#Requires -Version 5.1
<#
.SYNOPSIS
    输出 Windows GPU Process Memory 的 per-process dedicated/shared 用量（best-effort）。
.DESCRIPTION
    使用系统性能计数器 GPU Process Memory；不是 nvidia-smi 的 per-process（WDDM 下常为 N/A）。
    仅用于观测/告警，不用于强制准入；无法关闭 NVIDIA sysmem fallback。
.NOTES
    退出码：0 输出 JSON；2 计数器不可用。
#>
[CmdletBinding()]
param()
$ErrorActionPreference = 'Stop'
try {
    $set = Get-Counter -ListSet 'GPU Process Memory' -ErrorAction Stop
} catch {
    [pscustomobject]@{ ok = $false; error = 'GPU Process Memory counters unavailable' } | ConvertTo-Json -Compress
    exit 2
}
$paths = @(
    '\GPU Process Memory(*)\Dedicated Usage',
    '\GPU Process Memory(*)\Shared Usage'
)
try {
    $samples = (Get-Counter -Counter $paths -MaxSamples 1 -ErrorAction Stop).CounterSamples
} catch {
    [pscustomobject]@{ ok = $false; error = $_.Exception.Message } | ConvertTo-Json -Compress
    exit 2
}
$byPid = @{}
foreach ($s in $samples) {
    if ($s.InstanceName -notmatch '^pid_(\d+)_') { continue }
    $pidNum = [int]$Matches[1]
    if (-not $byPid.ContainsKey($pidNum)) {
        $byPid[$pidNum] = [pscustomobject]@{ pid = $pidNum; process = $null; dedicatedMiB = 0.0; sharedMiB = 0.0 }
    }
    $row = $byPid[$pidNum]
    if ($s.Path -like '*Dedicated Usage') { $row.dedicatedMiB = [math]::Round($s.CookedValue / 1MB, 2) }
    elseif ($s.Path -like '*Shared Usage') { $row.sharedMiB = [math]::Round($s.CookedValue / 1MB, 2) }
}
foreach ($pidNum in $byPid.Keys) {
    try {
        $p = Get-Process -Id $pidNum -ErrorAction Stop
        $byPid[$pidNum].process = $p.ProcessName
    } catch {}
}
[pscustomobject]@{
    ok = $true
    source = 'Windows GPU Process Memory counters (WDDM best-effort)'
    note = 'Dedicated/Shared 来自系统计数器；不能替代 nvidia-smi 的显存账本，也不能强制关闭 sysmem fallback。'
    processes = @($byPid.Values | Sort-Object -Property dedicatedMiB -Descending)
} | ConvertTo-Json -Depth 5 -Compress
exit 0
