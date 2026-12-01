<#
  check-bom.ps1 —— 检查仓库里所有 PowerShell 脚本（.ps1/.psm1/.psd1）是否带 UTF-8 BOM，并做语法校验

  为什么需要：
    Windows PowerShell 5.1 在没有 BOM 时按 ANSI（GBK）读脚本，
    中文注释和字符串会变成乱码，甚至直接 ParserError。
    这个坑今晚踩过一次（edit 工具写文件不带 BOM）。
    .psm1（模块）/ .psd1（模块清单）同样是 PS5.1 加载的脚本，一样要查；
    清单里常写中文描述，缺 BOM 会变成乱码。

  用法：
      .\scripts\check-bom.ps1
  退出码：0 全部 OK；1 有问题
#>
$ErrorActionPreference = 'Continue'
$root = Split-Path -Parent $PSScriptRoot
$bad = 0

# 三类都查：.ps1 脚本、.psm1 模块、.psd1 模块清单（PS5.1 都会按 ANSI 读无 BOM 文件）。
$patterns = @('*.ps1', '*.psm1', '*.psd1')
$files = Get-ChildItem $root -Recurse -File | Where-Object { $patterns -contains ('*' + $_.Extension) }

foreach ($f in $files) {
    $bytes = [IO.File]::ReadAllBytes($f.FullName)
    $hasBom = $bytes.Length -ge 3 -and $bytes[0] -eq 0xEF -and $bytes[1] -eq 0xBB -and $bytes[2] -eq 0xBF
    $errs = $null
    $null = [System.Management.Automation.Language.Parser]::ParseFile($f.FullName, [ref]$null, [ref]$errs)
    $syntaxOk = ($errs.Count -eq 0)

    if (-not $hasBom -or -not $syntaxOk) {
        $bad++
        $rel = $f.FullName.Replace($root, '').TrimStart('\')
        $reason = @()
        if (-not $hasBom) { $reason += '缺少 BOM（PS5.1 会按 GBK 读，中文乱码）' }
        if (-not $syntaxOk) { $reason += ("语法错误：" + $errs[0].Message) }
        Write-Host ("FAIL {0}  —  {1}" -f $rel, ($reason -join '；')) -ForegroundColor Red
    }
}

if ($bad -eq 0) {
    Write-Host 'OK 所有 .ps1/.psm1/.psd1 都带 BOM 且语法正确' -ForegroundColor Green
    exit 0
}
Write-Host ("共 {0} 个脚本有问题" -f $bad) -ForegroundColor Yellow
exit 1
