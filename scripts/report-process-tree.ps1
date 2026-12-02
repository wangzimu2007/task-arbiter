<#
  report-process-tree.ps1 —— 抢占阶段 2：把本次运行的进程树上报告给 arbiter

  用途：
    wrap-task 启动目标脚本后，把「根进程 + 子进程树」上报给 arbiter。服务端在强制终止前
    先拿这份上报做归属校验（根进程启动时间必须对得上），避免 Windows 复用 PID 时误杀
    别人的进程。**没有上报的租约，服务端拒绝强制终止**（这是有意的 fail-closed）。

  谁调：
    · v2 wrapper / 接入层：Start-Process 之后调用本脚本（独立进程模式）；
    · 也可以 dot-source 后直接调 Send-ProcessTreeReport 函数：
        . .\scripts\report-process-tree.ps1
        Send-ProcessTreeReport -TaskId task-abc -LeaseId lease-xyz -RootPid 12345
    v1 原版 wrap-task.ps1 不在本仓库、不允许改；接入时由上层脚本负责调用本脚本。

  参数：
    -TaskId <string>   必填，持有者任务 id（/api/state tasks[].id）
    -RootPid <int>     必填，wrap-task 直接启动的子进程 PID
    -LeaseId <string>  可选，租约 id；不填时服务端按 taskId 找当前活跃租约
    -BaseUrl <string>  可选，默认顺序：显式参数 > ARBITER_URL > 服务公布文件 > 本机 8787
    -DryRun            只打印将要发送的 JSON，不发请求

  依赖：
    Windows PowerShell 5.1+；Get-CimInstance（Win32_Process）；Invoke-RestMethod。

  输出：
    成功：一行摘要「已上报进程树 task=… lease=… root=… 进程数=N」（含 -DryRun 的 JSON）
    失败：WARN 行，说明原因；**不抛出、不阻塞调用方**（与 v1 wrapper 的 fail-open 一致）。

  退出码：
    0  已上报 / DryRun 成功 / 参数不全时主动跳过
    1  参数错误（TaskId 为空或 RootPid<=0）
    2  上报失败（CIM 或 HTTP 失败；调用方可忽略）

  已知坑：
    · PID 会被 Windows 复用：所以上报里带 rootStartedAt，服务端会与实测启动时间比对；
      本脚本读不到 CreationDate 时不编造，交给服务端按「无法确认归属」拒绝强杀。
    · CIM 返回的 CreationDate 可能带时区：统一转本地时间、格式化成服务端要的 naive
      本地时间串（yyyy-MM-ddTHH:mm:ss，不带时区偏移）。
    · 子进程收集有上限（512 个/64 层），防止异常进程树把 WMI 查询拖死。
    · 本脚本的所有失败都只 WARN，绝不退出码非 0 打断 wrapper 的任务执行。
#>
param(
    [string]$TaskId = '',
    [int]$RootPid = 0,
    [string]$LeaseId = '',
    [string]$BaseUrl = '',
    [switch]$DryRun
)

$ErrorActionPreference = 'Continue'

# 进程树收集上限（与服务端 preempt 包的防御上限一致：异常树不能拖死调用方）。
$MaxChildren = 512
$MaxDepth = 64

# Resolve-ArbiterBaseUrl —— 与 wrap-task.ps1 相同的解析顺序，避免两套脚本连不同端口。
function Resolve-ArbiterBaseUrl {
    param([string]$Explicit)
    if ($Explicit) { return $Explicit.TrimEnd('/') }
    if ($env:ARBITER_URL) { return $env:ARBITER_URL.TrimEnd('/') }
    $files = @()
    if ($env:PROGRAMDATA) { $files += (Join-Path $env:PROGRAMDATA 'arbiter\service-addr.json') }
    if ($env:LOCALAPPDATA) { $files += (Join-Path $env:LOCALAPPDATA 'arbiter\service-addr.json') }
    foreach ($file in $files) {
        if (-not (Test-Path -LiteralPath $file)) { continue }
        try {
            $rec = Get-Content -LiteralPath $file -Raw -Encoding UTF8 | ConvertFrom-Json
            $cand = ''
            foreach ($k in @('base', 'addr')) {
                if (($rec.PSObject.Properties.Name -contains $k) -and $rec.$k) { $cand = [string]$rec.$k; break }
            }
            if ($cand) {
                if ($cand -notmatch '^https?://') { $cand = 'http://' + $cand.TrimStart('/') }
                return $cand.TrimEnd('/')
            }
        } catch { }
    }
    return 'http://127.0.0.1:8787'   # HARDCODE-OK: 本机默认端口，可用 -BaseUrl / ARBITER_URL 覆盖
}

# Convert-ToNaiveLocal —— 把 CIM 的 CreationDate 转成服务端 core.Time 能解析的本地时间串。
function Convert-ToNaiveLocal {
    param($Value)
    if ($null -eq $Value) { return '' }
    try {
        $d = [datetime]$Value
        if ($d.Kind -eq [System.DateTimeKind]::Utc) { $d = $d.ToLocalTime() }
        return $d.ToString('yyyy-MM-ddTHH:mm:ss')
    } catch { return '' }
}

