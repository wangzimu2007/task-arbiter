#requires -Version 5.1
<#
.SYNOPSIS
    用 arbiter 租约托管启动一个外部命令，进程退出后自动 release。

.DESCRIPTION
    这是“外部自动化纳管”的 P0：先建 manual 任务并 acquire，再启动命令；
    退出时把 exitCode/durationSec/runStatusPath 一起 release 到 CARD-2 history。
    没有租约时不会启动命令。默认优先使用 Job Object（KILL_ON_JOB_CLOSE）；不可用时回退 taskkill /T。

调用方
    手动；或计划任务/快捷方式包装器。

依赖
    - task-arbiter 服务可访问（默认 http://127.0.0.1:8787）
    - Windows PowerShell 5.1

参数
    -Title            任务标题（必填）
    -Command          要执行的命令，交给 cmd.exe /c（必填）
    -Resources        资源列表，默认 cpu；可传 foreground,gpu,cpu
    -DurationMin      预估分钟，默认 60
    -TtlMin           租约 TTL 分钟，默认 min(DurationMin,240)
    -WorkingDirectory 子进程工作目录，默认当前目录
    -RunStatusPath    可选，仅记录字符串，不读取文件
    -BaseUrl          arbiter 地址，默认 $env:ARBITER_BASE_URL 或 127.0.0.1:8787
    -DryRun           只打印计划，不创建任务、不启动进程
    -KeepTask         release 后保留任务（默认删除任务，history 仍保留）

输出
    - 标准输出：任务/租约/退出码/耗时
    - history：CARD-2 三字段（exitCode/durationSec/runStatusPath）

退出码
    0-255  子进程退出码（正常透传）
    1      脚本/API 失败（任务未启动、acquire 失败、release 失败等）

已知坑
    - -Command 走 cmd.exe /c，含特殊字符时请自行转义/加引号；
    - Ctrl+C 依赖 PowerShell finally；极端强杀可能留下租约，等 TTL/overrun 清理；
    - 不读取 -RunStatusPath 指向的文件。
#>
param(
    [Parameter(Mandatory = $true)][string]$Title,
    [Parameter(Mandatory = $true)][string]$Command,
    [string[]]$Resources = @('cpu'),
    [int]$DurationMin = 60,
    [int]$TtlMin = 0,
    [string]$WorkingDirectory = '',
    [string]$RunStatusPath = '',
    [string]$BaseUrl = '',
    [ValidateSet('', 'avoid', 'takeover')][string]$ForegroundIntent = '',
    [int]$TargetPid = 0,
    [string]$HandoffFromTaskId = '',
    [switch]$DryRun,
    [switch]$NoJobObject,
    [switch]$KeepTask
)

$ErrorActionPreference = 'Stop'
if ([string]::IsNullOrWhiteSpace($BaseUrl)) { $BaseUrl = $env:ARBITER_BASE_URL }
if ([string]::IsNullOrWhiteSpace($BaseUrl)) { $BaseUrl = 'http://127.0.0.1:8787' }
$BaseUrl = $BaseUrl.TrimEnd('/')
# Job Object helper：默认启用；helper 缺失/创建失败时回退 taskkill。
$jobHelperLoaded = $false
if (-not $NoJobObject) {
    $jobHelper = Join-Path $PSScriptRoot 'lib\arbiter-job.ps1'
    if (Test-Path -LiteralPath $jobHelper) {
        . $jobHelper
        $jobHelperLoaded = $true
    } else {
        Write-Warning 'Job Object helper 不存在，回退 taskkill /T'
    }
} else {
    Write-Warning '已指定 -NoJobObject，回退 taskkill /T'
}
$jobHandle = [IntPtr]::Zero
$jobMode = 'taskkill'

# PowerShell 把 -Resources foreground,gpu,cpu 可能绑成一个字符串；统一拆成数组。
$res = @()
foreach ($r in @($Resources)) {
    if ($null -eq $r) { continue }
    foreach ($part in ([string]$r).Split(',')) {
        $p = $part.Trim()
        if ($p) { $res += $p }
    }
}
if ($res.Count -eq 0) { throw 'Resources 不能为空' }
if ($DurationMin -lt 1 -or $DurationMin -gt 1440) { throw 'DurationMin 必须在 1..1440' }
if ($TtlMin -lt 0 -or $TtlMin -gt 240) { throw 'TtlMin 必须在 0..240' }
if (-not $WorkingDirectory) { $WorkingDirectory = (Get-Location).Path }
$WorkingDirectory = (Resolve-Path -LiteralPath $WorkingDirectory).Path
if ($RunStatusPath.Length -gt 512) { throw 'RunStatusPath 最长 512 字符' }
$ttl = if ($TtlMin -gt 0) { $TtlMin } else { [Math]::Min($DurationMin, 240) }

$plan = [ordered]@{
    title = $Title
    command = $Command
    resources = $res
    durationMin = $DurationMin
    ttlMin = $ttl
    workingDirectory = $WorkingDirectory
    runStatusPath = $RunStatusPath
}
if ($DryRun) {
    Write-Host 'DRY-RUN：不会创建任务/不会启动进程'
    $plan | ConvertTo-Json -Depth 5 | Write-Host
    exit 0
}

