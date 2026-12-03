<#
  ArbiterTools.psm1 —— arbiter 脚本的公共工具（路径解析 + 地址解析）

  来源：
    原 scripts/arbiter-paths.ps1 与 scripts/resolve-endpoint.ps1 的全部函数收拢到这里。

  为什么合并成模块：
    - 两个 .ps1 原来被 8 个脚本 dot-source，同一段逻辑两份文件、改一处漏一处
    - 明确导出面（.psd1 的 FunctionsToExport），不再靠 dot-source 隐式共享
    - 模块根目录固定用 $script:ModuleRoot，不随调用方 cwd / dot-source 位置漂移

  兼容性（关键）：
    scripts/arbiter-paths.ps1、scripts/resolve-endpoint.ps1 保留为薄 shim，
    老调用方 `. (Join-Path $PSScriptRoot 'arbiter-paths.ps1')` 用法不变。

  路径解析顺序（原 arbiter-paths.ps1 语义，未改）：
      环境变量 → 常见候选（按顺序探测特征文件）→ 报错。
      环境变量：
          ARBITER_V1_DIR      v1 的根目录（含 server.py）
          ARBITER_V2_DIR      v2 仓库根目录
          ARBITER_DATA_DIR    v2 的数据目录（默认 <v2>/data）
          ARBITER_LOG_DIR     v2 的日志目录（默认 <v2>/logs）

  地址解析顺序（原 resolve-endpoint.ps1 语义，未改；2026-12-01 加宽 + 加公布文件）：
      1) 环境变量 ARBITER_URL（最高优先，手工覆盖用）
      2) 服务公布地址：%PROGRAMDATA%\arbiter\service-addr.json → %LOCALAPPDATA%\arbiter\service-addr.json
         （LocalSystem 服务写不到用户 LOCALAPPDATA，所以先看 PROGRAMDATA）
      3) data\addr.txt（arbiter 启动时写的实际地址）
      4) 按 Prefer 排序的候选端口：v1 → 8787 优先；v2 → 8788 优先
      5) 8780–8850 兜底（与 Go 桌面端 discover.go 的探测范围一致）
      只返回第一个 /api/health（或 /api/state）能通的地址。

  用法（新代码）：
      Import-Module (Join-Path $PSScriptRoot 'ArbiterTools.psd1')
      $repo = Get-RepoRoot
      $url  = Resolve-ArbiterUrl -Prefer v2
#>

# 模块自己的根目录（= <repo>\scripts），后面所有路径都从这里推，杜绝依赖调用方位置
$script:ModuleRoot = $PSScriptRoot
if (-not $script:ModuleRoot) {
    $script:ModuleRoot = Split-Path -Parent $MyInvocation.MyCommand.Path
}

# ============================ 路径解析（原 arbiter-paths.ps1） ============================

function Get-RepoRoot {
    if ($env:ARBITER_V2_DIR) { return (Resolve-Path $env:ARBITER_V2_DIR).Path }
    # 本模块在 <repo>\scripts\ 下
    return (Split-Path -Parent $script:ModuleRoot)
}

function Get-DataDir {
    if ($env:ARBITER_DATA_DIR) { return $env:ARBITER_DATA_DIR }
    return (Join-Path (Get-RepoRoot) 'data')
}

function Get-LogDir {
    if ($env:ARBITER_LOG_DIR) { return $env:ARBITER_LOG_DIR }
    return (Join-Path (Get-RepoRoot) 'logs')
}

# v1 根目录：找带 server.py 的那个目录
function Get-V1Dir {
    if ($env:ARBITER_V1_DIR) { return (Resolve-Path $env:ARBITER_V1_DIR).Path }

    # 常见安装目录：本机历史位置，可用环境变量 ARBITER_V1_DIR 覆盖（优先级最高，见函数开头）
    $candidates = @(
        'D:\AI\task-arbiter',  # HARDCODE-OK: v1 候选目录，可用 ARBITER_V1_DIR 覆盖
        'C:\AI\task-arbiter',  # HARDCODE-OK: v1 候选目录，可用 ARBITER_V1_DIR 覆盖
        'E:\AI\task-arbiter',  # HARDCODE-OK: v1 候选目录，可用 ARBITER_V1_DIR 覆盖
        (Join-Path $env:USERPROFILE 'task-arbiter')
    )
    foreach ($c in $candidates) {
        if (Test-Path (Join-Path $c 'server.py')) { return $c }
    }
    # 退而求其次：只要有 data\state.json 也算
    foreach ($c in $candidates) {
        if (Test-Path (Join-Path $c 'data\state.json')) { return $c }
    }
    throw "找不到 v1 目录；请设置环境变量 ARBITER_V1_DIR（当前试过：$($candidates -join ', ')）"
}

function Get-V1StatePath   { return (Join-Path (Get-V1Dir) 'data\state.json') }
function Get-V1WrapDir     { return (Join-Path (Get-V1Dir) 'logs') }
function Get-V1WrapTask    { return (Join-Path (Get-V1Dir) 'wrap-task.ps1') }
function Get-V1StartScript { return (Join-Path (Get-V1Dir) 'start-arbiter.ps1') }

