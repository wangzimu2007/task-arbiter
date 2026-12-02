<#
  report-process-tree.ps1 —— 抢占阶段 2：把本次运行的根进程上报给 arbiter

  用途：
    wrap-task 启动目标脚本后，把「根进程 PID + 启动时间」上报给 arbiter。服务端在强制
    终止前先拿这份上报做归属校验（根进程启动时间必须对得上、必须是租约调用方的后代），
    并用**自己的进程快照**从根 PID 枚举整棵子树。**没有上报的租约，服务端拒绝强制终止**
    （有意 fail-closed）。

  安全（T22 加固 2026-12-02；第四轮复审修订）：
    · -ReportToken 必填：acquire 响应里的 reportToken（per-lease 一次性令牌，服务端
      只存 SHA-256）。没有它 = 不是租约持有者，服务端 403 bad_report_token。
    · 不再采集/上报 children：进程树由服务端按 PPID 枚举，客户端上报的子树一律忽略
      （防止伪造 PID 树误杀无关进程）。
    · **不带任何桌面标记**：T22 身份层（P1）要求「desktop 头 + cap + 调用方进程 =
      安装的桌面 exe（路径+哈希 pin）」三者同时成立；本脚本是普通进程，带 desktop 头
      会被 403 desktop_identity_mismatch（第四轮复审实测）。`/api/processes` 只认
      reportToken + holderPID，不需要桌面身份。
    · **需要服务处于 readwrite 模式**：`/api/processes` 不在 readonly 档的调度脚本
      白名单里（只读档 403 read_only）。接入方要么显式切 readwrite，要么等后续把
      上报做成正式接入流程的一部分。

  谁调：
    · v2 wrapper / 接入层：Start-Process 之后调用本脚本（独立进程模式）；
    · 也可以 dot-source 后直接调 Send-ProcessTreeReport 函数：
        . .\scripts\report-process-tree.ps1
        Send-ProcessTreeReport -TaskId task-abc -RootPid 12345 -ReportToken <acquire 返回的 reportToken>
    v1 原版 wrap-task.ps1 不在本仓库、不允许改；接入时由上层脚本负责调用本脚本。

  参数：
    -TaskId <string>      必填，持有者任务 id（/api/state tasks[].id）
    -RootPid <int>        必填，wrap-task 直接启动的子进程 PID
    -ReportToken <string> 必填，acquire 响应里的 reportToken
    -LeaseId <string>     可选，租约 id；不填时服务端按 taskId 找当前活跃租约
    -BaseUrl <string>     可选，默认顺序：显式参数 > ARBITER_URL > 服务公布文件 > 本机 8787
    -DryRun               只打印将要发送的 JSON，不发请求

  依赖：
    Windows PowerShell 5.1+；Get-CimInstance（Win32_Process）；Invoke-RestMethod。

  输出：
    成功：一行摘要「已上报进程树 task=… lease=… root=…」
    失败：WARN 行，说明原因；**不抛出、不阻塞调用方**（与 v1 wrapper 的 fail-open 一致）。

  退出码：
    0  已上报 / DryRun 成功
    1  参数错误（TaskId/RootPid/ReportToken 缺失）
    2  上报失败（CIM 或 HTTP 失败；调用方可忽略）

  已知坑：
    · PID 会被 Windows 复用：所以上报里带 rootStartedAt，服务端会与实测启动时间比对；
      本脚本读不到 CreationDate 时不编造，交给服务端按「无法确认归属」拒绝强杀。
    · CIM 返回的 CreationDate 可能带时区：统一转本地时间、格式化成服务端要的 naive
      本地时间串（yyyy-MM-ddTHH:mm:ss，不带时区偏移）。
    · readonly 档调用 /api/processes 会 403 read_only：这是有意的访问控制（不是脚本坏了），
      接入方需要先把服务切 readwrite；不要靠伪造 desktop 头绕过（身份层会 403 identity_mismatch）。
    · 本脚本的所有失败都只 WARN，绝不退出码非 0 打断 wrapper 的任务执行。
#>
param(
    [string]$TaskId = '',
    [int]$RootPid = 0,
    [string]$ReportToken = '',
    [string]$LeaseId = '',
    [string]$BaseUrl = '',
    [switch]$DryRun
)

$ErrorActionPreference = 'Continue'

