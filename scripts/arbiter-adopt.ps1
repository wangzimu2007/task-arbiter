#requires -Version 5.1
<#
.SYNOPSIS
    把一个已在运行的外部进程“领养”进 arbiter：补 manual 租约，进程退出后自动 release。

.DESCRIPTION
    这是外部自动化纳管的 P0：不杀目标进程、不改目标进程，只建任务/租约并观察。
    适合用户手动启动的模型、游戏、下载器等；默认只领养一个 PID。
    保护名单（RustDesk/ToDesk/Tailscale）、系统进程、已持有租约的 PID 一律拒绝。

调用方
    手动；或桌面“纳管本次”按钮将来调用。

依赖
    - task-arbiter 服务可访问（默认 http://127.0.0.1:8787）
    - Windows PowerShell 5.1

参数
    -ProcessId      要领养的 PID（与 -ProcessName 二选一）
    -ProcessName    进程名（不含 .exe 也可；必须唯一）
    -Title          任务标题，默认 "Adopt: <进程名> (PID <pid>)"
    -Resources      资源列表，默认 cpu
    -DurationMin    预估分钟，默认 60
    -TtlMin         租约 TTL，默认 min(DurationMin,240)，运行中每 60s renew
    -BaseUrl        arbiter 地址
    -DryRun         只检查并打印计划，不建任务/不领养
    -KeepTask       release 后保留任务（默认删除任务，history 保留）

输出
    - 标准输出：目标进程/任务/租约/释放结果
    - history：durationSec（不伪造 exitCode）

退出码
    0   目标进程退出且 release 成功
    1   参数/API/进程检查失败
    2   目标进程受保护或已被纳管
    130 脚本被中断（已尽量 release，不杀目标）

已知坑
    - 目标进程可能在 acquire 前后退出；会立即 release。
    - 租约 holder 是 watcher 进程而不是目标进程；watcher 崩溃时靠 TTL/overrun 回收。
    - 不读取/不修改目标进程。
#>
param(
    [int]$ProcessId = 0,
    [string]$ProcessName = '',
    [string]$Title = '',
    [string[]]$Resources = @('cpu'),
    [int]$DurationMin = 60,
    [int]$TtlMin = 0,
    [string]$BaseUrl = '',
    [ValidateSet('', 'avoid', 'takeover')][string]$ForegroundIntent = '',
    [string]$HandoffFromTaskId = '',
    [switch]$DryRun,
    [switch]$KeepTask
)

$ErrorActionPreference = 'Stop'
if ([string]::IsNullOrWhiteSpace($BaseUrl)) { $BaseUrl = $env:ARBITER_BASE_URL }
if ([string]::IsNullOrWhiteSpace($BaseUrl)) { $BaseUrl = 'http://127.0.0.1:8787' }
$BaseUrl = $BaseUrl.TrimEnd('/')
if ($DurationMin -lt 1 -or $DurationMin -gt 1440) { throw 'DurationMin 必须在 1..1440' }
if ($TtlMin -lt 0 -or $TtlMin -gt 240) { throw 'TtlMin 必须在 0..240' }
if ($ProcessId -le 0 -and [string]::IsNullOrWhiteSpace($ProcessName)) {
    throw '必须提供 -ProcessId 或 -ProcessName'
}
if (-not [string]::IsNullOrWhiteSpace($ProcessName) -and $ProcessId -gt 0) {
    throw '-ProcessId 与 -ProcessName 二选一'
}

$res = @()
foreach ($r in @($Resources)) {
    if ($null -eq $r) { continue }
    foreach ($part in ([string]$r).Split(',')) {
        $p = $part.Trim()
        if ($p) { $res += $p }
    }
}
if ($res.Count -eq 0) { throw 'Resources 不能为空' }
$ttl = if ($TtlMin -gt 0) { $TtlMin } else { [Math]::Min($DurationMin, 240) }

# 先解析目标进程；不做任何 API 写操作。
$target = $null
if ($ProcessId -gt 0) {
    $target = Get-Process -Id $ProcessId -ErrorAction SilentlyContinue
} else {
    $name = $ProcessName.Trim()
    if ($name.EndsWith('.exe', [StringComparison]::OrdinalIgnoreCase)) { $name = $name.Substring(0, $name.Length - 4) }
    $candidates = @(Get-Process -Name $name -ErrorAction SilentlyContinue)
    if ($candidates.Count -eq 1) { $target = $candidates[0] }
    elseif ($candidates.Count -gt 1) { throw ("进程名 {0} 匹配到 {1} 个，请改用 -ProcessId" -f $name, $candidates.Count) }
}
if ($null -eq $target) { throw '目标进程不存在' }
$targetPid = [int]$target.Id
if ($targetPid -le 4) { throw ("拒绝领养系统进程 PID={0}" -f $targetPid) }
if ($targetPid -eq $PID) { throw '拒绝领养当前 PowerShell 进程' }
if ([string]::IsNullOrWhiteSpace($Title)) { $Title = ("Adopt: {0} (PID {1})" -f $target.ProcessName, $targetPid) }

