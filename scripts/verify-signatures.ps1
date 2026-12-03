<#
  verify-signatures.ps1 —— 校验 task-arbiter 发布产物的代码签名（T65）

  用途：
    发布前/CI 里确认「exe / NSIS 安装包」是否已用受信证书签名、是否有时间戳；
    zip 没有 Authenticode 签名格式支持，默认明确判不通过并给出替代方案。
    **当前所有产物未签名（T65 未采购证书），所以本脚本现在预期 FAIL（exit 1）**；
    这是如实报告，不是脚本坏。证书落地后应转 PASS，才可接入发布门禁。

  谁调：
    人（发布前）；未来的 release CI（签名后验证步骤）；docs/CODE-SIGNING.md。

  硬约束：
    只读：不签名、不改文件、不写磁盘、不联网（证书链验证用系统状态）。
    不写死本机绝对路径：仓库根由 $PSScriptRoot 推导，产物路径相对仓库。

  参数：
    -Path <string[]>   要校验的文件或目录（文件：exe/dll/msi/zip/ps1；目录：递归找这些类型）。
                       不传 = 校验仓库已知产物（bin\arbiter.exe、桌面 exe、
                       cmd\desktop\build\bin\*installer*.exe、dist\*.zip）。
    -RepoRoot <path>   仓库根（默认：本脚本上一级）。
    -AllowNoTimestamp  允许「签名有效但没有时间戳」（默认不允许：证书过期后无时间戳签名会失效）。
    -SkipZip           跳过 zip（zip 无法 Authenticode 签名；跳过时记 WARN，需在评审单写理由）。
    -Json              机器可读输出（CI/评审单留证）。

  输出：
    逐项 [PASS]/[WARN]/[FAIL] + 汇总 + 结论；-Json 输出结构化 JSON。

  退出码：
    0 = 全部校验通过（可能有 WARN，如 -SkipZip）
    1 = 至少一项不通过（未签名/签名无效/缺时间戳/明确要求签名的文件不存在）
    2 = 参数错误，或默认扫描下一个产物都没找到（先构建/打包）

  已知坑：
    - Get-AuthenticodeSignature 对 zip 恒为 NotSigned（微软文档：Authenticode 不支持 zip）。
    - 硬件令牌签的 exe 在未装令牌驱动的机器上仍能验证（验证只用证书链，不需要私钥）。
    - 离线机器缺中间证书时可能报 UnknownError/NotTrusted；这是环境问题，先装证书链再判。
    - 未签名阶段不要把它当 CI 必过门禁（会永久红）；见 docs/CODE-SIGNING.md §6。
#>
[CmdletBinding()]
param(
    [string[]]$Path = @(),
    [string]$RepoRoot = '',
    [switch]$AllowNoTimestamp,
    [switch]$SkipZip,
    [switch]$Json
)

$ErrorActionPreference = 'Continue'

$results = New-Object System.Collections.ArrayList

function Add-Result([string]$Item, [string]$Status, [string]$Detail) {
    $null = $results.Add([pscustomobject]@{ item = $Item; status = $Status; detail = $Detail })
}

function Write-ResultLine([string]$Item, [string]$Status, [string]$Detail) {
    $tag = '[' + $Status + ']'
    $color = 'Gray'
    if ($Status -eq 'PASS') { $color = 'Green' }
    elseif ($Status -eq 'WARN') { $color = 'Yellow' }
    elseif ($Status -eq 'FAIL') { $color = 'Red' }
    Write-Host ($tag.PadRight(7) + $Item.PadRight(10) + ' : ' + $Detail) -ForegroundColor $color
}

function Get-Brief([string]$Text, [int]$Max = 160) {
    if (-not $Text) { return '' }
    $t = ($Text -replace '\s+', ' ').Trim()
    if ($t.Length -gt $Max) { return $t.Substring(0, $Max) + '…' }
    return $t
}

function Resolve-RepoRoot([string]$Root) {
    if ($Root) { return $Root }
    return (Split-Path -Parent $PSScriptRoot)
}

$root = Resolve-RepoRoot $RepoRoot
if (-not (Test-Path -LiteralPath $root)) {
    Write-Host ("参数错误：仓库根不存在：" + $root) -ForegroundColor Red
    exit 2
}

# 扩展名分类：可 Authenticode 签名的 / zip / 其它
$signableExt = @('.exe', '.dll', '.msi', '.msix', '.ps1', '.sys', '.cab', '.ocx')
$zipExt = @('.zip')

