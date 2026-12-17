<#
  release-checklist.ps1 —— 发布清单只读检查（T69）

  用途：
    发布前逐项核对：干净工作树 / CI 是否绿 / 版本是否一致 / CHANGELOG 是否记录 /
    产物签名状态 / 打包产物哈希 / SBOM 是否存在。**只读**：不 build、不写文件、不发布。

  用法：
      .\scripts\release-checklist.ps1
      .\scripts\release-checklist.ps1 -Strict            # WARN 也算不通过（正式发布门禁用）
      .\scripts\release-checklist.ps1 -Json              # 机器可读结果
      .\scripts\release-checklist.ps1 -AllowUnsigned     # 未签名降级为 WARN（T65 未采购证书阶段）
      .\scripts\release-checklist.ps1 -SkipCi            # 跳过 CI 检查（离线/未装 gh）

  参数：
      -Strict          WARN 升级为 FAIL（退出码 1）
      -Json            输出 JSON（含每项 id/name/status/detail 与 verdict）
      -AllowUnsigned   产物未签名时只记 WARN 不记 FAIL（T65 已知缺口）
      -SkipCi          跳过 CI green 检查（记 WARN）
      -SbomPath <p>    SBOM 路径（默认 dist\sbom.json）
      -ArtifactPath <p> 指定要校验的发布 zip（默认 dist 下最新 zip）

  判定：
      PASS            通过
      WARN            发布前应处理/知悉，但未到阻断程度（-Strict 下算失败）
      FAIL            阻断发布
  退出码：0 无 FAIL；1 有 FAIL；2 参数/环境错误（不在 git 仓库）。
  说明：
      - CI 检查依赖 gh CLI（GitHub Actions）；未安装/未登录时记 WARN，不联网探测；
      - 签名检查复用 scripts\verify-signatures.ps1（zip 不支持 Authenticode，这里 -SkipZip，
        发布物完整性由 SHA256 校验兜底）；
      - 未打包（dist 无 zip）或未生成 SBOM 记 WARN，不伪造通过。
#>
[CmdletBinding()]
param(
    [switch]$Strict,
    [switch]$Json,
    [switch]$AllowUnsigned,
    [switch]$SkipCi,
    [string]$SbomPath = 'dist\sbom.json',
    [string]$ArtifactPath = ''
)

$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'release-lib.ps1')
Initialize-Utf8Console

$root = Get-RepoRoot
$checks = New-Object System.Collections.ArrayList

function Add-Check {
    param(
        [Parameter(Mandatory = $true)][string]$Id,
        [Parameter(Mandatory = $true)][string]$Name,
        [Parameter(Mandatory = $true)][ValidateSet('PASS', 'WARN', 'FAIL')][string]$Status,
        [AllowEmptyString()][string]$Detail = ''
    )
    $null = $checks.Add([pscustomobject]@{ id = $Id; name = $Name; status = $Status; detail = $Detail })
}

# 多子项合并成一个检查项状态（任一 FAIL→FAIL；有 WARN→WARN；全 PASS→PASS）。
function Merge-Status {
    param([string[]]$Statuses)
    if (@($Statuses | Where-Object { $_ -eq 'FAIL' }).Count -gt 0) { return 'FAIL' }
    if (@($Statuses | Where-Object { $_ -eq 'WARN' }).Count -gt 0) { return 'WARN' }
    return 'PASS'
}

function Write-CheckLine {
    param($Check)
    $tag = '[' + $Check.status + ']'
    $color = 'Green'
    if ($Check.status -eq 'WARN') { $color = 'Yellow' }
    elseif ($Check.status -eq 'FAIL') { $color = 'Red' }
    $line = $tag.PadRight(7) + $Check.id.PadRight(12) + ' ' + $Check.detail
    Write-Host $line -ForegroundColor $color
}

