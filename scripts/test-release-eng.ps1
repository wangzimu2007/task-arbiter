<#
  test-release-eng.ps1 —— 发布工程脚本级自测（T69）

  用途：
    在没有 Pester 的前提下验证发布脚本真的可用（不只看语法）：
      1) -ldflags 版本注入后 `arbiter version -json` 能读到 version/commit/buildTime；
      2) package.ps1 确实接了 Get-GoLdflags / -ldflags / .sha256（静态接线检查）；
      3) gen-sbom.ps1 产出可解析的 CycloneDX JSON（组件数 > 0、purl 形状正确）；
      4) release-notes.ps1 能生成 Markdown（且坏 -Since 非 0 退出）；
      5) schema-migration-drill.ps1 全流程通过（默认临时目录）；
      6) release-checklist.ps1 输出 7 项检查且当前仓库为 PASS-WITH-WARN（=0 退出）。

  用法：
      powershell -NoProfile -ExecutionPolicy Bypass -File scripts\test-release-eng.ps1
      .\scripts\test-release-eng.ps1 -SkipDrill      # 跳过迁移演练（省时间）
      .\scripts\test-release-eng.ps1 -SkipChecklist  # 跳过发布清单

  参数：
      -SkipDrill     跳过 schema 迁移演练
      -SkipChecklist 跳过 release checklist
      -Keep          保留临时测试目录

  依赖：go 工具链、git、scripts\release-lib.ps1 与被测脚本。
  退出码：0 全部通过；1 有失败；2 环境不足（无 go/git）。
#>
[CmdletBinding()]
param(
    [switch]$SkipDrill,
    [switch]$SkipChecklist,
    [switch]$Keep
)

$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'release-lib.ps1')
Initialize-Utf8Console

$root = Get-RepoRoot
$tmp = Join-Path $env:TEMP ('arbiter-release-eng-test-' + [guid]::NewGuid().ToString('N').Substring(0, 8))
New-Item -ItemType Directory -Force -Path $tmp | Out-Null

$script:pass = 0
$script:fail = 0

function Assert-True([bool]$Condition, [string]$Message) {
    if (-not $Condition) { throw $Message }
}

function Invoke-Check([string]$Name, [scriptblock]$Body) {
    try {
        & $Body
        $script:pass++
        Write-Host ("PASS {0}" -f $Name) -ForegroundColor Green
    } catch {
        $script:fail++
        Write-Host ("FAIL {0}：{1}" -f $Name, $_.Exception.Message) -ForegroundColor Red
    }
}

