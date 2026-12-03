<#
  build-mcp.ps1 —— 构建 arbiter-mcp（task-arbiter 的 stdio MCP server）

  用途：
    把 cmd\arbiter-mcp 编译成 bin\arbiter-mcp.exe，供 DSH / 其它 MCP 客户端
    以 stdio 方式启动。设计说明见 docs\MCP-SERVER.md。

  谁调：
    人工构建、冒烟脚本、需要随包分发时的打包流程。

  参数：
    -OutDir   产物目录（默认 <仓库根>\bin）
    -WhatIf   只打印将执行的命令，不构建

  依赖：
    Go 工具链（go 必须在 PATH 上）

  输出：
    bin\arbiter-mcp.exe，并打印产物路径与大小

  退出码：
    0 构建成功；1 失败（找不到 go / 找不到包目录 / go build 非 0）

  已知坑：
    - 只做 `go build`，不联网下载依赖、不跑 go mod tidy（本项目不新增第三方依赖）。
    - 产物落在 .gitignore 的 /bin/ 下，不提交二进制。
    - 仓库根由 $PSScriptRoot 推导，不写死本机路径。
#>
param(
    [string]$OutDir = '',
    [switch]$WhatIf
)

$ErrorActionPreference = 'Stop'

# 仓库根 = scripts 的上一级（不写死本机路径，换盘/换目录都能用）。
$repoRoot = Split-Path -Parent $PSScriptRoot
if (-not $OutDir) { $OutDir = Join-Path $repoRoot 'bin' }
$outExe = Join-Path $OutDir 'arbiter-mcp.exe'
$pkgDir = Join-Path $repoRoot 'cmd\arbiter-mcp'

$go = Get-Command go -ErrorAction SilentlyContinue
if (-not $go) {
    Write-Host 'FAIL 找不到 go：请把 Go 的 bin 目录加进 PATH 后重试' -ForegroundColor Red
    exit 1
}
if (-not (Test-Path -LiteralPath $pkgDir)) {
    Write-Host ("FAIL 找不到包目录：{0}" -f $pkgDir) -ForegroundColor Red
    exit 1
}
if (-not (Test-Path -LiteralPath $OutDir)) {
    New-Item -ItemType Directory -Path $OutDir -Force | Out-Null
}

Write-Host ("go      : {0}" -f $go.Source)
Write-Host ("包目录  : {0}" -f $pkgDir)
Write-Host ("产物    : {0}" -f $outExe)

if ($WhatIf) {
    Write-Host 'WhatIf：未执行构建'
    exit 0
}

Push-Location $repoRoot
try {
    & $go.Source build -o $outExe ./cmd/arbiter-mcp
    $code = $LASTEXITCODE
} finally {
    Pop-Location
}

if ($code -ne 0) {
    Write-Host ("FAIL go build 退出码 {0}" -f $code) -ForegroundColor Red
    exit 1
}
if (-not (Test-Path -LiteralPath $outExe)) {
    Write-Host 'FAIL 构建完成但找不到产物' -ForegroundColor Red
    exit 1
}

$size = (Get-Item -LiteralPath $outExe).Length
if ($size -ge 1MB) {
    $sizeText = '{0:N2} MB' -f ($size / 1MB)
} else {
    $sizeText = '{0:N1} KB' -f ($size / 1KB)
}
Write-Host ("OK {0}（{1}）" -f $outExe, $sizeText) -ForegroundColor Green
exit 0
