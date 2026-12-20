#Requires -Version 5.1
<#
.SYNOPSIS
    输出 Windows GPU Process Memory 的 per-process Local/Dedicated/Shared 用量（best-effort）。
.DESCRIPTION
    使用系统性能计数器 GPU Process Memory；不是 nvidia-smi 的 per-process（WDDM 下常为 N/A）。
    Local Usage 是本地段进程计数，优先参考；Dedicated Usage 原计数可能偏高；Shared Usage 原计数。
    三者按 PID + LUID + 物理节点对齐，同实例去重，按原始字节汇总后再舍入。
    不做动态适配器容量比较，不调用 nvidia-smi；仅观测/告警，不是准入账本。
.NOTES
    退出码：0 输出 JSON（可含 partial/null）；2 全部计数器不可用。
    字段兼容：dedicatedMiB 是旧名，与 Dedicated Usage 同值，至少保留一个迁移周期；绝不指向 Local。
#>
[CmdletBinding()]
param()
$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = New-Object System.Text.UTF8Encoding($false)
$OutputEncoding = [Console]::OutputEncoding

function Read-CounterSet {
    param([string]$CounterPath)
    try {
        $c = Get-Counter -Counter $CounterPath -MaxSamples 1 -ErrorAction Stop
        return [pscustomobject]@{ available = $true; error = $null; samples = @($c.CounterSamples) }
    } catch {
        return [pscustomobject]@{ available = $false; error = $_.Exception.Message; samples = @() }
    }
}

$defs = @(
    [pscustomobject]@{ name = 'local'; path = '\GPU Process Memory(*)\Local Usage' },
    [pscustomobject]@{ name = 'dedicated'; path = '\GPU Process Memory(*)\Dedicated Usage' },
    [pscustomobject]@{ name = 'shared'; path = '\GPU Process Memory(*)\Shared Usage' }
)
$counters = @{}
$adapters = @{}
$anyAvailable = $false

foreach ($def in $defs) {
    $r = Read-CounterSet -CounterPath $def.path
    $seenInstances = @{}
    $invalid = 0
    $ignored = 0
    if ($r.available) { $anyAvailable = $true }
    foreach ($s in @($r.samples)) {
        $inst = [string]$s.InstanceName
        if ($seenInstances.ContainsKey($inst)) { continue }
        $seenInstances[$inst] = $true
        if ($inst -notmatch '^pid_(\d+)_luid_(0x[0-9a-fA-F]+)_(0x[0-9a-fA-F]+)_phys_(\d+)(?:#\d+)?$') {
            $ignored++
            continue
        }
        $pidNum = [int]$Matches[1]
        $luid1 = $Matches[2].ToLowerInvariant()
        $luid2 = $Matches[3].ToLowerInvariant()
        $phys = [int]$Matches[4]
        try { $v = [double]$s.CookedValue } catch { $invalid++; continue }
        if ([double]::IsNaN($v) -or [double]::IsInfinity($v) -or $v -lt 0) { $invalid++; continue }
        $key = "$pidNum|$luid1|$luid2|$phys"
        if (-not $adapters.ContainsKey($key)) {
            $adapters[$key] = [pscustomobject]@{
                pid = $pidNum; luid1 = $luid1; luid2 = $luid2; phys = $phys
                localBytes = 0.0; dedicatedBytes = 0.0; sharedBytes = 0.0
                localSeen = $false; dedicatedSeen = $false; sharedSeen = $false
            }
        }
        $a = $adapters[$key]
        if ($def.name -eq 'local') { $a.localBytes += $v; $a.localSeen = $true }
        elseif ($def.name -eq 'dedicated') { $a.dedicatedBytes += $v; $a.dedicatedSeen = $true }
        else { $a.sharedBytes += $v; $a.sharedSeen = $true }
    }
    $counters[$def.name] = [pscustomobject]@{
        available = $r.available; error = $r.error; samples = @($r.samples).Count
        invalid = $invalid; ignored = $ignored
    }
}

if (-not $anyAvailable) {
    [pscustomobject][ordered]@{
        ok = $false
        error = 'GPU Process Memory counters unavailable'
        counters = $counters
    } | ConvertTo-Json -Depth 8 -Compress
    exit 2
}

$byPid = @{}
foreach ($a in $adapters.Values) {
    if (-not $byPid.ContainsKey($a.pid)) { $byPid[$a.pid] = @() }
    $byPid[$a.pid] += $a
}
$processNames = @{}
foreach ($pidNum in $byPid.Keys) {
    try { $processNames[$pidNum] = (Get-Process -Id $pidNum -ErrorAction Stop).ProcessName } catch { $processNames[$pidNum] = $null }
}