Push-Location $root
try {
    # git 是否可用
    $isGit = Invoke-Git -Arguments @('rev-parse', '--is-inside-work-tree') -AllowFail
    if (-not $isGit) {
        Write-Host 'FAIL 不在 git 工作树内，无法做发布检查' -ForegroundColor Red
        exit 2
    }

    $version = Get-RepoVersion
    $shortSha = Get-GitShortSha

    # ---------- 1. 干净工作树 ----------
    $statusLines = @(Invoke-Git -Arguments @('status', '--porcelain') -AllowFail)
    if ($null -eq $statusLines -or $statusLines.Count -eq 0) {
        Add-Check -Id 'worktree' -Name '干净工作树' -Status 'PASS' -Detail 'git 工作树干净'
    } else {
        $sample = (@($statusLines | Select-Object -First 3) -join ' / ')
        Add-Check -Id 'worktree' -Name '干净工作树' -Status 'WARN' `
            -Detail ("有 {0} 项未提交改动（发布必须从干净树构建）：{1}" -f $statusLines.Count, $sample)
    }

    # ---------- 2. CI green ----------
    if ($SkipCi) {
        Add-Check -Id 'ci' -Name 'CI green' -Status 'WARN' -Detail '按 -SkipCi 跳过（需人工确认 GitHub Actions）'
    } elseif (-not (Get-Command gh -ErrorAction SilentlyContinue)) {
        Add-Check -Id 'ci' -Name 'CI green' -Status 'WARN' -Detail '未安装 gh CLI，无法自动确认 CI（可人工查看 GitHub Actions）'
    } else {
        $ghCmd = Get-Command gh
        $gh = Invoke-Native -FilePath $ghCmd.Source -Arguments @('run', 'list', '-L', '1', '--json', 'conclusion,status,headSha,displayTitle')
        $ghOut = $gh.Lines
        $ghCode = $gh.Code
        if ($ghCode -ne 0 -or -not $ghOut) {
            Add-Check -Id 'ci' -Name 'CI green' -Status 'WARN' -Detail 'gh run list 失败（未登录/无网络/无远端），无法确认 CI'
        } else {
            try {
                $run = (($ghOut -join "`n") | ConvertFrom-Json) | Select-Object -First 1
            } catch {
                $run = $null
            }
            if (-not $run) {
                Add-Check -Id 'ci' -Name 'CI green' -Status 'WARN' -Detail 'gh 返回为空，无法确认 CI'
            } elseif ([string]$run.status -ne 'completed') {
                Add-Check -Id 'ci' -Name 'CI green' -Status 'WARN' -Detail ("最新 CI 仍在运行（status={0}）" -f $run.status)
            } elseif ([string]$run.conclusion -ne 'success') {
                Add-Check -Id 'ci' -Name 'CI green' -Status 'FAIL' -Detail ("最新 CI 结论：{0}（{1}）" -f $run.conclusion, $run.displayTitle)
            } elseif ([string]$run.headSha -ne (Invoke-Git -Arguments @('rev-parse', 'HEAD') -AllowFail | Select-Object -First 1)) {
                Add-Check -Id 'ci' -Name 'CI green' -Status 'WARN' `
                    -Detail ("最新 CI 对应 {0}，不是当前 HEAD {1}（需要本轮推送后的 CI）" -f ([string]$run.headSha).Substring(0, [Math]::Min(7, ([string]$run.headSha).Length)), $shortSha)
            } else {
                Add-Check -Id 'ci' -Name 'CI green' -Status 'PASS' -Detail ("最新 CI 成功：{0}" -f $run.displayTitle)
            }
        }
    }

    # ---------- 3. 版本一致 ----------
    $verStatuses = New-Object System.Collections.ArrayList
    $verDetails = New-Object System.Collections.ArrayList
    if (Test-SemverString -Version $version) {
        $null = $verStatuses.Add('PASS')
        $null = $verDetails.Add(("版本号 {0} 是合法语义化版本" -f $version))
    } else {
        $null = $verStatuses.Add('FAIL')
        $null = $verDetails.Add(("版本号 {0} 不是合法语义化版本" -f $version))
    }
    $wailsVer = Get-WailsProductVersion
    $coreVer = Get-VersionCore -Version $version
    if ($wailsVer -eq $coreVer) {
        $null = $verStatuses.Add('PASS')
        $null = $verDetails.Add(("wails.json productVersion={0} 与版本核心一致" -f $wailsVer))
    } else {
        $null = $verStatuses.Add('FAIL')
        $null = $verDetails.Add(("wails.json productVersion={0} 与版本核心 {1} 不一致" -f $wailsVer, $coreVer))
    }
    $exactTag = Get-GitExactTag
    if ($exactTag) {
        $wantTag = 'v' + $version
        if ($exactTag -eq $wantTag -or $exactTag -eq $version) {
            $null = $verStatuses.Add('PASS')
            $null = $verDetails.Add(("HEAD tag={0} 与版本一致" -f $exactTag))
        } else {
            $null = $verStatuses.Add('FAIL')
            $null = $verDetails.Add(("HEAD tag={0} 与版本 {1} 不一致" -f $exactTag, $version))
        }
    } elseif ($version -eq (Get-RepoDevVersion)) {
        $null = $verStatuses.Add('PASS')
        $null = $verDetails.Add('开发构建无 tag（按 v0.0.1-dev 规则允许）')
    } else {
        $null = $verStatuses.Add('WARN')
        $null = $verDetails.Add('版本看起来是发布版但 HEAD 上没有 tag')
    }
    Add-Check -Id 'version' -Name '版本一致' -Status (Merge-Status $verStatuses) -Detail ($verDetails -join '；')

    # ---------- 4. CHANGELOG 有记录 ----------
    $changelog = Join-Path $root 'CHANGELOG.md'
    if (-not (Test-Path -LiteralPath $changelog)) {
        Add-Check -Id 'changelog' -Name 'CHANGELOG' -Status 'FAIL' -Detail 'CHANGELOG.md 不存在'
    } else {
        $top = Get-ChangelogTopVersion
        $dev = ($version -eq (Get-RepoDevVersion))
        if (-not $top) {
            Add-Check -Id 'changelog' -Name 'CHANGELOG' -Status 'FAIL' -Detail 'CHANGELOG.md 里没有版本条目（## [x.y.z]）'
        } elseif ($top -eq $version -or ($dev -and $top -eq 'Unreleased')) {
            Add-Check -Id 'changelog' -Name 'CHANGELOG' -Status 'PASS' -Detail ("顶部条目 {0} 与版本 {1} 匹配" -f $top, $version)
        } else {
            Add-Check -Id 'changelog' -Name 'CHANGELOG' -Status 'FAIL' -Detail ("顶部条目是 {0}，与当前版本 {1} 不匹配" -f $top, $version)
        }
    }

    # ---------- 5. 签名状态 ----------
    $sigScript = Join-Path $PSScriptRoot 'verify-signatures.ps1'
    if (-not (Test-Path -LiteralPath $sigScript)) {
        Add-Check -Id 'signature' -Name '签名状态' -Status 'WARN' -Detail '找不到 scripts\verify-signatures.ps1'
    } else {
        $sigRun = Invoke-ScriptCapture -ScriptPath $sigScript -Parameters @{ Json = $true; SkipZip = $true }
        $sigRaw = $sigRun.Lines
        $sigCode = $sigRun.Code
        $sig = $null
        try { $sig = (($sigRaw -join "`n") | ConvertFrom-Json) } catch { $sig = $null }
        if ($sigCode -eq 2 -or -not $sig) {
            Add-Check -Id 'signature' -Name '签名状态' -Status 'WARN' -Detail '没有可校验的产物（先 package.ps1）'
        } elseif ([string]$sig.verdict -eq 'PASS') {
            Add-Check -Id 'signature' -Name '签名状态' -Status 'PASS' `
                -Detail ("签名校验通过（PASS {0} / WARN {1} / FAIL {2}）" -f $sig.summary.pass, $sig.summary.warn, $sig.summary.fail)
        } elseif ($AllowUnsigned) {
            Add-Check -Id 'signature' -Name '签名状态' -Status 'WARN' `
                -Detail ("产物未签名（T65 已知缺口，-AllowUnsigned 降级为 WARN；FAIL {0} 项）" -f $sig.summary.fail)
        } else {
            Add-Check -Id 'signature' -Name '签名状态' -Status 'FAIL' `
                -Detail ("签名校验未通过（FAIL {0} 项）：未签名产物不得作为正式发布（见 docs/CODE-SIGNING.md；本地可用 -AllowUnsigned）" -f $sig.summary.fail)
        }
    }

    # ---------- 6. 打包产物哈希 ----------
    $zip = $null
    if ($ArtifactPath) {
        if (-not [IO.Path]::IsPathRooted($ArtifactPath)) { $ArtifactPath = Join-Path $root $ArtifactPath }
        if (Test-Path -LiteralPath $ArtifactPath -PathType Leaf) {
            $zip = Get-Item -LiteralPath $ArtifactPath
        }
    } else {
        $artifacts = @(Get-RepoArtifacts)
        if ($artifacts.Count -gt 0) { $zip = $artifacts[0] }
    }
    if (-not $zip) {
        Add-Check -Id 'artifacts' -Name '产物哈希' -Status 'WARN' -Detail 'dist 下还没有发布 zip（先跑 package.ps1）'
    } else {
        $sidecar = $zip.FullName + '.sha256'
        if (-not (Test-Path -LiteralPath $sidecar)) {
            Add-Check -Id 'artifacts' -Name '产物哈希' -Status 'FAIL' `
                -Detail ("{0} 缺少 SHA256 文件（{1}.sha256；package.ps1 应生成）" -f $zip.Name, $zip.Name)
        } else {
            $declared = ((Get-Content -LiteralPath $sidecar -Raw -Encoding UTF8).Trim() -split '\s+')[0].ToLowerInvariant()
            $actual = Get-ArtifactSha256 -Path $zip.FullName
            if ($declared -eq $actual) {
                Add-Check -Id 'artifacts' -Name '产物哈希' -Status 'PASS' `
                    -Detail ("{0}（{1} MB）SHA256 校验一致：{2}…" -f $zip.Name, [math]::Round($zip.Length / 1MB, 1), $actual.Substring(0, 16))
            } else {
                Add-Check -Id 'artifacts' -Name '产物哈希' -Status 'FAIL' `
                    -Detail ("SHA256 不一致：声明 {0}…，实际 {1}…" -f $declared.Substring(0, [Math]::Min(16, $declared.Length)), $actual.Substring(0, 16))
            }
        }
    }

    # ---------- 7. SBOM 存在 ----------
    $sbom = $SbomPath
    if (-not [IO.Path]::IsPathRooted($sbom)) { $sbom = Join-Path $root $sbom }
    if (-not (Test-Path -LiteralPath $sbom)) {
        Add-Check -Id 'sbom' -Name 'SBOM' -Status 'WARN' -Detail ("尚未生成 SBOM（跑 scripts\gen-sbom.ps1 -Out {0}）" -f $SbomPath)
    } else {
        try {
            $bom = Get-Content -LiteralPath $sbom -Raw -Encoding UTF8 | ConvertFrom-Json
            if ([string]$bom.bomFormat -ne 'CycloneDX') {
                Add-Check -Id 'sbom' -Name 'SBOM' -Status 'FAIL' -Detail ("SBOM 不是 CycloneDX（bomFormat={0}）" -f $bom.bomFormat)
            } elseif (-not $bom.components -or @($bom.components).Count -eq 0) {
                Add-Check -Id 'sbom' -Name 'SBOM' -Status 'FAIL' -Detail 'SBOM 里没有 components'
            } else {
                $unknown = 0
                foreach ($c in @($bom.components)) {
                    if ($c.licenses -and $c.licenses.Count -gt 0 -and [string]$c.licenses[0].license.name -eq 'unknown') { $unknown++ }
                }
                $status = 'PASS'
                $detail = ("CycloneDX {0}，组件 {1} 个，许可证 unknown {2} 个" -f $bom.specVersion, @($bom.components).Count, $unknown)
                if ($unknown -gt 0) { $status = 'WARN'; $detail += '（发布评审需人工复核 unknown 许可证）' }
                Add-Check -Id 'sbom' -Name 'SBOM' -Status $status -Detail $detail
            }
        } catch {
            Add-Check -Id 'sbom' -Name 'SBOM' -Status 'FAIL' -Detail ("SBOM 不是合法 JSON：{0}" -f $_.Exception.Message)
        }
    }

    # ---------- 8. 首版排除 NSIS 安装器（R2-01 / R3-V1 A1） ----------
    $distDir = Join-Path $root 'dist'
    $distInstallers = @()
    if (Test-Path -LiteralPath $distDir) {
        $distInstallers = @(Get-ChildItem -LiteralPath $distDir -Filter '*installer*.exe' -ErrorAction SilentlyContinue)
    }
    $histInstaller = Join-Path $root 'cmd\desktop\build\bin\arbiter-amd64-installer.exe'
    if ($distInstallers.Count -gt 0) {
        Add-Check -Id 'nsis-excluded' -Name '首版排除 NSIS' -Status 'FAIL' `
            -Detail ("dist 发现 NSIS 安装器：{0}；首版发行不得含递归卸载入口（R2-01）" -f (($distInstallers | ForEach-Object { $_.Name }) -join ', '))
    } elseif (Test-Path -LiteralPath $histInstaller) {
        Add-Check -Id 'nsis-excluded' -Name '首版排除 NSIS' -Status 'WARN' `
            -Detail 'dist 无安装器；历史 build 产物 cmd\desktop\build\bin\arbiter-amd64-installer.exe 存在，不得随首版发行（排除清单）'
    } else {
        Add-Check -Id 'nsis-excluded' -Name '首版排除 NSIS' -Status 'PASS' `
            -Detail 'dist 无 NSIS 安装器（首版只分发便携 zip；-Nsis 需显式 -AllowNsis 并另行验收）'
    }

    # ---------- 汇总 ----------
    $pass = @($checks | Where-Object { $_.status -eq 'PASS' }).Count
    $warn = @($checks | Where-Object { $_.status -eq 'WARN' }).Count
    $fail = @($checks | Where-Object { $_.status -eq 'FAIL' }).Count
    $verdict = 'PASS'
    if ($fail -gt 0) {
        $verdict = 'FAIL'
    } elseif ($warn -gt 0) {
        if ($Strict) { $verdict = 'FAIL' } else { $verdict = 'PASS-WITH-WARN' }
    }

    if ($Json) {
        $payload = [ordered]@{
            time      = (Get-Date).ToUniversalTime().ToString('yyyy-MM-ddTHH:mm:ssZ')
            repoRoot  = $root
            version   = $version
            commit    = $shortSha
            strict    = [bool]$Strict
            checks    = @($checks)
            summary   = [ordered]@{ pass = $pass; warn = $warn; fail = $fail }
            verdict   = $verdict
        }
        $payload | ConvertTo-Json -Depth 8
    } else {
        Write-Host ''
        Write-Host 'task-arbiter 发布清单（只读）' -ForegroundColor Cyan
        Write-Host ('仓库根：{0}' -f $root)
        Write-Host ('版本  ：{0}（{1}）' -f $version, $shortSha)
        Write-Host ('时间  ：{0}' -f (Get-Date -Format 'yyyy-MM-dd HH:mm:ss'))
        Write-Host ('-' * 78)
        foreach ($c in $checks) { Write-CheckLine -Check $c }
        Write-Host ('-' * 78)
        Write-Host ('汇总：PASS {0} / WARN {1} / FAIL {2}' -f $pass, $warn, $fail) -ForegroundColor Cyan
        if ($verdict -eq 'FAIL') {
            if ($Strict -and $fail -eq 0) {
                Write-Host '结论：FAIL（-Strict：WARN 视为不通过；逐项处理后重跑）' -ForegroundColor Red
            } else {
                Write-Host '结论：FAIL（有阻断项，见上面 [FAIL]）' -ForegroundColor Red
            }
        } elseif ($verdict -eq 'PASS-WITH-WARN') {
            Write-Host '结论：PASS-WITH-WARN（WARN 项需知悉/处理；-Strict 会判不通过）' -ForegroundColor Yellow
        } else {
            Write-Host '结论：PASS' -ForegroundColor Green
        }
    }

    if ($verdict -eq 'FAIL') { exit 1 }
    exit 0
} finally {
    Pop-Location
}