# ============================ 地址解析（原 resolve-endpoint.ps1） ============================

function Test-ArbiterUrl {
    param([string]$Url, [int]$TimeoutSec = 2)
    foreach ($path in '/api/health', '/api/state') {
        try {
            $null = Invoke-RestMethod -Uri ($Url.TrimEnd('/') + $path) -TimeoutSec $TimeoutSec -ErrorAction Stop
            return $true
        } catch { }
    }
    return $false
}

# 读服务公布的本机地址（service-addr.json）。
# 写入方是 arbiter 服务进程：普通用户进程写 %LOCALAPPDATA%\arbiter\，
# LocalSystem 服务写 %PROGRAMDATA%\arbiter\（它的 LOCALAPPDATA 是 systemprofile）。
# 文件只是线索：调用方仍会用 /api/health 复核，服务被强杀后残留的陈旧地址会被跳过。
function Get-PublishedArbiterUrls {
    $urls = New-Object System.Collections.Generic.List[string]
    $files = @()
    if ($env:PROGRAMDATA) { $files += (Join-Path $env:PROGRAMDATA 'arbiter\service-addr.json') }
    if ($env:LOCALAPPDATA) { $files += (Join-Path $env:LOCALAPPDATA 'arbiter\service-addr.json') }
    foreach ($file in $files) {
        if (-not (Test-Path -LiteralPath $file)) { continue }
        try {
            $rec = Get-Content -LiteralPath $file -Raw -Encoding UTF8 | ConvertFrom-Json
        } catch { continue }
        $base = ''
        foreach ($key in @('base', 'Base', 'addr', 'Addr', 'url')) {
            if (($rec.PSObject.Properties.Name -contains $key) -and $rec.$key) { $base = [string]$rec.$key; break }
        }
        if (-not $base) { continue }
        $base = $base.Trim()
        if ($base -notmatch '^https?://') { $base = 'http://' + $base.TrimStart('/') }
        $base = $base.TrimEnd('/')
        if (-not $urls.Contains($base)) { $urls.Add($base) | Out-Null }
    }
    return ,$urls.ToArray()
}

function Resolve-ArbiterUrl {
    param(
        [ValidateSet('v1', 'v2', 'auto')][string]$Prefer = 'auto',
        [int]$TimeoutSec = 2,
        [int[]]$ExcludePorts = @()
    )

    if ($env:ARBITER_URL) { return $env:ARBITER_URL.TrimEnd('/') }

    $root = Split-Path -Parent $script:ModuleRoot
    $ordered = New-Object System.Collections.Generic.List[string]

    $addrFile = Join-Path $root 'data\addr.txt'
    $fromFile = $null
    if (Test-Path $addrFile) {
        $raw = (Get-Content $addrFile -Raw -EA SilentlyContinue)
        if ($raw) { $fromFile = 'http://' + $raw.Trim() }
    }

    $candidates = @()
    switch ($Prefer) {
        'v1' { $candidates += 'http://127.0.0.1:8787' }
        'v2' { $candidates += 'http://127.0.0.1:8788' }
    }
    # 公布地址比猜端口可靠，排在端口扫描前面（仍要 /api/health 复核后才采用）
    $candidates += @(Get-PublishedArbiterUrls)
    if ($fromFile) { $candidates += $fromFile }
    # 端口范围与 Go 桌面端 discover.go 一致（8780..8850）：别再维护一份窄列表，
    # 否则服务 -addr auto 落到加宽段时脚本找不到。
    foreach ($p in 8780..8850) { $candidates += "http://127.0.0.1:$p" }

    foreach ($c in $candidates) {
        if ($ordered.Contains($c)) { continue }
        $port = 0
        if ($c -match ':(\d+)$') { $port = [int]$Matches[1] }
        if ($ExcludePorts -contains $port) { continue }
        $ordered.Add($c) | Out-Null
    }

    foreach ($c in $ordered) {
        if (Test-ArbiterUrl -Url $c -TimeoutSec $TimeoutSec) { return $c }
    }
    throw "找不到可用的 arbiter 地址（已试：$($ordered -join ', ')）"
}

function Get-ArbiterPort {
    param([string]$Url)
    if ($Url -match ':(\d+)$') { return [int]$Matches[1] }
    return 0
}

# ============================ 导出面 ============================
# 与 .psd1 的 FunctionsToExport 保持一致（显式两处都写，方便人肉 review）
Export-ModuleMember -Function @(
    'Get-RepoRoot',
    'Get-DataDir',
    'Get-LogDir',
    'Get-V1Dir',
    'Get-V1StatePath',
    'Get-V1WrapDir',
    'Get-V1WrapTask',
    'Get-V1StartScript',
    'Test-ArbiterUrl',
    'Resolve-ArbiterUrl',
    'Get-ArbiterPort'
)