function Get-RowMetric {
    param($AdapterList, [string]$CounterName, [string]$SeenField, [string]$BytesField)
    $c = $counters[$CounterName]
    if (-not $c.available) { return [pscustomobject]@{ value = $null; status = 'unknown' } }
    $sum = 0.0; $seen = 0
    foreach ($a in $AdapterList) {
        if ($a.$SeenField) { $sum += [double]$a.$BytesField; $seen++ }
    }
    if ($seen -eq 0) { return [pscustomobject]@{ value = $null; status = 'unknown' } }
    $status = 'ok'
    if ($seen -lt $AdapterList.Count -or $c.invalid -gt 0 -or $c.ignored -gt 0) { $status = 'partial' }
    return [pscustomobject]@{ value = [math]::Round($sum / 1MB, 2); status = $status }
}

$rows = @()
$dedicatedBytesTotal = 0.0
$dedicatedComplete = [bool]$counters.dedicated.available
if ($dedicatedComplete -and ($counters.dedicated.invalid -gt 0 -or $counters.dedicated.ignored -gt 0)) { $dedicatedComplete = $false }
foreach ($pidNum in $byPid.Keys) {
    $list = @($byPid[$pidNum] | Sort-Object -Property phys, luid1, luid2)
    $local = Get-RowMetric $list 'local' 'localSeen' 'localBytes'
    $ded = Get-RowMetric $list 'dedicated' 'dedicatedSeen' 'dedicatedBytes'
    $shared = Get-RowMetric $list 'shared' 'sharedSeen' 'sharedBytes'
    $details = @()
    foreach ($a in $list) {
        $lv = $null; $dv = $null; $sv = $null
        if ($a.localSeen) { $lv = [math]::Round($a.localBytes / 1MB, 2) }
        if ($a.dedicatedSeen) { $dv = [math]::Round($a.dedicatedBytes / 1MB, 2) }
        if ($a.sharedSeen) { $sv = [math]::Round($a.sharedBytes / 1MB, 2) }
        if ($a.dedicatedSeen) { $dedicatedBytesTotal += [double]$a.dedicatedBytes }
        $details += [pscustomobject][ordered]@{
            luid = "$($a.luid1):$($a.luid2)"; physicalNode = $a.phys
            localMiB = $lv
            dedicatedUsageMiB = $dv
            sharedMiB = $sv
        }
    }
    if ($ded.status -ne 'ok') { $dedicatedComplete = $false }
    $rows += [pscustomobject][ordered]@{
        pid = $pidNum; process = $processNames[$pidNum]
        localMiB = $local.value; localStatus = $local.status
        dedicatedUsageMiB = $ded.value; dedicatedUsageStatus = $ded.status
        dedicatedMiB = $ded.value
        sharedMiB = $shared.value; sharedStatus = $shared.status
        adapters = @($details)
    }
}

$rows = @($rows | Sort-Object -Property `
    @{ Expression = { if ($_.localMiB -ne $null) { 1 } else { 0 } }; Descending = $true }, `
    @{ Expression = { if ($_.localMiB -ne $null) { [double]$_.localMiB } else { -1.0 } }; Descending = $true }, `
    @{ Expression = { if ($_.dedicatedUsageMiB -ne $null) { 1 } else { 0 } }; Descending = $true }, `
    @{ Expression = { if ($_.dedicatedUsageMiB -ne $null) { [double]$_.dedicatedUsageMiB } else { -1.0 } }; Descending = $true }, `
    @{ Expression = { [int]$_.pid }; Descending = $false })

$partial = $false
foreach ($k in $counters.Keys) {
    $c = $counters[$k]
    if (-not $c.available -or $c.invalid -gt 0 -or $c.ignored -gt 0) { $partial = $true }
}
$total = $null
if ($dedicatedComplete -and $rows.Count -gt 0) { $total = [math]::Round($dedicatedBytesTotal / 1MB, 2) }
[pscustomobject][ordered]@{
    ok = $true
    source = 'Windows GPU Process Memory counters (WDDM best-effort)'
    note = 'Local Usage=本地段进程计数，优先参考（不保证所有驱动下精确等于物理驻留）；Dedicated Usage 原计数，可能偏高（本字段不是已测得的 commit 预约量）；Shared Usage 原计数。仅观测/告警，不是准入账本；容量未对齐，adapterTotalMiB/commitWarning 保持 null。旧 dedicatedMiB 与 Dedicated 原读数同值。'
    partial = $partial
    counters = $counters
    dedicatedUsageTotalMiB = $total
    adapterTotalMiB = $null
    commitWarning = $null
    processes = @($rows)
} | ConvertTo-Json -Depth 10 -Compress
exit 0
