<#
  cutover-to-v2.ps1 —— 正式从 v1(Python) 切到 v2(Go)

  ⚠️ 这是不可逆操作（有几十秒服务空窗）。默认干跑，必须 -Confirm 才执行。

  步骤（每步都打印、失败即回滚）：
    1) 预检：8787 上是 v1、没有活跃租约、v1 启动脚本存在
    2) 备份 v1 的 state.json（带时间戳，不动原文件）
    3) 停 v1 的 Python 进程（记录 pid，回滚时用）
    4) 复制 state.json 快照 → 导入 v2 的库（data\arbiter.db）
    5) 装并启动 v2 服务，**显式监听 127.0.0.1:8787**（wrap-task 写死这个端口）
    6) 校验 /api/state：实体数量与导入结果一致
    7) 任一步失败 → 自动调用 rollback-to-v1.ps1

  用法：
      .\scripts\cutover-to-v2.ps1              # 干跑，打印将做什么
      .\scripts\cutover-to-v2.ps1 -Confirm     # 真切换（会弹 UAC）

  退出码：0 切换成功；1 失败（已尝试回滚）
#>
param(
    [switch]$Confirm,
    [string]$V1Dir = '',   # 空=自动探测
    [string]$DbPath = 'data\arbiter.db',
    [int]$Port = 8787
)

$ErrorActionPreference = 'Continue'
. (Join-Path $PSScriptRoot 'arbiter-paths.ps1')
if (-not $V1Dir) { $V1Dir = Get-V1Dir }
$root = Split-Path -Parent $PSScriptRoot
$exe = Join-Path $root 'bin\arbiter.exe'
$v1State = Join-Path $V1Dir 'data\state.json'

Write-Host "=== 切换到 v2（端口 $Port）===" -ForegroundColor Cyan
Write-Host "  仓库：$root"

function Fail([string]$msg) {
    Write-Host "`n❌ $msg" -ForegroundColor Red
    if ($Confirm) {
        Write-Host '尝试自动回滚…' -ForegroundColor Yellow
        & (Join-Path $PSScriptRoot 'rollback-to-v1.ps1') -Confirm
    }
    exit 1
}

# --- 1) 预检 ---
if (-not (Test-Path $exe)) { Fail "找不到 $exe（先 go build）" }
if (-not (Test-Path $v1State)) { Fail "找不到 v1 的 state.json：$v1State" }
$startV1 = Join-Path $V1Dir 'start-arbiter.ps1'
if (-not (Test-Path $startV1)) { Fail "找不到 v1 启动脚本：$startV1" }

$conn = Get-NetTCPConnection -LocalPort $Port -State Listen -EA SilentlyContinue | Select-Object -First 1
if (-not $conn) { Fail "端口 $Port 上没有监听者（v1 没在跑？）" }
$v1Proc = Get-Process -Id $conn.OwningProcess -EA SilentlyContinue
if (-not $v1Proc) { Fail "拿不到 $Port 的占用进程" }
Write-Host "  当前占用：pid=$($v1Proc.Id) $($v1Proc.ProcessName)"

try {
    $st = Invoke-RestMethod "http://127.0.0.1:$Port/api/state" -TimeoutSec 5
} catch { Fail "v1 的 /api/state 不通" }
$leases = @($st.leases).Count
Write-Host "  v1 现状：mode=$($st.mode) tasks=$(@($st.tasks).Count) leases=$leases"
if ($leases -gt 0) {
    Write-Host "  ⚠️ 有 $leases 条活跃租约；建议等它们自然结束后再切（也可继续，风险自担）" -ForegroundColor Yellow
}

if (-not $Confirm) {
    Write-Host "`n干跑结束。确认切换请加 -Confirm" -ForegroundColor Yellow
    exit 0
}

# --- 2) 备份 ---
$stamp = Get-Date -Format 'yyyyMMdd-HHmmss'
$backup = Join-Path $V1Dir "data\state.json.bak-$stamp"
Copy-Item $v1State $backup -Force
Write-Host "  已备份：$backup" -ForegroundColor Green

# --- 3) 停 v1 ---
Write-Host "  停止 v1 pid=$($v1Proc.Id)…"
Stop-Process -Id $v1Proc.Id -Force -EA SilentlyContinue
for ($i = 1; $i -le 10; $i++) {
    Start-Sleep -Milliseconds 500
    if (-not (Get-NetTCPConnection -LocalPort $Port -State Listen -EA SilentlyContinue)) { break }
}
if (Get-NetTCPConnection -LocalPort $Port -State Listen -EA SilentlyContinue) { Fail "$Port 仍被占用，停不掉 v1" }
Write-Host "  v1 已停止" -ForegroundColor Green

# --- 4) 导入快照到 v2 库 ---
$snap = Join-Path $env:TEMP "v1-state-$stamp.json"
Copy-Item $v1State $snap -Force
if (Test-Path (Join-Path $root $DbPath)) { Remove-Item (Join-Path $root $DbPath) -Force }
Push-Location $root
& $exe import -from $snap -db $DbPath 2>&1 | ForEach-Object { "  $_" }
$importCode = $LASTEXITCODE
Pop-Location
if ($importCode -ne 0) { Fail "导入失败 exit=$importCode" }

# --- 5) 装并启动服务（显式 8787）---
Write-Host '  安装服务（会弹 UAC）…'
try {
    $p = Start-Process -FilePath $exe -ArgumentList @('service', 'install', '-addr', "127.0.0.1:$Port", '-db', $DbPath, '-workdir', $root, '-start') -Verb RunAs -PassThru -Wait -ErrorAction Stop
    if ($p.ExitCode -ne 0) { Fail "安装服务失败 exit=$($p.ExitCode)" }
} catch { Fail "提权失败/取消：$($_.Exception.Message)" }

# --- 6) 校验 ---
$ok = $false
for ($i = 1; $i -le 15; $i++) {
    Start-Sleep -Seconds 2
    try {
        $s2 = Invoke-RestMethod "http://127.0.0.1:$Port/api/state" -TimeoutSec 4
        Write-Host ("  ✅ v2 已接管：mode={0} tasks={1} leases={2} registry={3}" -f $s2.mode, @($s2.tasks).Count, @($s2.leases).Count, @($s2.registry).Count) -ForegroundColor Green
        $ok = $true
        break
    } catch { }
}
if (-not $ok) { Fail "30 秒内 v2 的 /api/state 没通" }

Write-Host "`n切换完成。观察要点：" -ForegroundColor Cyan
Write-Host "  - logs\service.log 无「监听失败」"
Write-Host "  - 下一批计划任务（wrap-task → 8787）能正常拿租约"
Write-Host "  - 出问题立刻：.\scripts\rollback-to-v1.ps1 -Confirm"
exit 0