function Invoke-Arbiter {
    param([string]$Method, [string]$Path, $Body)
    $uri = $BaseUrl + $Path
    $reqArgs = @{ Method = $Method; Uri = $uri; TimeoutSec = 30 }
    if ($null -ne $Body) {
        $reqArgs['ContentType'] = 'application/json; charset=utf-8'
        $reqArgs['Body'] = ($Body | ConvertTo-Json -Depth 8 -Compress)
    }
    Invoke-RestMethod @reqArgs
}

$taskId = ''
$leaseId = ''
$proc = $null
$exitCode = $null
$releaseOk = $false
$startedAt = Get-Date
$failure = ''

try {
    $created = Invoke-Arbiter -Method Post -Path '/api/tasks' -Body @{
        title = $Title
        resources = $res
        durationMin = $DurationMin
        kind = 'file'
        manual = $true
    }
    $taskId = [string]$created.task.id
    if (-not $taskId) { throw '创建任务失败：响应没有 task.id' }
    $status = [string]$created.task.status
    if ($status -ne 'approved') {
        throw ("任务未获批准（status={0}），不启动命令" -f $status)
    }

    $acq = Invoke-Arbiter -Method Post -Path '/api/acquire' -Body @{
        id = $taskId
        ttlMin = $ttl
        pid = $PID
    }
    if ($ForegroundIntent) { $acqBody.foregroundIntent = $ForegroundIntent }
    if ($TargetPid -gt 0) { $acqBody.targetPid = $TargetPid }
    if ($HandoffFromTaskId) { $acqBody.handoffFromTaskId = $HandoffFromTaskId }
    if (-not $acq.ok) { throw 'acquire 失败，不启动命令' }
    $leaseId = [string]$acq.lease.id
    Write-Host ("任务={0} 租约={1} 资源={2} 到期={3}" -f $taskId, $leaseId, ($res -join ','), $acq.lease.expiresAt)

    if ($jobHelperLoaded) {
        try { $jobHandle = New-ArbiterJob; $jobMode = 'job' } catch {
            Write-Warning ("Job Object 创建失败，回退 taskkill：{0}" -f $_.Exception.Message)
            $jobHandle = [IntPtr]::Zero
        }
    }
    $proc = $null
    $jobLaunched = $false
    if ($jobHandle -ne [IntPtr]::Zero) {
        try {
            $jobPid = Start-ArbiterJobProcess -Job $jobHandle -Command $Command -WorkingDirectory $WorkingDirectory
            $jobLaunched = $true
            $proc = Get-Process -Id $jobPid -ErrorAction Stop
            $jobMode = 'job'
            Write-Host 'Job Object: CREATE_SUSPENDED 绑定子进程树'
        } catch {
            Write-Warning ("Job Object 启动失败，回退 taskkill：{0}" -f $_.Exception.Message)
            Close-ArbiterJob -Job $jobHandle
            $jobHandle = [IntPtr]::Zero
            $jobMode = 'taskkill'
        }
    }
    if ($null -eq $proc) {
        if ($jobLaunched) { throw '进程已在 job 内启动但无法取得 Process 对象' }
        $psi = New-Object System.Diagnostics.ProcessStartInfo
        $psi.FileName = 'cmd.exe'
        $psi.Arguments = '/c ' + $Command
        $psi.WorkingDirectory = $WorkingDirectory
        $psi.UseShellExecute = $false
        $psi.CreateNoWindow = $false
        $proc = [System.Diagnostics.Process]::Start($psi)
    }
    $startedAt = Get-Date
    Write-Host ("保护模式={0}" -f $jobMode)
    Write-Host ("已启动 pid={0} command={1}" -f $proc.Id, $Command)
    $proc.WaitForExit()
    $exitCode = [int]$proc.ExitCode
    Write-Host ("进程结束 exitCode={0} 耗时={1:N1}s" -f $exitCode, ((Get-Date) - $startedAt).TotalSeconds)
}
catch {
    $failure = $_.Exception.Message
    Write-Error ("arbiter-run 失败：{0}" -f $failure)
}
finally {
    if ($null -ne $proc -and -not $proc.HasExited) {
        Write-Host ("中断清理：taskkill /T /F pid={0}" -f $proc.Id)
        & taskkill.exe /T /F /PID $proc.Id 2>&1 | Out-Null
    }
    if ($jobHandle -ne [IntPtr]::Zero) {
        Close-ArbiterJob -Job $jobHandle
        $jobHandle = [IntPtr]::Zero
    }

    $endedAt = Get-Date
    $durationSec = [Math]::Max(0, [Math]::Round(($endedAt - $startedAt).TotalSeconds, 1))
    if ($leaseId) {
        $result = 'failed'
        if ($null -ne $exitCode -and $exitCode -eq 0) { $result = 'ok' }
        $releaseBody = @{
            id = $taskId
            leaseId = $leaseId
            result = $result
            durationSec = $durationSec
        }
        if ($null -ne $exitCode) { $releaseBody['exitCode'] = $exitCode }
        if ($RunStatusPath) { $releaseBody['runStatusPath'] = $RunStatusPath }
        try {
            $rel = Invoke-Arbiter -Method Post -Path '/api/release' -Body $releaseBody
            $releaseOk = [bool]$rel.ok
            Write-Host ("release ok={0} result={1}" -f $releaseOk, $result)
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

if ($failure -or -not $releaseOk) { exit 1 }
if ($null -eq $exitCode) { exit 1 }
exit $exitCode
