<#
  soak-monitor.ps1 —— 对**已运行的服务**做长跑采样（T54）：不自己起服务，只读 /api/health、/api/ready、/api/state、/api/metrics 与进程/DB/日志大小。
  用途：部署后整夜观察生产服务；与 scripts\soak.ps1（自带临时实例）互补。
  用法：
    powershell -NoProfile -ExecutionPolicy Bypass -File scripts\soak-monitor.ps1 [-Hours 8] [-IntervalSec 300] [-Base http://127.0.0.1:8787] [-OutDir <目录>]
  输出：<OutDir>\samples.jsonl、summary.txt
  退出码：0 正常结束；1 期间出现 health 失败；2 参数错误。
  注意：只读调用，不发通知、不改状态；不读敏感内容（state 只取计数）。
#>
param(
  [double]$Hours = 8,
  [int]$IntervalSec = 300,
  [string]$Base = 'http://127.0.0.1:8787',
  [string]$OutDir = ''
)
$ErrorActionPreference = 'Stop'
$root = if ($OutDir) { $OutDir } else { Join-Path $env:TEMP ('arbiter-soak-mon-' + (Get-Date -Format 'yyyyMMdd-HHmmss')) }
New-Item -ItemType Directory -Force $root | Out-Null
$samples = Join-Path $root 'samples.jsonl'
$summary = Join-Path $root 'summary.txt'
$deadline = (Get-Date).AddHours($Hours)
$start = Get-Date
$failures = 0
$i = 0
while ((Get-Date) -lt $deadline) {
  $i++
  $now = Get-Date
  $h = $null; $ready = $null; $st = $null; $m = $null
  $healthErr = $null
  try { $h = Invoke-RestMethod "$Base/api/health" -TimeoutSec 8 } catch { $healthErr = $_.Exception.Message }
  try { $ready = Invoke-RestMethod "$Base/api/ready" -TimeoutSec 8 } catch { }
  try { $st = Invoke-RestMethod "$Base/api/state" -TimeoutSec 10 } catch { }
  try { $m = Invoke-RestMethod "$Base/api/metrics" -TimeoutSec 10 } catch { }
  $proc = $null
  if ($h -and $h.pid) { $proc = Get-Process -Id $h.pid -ErrorAction SilentlyContinue }
  $repo = Split-Path -Parent $PSScriptRoot
  $dataPath = if ($env:ARBITER_DATA_DIR) { $env:ARBITER_DATA_DIR } else { Join-Path $repo 'data' }
  $dbBytes = (Get-ChildItem $dataPath -Recurse -File -Filter '*.db' -ErrorAction SilentlyContinue | Measure-Object Length -Sum).Sum
  $sample = [ordered]@{
    at = $now.ToString('o')
    healthOk = [bool]($h -and $h.ok)
    healthErr = $healthErr
    ready = if ($ready) { [bool]$ready.ok } else { $null }
    readyReasons = if ($ready -and $ready.reasons) { @($ready.reasons) -join ',' } else { $null }
    pid = if ($h) { $h.pid } else { $null }
    uptimeSec = if ($h) { $h.uptimeSec } else { $null }
    workingSetMB = if ($proc) { [math]::Round($proc.WorkingSet64/1MB,1) } else { $null }
    handles = if ($proc) { $proc.HandleCount } else { $null }
    tasks = if ($st) { @($st.tasks).Count } else { $null }
    leases = if ($st) { @($st.leases).Count } else { $null }
    pending = if ($st) { @($st.pending).Count } else { $null }
    dbBytes = $dbBytes
    goroutines = if ($m -and $m.counters) { $m.counters.goroutines } else { $null }
  }
  $sample | ConvertTo-Json -Compress | Add-Content -Path $samples -Encoding UTF8
  if (-not ($h -and $h.ok)) { $failures++ }
  Start-Sleep -Seconds $IntervalSec
}
$elapsed = ((Get-Date) - $start).TotalHours
$parsed = Get-Content $samples -ErrorAction SilentlyContinue | ForEach-Object { try { $_ | ConvertFrom-Json } catch { } } | Where-Object { $_ }
$ws = @($parsed | Where-Object { $_.workingSetMB -ne $null } | ForEach-Object { [double]$_.workingSetMB })
$sum = @(
  'soak-monitor summary',
  "base: $Base",
  "samples: $($parsed.Count) over $([math]::Round($elapsed,2)) h",
  "health failures: $failures",
  "ready false count: " + @($parsed | Where-Object { $_.ready -eq $false }).Count,
  "workingSetMB first/last/min/max: " + $(if ($ws.Count) { '{0:N1} / {1:N1} / {2:N1} / {3:N1}' -f $ws[0], $ws[-1], ($ws | Measure-Object -Minimum).Minimum, ($ws | Measure-Object -Maximum).Maximum } else { 'n/a' }),
  "dbBytes last: " + $(if ($parsed.Count) { $parsed[-1].dbBytes } else { 'n/a' }),
  "uptimeSec last: " + $(if ($parsed.Count) { $parsed[-1].uptimeSec } else { 'n/a' })
)
$sum | Out-File $summary -Encoding UTF8
$sum | ForEach-Object { Write-Host $_ }
exit $(if ($failures -gt 0) { 1 } else { 0 })
