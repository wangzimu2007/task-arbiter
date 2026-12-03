<#
  refresh-parallel.ps1 —— 把 v1 的最新快照重新导入 v2 的观察库，并重启 8788

  为什么需要：
    v2 的观察实例用的是导入那一刻的快照；v1 之后新建的任务不会自动同步，
    导致并行对比里 tasks/leases 永远分叉。定期重导后这些字段才可比。

  安全设计：
    - 只读 v1 的 state.json（复制一份再导入，绝不写 v1）
    - 解析失败（v1 正在写）就重试 3 次；仍失败就放弃本次，不动 v2
    - 只重建 data/parallel.db，不碰 data/arbiter.db

  用法：
      .\scripts\refresh-parallel.ps1           # 重导 + 重启 8788
      .\scripts\refresh-parallel.ps1 -DryRun   # 只检查快照是否可读
#>
param(
    [switch]$DryRun,
    [string]$SrcState = '',   # 空=自动探测
    [string]$DB = 'data\parallel.db',
    # 空=自动探测 v2 端口
    [string]$Addr = ''
)

$ErrorActionPreference = 'Continue'
. (Join-Path $PSScriptRoot 'arbiter-paths.ps1')
if (-not $SrcState) { $SrcState = Get-V1StatePath }
. (Join-Path $PSScriptRoot 'resolve-endpoint.ps1')
if (-not $Addr) {
    try { $Addr = (Resolve-ArbiterUrl -Prefer v2 -ExcludePorts @(8787)) -replace '^http://', '' }
    catch { $Addr = '127.0.0.1:8788' }
}
$root = Split-Path -Parent $PSScriptRoot
Push-Location $root

function Log($m) { Write-Host ("[{0}] {1}" -f (Get-Date -Format 'HH:mm:ss'), $m) }

# 1) 取一份可解析的快照
$tmp = Join-Path $env:TEMP ("arbiter-snap-{0}.json" -f (Get-Date -Format 'HHmmss'))
$ok = $false
for ($i = 1; $i -le 3; $i++) {
    try {
        Copy-Item $SrcState $tmp -Force -ErrorAction Stop
        $null = Get-Content $tmp -Raw -Encoding UTF8 | ConvertFrom-Json
        $ok = $true
        break
    } catch {
        Log ("快照读取失败（第 $i 次）：$($_.Exception.Message)")
        Start-Sleep -Seconds 2
    }
}
if (-not $ok) {
    Log '拿不到可解析的 v1 快照，放弃本次刷新（v2 保持原状）'
    Remove-Item $tmp -Force -ErrorAction SilentlyContinue
    Pop-Location
    exit 1
}
Log ("快照可用：{0}" -f $tmp)

if ($DryRun) {
    Log 'DryRun：不重启、不导入'
    Remove-Item $tmp -Force -ErrorAction SilentlyContinue
    Pop-Location
    exit 0
}

# 2) 停掉当前的 8788 观察实例
$procs = Get-CimInstance Win32_Process -Filter "Name='arbiter.exe'" |
         Where-Object { $_.CommandLine -like "*serve*$Addr*" }
foreach ($p in $procs) {
    Log ("停止观察实例 pid=$($p.ProcessId)")
    Stop-Process -Id $p.ProcessId -Force -ErrorAction SilentlyContinue
}
Start-Sleep -Seconds 1

# 3) 导入 + 启动
$import = & '.\bin\arbiter.exe' import -from $tmp -db $DB 2>&1
Log ("导入：$import")
$proc = Start-Process -FilePath (Join-Path $root 'bin\arbiter.exe') `
    -ArgumentList @('serve', '-addr', $Addr, '-db', $DB) `
    -WorkingDirectory $root -PassThru -WindowStyle Hidden
Start-Sleep -Seconds 2

# 4) 验收
try {
    $st = Invoke-RestMethod "http://$Addr/api/state" -TimeoutSec 8
    Log ("已恢复：mode={0} tasks={1} leases={2} pid={3}" -f $st.mode, @($st.tasks).Count, @($st.leases).Count, $proc.Id)
    # 记一条刷新事件，供报告按"刷新点"切分统计
    $evFile = Join-Path $root 'logs\parallel-events.log'
    ("{0} refresh tasks={1} leases={2} mode={3}" -f (Get-Date -Format 'yyyy-MM-dd HH:mm:ss'), @($st.tasks).Count, @($st.leases).Count, $st.mode) |
        Out-File $evFile -Append -Encoding utf8
} catch {
    Log ("启动后查询失败：$($_.Exception.Message)")
}
Remove-Item $tmp -Force -ErrorAction SilentlyContinue
Pop-Location
exit 0
