#Requires -Version 5.1
<#
.SYNOPSIS
    输出 Windows GPU Process Memory 的 per-process Local/Dedicated/Shared 用量（best-effort）。
.DESCRIPTION
    使用系统性能计数器 GPU Process Memory；不是 nvidia-smi 的 per-process（WDDM 下常为 N/A）。
    Local Usage 是本地段进程计数，优先参考；Dedicated Usage 原计数可能偏高；Shared Usage 原计数。
    按 PID + LUID + 物理节点对齐、按实例编号核对完整性，同实例去重，原始字节汇总后再舍入。
    仅接受有效状态（Status 0/1）和非空有限非负 Raw/Cooked；无效样本不参与合计。
    不做动态适配器容量比较，不调用 nvidia-smi；仅观测/告警，不是准入账本。
.NOTES
    退出码：0 输出 JSON（可含 partial/null）；2 全部计数器不可用。
    partial 行值是可用小计，不完整、不用于比较；unknown 不等于真实 0。
    顶层 partial 汇总计数器不可用/无效/忽略样本以及各行缺项/部分状态；成功空列表单独返回 []。
    字段兼容：dedicatedMiB 是旧名，与 Dedicated Usage 同值，至少保留一个迁移周期；绝不指向 Local。
#>
[CmdletBinding()]
param()
$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = New-Object System.Text.UTF8Encoding($false)
$OutputEncoding = [Console]::OutputEncoding