# Resolve-ArbiterBaseUrl —— 与 wrap-task.ps1 相同的解析顺序，避免两套脚本连不同端口。
function Resolve-ArbiterBaseUrl {
    param([string]$Explicit)
    if ($Explicit) { return $Explicit.TrimEnd('/') }
    if ($env:ARBITER_URL) { return $env:ARBITER_URL.TrimEnd('/') }
    $files = @()
    if ($env:PROGRAMDATA) { $files += (Join-Path $env:PROGRAMDATA 'arbiter\service-addr.json') }
    if ($env:LOCALAPPDATA) { $files += (Join-Path $env:LOCALAPPDATA 'arbiter\service-addr.json') }
    if ($env:ARBITER_DATA_DIR) { $files += (Join-Path $env:ARBITER_DATA_DIR 'service-addr.json') }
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

# Get-RootProcessInfo —— 只查根进程的名称与启动时间（子树由服务端自己枚举）。
function Get-RootProcessInfo {
    param([int]$Root)
    $result = [ordered]@{ rootName = ''; rootStartedAt = ''; found = $false }
    if ($Root -le 0) { return $result }
    try {
        $p = Get-CimInstance -ClassName Win32_Process -Filter ("ProcessId = " + $Root) `
            -Property ProcessId, Name, CreationDate -ErrorAction Stop
    } catch {
        return $result
    }
    if ($null -eq $p) { return $result }
    $result.rootName = [string]$p.Name
    $result.rootStartedAt = Convert-ToNaiveLocal $p.CreationDate
    $result.found = $true
    return $result
}

# Send-ProcessTreeReport —— 上报一次根进程。返回 $true = 已上报，$false = 失败/跳过。
# dot-source 本脚本后可直接调用（不走脚本参数）。
function Send-ProcessTreeReport {
    param(
        [string]$TaskId,
        [int]$RootPid,
        [string]$ReportToken,
        [string]$LeaseId = '',
        [string]$BaseUrl = '',
        [switch]$DryRun
    )
    if ([string]::IsNullOrWhiteSpace($TaskId) -or $RootPid -le 0) {
        Write-Warning 'report-process-tree: TaskId 为空或 RootPid<=0，跳过上报'
        return $false
    }
    if ([string]::IsNullOrWhiteSpace($ReportToken)) {
        # 没有 reportToken = 服务端认不出「你是这轮租约的持有者」，上报必然 403。
        Write-Warning 'report-process-tree: 缺少 -ReportToken（acquire 响应里的 reportToken），跳过上报'
        return $false
    }
    $info = Get-RootProcessInfo -Root $RootPid
    if (-not $info.found) {
        # 根进程已退出：读不到 rootStartedAt，服务端会以 root_mismatch 拒绝这份上报
        # （没有启动时间就无法校验归属）。调用方只需知道强杀会因此被拒绝，继续跑即可。
        Write-Warning ('report-process-tree: 根进程 pid=' + $RootPid + ' 已不存在，跳过上报')
        return $false
    }
    $body = [ordered]@{
        taskId        = $TaskId
        rootPid       = $RootPid
        rootName      = $info.rootName
        rootStartedAt = $info.rootStartedAt
        reportToken   = $ReportToken
    }
    if ($LeaseId) { $body.leaseId = $LeaseId }
    $json = $body | ConvertTo-Json -Depth 4 -Compress
    if ($DryRun) {
        Write-Host $json
        return $true
    }
    $base = Resolve-ArbiterBaseUrl $BaseUrl
    # T22 第四轮：不带桌面标记（身份层会拒绝普通进程冒充桌面端）；/api/processes 只认
    # reportToken + holderPID，但要求服务处于 readwrite 模式（readonly 档 403 read_only）。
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

# 独立进程模式：给了 TaskId / RootPid 就跑一次；dot-source（无参数）时只定义函数、不执行。
if (-not [string]::IsNullOrWhiteSpace($TaskId) -or $RootPid -gt 0 -or -not [string]::IsNullOrWhiteSpace($ReportToken)) {
    if ([string]::IsNullOrWhiteSpace($TaskId) -or $RootPid -le 0 -or [string]::IsNullOrWhiteSpace($ReportToken)) {
        Write-Warning 'report-process-tree: 需要 -TaskId、-RootPid（>0）和 -ReportToken'
        exit 1
    }
    if (Send-ProcessTreeReport -TaskId $TaskId -RootPid $RootPid -ReportToken $ReportToken `
        -LeaseId $LeaseId -BaseUrl $BaseUrl -DryRun:$DryRun) {
        exit 0
    }
    exit 2
}
