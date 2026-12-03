<#
  watchdog.ps1 —— arbiter 服务自监控（T70）

  用途：
    在服务「自己没法告警」的前提下做外部看护：周期性检查
      GET /api/health  —— 存活（进程在、HTTP 在服务）
      GET /api/ready   —— 就绪（DB 可读 / 写者锁在本进程 / 必要目录可写）
    连续异常时写本地日志；**只有在显式配置了 -NotifyCommand 时**才执行外部通知命令。

  谁调：
    - 手工排障：powershell -File scripts\watchdog.ps1 -Once
    - 可选的本机计划任务（本脚本不会自动创建任务；怎么建见 docs/OBSERVABILITY.md §5）
    - 测试：-Once + -Url/-LogPath/-NotifyCommand 指向临时对象

  为什么不直接用服务自己的通知渠道：
    服务进程挂掉时（最常见的一类故障）它没有机会发通知；所以邮件/微信/ntfy 这类
    外发必须由看护进程完成。看护进程读不到服务的数据目录凭据（T60 ACL 收紧），
    所以这里不复制通知实现，而是把「发到哪个已有渠道」交给使用者显式配置一条命令。

  参数：
    -Once              只检查一次并退出（测试/计划任务用）
    -IntervalSec       周期模式间隔秒数（默认 180，与 OPERATIONS 的限流估算一致）
    -Url               服务地址；空 = 用 ArbiterTools 的地址解析（env/published/端口扫描）
    -TimeoutSec        单次 HTTP 超时秒数（默认 5）
    -LogPath           本地日志路径；空 = <日志目录>\watchdog.log（日志目录由 ArbiterTools 推导）
    -NotifyCommand     异常/恢复时执行的外部通知命令（exe/ps1/任意可执行）；空 = 不通知
    -NotifyArgs        传给 -NotifyCommand 的额外参数数组
    -NotifyCooldownSec 同一异常状态重复通知的最小间隔秒数（默认 1800；状态变化立即通知）
    -DryRun            只检查、不写日志、不通知（手工确认用）

  通知命令的约定（环境变量，避免命令行转义问题）：
    ARBITER_ALERT_STATUS   down / not_ready / recovered
    ARBITER_ALERT_URL      被检查的服务地址
    ARBITER_ALERT_DETAIL   人话摘要（不含 token/路径）
    ARBITER_ALERT_AT       UTC RFC3339 时间

  本地日志：
    <日志目录>\watchdog.log，按大小×份数轮转（与 service.log 同一套环境变量
    ARBITER_LOG_MAX_MB / ARBITER_LOG_KEEP；默认 10MiB×5）。
    状态文件 watchdog.state.json 记住上次状态/上次通知时间，用于去重与恢复通知。

  退出码：
    0  健康（-Once 时）
    1  异常：DOWN（health 不通）或 NOT_READY（ready 非 200）
    2  前置条件不足（如 -NotifyCommand 指定了不存在的文件）

  已知坑：
    - PowerShell 5.1 的 Invoke-RestMethod 对 503 会抛异常；ready 的原因从
      $_.ErrorDetails.Message 里解析（拿不到就只报 HTTP 状态码，不猜原因）。
    - 脚本自身不创建/修改计划任务；后台启动务必用 wscript+VBS（AGENTS §6），
      不要用 -WindowStyle Hidden 抢前台。
#>
param(
    [switch]$Once,
    [int]$IntervalSec = 180,
    [string]$Url = '',
    [int]$TimeoutSec = 5,
    [string]$LogPath = '',
    [string]$NotifyCommand = '',
    [string[]]$NotifyArgs = @(),
    [int]$NotifyCooldownSec = 1800,
    [switch]$DryRun
)

$ErrorActionPreference = 'Continue'

# ---- 路径/地址解析：优先用仓库既有工具（不写死任何本机路径）----
$repoRoot = Split-Path -Parent $PSScriptRoot
$logDir = Join-Path $repoRoot 'logs'
$toolsModule = Join-Path $PSScriptRoot 'ArbiterTools.psd1'
if (Test-Path -LiteralPath $toolsModule) {
    try {
        Import-Module $toolsModule -ErrorAction Stop
        $repoRoot = Get-RepoRoot
        $logDir = Get-LogDir
    } catch {
        # 模块加载失败不致命：退回脚本相对路径（仍不是写死路径）
    }
}

if (-not $LogPath) { $LogPath = Join-Path $logDir 'watchdog.log' }
# state 跟随实际日志目录：计划任务 -LogPath 指到用户可写目录时不能写仓库 logs（T60 ACL）。
$statePath = Join-Path (Split-Path -Parent $LogPath) 'watchdog.state.json'

