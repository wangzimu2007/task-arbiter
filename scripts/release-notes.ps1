<#
  release-notes.ps1 —— 从 git log 生成当前版本的 Markdown 变更摘要（T69）

  用途：
    发布前/发布说明用。按 Keep a Changelog 的分类（新增/修复/文档/重构/测试/构建与 CI/
    性能/安全/其它）汇总提交；合并提交单独列在「合并记录」，不混进功能分类。

  用法：
      .\scripts\release-notes.ps1                          # 从上一个 tag（无 tag 则全历史）到 HEAD，打印到 stdout
      .\scripts\release-notes.ps1 -Since v0.0.1            # 指定起点
      .\scripts\release-notes.ps1 -Out dist\release-notes.md
      .\scripts\release-notes.ps1 -Version 0.0.1-dev       # 覆盖标题里的版本（默认按 tag/DevVersion 推导）

  参数：
      -Since <ref>   起始 ref（tag/branch/sha）；不传 = 最近一个 tag；仓库没有 tag 时用全历史
      -Version <s>   版本号（默认 Get-RepoVersion：HEAD tag 或 buildinfo DevVersion）
      -Out <path>    输出文件（相对仓库根；不传 = 打印到 stdout）
      -IncludeMerges 合并提交也参与分类（默认它们只出现在「合并记录」）

  依赖：git；scripts\release-lib.ps1。
  输出：Markdown（UTF-8 无 BOM）。
  退出码：0 成功；1 失败（不在 git 仓库 / -Since 不存在 / 写文件失败）。
  已知坑：PS 5.1 默认按 GBK 解码 git 输出，中文提交信息会乱码；本脚本已切 UTF-8 控制台解码。
#>
#Requires -Version 5.1
[CmdletBinding()]
param(
    [string]$Since = '',
    [string]$Version = '',
    [string]$Out = '',
    [switch]$IncludeMerges
)

$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'release-lib.ps1')
Initialize-Utf8Console

# 分类顺序 = Keep a Changelog 常见顺序（只输出有内容的段）。
$categories = [ordered]@{
    '新增'      = 'feat'
    '修复'      = 'fix'
    '文档'      = 'docs'
    '重构'      = 'refactor'
    '测试'      = 'test'
    '构建与 CI' = 'build'
    '性能'      = 'perf'
    '安全'      = 'security'
    '其它'      = 'other'
}
$typeToCategory = @{
    'feat'     = '新增'
    'fix'      = '修复'
    'docs'     = '文档'
    'refactor' = '重构'
    'test'     = '测试'
    'build'    = '构建与 CI'
    'ci'       = '构建与 CI'
    'perf'     = '性能'
    'security' = '安全'
    'style'    = '其它'
    'chore'    = '其它'
    'revert'   = '其它'
}

function Get-CommitLines {
    param([string]$Range, [switch]$NoMerges)
    $argList = @('log', $Range, '--date=short', '--pretty=format:%h%x09%ad%x09%p%x09%s')
    if ($NoMerges) { $argList += '--no-merges' }
    $lines = Invoke-Git -Arguments $argList
    if (-not $lines) { return @() }
    return @($lines)
}

function Split-CommitLine {
    param([string]$Line)
    # %h \t %ad \t %p \t %s（subject 里即使有 tab 也只会留在最后一列）
    $parts = $Line -split "`t", 4
    if ($parts.Count -lt 4) {
        return [pscustomobject]@{ Sha = $Line.Trim(); Date = ''; Parents = ''; Subject = $Line.Trim() }
    }
    return [pscustomobject]@{ Sha = $parts[0]; Date = $parts[1]; Parents = $parts[2]; Subject = $parts[3] }
}

function Get-CommitCategory {
    param([string]$Subject)
    $m = [regex]::Match($Subject, '^(?<type>[A-Za-z]+)(\([^)]*\))?!?:\s*(?<desc>.+)$')
    if ($m.Success) {
        $t = $m.Groups['type'].Value.ToLowerInvariant()
        if ($typeToCategory.ContainsKey($t)) { return $typeToCategory[$t] }
    }
    return '其它'
}

function Format-Item {
    param($Commit)
    $subject = $Commit.Subject
    if (-not $subject) { $subject = '(无提交信息)' }
    return ('- `{0}` {1}' -f $Commit.Sha, $subject)
}

