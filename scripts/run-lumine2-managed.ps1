#requires -Version 5.1
<#
.SYNOPSIS
    Lumine2 模型+游戏复合托管规划器（默认 dry-run，不启动任何东西）。

.DESCRIPTION
    外部自动化纳管的 P1 runbook：把 Lumine2 server / 游戏 / client 视为一个任务，
    同一个租约申请 foreground+gpu+cpu，server 使用 32K 上下文避免和游戏抢爆显存。
    默认只打印计划；-Execute 当前不实现，防止无人值守时误启动游戏/键鼠。

调用方
    手动；等用户确认游戏在可操作画面后再执行实际启动（后续实现）。

依赖
    - Lumine2 根目录（-LumineRoot 或 $env:LUMINE2_ROOT）
    - 同目录 scripts/arbiter-run.ps1
    - Windows PowerShell 5.1

参数
    -LumineRoot     Lumine2 根目录；默认 $env:LUMINE2_ROOT
    -Game           Lumine2 内置游戏键，默认 genshin_impact_cn
    -ProcessName    游戏进程名，默认 YuanShen.exe
    -Instruction    给客户端的指令
    -MaxLen         服务端上下文长度，默认 32768
    -GamePath       游戏可执行文件路径；dry-run 可为空
    -DurationMin    任务预估分钟
    -DryRun         显式 dry-run（默认也是 dry-run）
    -Execute        预留；当前返回未实现，不会启动模型/游戏

退出码
    0 dry-run 成功
    1 参数/前置检查失败
    2 -Execute 尚未实现（安全拒绝）
#>
param(
    [string]$LumineRoot = '',
    [string]$Game = 'genshin_impact_cn',
    [string]$ProcessName = 'YuanShen.exe',
    [string]$Instruction = '推进游戏主线剧情',
    [int]$MaxLen = 32768,
    [string]$GamePath = '',
    [int]$DurationMin = 60,
    [switch]$DryRun,
    [switch]$Execute
)

$ErrorActionPreference = 'Stop'
if ([string]::IsNullOrWhiteSpace($LumineRoot)) { $LumineRoot = $env:LUMINE2_ROOT }
if ([string]::IsNullOrWhiteSpace($LumineRoot)) {
    throw '缺少 -LumineRoot 或环境变量 LUMINE2_ROOT（不写死本机路径）'
}
$LumineRoot = (Resolve-Path -LiteralPath $LumineRoot).Path
$tool = Join-Path $LumineRoot 'tools\lumine2.ps1'
if (-not (Test-Path -LiteralPath $tool)) { throw ("找不到 lumine2.ps1：{0}" -f $tool) }
if ($MaxLen -lt 4096 -or $MaxLen -gt 131072) { throw 'MaxLen 必须在 4096..131072' }
if ($DurationMin -lt 1 -or $DurationMin -gt 1440) { throw 'DurationMin 必须在 1..1440' }
$arbiterRun = Join-Path $PSScriptRoot 'arbiter-run.ps1'
if (-not (Test-Path -LiteralPath $arbiterRun)) { throw ("找不到 arbiter-run.ps1：{0}" -f $arbiterRun) }

$gameDisplay = if ($GamePath) { $GamePath } else { '<游戏可执行文件，需 -GamePath>' }
$plan = [ordered]@{
    lumineRoot = $LumineRoot
    task = [ordered]@{
        title = 'Lumine2 模型+游戏'
        resources = @('foreground', 'gpu', 'cpu')
        durationMin = $DurationMin
        lease = 'manual=true; 一个复合任务，不拆成 server/game 两个任务'
    }
    server = [ordered]@{
        command = "powershell -NoProfile -ExecutionPolicy Bypass -File `"$tool`" -Action serve-start -MaxLen $MaxLen"
        wait = '8000 端口 + /v1/models（或健康探针）就绪；约 1.5-3 分钟'
    }
    game = [ordered]@{
        game = $Game
        processName = $ProcessName
        path = $gameDisplay
        requirement = '游戏必须在可操作画面；不自动点 UI，不抢前台'
    }
    client = [ordered]@{
        command = "powershell -NoProfile -ExecutionPolicy Bypass -File `"$tool`" -Action client -Game $Game -ProcessName $ProcessName -Instruction `"$Instruction`""
    }
    stopOrder = @('停 client', '可选停游戏', 'lumine2.ps1 -Action serve-stop（释放显存）', 'arbiter release')
    arbiterRun = $arbiterRun
    dryRun = $true
}

Write-Host 'Lumine2 复合托管计划（默认 dry-run，不启动模型/游戏）'
$plan | ConvertTo-Json -Depth 8 | Write-Host

if ($Execute) {
    Write-Warning '-Execute 尚未实现：为避免无人值守误启动游戏/键鼠，当前只允许 dry-run；等用户确认游戏在可操作画面后再实现执行器。'
    exit 2
}
exit 0