$state = Invoke-RestMethod -Method Get -Uri ($BaseUrl + '/api/state') -TimeoutSec 15
foreach ($p in @($state.protected)) {
    if ($null -eq $p -or -not $p.enabled) { continue }
    $pat = [string]$p.match
    if ($pat -and ($target.ProcessName.ToLower().Contains($pat.ToLower()))) {
        Write-Error ("拒绝领养保护名单进程：{0}（{1}）" -f $target.ProcessName, $p.reason)
        exit 2
    }
}
foreach ($l in @($state.leases)) {
    if ([int]$l.holderPid -eq $targetPid) {
        Write-Error ("PID {0} 已持有租约 {1}，不重复领养" -f $targetPid, $l.id)
        exit 2
    }
}

$plan = [ordered]@{
    title = $Title
    process = $target.ProcessName
    pid = $targetPid
    path = $target.Path
    resources = $res
    durationMin = $DurationMin
    ttlMin = $ttl
}
if ($DryRun) {
    Write-Host 'DRY-RUN：不会创建任务/不会领养'
    $plan | ConvertTo-Json -Depth 5 | Write-Host
    exit 0
}

function Invoke-Arbiter {
    param([string]$Method, [string]$Path, $Body)
    $reqArgs = @{ Method = $Method; Uri = $BaseUrl + $Path; TimeoutSec = 30 }
    if ($null -ne $Body) {
        $reqArgs['ContentType'] = 'application/json; charset=utf-8'
        $reqArgs['Body'] = ($Body | ConvertTo-Json -Depth 8 -Compress)
    }
    Invoke-RestMethod @reqArgs
}

$taskId = ''
$leaseId = ''
$releaseOk = $false
$startedAt = Get-Date
$interrupted = $false
$failure = ''

try {
    $created = Invoke-Arbiter -Method Post -Path '/api/tasks' -Body @{
        title = $Title
        resources = $res
        durationMin = $DurationMin
        kind = 'external'
        manual = $true
    }
    $taskId = [string]$created.task.id
    if (-not $taskId) { throw '创建任务失败' }
    if ([string]$created.task.status -ne 'approved') { throw ("任务未批准：{0}" -f $created.task.status) }
    $acqBody = @{ id = $taskId; ttlMin = $ttl; pid = $PID; targetPid = $targetPid }
    if ($ForegroundIntent) { $acqBody.foregroundIntent = $ForegroundIntent }
    if ($HandoffFromTaskId) { $acqBody.handoffFromTaskId = $HandoffFromTaskId }
    $acq = Invoke-Arbiter -Method Post -Path '/api/acquire' -Body $acqBody
    if (-not $acq.ok) { throw 'acquire 失败' }
    $leaseId = [string]$acq.lease.id
    Write-Host ("已领养 pid={0} name={1} task={2} lease={3} ttl={4}m" -f `
        $targetPid, $target.ProcessName, $taskId, $leaseId, $ttl)

    $lastRenew = Get-Date
    while ($true) {
        $live = Get-Process -Id $targetPid -ErrorAction SilentlyContinue
        if ($null -eq $live) { break }
        Start-Sleep -Seconds 2
        if (((Get-Date) - $lastRenew).TotalSeconds -ge 60) {
            try {
                Invoke-Arbiter -Method Post -Path '/api/renew' -Body @{ id = $taskId; ttlMin = $ttl } | Out-Null
                $lastRenew = Get-Date
            }
            catch {
                Write-Warning ("renew 失败：{0}" -f $_.Exception.Message)
            }
        }
    }
}
catch {
    $failure = $_.Exception.Message
    if ($_.Exception.Message -match 'PipelineStopped|interrupted|Ctrl') { $interrupted = $true }
    Write-Error ("arbiter-adopt 失败：{0}" -f $failure)
}
finally {
    $endedAt = Get-Date
    $durationSec = [Math]::Max(0, [Math]::Round(($endedAt - $startedAt).TotalSeconds, 1))
    if ($leaseId) {
        try {
            $rel = Invoke-Arbiter -Method Post -Path '/api/release' -Body @{ id = $taskId; leaseId = $leaseId; result = 'ok'; durationSec = $durationSec }
            $releaseOk = [bool]$rel.ok
            Write-Host ("release ok={0} durationSec={1}" -f $releaseOk, $durationSec)
        }
        catch {
            Write-Warning ("release 失败：{0}" -f $_.Exception.Message)
        }
    }
    if ($taskId -and -not $KeepTask -and $releaseOk) {
        try { Invoke-Arbiter -Method Post -Path '/api/tasks/delete' -Body @{ id = $taskId } | Out-Null }
        catch { Write-Warning ("删除已结束任务失败：{0}" -f $_.Exception.Message) }
    }
}

if ($interrupted) { exit 130 }
if ($failure -or -not $releaseOk) { exit 1 }
exit 0