$root = Get-RepoRoot
Push-Location $root
try {
    $inside = Invoke-Git -Arguments @('rev-parse', '--is-inside-work-tree') -AllowFail
    if (-not $inside) { throw '当前目录不是 git 工作树' }

    if (-not $Version) { $Version = Get-RepoVersion }

    # 范围：显式 -Since > 最近 tag > 全历史。
    if ($Since) {
        $exists = Invoke-Git -Arguments @('rev-parse', '--verify', '--quiet', ($Since + '^{commit}')) -AllowFail
        if (-not $exists) { throw ("-Since 指定的引用不存在：{0}" -f $Since) }
        $range = $Since + '..HEAD'
        $rangeText = $range
    } else {
        $tagOut = @(Invoke-Git -Arguments @('describe', '--tags', '--abbrev=0') -AllowFail)
        if ($tagOut.Count -gt 0 -and $null -ne $tagOut[0]) {
            $lastTag = ([string]$tagOut[0]).Trim()
            $range = $lastTag + '..HEAD'
            $rangeText = $range
        } else {
            $range = 'HEAD'
            $rangeText = 'HEAD（仓库还没有 tag，包含全部历史）'
        }
    }

    $all = @(Get-CommitLines -Range $range)
    $nonMerge = @($all | ForEach-Object { Split-CommitLine $_ } | Where-Object { $_.Parents -notmatch '\S+\s+\S+' })
    $merges = @($all | ForEach-Object { Split-CommitLine $_ } | Where-Object { $_.Parents -match '\S+\s+\S+' })
    if ($IncludeMerges) {
        $nonMerge = @($all | ForEach-Object { Split-CommitLine $_ })
    }

    $buckets = [ordered]@{}
    foreach ($name in $categories.Keys) { $buckets[$name] = New-Object System.Collections.ArrayList }
    foreach ($c in $nonMerge) {
        $cat = Get-CommitCategory -Subject $c.Subject
        if (-not $buckets.Contains($cat)) { $cat = '其它' }
        $null = $buckets[$cat].Add($c)
    }

    $gen = (Get-Date).ToUniversalTime().ToString('yyyy-MM-ddTHH:mm:ssZ')
    $branch = ([string](Invoke-Git -Arguments @('rev-parse', '--abbrev-ref', 'HEAD') -AllowFail | Select-Object -First 1)).Trim()
    if (-not $branch) { $branch = '(unknown)' }

    $sb = New-Object System.Text.StringBuilder
    $null = $sb.AppendLine(('# Release notes — {0}' -f $Version))
    $null = $sb.AppendLine('')
    $null = $sb.AppendLine(('- 版本：`{0}`' -f $Version))
    $null = $sb.AppendLine(('- 分支：`{0}`' -f $branch))
    $null = $sb.AppendLine(('- 范围：`{0}`' -f $rangeText))
    $null = $sb.AppendLine(('- 提交：{0} 个（其中合并 {1} 个）' -f $all.Count, $merges.Count))
    $null = $sb.AppendLine(('- 生成时间：{0}' -f $gen))
    $null = $sb.AppendLine('- 生成命令：`scripts\release-notes.ps1 -Since <ref>`')
    $null = $sb.AppendLine('')

    $empty = $true
    foreach ($name in $categories.Keys) {
        $items = @($buckets[$name])
        if ($items.Count -eq 0) { continue }
        $empty = $false
        $null = $sb.AppendLine(('## {0}' -f $name))
        $null = $sb.AppendLine('')
        foreach ($c in $items) {
            $null = $sb.AppendLine((Format-Item -Commit $c))
        }
        $null = $sb.AppendLine('')
    }
    if ($empty) {
        $null = $sb.AppendLine('## 变更')
        $null = $sb.AppendLine('')
        $null = $sb.AppendLine('（该范围内没有非合并提交）')
        $null = $sb.AppendLine('')
    }
    if (-not $IncludeMerges -and $merges.Count -gt 0) {
        $null = $sb.AppendLine('## 合并记录')
        $null = $sb.AppendLine('')
        foreach ($c in $merges) {
            $null = $sb.AppendLine((Format-Item -Commit $c))
        }
        $null = $sb.AppendLine('')
    }

    $markdown = $sb.ToString()
    if ($Out) {
        $outPath = $Out
        if (-not [IO.Path]::IsPathRooted($outPath)) { $outPath = Join-Path $root $outPath }
        Write-TextFileUtf8 -Path $outPath -Content $markdown
        Write-Host ("release notes 已写入：{0}" -f $outPath) -ForegroundColor Green
    } else {
        Write-Output $markdown
    }
    exit 0
} catch {
    Write-Host ("FAIL {0}" -f $_.Exception.Message) -ForegroundColor Red
    exit 1
} finally {
    Pop-Location
}
