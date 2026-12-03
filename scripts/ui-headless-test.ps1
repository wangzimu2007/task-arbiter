<#
  ui-headless-test.ps1 —— 无感 GUI 回归入口（headless Edge + CDP + stub Wails 桥）

  用途：
    所有桌面 UI 任务统一跑这一套，不再各自写临时 headless 脚本；只启动
    msedge --headless=new 加载 dist/index.html，页面里的 window.go.main.App 由
    cmd/desktop/frontend/tools/headless.mjs 注入的 stub 提供，交互全部是 DOM 合成事件。
    不弹真实窗口、不移动真实鼠标、不发真实按键。

  谁调：
    人 / CI / 其它 agent；scripts\ui-headless-test.cmd 是同一个入口的薄包装。

  参数：
    -List               只列场景名与标题，不启动浏览器
    -Scenario <名>      只跑一个场景（名称前缀匹配，如 t31）
    -KeepScreenshots    每个场景都截图到 -OutDir（默认只截失败场景）
    -OutDir <目录>      报告与截图目录（默认 <仓库>\docs）

  依赖：
    Node.js 18+（内置 fetch / WebSocket；优先 DSH 内置运行时，其次 PATH）
    Microsoft Edge（从 PROGRAMFILES / PROGRAMFILES(X86) / LOCALAPPDATA 推导，
    或用环境变量 ARBITER_EDGE 指定；不会自动下载）

  输出：
    逐条 PASS/FAIL、汇总行、RESULT=OK/FAILED
    <OutDir>\harness-report.json（报告，不含本机绝对路径）
    <OutDir>\harness-fail-<场景>.png（失败场景截图）

  退出码：
    0 = 全部 PASS；1 = 有失败 / 缺 node / 缺页面

  已知坑：
    · Edge 必须能写临时 user-data 目录（%TEMP%），否则 headless 起不来。
    · 调试端口用随机空闲端口，跑完会核对释放；有残留时看报告里的 cleanup。
    · PS5.1 控制台中文输出需要 UTF-8 输出编码（本脚本已设置）。
    · 字体 / DPI / 剪贴板 / 系统缩放不在 headless 覆盖范围内，仍需人眼确认。
#>
[CmdletBinding()]
param(
    [string]$Scenario = '',
    [switch]$List,
    [switch]$KeepScreenshots,
    [string]$OutDir = ''
)

$ErrorActionPreference = 'Stop'
try { [Console]::OutputEncoding = [System.Text.UTF8Encoding]::new() } catch { }

$root = Split-Path -Parent $PSScriptRoot
$runner = Join-Path $root 'cmd\desktop\frontend\tools\run-scenarios.mjs'
$index = Join-Path $root 'cmd\desktop\frontend\dist\index.html'

function Find-Node {
    # 1) 显式环境变量
    if ($env:ARBITER_NODE -and (Test-Path -LiteralPath $env:ARBITER_NODE)) { return $env:ARBITER_NODE }
    # 2) DSH 内置运行时（路径从环境变量推导，不写死本机绝对路径）
    $homes = @()
    if ($env:DSH_HOME) { $homes += $env:DSH_HOME }
    if ($env:USERPROFILE) { $homes += (Join-Path $env:USERPROFILE '.dsh') }
    foreach ($runtimeHome in ($homes | Select-Object -Unique)) {
        $pattern = Join-Path $runtimeHome 'dsh-runtimes\*\dependencies\node\bin\node.exe'
        $hit = Get-ChildItem -Path $pattern -ErrorAction SilentlyContinue | Select-Object -First 1
        if ($hit) { return $hit.FullName }
    }
    # 3) PATH
    $cmd = Get-Command 'node.exe' -ErrorAction SilentlyContinue
    if ($cmd) { return $cmd.Source }
    return $null
}

if (-not (Test-Path -LiteralPath $runner)) {
    Write-Host ("找不到回归入口：{0}" -f $runner) -ForegroundColor Red
    exit 1
}
if (-not $List -and -not (Test-Path -LiteralPath $index)) {
    Write-Host ("找不到成品页面：{0}" -f $index) -ForegroundColor Red
    Write-Host '先在 cmd\desktop 下用 wails build 生成 dist/index.html。' -ForegroundColor Yellow
    exit 1
}

$node = Find-Node
if (-not $node) {
    Write-Host '找不到 Node.js（本工具零 npm 依赖，但需要 Node 18+ 跑内置 fetch / WebSocket）' -ForegroundColor Red
    Write-Host '  处理：1) 安装 Node.js 18+；或 2) 设置环境变量 ARBITER_NODE=<node.exe 路径>。' -ForegroundColor Yellow
    exit 1
}

$nodeArgs = @($runner)
if ($List) { $nodeArgs += '--list' }
if ($Scenario) { $nodeArgs += @('--scenario', $Scenario) }
if ($KeepScreenshots) { $nodeArgs += '--keep-screenshots' }
if ($OutDir) { $nodeArgs += @('--out-dir', $OutDir) }

Write-Host ("node: {0}" -f $node) -ForegroundColor DarkGray
& $node @nodeArgs
exit $LASTEXITCODE