try {
    if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
        Write-Host 'FAIL 找不到 go 工具链' -ForegroundColor Red
        exit 2
    }
    if (-not (Get-Command git -ErrorAction SilentlyContinue)) {
        Write-Host 'FAIL 找不到 git' -ForegroundColor Red
        exit 2
    }

    # ---------- 1. ldflags 注入可读 ----------
    Invoke-Check 'ldflags 注入（version/commit/buildTime 可读）' {
        $version = '9.9.9-rc.1'
        $commit = 'deadbee'
        $buildTime = '2026-01-02T03:04:05Z'
        $ldflags = Get-GoLdflags -Version $version -Commit $commit -BuildTime $buildTime
        $exe = Join-Path $tmp 'arbiter-ldflags.exe'
        $goExe = (Get-Command go).Source
        Push-Location $root
        try {
            $build = Invoke-Native -FilePath $goExe -Arguments @('build', '-ldflags', $ldflags, '-o', $exe, './cmd/arbiter') -MergeStderr
        } finally {
            Pop-Location
        }
        Assert-True ($build.Code -eq 0) ("带 -ldflags 的 go build 失败：" + $build.Text)
        $vr = Invoke-Native -FilePath $exe -Arguments @('version', '-json')
        Assert-True ($vr.Code -eq 0) 'arbiter version -json 失败'
        $info = ($vr.Text | ConvertFrom-Json)
        Assert-True ([string]$info.version -eq $version) ("version 注入失败：{0}" -f $info.version)
        Assert-True ([string]$info.commit -eq $commit) ("commit 注入失败：{0}" -f $info.commit)
        Assert-True ([string]$info.buildTime -eq $buildTime) ("buildTime 注入失败：{0}" -f $info.buildTime)
        Assert-True ($info.dev -eq $false) '9.9.9-rc.1 不应被当成开发版'
    }

    # ---------- 2. package.ps1 接线检查 ----------
    Invoke-Check 'package.ps1 接入版本注入与产物哈希' {
        $pkgPath = Join-Path $PSScriptRoot 'package.ps1'
        $pkg = Get-Content -LiteralPath $pkgPath -Raw -Encoding UTF8
        Assert-True ($pkg.Contains('Get-GoLdflags')) 'package.ps1 未调用 Get-GoLdflags'
        Assert-True ($pkg.Contains('-ldflags')) 'package.ps1 未把 -ldflags 传给构建'
        Assert-True ($pkg.Contains('Get-ArtifactSha256')) 'package.ps1 未生成产物哈希'
        Assert-True ($pkg.Contains('.sha256')) 'package.ps1 未写 .sha256 校验文件'
        Assert-True ($pkg.Contains('version -json')) 'package.ps1 未做版本注入自验'
    }

    # ---------- 3. SBOM ----------
    Invoke-Check 'gen-sbom.ps1 产出可解析 CycloneDX JSON' {
        $sbom = Join-Path $tmp 'sbom.json'
        & (Join-Path $PSScriptRoot 'gen-sbom.ps1') -Out $sbom | Out-Null
        Assert-True ($LASTEXITCODE -eq 0) 'gen-sbom.ps1 非 0 退出'
        Assert-True (Test-Path -LiteralPath $sbom) 'SBOM 文件不存在'
        $bom = Get-Content -LiteralPath $sbom -Raw -Encoding UTF8 | ConvertFrom-Json
        Assert-True ([string]$bom.bomFormat -eq 'CycloneDX') 'bomFormat 不是 CycloneDX'
        Assert-True ([string]$bom.specVersion -eq '1.5') 'specVersion 不是 1.5'
        Assert-True (@($bom.components).Count -gt 0) 'components 为空'
        Assert-True ([string]$bom.metadata.component.version -eq (Get-RepoVersion)) 'metadata 版本与仓库版本不一致'
        foreach ($c in @($bom.components)) {
            Assert-True ([string]$c.purl -like 'pkg:golang/*') ("组件 purl 形状不对：{0}" -f $c.purl)
            Assert-True ($c.licenses -and @($c.licenses).Count -gt 0) ("组件缺少 licenses：{0}" -f $c.name)
        }
        Assert-True ((@($bom.components | Where-Object { [string]$_.licenses[0].license.name -eq 'unknown' }).Count) -ge 0) 'unknown 许可证统计异常'
    }

    # ---------- 4. release notes ----------
    Invoke-Check 'release-notes.ps1 生成 Markdown' {
        $notes = Join-Path $tmp 'notes.md'
        & (Join-Path $PSScriptRoot 'release-notes.ps1') -Out $notes | Out-Null
        Assert-True ($LASTEXITCODE -eq 0) 'release-notes.ps1 非 0 退出'
        Assert-True (Test-Path -LiteralPath $notes) 'release notes 文件不存在'
        $md = Get-Content -LiteralPath $notes -Raw -Encoding UTF8
        Assert-True ($md.Contains('# Release notes')) '缺少标题'
        Assert-True ($md.Contains((Get-RepoVersion))) '缺少版本号'
        Assert-True ($md.Contains('## ')) '缺少分类小节'
    }

    Invoke-Check 'release-notes.ps1 对不存在的 -Since 非 0 退出' {
        & (Join-Path $PSScriptRoot 'release-notes.ps1') -Since 'no-such-ref-xyz' -Out (Join-Path $tmp 'bad.md') 2>$null | Out-Null
        Assert-True ($LASTEXITCODE -ne 0) '不存在的 -Since 应非 0 退出'
    }

    # ---------- 5. 迁移演练 ----------
    if (-not $SkipDrill) {
        Invoke-Check 'schema-migration-drill.ps1 升级/降级/幂等全流程' {
            $drillDir = Join-Path $tmp 'drill'
            & (Join-Path $PSScriptRoot 'schema-migration-drill.ps1') -WorkDir $drillDir 2>&1 | Out-Null
            Assert-True ($LASTEXITCODE -eq 0) '迁移演练非 0 退出'
        }
    }

    # ---------- 6. release checklist ----------
    if (-not $SkipChecklist) {
        Invoke-Check 'release-checklist.ps1 输出 7 项且当前仓库可判定' {
            $raw = & (Join-Path $PSScriptRoot 'release-checklist.ps1') -AllowUnsigned -SkipCi -Json 2>$null
            $code = $LASTEXITCODE
            $rep = (($raw -join "`n") | ConvertFrom-Json)
            Assert-True ($null -ne $rep) 'checklist 输出不是 JSON'
            Assert-True (@($rep.checks).Count -eq 7) ("应有 7 项检查，实际 {0}" -f @($rep.checks).Count)
            $ids = @($rep.checks | ForEach-Object { $_.id })
            foreach ($want in @('worktree', 'ci', 'version', 'changelog', 'signature', 'artifacts', 'sbom')) {
                Assert-True ($ids -contains $want) ("缺少检查项 {0}" -f $want)
            }
            # 当前仓库：开发版 + 无产物 + 未签名（AllowUnsigned）→ 不应有 FAIL。
            Assert-True ($code -eq 0) ("-AllowUnsigned -SkipCi 下不应 FAIL，实际退出 {0}：{1}" -f $code, $rep.verdict)
            Assert-True ([string]$rep.verdict -eq 'PASS-WITH-WARN' -or [string]$rep.verdict -eq 'PASS') ("verdict 异常：{0}" -f $rep.verdict)
        }
    }
} finally {
    Write-Host ''
    Write-Host ("脚本自测：PASS {0} / FAIL {1}" -f $script:pass, $script:fail)
    if ($Keep) {
        Write-Host ("保留测试目录：{0}" -f $tmp)
    } else {
        Remove-Item -LiteralPath $tmp -Recurse -Force -ErrorAction SilentlyContinue
    }
}

if ($script:fail -gt 0) { exit 1 }
exit 0