function Test-Signature([string]$File, [bool]$Explicit) {
    $name = [IO.Path]::GetFileName($File)
    $ext = [IO.Path]::GetExtension($File).ToLowerInvariant()

    if (-not (Test-Path -LiteralPath $File -PathType Leaf)) {
        if ($Explicit) {
            Add-Result $name 'FAIL' ('文件不存在，无法验证 → 不通过：' + $File)
        } else {
            Add-Result $name 'WARN' ('默认产物不存在（未构建/未打包）：' + $File)
        }
        return
    }

    if ($zipExt -contains $ext) {
        if ($SkipZip) {
            Add-Result $name 'WARN' '按 -SkipZip 跳过（zip 不支持 Authenticode，需在评审单记录替代完整性方案）'
        } else {
            Add-Result $name 'FAIL' 'zip 不支持 Authenticode 签名：请分发已签名安装包，或发布 `SHA256SUMS` 并用已签名校验文件保护（见 docs/CODE-SIGNING.md §3.4）；确要跳过用 -SkipZip'
        }
        return
    }

    if ($signableExt -notcontains $ext) {
        Add-Result $name 'WARN' ('不支持校验的类型（' + $ext + '）：跳过')
        return
    }

    $sig = $null
    try {
        $sig = Get-AuthenticodeSignature -LiteralPath $File -ErrorAction Stop
    } catch {
        Add-Result $name 'FAIL' ('签名读取失败：' + (Get-Brief $_.Exception.Message))
        return
    }

    $status = [string]$sig.Status
    if ($status -eq 'Valid') {
        $subject = ''
        if ($sig.SignerCertificate) { $subject = [string]$sig.SignerCertificate.Subject }
        $hasTs = $null -ne $sig.TimeStamperCertificate
        if (-not $hasTs -and -not $AllowNoTimestamp) {
            Add-Result $name 'FAIL' ('签名有效但**没有时间戳**（证书过期后失效；用 signtool /tr + /td SHA256 重签，或显式 -AllowNoTimestamp）：' + (Get-Brief $subject))
            return
        }
        $tsText = '含时间戳'
        if (-not $hasTs) { $tsText = '无时间戳（已允许）' }
        Add-Result $name 'PASS' ('签名有效，' + $tsText + '：' + (Get-Brief $subject 120))
        return
    }

    if ($status -eq 'NotSigned') {
        Add-Result $name 'FAIL' '未签名（T65 未采购证书的已知状态；签名流程见 docs/CODE-SIGNING.md，当前预期 FAIL）'
        return
    }

    Add-Result $name 'FAIL' ('签名状态=' + $status + '（不是 NotSigned：签名坏/被改/证书不受信）；' + (Get-Brief ([string]$sig.StatusMessage)))
}

# ---------- 收集目标 ----------
$explicitMode = ($Path.Count -gt 0)
$targets = New-Object System.Collections.ArrayList

if ($explicitMode) {
    foreach ($p in $Path) {
        if (Test-Path -LiteralPath $p -PathType Container) {
            Get-ChildItem -LiteralPath $p -Recurse -File -ErrorAction SilentlyContinue |
                Where-Object { ($signableExt + $zipExt) -contains $_.Extension.ToLowerInvariant() } |
                ForEach-Object { $null = $targets.Add($_.FullName) }
        } else {
            $null = $targets.Add($p)
        }
    }
} else {
    $candidates = @(
        (Join-Path (Join-Path $root 'bin') 'arbiter.exe'),
        (Join-Path (Join-Path $root 'cmd\desktop\build\bin') 'arbiter.exe')
    )
    $installerDir = Join-Path $root 'cmd\desktop\build\bin'
    if (Test-Path -LiteralPath $installerDir) {
        Get-ChildItem -LiteralPath $installerDir -Filter '*installer*.exe' -File -ErrorAction SilentlyContinue |
            ForEach-Object { $candidates += $_.FullName }
    }
    $distDir = Join-Path $root 'dist'
    if (Test-Path -LiteralPath $distDir) {
        Get-ChildItem -LiteralPath $distDir -Filter '*.zip' -File -ErrorAction SilentlyContinue |
            ForEach-Object { $candidates += $_.FullName }
    }
    foreach ($c in $candidates) {
        if (Test-Path -LiteralPath $c -PathType Leaf) { $null = $targets.Add($c) }
    }
    if ($targets.Count -eq 0) {
        if ($Json) {
            [pscustomobject]@{
                time    = (Get-Date -Format 'o')
                repoRoot = $root
                results = @()
                summary = [pscustomobject]@{ pass = 0; warn = 0; fail = 0 }
                verdict = 'NO-ARTIFACTS'
            } | ConvertTo-Json -Depth 5
        } else {
            Write-Host '没找到可校验的产物（先 build/package，或用 -Path 指定文件/目录）' -ForegroundColor Yellow
        }
        exit 2
    }
}

foreach ($f in $targets) { Test-Signature $f $explicitMode }

# ---------- 汇总 ----------
$pass = @($results | Where-Object { $_.status -eq 'PASS' }).Count
$warn = @($results | Where-Object { $_.status -eq 'WARN' }).Count
$fail = @($results | Where-Object { $_.status -eq 'FAIL' }).Count
$verdict = 'PASS'
if ($fail -gt 0) { $verdict = 'FAIL' } elseif ($warn -gt 0) { $verdict = 'PASS-WITH-WARN' }

if (-not $Json) {
    Write-Host ''
    Write-Host 'task-arbiter 产物签名校验（只读，T65）' -ForegroundColor Cyan
    Write-Host ('仓库根 : ' + $root)
    Write-Host ('时间   : ' + (Get-Date -Format 'yyyy-MM-dd HH:mm:ss'))
    Write-Host ('-' * 78)
    foreach ($r in $results) { Write-ResultLine $r.item $r.status $r.detail }
    Write-Host ('-' * 78)
    Write-Host ('汇总: PASS ' + $pass + ' / WARN ' + $warn + ' / FAIL ' + $fail) -ForegroundColor Cyan
    if ($verdict -eq 'FAIL') {
        Write-Host '结论: FAIL —— 产物未签名或签名无效（当前未签名是已知状态，T65 见 docs/CODE-SIGNING.md）' -ForegroundColor Red
    } elseif ($verdict -eq 'PASS-WITH-WARN') {
        Write-Host '结论: PASS-WITH-WARN —— WARN 需在评审单记录理由' -ForegroundColor Yellow
    } else {
        Write-Host '结论: PASS —— 全部产物签名有效且含时间戳' -ForegroundColor Green
    }
} else {
    [pscustomobject]@{
        time     = (Get-Date -Format 'o')
        repoRoot = $root
        results  = @($results)
        summary  = [pscustomobject]@{ pass = $pass; warn = $warn; fail = $fail }
        verdict  = $verdict
    } | ConvertTo-Json -Depth 5
}

if ($fail -gt 0) { exit 1 }
exit 0