function Read-CounterSet {
    param([string]$CounterPath)
    $errs = @()
    try {
        # Get-Counter can emit a non-terminating error when only some samples
        # have a bad Status (observed on the service account for Dedicated).
        # Keep any returned samples; per-sample validation below rejects the
        # bad ones without discarding the valid counter data.
        $c = Get-Counter -Counter $CounterPath -MaxSamples 1 -ErrorAction SilentlyContinue -ErrorVariable +errs
        $samples = @()
        if ($null -ne $c) { $samples = @($c.CounterSamples) }
        if ($samples.Count -gt 0) {
            $msg = $null
            if ($errs.Count -gt 0) { $msg = (($errs | ForEach-Object { $_.Exception.Message }) -join '; ') }
            return [pscustomobject]@{ available = $true; error = $msg; samples = $samples }
        }
        if ($errs.Count -gt 0) {
            $msg = (($errs | ForEach-Object { $_.Exception.Message }) -join '; ')
            return [pscustomobject]@{ available = $false; error = $msg; samples = @() }
        }
        return [pscustomobject]@{ available = $true; error = $null; samples = @() }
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
$counterInstances = @{}
$invalidByPid = @{}
$adapterInstances = @{}
$adapters = @{}
$anyAvailable = $false

foreach ($def in $defs) {
    $r = Read-CounterSet -CounterPath $def.path
    $seenInstances = @{}
    $invalid = 0
    $ignored = 0
    $badPids = @{}
    if ($r.available) { $anyAvailable = $true }
    $counterInstances[$def.name] = @{}
    $invalidByPid[$def.name] = @{}
    foreach ($s in @($r.samples)) {
        if ($null -eq $s) { $invalid++; continue }
        $inst = [string]$s.InstanceName
        if ($seenInstances.ContainsKey($inst)) { continue }
        $seenInstances[$inst] = $true
        if ($inst -notmatch '^pid_(\d+)_luid_(0x[0-9a-fA-F]+)_(0x[0-9a-fA-F]+)_phys_(\d+)(#\d+)?$') {
            $ignored++
            continue
        }
        $pidNum = [int]$Matches[1]
        $luid1 = $Matches[2].ToLowerInvariant()
        $luid2 = $Matches[3].ToLowerInvariant()
        $phys = [int]$Matches[4]
        $suffix = ''
        if ($Matches[5]) { $suffix = [string]$Matches[5] }
        if ($pidNum -le 0) {
            $ignored++
            continue
        }
        $key = "$pidNum|$luid1|$luid2|$phys"
        $instanceKey = "$key|$suffix"
        $counterInstances[$def.name][$instanceKey] = $true
        if (-not $adapterInstances.ContainsKey($key)) { $adapterInstances[$key] = @{} }
        $adapterInstances[$key][$instanceKey] = $true
        if (-not $adapters.ContainsKey($key)) {
            $adapters[$key] = [pscustomobject]@{
                key = $key; pid = $pidNum; luid1 = $luid1; luid2 = $luid2; phys = $phys
                localBytes = 0.0; dedicatedBytes = 0.0; sharedBytes = 0.0
                localSeen = $false; dedicatedSeen = $false; sharedSeen = $false
            }
        }

        # Validate the sample BEFORE any numeric cast. Null/empty raw or cooked
        # values must never silently become 0. Only PDH valid/new data (0/1) count.
        $statusValue = $s.Status
        $rawText = $s.RawValue
        $cookedValue = $s.CookedValue
        $bad = $false
        if ($null -eq $statusValue -or $null -eq $rawText -or $null -eq $cookedValue) { $bad = $true }
        elseif (($rawText -is [string]) -and [string]::IsNullOrWhiteSpace($rawText)) { $bad = $true }
        elseif (($cookedValue -is [string]) -and [string]::IsNullOrWhiteSpace($cookedValue)) { $bad = $true }
        $statusNum = -1
        $raw = 0.0
        $v = 0.0
        if (-not $bad) {
            try { $statusNum = [int]$statusValue } catch { $bad = $true }
        }
        if (-not $bad -and $statusNum -ne 0 -and $statusNum -ne 1) { $bad = $true }
        if (-not $bad) {
            try { $raw = [double]$rawText; $v = [double]$cookedValue } catch { $bad = $true }
        }
        if (-not $bad) {
            if ([double]::IsNaN($raw) -or [double]::IsInfinity($raw) -or $raw -lt 0 -or
                [double]::IsNaN($v) -or [double]::IsInfinity($v) -or $v -lt 0) { $bad = $true }
        }
        if ($bad) {
            $invalid++
            if (-not $badPids.ContainsKey($pidNum)) { $badPids[$pidNum] = 0 }
            $badPids[$pidNum] = [int]$badPids[$pidNum] + 1
            continue
        }

        $a = $adapters[$key]
        if ($def.name -eq 'local') { $a.localBytes += $v; $a.localSeen = $true }
        elseif ($def.name -eq 'dedicated') { $a.dedicatedBytes += $v; $a.dedicatedSeen = $true }
        else { $a.sharedBytes += $v; $a.sharedSeen = $true }
    }
    $invalidByPid[$def.name] = $badPids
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
    param($AdapterList, [string]$CounterName, [string]$SeenField, [string]$BytesField, [int]$PidNum, $RowInstances)
    $c = $counters[$CounterName]
    if (-not $c.available) { return [pscustomobject]@{ value = $null; status = 'unknown' } }
    $sum = 0.0; $seen = 0
    foreach ($a in $AdapterList) {
        if ($a.$SeenField) { $sum += [double]$a.$BytesField; $seen++ }
    }
    if ($seen -eq 0) { return [pscustomobject]@{ value = $null; status = 'unknown' } }
    $status = 'ok'
    # Completeness is per adapter AND per instance key (including suffix), not
    # just "this adapter saw some value in this counter".
    foreach ($ik in $RowInstances) {
        if (-not $counterInstances[$CounterName].ContainsKey($ik)) { $status = 'partial'; break }
    }
    if ($status -eq 'ok') {
        $badPids = $invalidByPid[$CounterName]
        if ($badPids.ContainsKey($PidNum) -and [int]$badPids[$PidNum] -gt 0) { $status = 'partial' }
    }
    return [pscustomobject]@{ value = [math]::Round($sum / 1MB, 2); status = $status }
}

$rows = @()
$dedicatedBytesTotal = 0.0
$dedicatedComplete = [bool]$counters.dedicated.available
if ($dedicatedComplete -and ($counters.dedicated.invalid -gt 0 -or $counters.dedicated.ignored -gt 0)) { $dedicatedComplete = $false }
foreach ($pidNum in $byPid.Keys) {
    $list = @($byPid[$pidNum] | Sort-Object -Property phys, luid1, luid2)
    $rowInstances = @()
    foreach ($a in $list) {
        foreach ($ik in $adapterInstances[$a.key].Keys) {
            if ($rowInstances -notcontains $ik) { $rowInstances += $ik }
        }
    }
    $local = Get-RowMetric $list 'local' 'localSeen' 'localBytes' $pidNum $rowInstances
    $ded = Get-RowMetric $list 'dedicated' 'dedicatedSeen' 'dedicatedBytes' $pidNum $rowInstances
    $shared = Get-RowMetric $list 'shared' 'sharedSeen' 'sharedBytes' $pidNum $rowInstances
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

# Top-level partial includes every row's known missing/partial/unknown metric.
# A successful empty processes[] stays partial=false when all counters are clean.
$partial = $false
foreach ($k in $counters.Keys) {
    $c = $counters[$k]
    if (-not $c.available -or $c.invalid -gt 0 -or $c.ignored -gt 0) { $partial = $true }
}
foreach ($row in $rows) {
    if ($row.localStatus -ne 'ok' -or $row.dedicatedUsageStatus -ne 'ok' -or $row.sharedStatus -ne 'ok') { $partial = $true }
}
$total = $null
if ($dedicatedComplete -and $rows.Count -gt 0) { $total = [math]::Round($dedicatedBytesTotal / 1MB, 2) }
[pscustomobject][ordered]@{
    ok = $true
    source = 'Windows GPU Process Memory counters (WDDM best-effort)'
    note = 'Local Usage=本地段进程计数，优先参考（不保证所有驱动下精确等于物理驻留）；Dedicated Usage 原计数，可能偏高（本字段不是已测得的 commit 预约量）；Shared Usage 原计数。partial 行值是可用小计、不是完整值；unknown 不等于真实 0；顶层 partial 汇总计数器与各行缺项。仅观测/告警，不是准入账本；容量未对齐，adapterTotalMiB/commitWarning 保持 null。旧 dedicatedMiB 与 Dedicated 原读数同值。'
    partial = $partial
    counters = $counters
    dedicatedUsageTotalMiB = $total
    adapterTotalMiB = $null
    commitWarning = $null
    processes = @($rows)
} | ConvertTo-Json -Depth 10 -Compress
exit 0
