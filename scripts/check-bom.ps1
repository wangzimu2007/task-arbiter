<#
  check-bom.ps1 —— 检查仓库里所有 PowerShell 脚本（.ps1/.psm1/.psd1）与 NSIS 脚本（.nsi）是否带 UTF-8 BOM，并对 PowerShell 脚本做语法校验

  为什么需要：
    Windows PowerShell 5.1 在没有 BOM 时按 ANSI（GBK）读脚本，
    中文注释和字符串会变成乱码，甚至直接 ParserError。
    这个坑今晚踩过一次（edit 工具写文件不带 BOM）。
    .psm1（模块）/ .psd1（模块清单）同样是 PS5.1 加载的脚本，一样要查；
    清单里常写中文描述，缺 BOM 会变成乱码。
    .nsi（NSIS 安装脚本）同样要查：project.nsi 声明 Unicode true 且含中文注释，
    缺 BOM 时 makensis 按 ACP 解析并直接报 "Bad text encoding"（T8 打包实测踩到，
    导致 NSIS 安装包整个构建失败）。

  用法：
      .\scripts\check-bom.ps1
  退出码：0 全部 OK；1 有问题
#>
$ErrorActionPreference = 'Continue'
$root = Split-Path -Parent $PSScriptRoot
$bad = 0

function Get-RelPath($full) { $full.Replace($root, '').TrimStart('\') }

# 三类 PowerShell 脚本：.ps1 脚本、.psm1 模块、.psd1 模块清单（PS5.1 都会按 ANSI 读无 BOM 文件），
# 额外跑 PS Parser 做语法校验。
$psPatterns = @('*.ps1', '*.psm1', '*.psd1')
$psFiles = Get-ChildItem $root -Recurse -File | Where-Object { $psPatterns -contains ('*' + $_.Extension) }

foreach ($f in $psFiles) {
    $bytes = [IO.File]::ReadAllBytes($f.FullName)
    $hasBom = $bytes.Length -ge 3 -and $bytes[0] -eq 0xEF -and $bytes[1] -eq 0xBB -and $bytes[2] -eq 0xBF
    $errs = $null
    $null = [System.Management.Automation.Language.Parser]::ParseFile($f.FullName, [ref]$null, [ref]$errs)
    $syntaxOk = ($errs.Count -eq 0)

    if (-not $hasBom -or -not $syntaxOk) {
        $bad++
        $rel = Get-RelPath $f.FullName
        $reason = @()
        if (-not $hasBom) { $reason += '缺少 BOM（PS5.1 会按 GBK 读，中文乱码）' }
        if (-not $syntaxOk) { $reason += ("语法错误：" + $errs[0].Message) }
        Write-Host ("FAIL {0}  —  {1}" -f $rel, ($reason -join '；')) -ForegroundColor Red
    }
}

# NSIS 脚本单独查 BOM：.nsi 是 NSIS 语法不是 PowerShell 语法，不能跑 PS Parser，
# 但 Unicode true 的脚本必须带 UTF-8 BOM，否则 makensis 按 ACP 解析中文字符串/注释直接失败。
$nsiFiles = @(Get-ChildItem $root -Recurse -File -Filter '*.nsi')
foreach ($f in $nsiFiles) {
    $bytes = [IO.File]::ReadAllBytes($f.FullName)
    $hasBom = $bytes.Length -ge 3 -and $bytes[0] -eq 0xEF -and $bytes[1] -eq 0xBB -and $bytes[2] -eq 0xBF
    if (-not $hasBom) {
        $bad++
        Write-Host ("FAIL {0}  —  缺少 BOM（NSIS Unicode 脚本会按 ACP 解析，中文注释报 Bad text encoding）" -f (Get-RelPath $f.FullName)) -ForegroundColor Red
    }
}

if ($bad -eq 0) {
    Write-Host ("OK 所有 .ps1/.psm1/.psd1 都带 BOM 且语法正确；.nsi 均带 BOM（{0} 个）" -f $nsiFiles.Count) -ForegroundColor Green
    exit 0
}
Write-Host ("共 {0} 个脚本有问题" -f $bad) -ForegroundColor Yellow
exit 1
