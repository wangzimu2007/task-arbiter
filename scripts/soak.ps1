<#
  soak.ps1 —— 长跑观察（T54）：起一个隔离的临时实例，周期性采样健康/资源/指标，输出 JSONL 与汇总。
  用途：整夜 soak、发布前稳定性验证；不碰生产库/服务，不对外发通知。
  用法：
    powershell -NoProfile -ExecutionPolicy Bypass -File scripts\soak.ps1 [-Hours 8] [-IntervalSec 300] [-Probe fake|real] [-OutDir <目录>]
  输出：<OutDir>\samples.jsonl（每次采样一行 JSON）、<OutDir>\summary.txt、<OutDir>\server.log
  退出码：0 采样完成；1 采样期间出现 health 失败/进程退出；2 参数/环境错误。
  隔离：数据目录/端口/临时目录全部在 %TEMP%；设置 ARBITER_NOTIFY_DISABLED=1（不真发通知）；
        PROGRAMDATA/LOCALAPPDATA 重定向到临时目录（避免污染生产发现文件）。
  注意：本脚本用于验证，不是生产服务；-Hours 到点自动停实例并清理（保留采样证据）。
#>
#Requires -Version 5.1
param(
  [double]$Hours = 8,
  [int]$IntervalSec = 300,
  [ValidateSet('fake','real')][string]$Probe = 'fake',
  [string]$OutDir = ''
)
$ErrorActionPreference = 'Stop'
$repo = Split-Path -Parent $PSScriptRoot
$soakRoot = if ($OutDir) { $OutDir } else { Join-Path $env:TEMP ('arbiter-soak-' + (Get-Date -Format 'yyyyMMdd-HHmmss')) }
New-Item -ItemType Directory -Force $soakRoot | Out-Null
$dataDir = Join-Path $soakRoot 'data'
$localAppData = Join-Path $soakRoot 'localappdata'
$programData = Join-Path $soakRoot 'programdata'
New-Item -ItemType Directory -Force $dataDir, $localAppData, $programData | Out-Null
$samples = Join-Path $soakRoot 'samples.jsonl'
$summary = Join-Path $soakRoot 'summary.txt'
$serverLog = Join-Path $soakRoot 'server.log'

# 选二进制：优先环境变量 ARBITER_SOAK_EXE，其次仓库 deploy-artifacts 下最新构建，最后 bin\arbiter.exe
$bin = $env:ARBITER_SOAK_EXE
if (-not $bin -or -not (Test-Path $bin)) {
  $cands = @()
  $art = Join-Path $repo 'deploy-artifacts'
  if (Test-Path $art) { $cands += Get-ChildItem $art -Recurse -Filter 'arbiter.exe' -ErrorAction SilentlyContinue | Sort-Object LastWriteTime -Descending | Select-Object -ExpandProperty FullName }
  $cands += (Join-Path $repo 'bin\arbiter.exe')
  $bin = $cands | Where-Object { $_ -and (Test-Path $_) } | Select-Object -First 1
}
if (-not $bin) { Write-Host '找不到 arbiter.exe（可设置 ARBITER_SOAK_EXE）'; exit 2 }

# 随机端口（避开生产 8787）
$port = Get-Random -Minimum 19000 -Maximum 19999
$env:PROGRAMDATA = $programData
$env:LOCALAPPDATA = $localAppData
$env:ARBITER_NOTIFY_DISABLED = '1'
$env:ARBITER_ALLOW_UNVERIFIED_DESKTOP = '1'
# serve 子命令没有 -workdir：用 cwd + 绝对 db 隔离工作目录（dataDir 回落到 <cwd>\data）。
$argList = @('serve', '-addr', "127.0.0.1:$port", '-db', (Join-Path $dataDir 'arbiter.db'), '-probe', $Probe)
$proc = Start-Process -FilePath $bin -ArgumentList $argList -WorkingDirectory $soakRoot -RedirectStandardOutput $serverLog -RedirectStandardError (Join-Path $soakRoot 'server.err.log') -PassThru -WindowStyle Hidden
Write-Host "soak: exe=$bin port=$port pid=$($proc.Id) out=$soakRoot"

function Get-Health {
  try { return Invoke-RestMethod "http://127.0.0.1:$port/api/health" -TimeoutSec 5 } catch { return $null }
}
$deadline = (Get-Date).AddHours($Hours)
$i = 0
$failures = 0
$start = Get-Date
while ((Get-Date) -lt $deadline) {
  $i++
  $now = Get-Date
  $proc.Refresh()
  $alive = -not $proc.HasExited
  $h = Get-Health
  $state = $null
  $metrics = $null
  try { $state = Invoke-RestMethod "http://127.0.0.1:$port/api/state" -TimeoutSec 8 } catch { }
  try { $metrics = Invoke-RestMethod "http://127.0.0.1:$port/api/metrics" -TimeoutSec 8 } catch { }
  $dbBytes = (Get-ChildItem $dataDir -Recurse -File -Filter '*.db' -ErrorAction SilentlyContinue | Measure-Object Length -Sum).Sum
  $logBytes = (Get-ChildItem $dataDir -Recurse -File -Filter '*.log' -ErrorAction SilentlyContinue | Measure-Object Length -Sum).Sum
  $sample = [ordered]@{
    at = $now.ToString('o'); alive = $alive; healthOk = [bool]($h -and $h.ok); pid = $proc.Id
    workingSetMB = if ($alive) { [math]::Round($proc.WorkingSet64/1MB,1) } else { $null }
    handles = if ($alive) { $proc.HandleCount } else { $null }
    tasks = if ($state) { @($state.tasks).Count } else { $null }
    leases = if ($state) { @($state.leases).Count } else { $null }
    pending = if ($state) { @($state.pending).Count } else { $null }
    dbBytes = $dbBytes; logBytes = $logBytes
    goroutines = if ($metrics -and $metrics.counters) { $metrics.counters.goroutines } else { $null }
  }
  $sample | ConvertTo-Json -Compress | Add-Content -Path $samples -Encoding UTF8
  if (-not $alive -or -not ($h -and $h.ok)) { $failures++ }
  Start-Sleep -Seconds $IntervalSec
}
# 收尾：停实例
if (-not $proc.HasExited) { Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue }
$elapsed = ((Get-Date) - $start).TotalHours
$lines = Get-Content $samples -ErrorAction SilentlyContinue
$parsed = $lines | ForEach-Object { try { $_ | ConvertFrom-Json } catch { } } | Where-Object { $_ }
$ws = @($parsed | Where-Object { $_.workingSetMB -ne $null } | ForEach-Object { [double]$_.workingSetMB })
$sum = @(
  "soak summary",
  "exe: $bin",
  "port: $port",
  "samples: $($parsed.Count) over $([math]::Round($elapsed,2)) h",
  "health/alive failures: $failures",
  "workingSetMB first/last/min/max: " + $(if ($ws.Count) { '{0:N1} / {1:N1} / {2:N1} / {3:N1}' -f $ws[0], $ws[-1], ($ws | Measure-Object -Minimum).Minimum, ($ws | Measure-Object -Maximum).Maximum } else { 'n/a' }),
  "dbBytes last: " + $(if ($parsed.Count) { $parsed[-1].dbBytes } else { 'n/a' })
)
$sum | Out-File $summary -Encoding UTF8
$sum | ForEach-Object { Write-Host $_ }
exit $(if ($failures -gt 0) { 1 } else { 0 })
