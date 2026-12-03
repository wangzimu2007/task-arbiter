<#
  rollback-to-v1.ps1 —— 从 v2 回滚到 Python 版 v1（目标 < 60 秒）

  什么时候用：
    - 切换后 `/api/state` 不通、或夜间任务开始失败
    - 阶段演练发现 v2 行为不对，想立刻恢复原状

  它做什么：
    1) 卸载 v2 服务（提权）
    2) 用 v1 自己的启动脚本拉起 Python 版
    3) 校验 8787 的 /api/state 正常，并打印实体数量

  安全边界：
    - **不删 v1 的 state.json、不改 v1 代码**
    - 只动服务注册，v1 的数据文件全程只读

  用法：
      .\scripts\rollback-to-v1.ps1            # 干跑：只打印将执行的步骤
      .\scripts\rollback-to-v1.ps1 -Confirm   # 真执行

  退出码：0 已回滚且 v1 正常；1 失败
#>
param(
    [switch]$Confirm,
    [string]$V1Dir = '',   # 空=自动探测
    [int]$Port = 8787
)

$ErrorActionPreference = 'Continue'
. (Join-Path $PSScriptRoot 'arbiter-paths.ps1')
if (-not $V1Dir) { $V1Dir = Get-V1Dir }
$root = Split-Path -Parent $PSScriptRoot
$exe = Join-Path $root 'bin\arbiter.exe'

$startV1 = Join-Path $V1Dir 'start-arbiter.ps1'
Write-Host "回滚到 v1（$V1Dir，端口 $Port）" -ForegroundColor Cyan
Write-Host "  1) 卸载服务 TaskArbiterV2（提权）"
Write-Host "  2) 拉起 v1：$startV1"
Write-Host "  3) 校验 http://127.0.0.1:$Port/api/state"

if (-not (Test-Path $startV1)) { Write-Host "找不到 v1 启动脚本：$startV1" -ForegroundColor Red; exit 1 }
if (-not $Confirm) { Write-Host "`n这是干跑；确认执行加 -Confirm" -ForegroundColor Yellow; exit 0 }

# 1) 卸服务
if (Test-Path $exe) {
    try {
        $p = Start-Process -FilePath $exe -ArgumentList @('service', 'uninstall') -Verb RunAs -PassThru -Wait -ErrorAction Stop
        Write-Host "  卸载退出码=$($p.ExitCode)"
    } catch {
        Write-Host "  卸载失败/取消：$($_.Exception.Message)" -ForegroundColor Yellow
    }
}

# 2) 拉起 v1
Write-Host '  启动 v1…'
$vp = Start-Process -FilePath 'powershell.exe' -ArgumentList @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', $startV1) -PassThru -WindowStyle Hidden
Write-Host "  v1 启动进程 pid=$($vp.Id)"

# 3) 校验（最多等 20 秒）
$ok = $false
for ($i = 1; $i -le 10; $i++) {
    Start-Sleep -Seconds 2
    try {
        $s = Invoke-RestMethod "http://127.0.0.1:$Port/api/state" -TimeoutSec 4
        Write-Host ("  ✅ v1 已恢复：mode={0} tasks={1} leases={2} registry={3}" -f $s.mode, @($s.tasks).Count, @($s.leases).Count, @($s.registry).Count) -ForegroundColor Green
        $ok = $true
        break
    } catch { }
}
if (-not $ok) {
    Write-Host "  ❌ 20 秒内 v1 没起来，检查 $V1Dir 的日志与端口占用" -ForegroundColor Red
    exit 1
}
Write-Host "`n回滚完成；记得看一眼下一批计划任务是否正常" -ForegroundColor Green
exit 0