# Get-ProcessTreeSnapshot —— 枚举根进程及其所有后代（BFS，带层数/节点上限）。
function Get-ProcessTreeSnapshot {
    param([int]$Root)
    $result = [ordered]@{
        rootName      = ''
        rootStartedAt = ''
        children      = New-Object System.Collections.Generic.List[object]
        found         = $false
    }
    if ($Root -le 0) { return $result }

    $all = @(Get-CimInstance -ClassName Win32_Process -Property ProcessId, ParentProcessId, Name, CreationDate -ErrorAction Stop)
    $byPid = @{}
    $byParent = @{}
    foreach ($p in $all) {
        $pidValue = [int]$p.ProcessId
        $byPid[$pidValue] = $p
        $parentValue = [int]$p.ParentProcessId
        if (-not $byParent.ContainsKey($parentValue)) { $byParent[$parentValue] = New-Object System.Collections.Generic.List[object] }
        $byParent[$parentValue].Add($p) | Out-Null
    }

    if ($byPid.ContainsKey($Root)) {
        $rootProc = $byPid[$Root]
        $result.rootName = [string]$rootProc.Name
        $result.rootStartedAt = Convert-ToNaiveLocal $rootProc.CreationDate
        $result.found = $true
    }

    $seen = New-Object System.Collections.Generic.HashSet[int]
    [void]$seen.Add($Root)
    $queue = New-Object System.Collections.Generic.Queue[object]
    $queue.Enqueue(@{ pid = $Root; depth = 0 })
    while ($queue.Count -gt 0 -and $result.children.Count -lt $MaxChildren) {
        $cur = $queue.Dequeue()
        if (-not $byParent.ContainsKey([int]$cur.pid)) { continue }
        if ([int]$cur.depth -ge $MaxDepth) { continue }
        foreach ($child in $byParent[[int]$cur.pid]) {
            $childPid = [int]$child.ProcessId
            if ($seen.Contains($childPid)) { continue }
            [void]$seen.Add($childPid)
            $result.children.Add([ordered]@{
                pid       = $childPid
                name      = [string]$child.Name
                startedAt = Convert-ToNaiveLocal $child.CreationDate
            }) | Out-Null
            if ($result.children.Count -ge $MaxChildren) { break }
            $queue.Enqueue(@{ pid = $childPid; depth = [int]$cur.depth + 1 })
        }
    }
    return $result
}

# Send-ProcessTreeReport —— 上报一次进程树。返回 $true = 已上报，$false = 失败/跳过。
# dot-source 本脚本后可直接调用（不走脚本参数）。
function Send-ProcessTreeReport {
    param(
        [string]$TaskId,
        [int]$RootPid,
        [string]$LeaseId = '',
        [string]$BaseUrl = '',
        [switch]$DryRun
    )
    if ([string]::IsNullOrWhiteSpace($TaskId) -or $RootPid -le 0) {
        Write-Warning 'report-process-tree: TaskId 为空或 RootPid<=0，跳过上报'
        return $false
    }
    $snapshot = $null
    try {
        $snapshot = Get-ProcessTreeSnapshot -Root $RootPid
    } catch {
        Write-Warning ('report-process-tree: 枚举进程树失败（调用方继续跑）：' + $_.Exception.Message)
        return $false
    }
    if (-not $snapshot.found) {
        # 根进程已退出：仍上报 PID（无启动时间），服务端会按「无存活进程」拒绝强杀。
        Write-Warning ('report-process-tree: 根进程 pid=' + $RootPid + ' 已不存在，仍上报空树')
    }
    $body = [ordered]@{
        taskId        = $TaskId
        rootPid       = $RootPid
        rootName      = $snapshot.rootName
        rootStartedAt = $snapshot.rootStartedAt
        # 注意：不要写 @($snapshot.children) —— 在 PowerShell 7.5 上，把泛型 List
        # 塞进 [ordered] 字面量的 @() 会触发 "Argument types do not match"；
        # [object[]] 强转在 5.1 与 7.x 都正常。
        children      = [object[]]$snapshot.children
        source        = 'wrap-task'
    }
    if ($LeaseId) { $body.leaseId = $LeaseId }
    $json = $body | ConvertTo-Json -Depth 6 -Compress
    if ($DryRun) {
        Write-Host $json
        return $true
    }
    $base = Resolve-ArbiterBaseUrl $BaseUrl
    try {
        $bytes = [Text.Encoding]::UTF8.GetBytes($json)
        $resp = Invoke-RestMethod -Uri ($base + '/api/processes') -Method Post `
            -ContentType 'application/json; charset=utf-8' -Body $bytes -TimeoutSec 8
        if ($resp -and $resp.ok) {
            Write-Host ('已上报进程树 task=' + $TaskId + ' lease=' + [string]$resp.leaseId +
                ' root=' + $RootPid + ' 进程数=' + [int]$resp.processCount)
            return $true
        }
        Write-Warning ('report-process-tree: 服务端未确认上报：' + [string]($resp | ConvertTo-Json -Compress -Depth 4))
        return $false
    } catch {
        $detail = $_.Exception.Message
        if ($_.ErrorDetails -and $_.ErrorDetails.Message) { $detail = $detail + ' / ' + $_.ErrorDetails.Message }
        Write-Warning ('report-process-tree: 上报失败（调用方继续跑）：' + $detail)
        return $false
    }
}

# 独立进程模式：给了必填参数就跑一次；dot-source（无参数）时只定义函数、不执行。
if (-not [string]::IsNullOrWhiteSpace($TaskId) -or $RootPid -gt 0) {
    if ([string]::IsNullOrWhiteSpace($TaskId) -or $RootPid -le 0) {
        Write-Warning 'report-process-tree: 需要 -TaskId 和 -RootPid（RootPid > 0）'
        exit 1
    }
    if (Send-ProcessTreeReport -TaskId $TaskId -RootPid $RootPid -LeaseId $LeaseId -BaseUrl $BaseUrl -DryRun:$DryRun) {
        exit 0
    }
    exit 2
}