# ---- 日志轮转（与 service.log 同一套参数；复用既有脚本）----
$rotateScript = Join-Path $PSScriptRoot 'log-rotate.ps1'
$rotateLimits = @{ MaxBytes = 10MB; Keep = 5 }
if (Test-Path -LiteralPath $rotateScript) {
    . $rotateScript
    $rotateLimits = Get-LogRotationLimits
}

function Write-WatchdogLog([string]$line) {
    if ($DryRun) { return }
    try {
        $dir = Split-Path -Parent $LogPath
        if ($dir -and -not (Test-Path -LiteralPath $dir)) { New-Item -ItemType Directory -Force -Path $dir | Out-Null }
        if (Get-Command Rotate-LogFile -ErrorAction SilentlyContinue) {
            Rotate-LogFile -Path $LogPath -MaxBytes $rotateLimits.MaxBytes -Keep $rotateLimits.Keep
        }
        $stamp = (Get-Date).ToString('yyyy-MM-dd HH:mm:ss')
        Add-Content -LiteralPath $LogPath -Value ("[{0}] {1}" -f $stamp, $line) -Encoding UTF8
    } catch {
        # 日志写不进去不能影响判断；计划任务的 stdout 是黑洞，所以也不打印噪音。
    }
}

function Resolve-WatchdogUrl {
    param([string]$Explicit)
    if ($Explicit) { return $Explicit.TrimEnd('/') }
    if ($env:ARBITER_URL) { return $env:ARBITER_URL.TrimEnd('/') }
    if (Get-Command Resolve-ArbiterUrl -ErrorAction SilentlyContinue) {
        try {
            # -TimeoutSec 小一点：看护进程自己不能卡死；找不到就当作不可达。
            $resolved = Resolve-ArbiterUrl -Prefer v2 -TimeoutSec ([Math]::Min($TimeoutSec, 2))
            if ($resolved) { return $resolved.TrimEnd('/') }
        } catch { }
    }
    return ''
}

# Invoke-Api 返回 @{ Ok=$bool; Status=<int>; Body=<对象/空>; Error=<分类> }。
# 只做一次 HTTP，不重试（周期模式下一轮会自然重试；-Once 由外部计划任务重试）。
function Invoke-Api {
    param([string]$Base, [string]$Path)
    $uri = $Base + $Path
    try {
        $resp = Invoke-WebRequest -Uri $uri -TimeoutSec $TimeoutSec -UseBasicParsing -ErrorAction Stop
        $body = $null
        if ($resp.Content) {
            try { $body = $resp.Content | ConvertFrom-Json } catch { $body = $null }
        }
        return @{ Ok = $true; Status = [int]$resp.StatusCode; Body = $body; Error = '' }
    } catch {
        $status = 0
        $body = $null
        try { $status = [int]$_.Exception.Response.StatusCode } catch { }
        # PS5.1：错误响应的 body 在 ErrorDetails.Message；PS7 在 ErrorDetails.Message 也有。
        try {
            $raw = $_.ErrorDetails.Message
            if ($raw) { $body = $raw | ConvertFrom-Json }
        } catch { }
        $kind = 'unreachable'
        if ($status -ge 500) { $kind = 'server_error' }
        elseif ($status -ge 400) { $kind = 'client_error' }
        return @{ Ok = $false; Status = $status; Body = $body; Error = $kind }
    }
}

# Get-ReadyReasons 从 /api/ready 的 503 响应里取机器可读原因码（拿不到就空）。
function Get-ReadyReasons($body) {
    if ($null -eq $body) { return @() }
    $prop = $body.PSObject.Properties['reasons']
    if ($null -eq $prop -or $null -eq $prop.Value) { return @() }
    return @($prop.Value)
}

# Read-State / Save-State：记录上次状态与上次通知时间（去重 + 恢复通知）。
function Read-WatchdogState {
    if (-not (Test-Path -LiteralPath $statePath)) { return $null }
    try { return (Get-Content -LiteralPath $statePath -Raw -Encoding UTF8 | ConvertFrom-Json) } catch { return $null }
}

function Save-WatchdogState($state) {
    if ($DryRun) { return }
    try {
        $dir = Split-Path -Parent $statePath
        if ($dir -and -not (Test-Path -LiteralPath $dir)) { New-Item -ItemType Directory -Force -Path $dir | Out-Null }
        $state | ConvertTo-Json -Compress | Set-Content -LiteralPath $statePath -Encoding UTF8
    } catch { }
}

