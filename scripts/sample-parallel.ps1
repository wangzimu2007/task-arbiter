<#
  sample-parallel.ps1 —— 整夜并行观察：每 10 分钟抓 v1(8787) 与 v2(8788) 的 state，写 CSV。

  只读，不向任何一边发写请求。
  用法：powershell -NoProfile -ExecutionPolicy Bypass -File scripts\sample-parallel.ps1
#>
param(
    [string]$Out = 'logs\parallel-20261130.csv',
    [string]$Until = '2026-12-01 08:30',
    [int]$IntervalSec = 600,
    [int]$RefreshEvery = 6,  # 每 N 个采样点重导一次 v1 快照（让 tasks/leases 可比）
    [string]$v1Url = ',     # 空=自动探测
    [string]$v2Url = '
)

$ErrorActionPreference = 'Continue'
. (Join-Path $PSScriptRoot 'resolve-endpoint.ps1')
$root = Split-Path -Parent $PSScriptRoot
Push-Location $root
New-Item -ItemType Directory -Force -Path 'logs' | Out-Null
if (-not (Test-Path $Out)) {
    'time,v1_mode,v2_mode,v1_tasks,v2_tasks,v1_leases,v2_leases,v1_debts,v2_debts,v1_cal,v2_cal,v1_resv,v2_resv,v1_week,v2_week,v1_vramFree,v2_vramFree' |
        Out-File $Out -Encoding utf8
}

function Get-State([string]$url) {
    try { return Invoke-RestMethod $url -TimeoutSec 8 } catch { return $null }
}

function Num($st, [scriptblock]$pick) {
    if ($null -eq $st) { return 'ERR' }
    try { return (& $pick $st) } catch { return 'ERR' }
}

function Invoke-Refresh {
    $refresh = Join-Path $PSScriptRoot 'refresh-parallel.ps1'
    if (-not (Test-Path $refresh)) { return $false }
    & powershell -NoProfile -ExecutionPolicy Bypass -File $refresh *>> (Join-Path $root 'logs\parallel-refresh.log')
    return $true
}

$deadline = Get-Date $Until
$failStreak = 0
$n = 0
while ((Get-Date) -lt $deadline) {
    $t = Get-Date -Format 'yyyy-MM-dd HH:mm:ss'
    # 端口不写死：优先环境变量/addr.txt，再按 v1→8787、v2→8788/addr 顺序探测
    if (-not $v1Url) { $v1Url = Resolve-ArbiterUrl -Prefer v1 -TimeoutSec 2 }
    if (-not $v2Url) { try { $v2Url = Resolve-ArbiterUrl -Prefer v2 -TimeoutSec 2 -ExcludePorts @((Get-ArbiterPort $v1Url)) } catch { $v2Url = '' } }
    $a = if ($v1Url) { Get-State ($v1Url + '/api/state') } else { $null }
    $b = if ($v2Url) { Get-State ($v2Url + '/api/state') } else { $null }
    $row = @(
        $t,
        (Num $a { param($s) $s.mode }), (Num $b { param($s) $s.mode }),
        (Num $a { param($s) @($s.tasks).Count }), (Num $b { param($s) @($s.tasks).Count }),
        (Num $a { param($s) @($s.leases).Count }), (Num $b { param($s) @($s.leases).Count }),
        (Num $a { param($s) @($s.debts).Count }), (Num $b { param($s) @($s.debts).Count }),
        (Num $a { param($s) @($s.calendar).Count }), (Num $b { param($s) @($s.calendar).Count }),
        (Num $a { param($s) @($s.reserved).Count }), (Num $b { param($s) @($s.reserved).Count }),
        (Num $a { param($s) $s.currentWeek }), (Num $b { param($s) $s.currentWeek }),
        (Num $a { param($s) $s.ledger.vram.freeRealGB }), (Num $b { param($s) $s.ledger.vram.freeRealGB })
    ) -join ','
    $row | Out-File $Out -Append -Encoding utf8
    $n++

    # 自愈：v2 连续两次取不到 state，就重导快照重启（只影响观察实例）
    if ($null -eq $b) { $failStreak++ } else { $failStreak = 0 }
    $refreshed = $false
    if ($failStreak -ge 2) {
        if (Invoke-Refresh) { $refreshed = $true; $failStreak = 0 }
    }

    # 定期重导：让 v2 的 tasks/leases 跟上 v1，否则这两个字段永远分叉
    # 同一次迭代已经刷过就不再刷（否则会连着重启两次）
    if (-not $refreshed -and $RefreshEvery -gt 0 -and ($n % $RefreshEvery) -eq 0) {
        $null = Invoke-Refresh
    }
    Start-Sleep -Seconds $IntervalSec
}
"采样结束：$n 行 → $Out"
Pop-Location