# Send-Alert 只在显式配置了 NotifyCommand 时执行；失败只记日志（看护自身不能因此中断）。
function Send-Alert {
    param([string]$Status, [string]$Url, [string]$Detail)
    if (-not $NotifyCommand) { return }
    if (-not (Test-Path -LiteralPath $NotifyCommand)) {
        Write-WatchdogLog ("警告：NotifyCommand 不存在，跳过通知：{0}" -f $NotifyCommand)
        return
    }
    $env:ARBITER_ALERT_STATUS = $Status
    $env:ARBITER_ALERT_URL = $Url
    $env:ARBITER_ALERT_DETAIL = $Detail
    $env:ARBITER_ALERT_AT = (Get-Date).ToUniversalTime().ToString('yyyy-MM-ddTHH:mm:ssZ')
    try {
        & $NotifyCommand @NotifyArgs 2>&1 | ForEach-Object {
            if ("$_".Trim()) { Write-WatchdogLog ("  notify| " + $_) }
        }
        Write-WatchdogLog ("通知已发送：status={0} command={1}" -f $Status, (Split-Path -Leaf $NotifyCommand))
    } catch {
        Write-WatchdogLog ("通知命令执行失败（不影响看护）：{0}" -f $_.Exception.Message)
    } finally {
        Remove-Item Env:\ARBITER_ALERT_STATUS, Env:\ARBITER_ALERT_URL, Env:\ARBITER_ALERT_DETAIL, Env:\ARBITER_ALERT_AT -ErrorAction SilentlyContinue
    }
}

# Check-AndAlert 是「检查 + 状态迁移通知 + 落状态文件」的完整一轮（周期模式用）。
function Check-AndAlert {
    $base = Resolve-WatchdogUrl $Url
    if (-not $base) { $base = '' }
    $prev = Read-WatchdogState

    $status = 'down'
    $detail = ''
    if ($base) {
        $health = Invoke-Api $base '/api/health'
        if (-not $health.Ok) {
            $status = 'down'
            $detail = ("health 不可用（{0}，HTTP {1}）" -f $health.Error, $health.Status)
        } else {
            $ready = Invoke-Api $base '/api/ready'
            if ($ready.Ok) {
                $status = 'healthy'
                $detail = ("pid={0}" -f $health.Body.pid)
            } else {
                $status = 'not_ready'
                $reasons = (Get-ReadyReasons $ready.Body) -join ','
                $detail = ("ready 未就绪（HTTP {0}{1}）" -f $ready.Status, $(if ($reasons) { "；reasons=" + $reasons } else { '' }))
            }
        }
    } else {
        $detail = 'endpoint_unresolved（找不到服务地址）'
    }

    Write-WatchdogLog ("status={0} url={1} {2}" -f $status, $base, $detail)

    $now = Get-Date
    $prevStatus = ''
    $lastNotifyAt = $null
    if ($prev) {
        if ($prev.PSObject.Properties['lastStatus']) { $prevStatus = [string]$prev.lastStatus }
        if ($prev.PSObject.Properties['lastNotifyAt'] -and $prev.lastNotifyAt) {
            try { $lastNotifyAt = [datetime]::Parse([string]$prev.lastNotifyAt) } catch { }
        }
    }

    $shouldNotify = $false
    if ($status -ne 'healthy') {
        if ($status -ne $prevStatus) {
            $shouldNotify = $true # 状态变化（含首次异常）：立即通知
        } elseif ($null -eq $lastNotifyAt -or ($now - $lastNotifyAt).TotalSeconds -ge $NotifyCooldownSec) {
            $shouldNotify = $true # 持续异常：按冷却窗口重提醒
        }
    } elseif ($prevStatus -and $prevStatus -ne 'healthy') {
        $shouldNotify = $true # 恢复：通知一次
    }

    if ($shouldNotify -and $NotifyCommand) {
        $alertStatus = $status
        if ($status -eq 'healthy') { $alertStatus = 'recovered' }
        Send-Alert -Status $alertStatus -Url $base -Detail $detail
        $lastNotifyAt = $now
    }

    $state = @{
        lastStatus   = $status
        lastCheckAt  = $now.ToUniversalTime().ToString('yyyy-MM-ddTHH:mm:ssZ')
        lastNotifyAt = $(if ($lastNotifyAt) { $lastNotifyAt.ToUniversalTime().ToString('yyyy-MM-ddTHH:mm:ssZ') } else { '' })
    }
    Save-WatchdogState $state
    return $(if ($status -eq 'healthy') { 0 } else { 1 })
}

# ---- 入口 ----
if ($NotifyCommand -and -not (Test-Path -LiteralPath $NotifyCommand)) {
    Write-WatchdogLog ("配置错误：NotifyCommand 不存在：{0}" -f $NotifyCommand)
    exit 2
}

if ($Once) {
    exit (Check-AndAlert)
}

Write-WatchdogLog ("watchdog 启动：interval={0}s timeout={1}s notify={2}" -f $IntervalSec, $TimeoutSec, $(if ($NotifyCommand) { 'on' } else { 'off' }))
while ($true) {
    $null = Check-AndAlert
    Start-Sleep -Seconds ([Math]::Max(10, $IntervalSec))
}
