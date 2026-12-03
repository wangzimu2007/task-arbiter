<#
  release-lib.ps1 —— 发布脚本共用工具函数（T69）

  用途：
    被 release-notes.ps1 / gen-sbom.ps1 / schema-migration-drill.ps1 /
    release-checklist.ps1 / package.ps1 dot-source，集中放「版本、git、哈希、UTF-8 读写」
    这些容易各写一份、写歪的公共逻辑。

  约定：
    - 只用 $PSScriptRoot 推导仓库根，不写死盘符/用户名（AGENTS §3）；
    - 版本单一来源：internal/buildinfo（默认值 + git tag）。这里只读，不写版本；
    - 全部函数只读，不修改仓库文件（Write-TextFileUtf8 只给调用方指定的输出路径写）。

  兼容：Windows PowerShell 5.1（运行时统一 5.1；不要用 ?? / 三元 / -AsHashtable 等 7.x 语法）。
#>

# 记录本文件所在目录（scripts\），供 Get-RepoRoot 推导仓库根。
# 用普通变量而不是 $PSScriptRoot：dot-source 后函数里的 $PSScriptRoot 指向调用方脚本，
# 这里在加载时固化 lib 自己的位置。
$script:ReleaseLibDir = $PSScriptRoot

# Initialize-Utf8Console 让 PowerShell 5.1 按 UTF-8 解码原生命令输出。
#
# 为什么需要：本仓库提交信息是 UTF-8 中文，而 PS 5.1 默认用控制台代码页（中文系统 GBK）
# 解码 git 输出，中文会变乱码。设置 [Console]::OutputEncoding 只影响本进程，脚本退出即恢复。
function Initialize-Utf8Console {
    try {
        [Console]::OutputEncoding = New-Object System.Text.UTF8Encoding($false)
    } catch {
        # 无控制台（计划任务/CI 重定向）时设置失败也无所谓，不影响功能。
    }
}

# Get-RepoRoot 返回仓库根目录（本文件上一级 = scripts\ 的父目录）。
function Get-RepoRoot {
    return (Split-Path -Parent $script:ReleaseLibDir)
}

# Invoke-Native 执行原生命令，返回 { Code, Lines, Text }。
#
# 为什么需要（坑）：Windows PowerShell 5.1 在 $ErrorActionPreference='Stop' 下，会把原生
# 命令写到 stderr 的每一行当成**终止错误**抛出（即使调用处写了 2>$null）。go/git 等工具
# 正常运行时也会往 stderr 写日志（如 log.Printf），于是「只是有日志」会变成脚本中断。
# 这里在调用期间临时切到 Continue，拿完退出码/输出再恢复。
function Invoke-Native {
    param(
        [Parameter(Mandatory = $true)][string]$FilePath,
        [string[]]$Arguments = @(),
        [switch]$MergeStderr
    )
    $old = $ErrorActionPreference
    try {
        $ErrorActionPreference = 'Continue'
        if ($MergeStderr) {
            $out = & $FilePath @Arguments 2>&1
        } else {
            $out = & $FilePath @Arguments 2>$null
        }
        $code = $LASTEXITCODE
    } finally {
        $ErrorActionPreference = $old
    }
    $lines = @($out)
    return [pscustomobject]@{ Code = $code; Lines = $lines; Text = ($lines -join "`n") }
}

# Invoke-ScriptCapture 调用另一个 PowerShell 脚本并捕获输出/退出码。
#
# 为什么单独一个函数：对 .ps1 用**数组** splat（& $script @array）只会按位置传参，
# '-Json' 这种字符串不会被当成参数名（会绑到第一个位置参数上，实测踩过）。这里用
# hashtable 命名 splat 正确绑定开关；同时沿用 Invoke-Native 的 Continue 切换，
# 避免 PS5.1 把脚本 stderr 变终止错误。
function Invoke-ScriptCapture {
    param(
        [Parameter(Mandatory = $true)][string]$ScriptPath,
        [hashtable]$Parameters = @{}
    )
    $old = $ErrorActionPreference
    try {
        $ErrorActionPreference = 'Continue'
        $out = & $ScriptPath @Parameters 2>$null
        $code = $LASTEXITCODE
    } finally {
        $ErrorActionPreference = $old
    }
    $lines = @($out)
    return [pscustomobject]@{ Code = $code; Lines = $lines; Text = ($lines -join "`n") }
}

# Invoke-Git 执行 git 并返回输出行；失败返回 $null（allowFail=true）或抛错。
function Invoke-Git {
    param(
        [Parameter(Mandatory = $true)][string[]]$Arguments,
        [switch]$AllowFail
    )
    try {
        $r = Invoke-Native -FilePath 'git' -Arguments $Arguments
        if ($null -ne $r.Code -and $r.Code -ne 0) {
            if ($AllowFail) { return $null }
            throw ("git " + ($Arguments -join ' ') + " 失败（exit $($r.Code)）：" + $r.Text)
        }
        return $r.Lines
    } catch {
        if ($AllowFail) { return $null }
        throw
    }
}

# Get-GoModulePath 从 go.mod 读 module 路径（ldflags 需要完整 import path）。
function Get-GoModulePath {
    $root = Get-RepoRoot
    $mod = Join-Path $root 'go.mod'
    if (-not (Test-Path -LiteralPath $mod)) {
        throw "找不到 go.mod：$mod"
    }
    $line = Get-Content -LiteralPath $mod -Encoding UTF8 | Where-Object { $_ -match '^\s*module\s+\S+' } | Select-Object -First 1
    if (-not $line) { throw 'go.mod 里没有 module 行' }
    if ($line -match '^\s*module\s+(\S+)') { return $Matches[1] }
    throw "无法解析 module 行：$line"
}

# Get-BuildinfoFile 返回 internal/buildinfo/buildinfo.go 路径（不存在则抛错）。
function Get-BuildinfoFile {
    $p = Join-Path (Join-Path (Get-RepoRoot) 'internal') 'buildinfo\buildinfo.go'
    if (-not (Test-Path -LiteralPath $p)) {
        throw "找不到版本单一来源 $p（internal/buildinfo 应随代码交付）"
    }
    return $p
}

# Get-RepoDevVersion 读 internal/buildinfo 里 DevVersion 常量（未发布构建的版本号）。
function Get-RepoDevVersion {
    $raw = Get-Content -LiteralPath (Get-BuildinfoFile) -Raw -Encoding UTF8
    $m = [regex]::Match($raw, 'const\s+DevVersion\s*=\s*"([^"]+)"')
    if ($m.Success) { return $m.Groups[1].Value }
    throw 'internal/buildinfo 里找不到 const DevVersion'
}

# Test-SemverString 校验语义化版本（允许前导 v），与 buildinfo.ValidateVersion 规则一致。
function Test-SemverString {
    param([Parameter(Mandatory = $true)][string]$Version)
    $v = $Version.Trim()
    if ($v.StartsWith('v') -or $v.StartsWith('V')) { $v = $v.Substring(1) }
    return ($v -match '^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$')
}

# Get-GitExactTag 返回恰好指向 HEAD 的 tag（去掉空白）；没有返回 $null。
function Get-GitExactTag {
    # 注意：PowerShell 函数返回单元素数组会退化成字符串，必须用 @() 重新包成数组再取 [0]，
    # 否则 "...".Substring 类的索引会拿到第一个字符（踩过：tag 只剩 "v"）。
    $out = @(Invoke-Git -Arguments @('describe', '--tags', '--exact-match', 'HEAD') -AllowFail)
    if ($out.Count -eq 0 -or $null -eq $out[0]) { return $null }
    $tag = ([string]$out[0]).Trim()
    if ($tag) { return $tag }
    return $null
}

# Get-RepoVersion 返回当前代码应使用的版本号（不带前导 v）：
#   - HEAD 上有合法语义化 tag（vX.Y.Z…）→ 用 tag（发布会用）；
#   - 否则 → internal/buildinfo 的 DevVersion（开发构建固定 0.0.1-dev）。
function Get-RepoVersion {
    $tag = Get-GitExactTag
    if ($tag) {
        $v = $tag
        if ($v.StartsWith('v') -or $v.StartsWith('V')) { $v = $v.Substring(1) }
        if (Test-SemverString -Version $v) { return $v }
    }
    return (Get-RepoDevVersion)
}

# Get-GitShortSha 返回 git 短 sha；不在 git 仓库/失败时返回 'unknown'。
function Get-GitShortSha {
    $out = @(Invoke-Git -Arguments @('rev-parse', '--short', 'HEAD') -AllowFail)
    if ($out.Count -eq 0 -or $null -eq $out[0]) { return 'unknown' }
    $sha = ([string]$out[0]).Trim()
    if ($sha) { return $sha }
    return 'unknown'
}

# Get-BuildTimeUtc 返回 RFC3339 UTC 构建时间（注入 buildinfo.BuildTime）。
function Get-BuildTimeUtc {
    return (Get-Date).ToUniversalTime().ToString("yyyy-MM-ddTHH:mm:ssZ")
}

# Get-GoLdflags 生成注入 internal/buildinfo 的 -ldflags 字符串。
#
# 参数缺省时从仓库现状推导（版本=tag/DevVersion，commit=HEAD 短 sha，构建时间=now）。
function Get-GoLdflags {
    param(
        [string]$Version = '',
        [string]$Commit = '',
        [string]$BuildTime = ''
    )
    if (-not $Version) { $Version = Get-RepoVersion }
    if (-not $Commit) { $Commit = Get-GitShortSha }
    if (-not $BuildTime) { $BuildTime = Get-BuildTimeUtc }
    $mod = Get-GoModulePath
    $pkg = $mod + '/internal/buildinfo'
    return ('-X {0}.Version={1} -X {0}.Commit={2} -X {0}.BuildTime={3}' -f $pkg, $Version, $Commit, $BuildTime)
}

# Get-ArtifactSha256 返回文件 SHA-256（小写十六进制）。
function Get-ArtifactSha256 {
    param([Parameter(Mandatory = $true)][string]$Path)
    if (-not (Test-Path -LiteralPath $Path -PathType Leaf)) {
        throw "文件不存在，无法计算哈希：$Path"
    }
    return (Get-FileHash -LiteralPath $Path -Algorithm SHA256).Hash.ToLowerInvariant()
}

# Write-TextFileUtf8 以 UTF-8（无 BOM）写文件，自动建父目录。
#
# 为什么不用 Set-Content：PS 5.1 的 Set-Content/Out-File 默认编码是 ANSI(GBK)，
# 写 Markdown/JSON 会乱码且不报错（AGENTS §6）。显式指定编码。
function Write-TextFileUtf8 {
    param(
        [Parameter(Mandatory = $true)][string]$Path,
        [Parameter(Mandatory = $true)][AllowEmptyString()][string]$Content
    )
    $dir = Split-Path -Parent $Path
    if ($dir -and -not (Test-Path -LiteralPath $dir)) {
        New-Item -ItemType Directory -Force -Path $dir | Out-Null
    }
    [IO.File]::WriteAllText($Path, $Content, (New-Object System.Text.UTF8Encoding($false)))
}

# Get-ChangelogTopVersion 返回 CHANGELOG.md 最上面一条版本条目的版本串（Unreleased 也返回）。
function Get-ChangelogTopVersion {
    $p = Join-Path (Get-RepoRoot) 'CHANGELOG.md'
    if (-not (Test-Path -LiteralPath $p)) { return $null }
    $raw = Get-Content -LiteralPath $p -Raw -Encoding UTF8
    $m = [regex]::Match($raw, '(?m)^##\s+\[?([^\]\s]+)\]?')
    if ($m.Success) { return $m.Groups[1].Value }
    return $null
}

# Get-WailsProductVersion 返回 cmd/desktop/wails.json 里的 productVersion（Windows 文件版本资源）。
function Get-WailsProductVersion {
    $p = Join-Path (Join-Path (Join-Path (Get-RepoRoot) 'cmd') 'desktop') 'wails.json'
    if (-not (Test-Path -LiteralPath $p)) { return $null }
    $cfg = Get-Content -LiteralPath $p -Raw -Encoding UTF8 | ConvertFrom-Json
    if ($cfg -and $cfg.info -and $cfg.info.productVersion) { return [string]$cfg.info.productVersion }
    return $null
}

# Get-RepoArtifacts 返回 dist 下的发布产物（zip，按修改时间新→旧）。
function Get-RepoArtifacts {
    $dist = Join-Path (Get-RepoRoot) 'dist'
    if (-not (Test-Path -LiteralPath $dist)) { return @() }
    return @(Get-ChildItem -LiteralPath $dist -Filter '*.zip' -File -ErrorAction SilentlyContinue |
        Sort-Object LastWriteTimeUtc -Descending)
}

# Get-VersionCore 返回去掉预发布/构建元数据的 X.Y.Z（用于和 wails.json 的 productVersion 对齐）。
function Get-VersionCore {
    param([Parameter(Mandatory = $true)][string]$Version)
    $v = $Version.Trim()
    if ($v.StartsWith('v') -or $v.StartsWith('V')) { $v = $v.Substring(1) }
    $i = $v.IndexOf('+')
    if ($i -ge 0) { $v = $v.Substring(0, $i) }
    $i = $v.IndexOf('-')
    if ($i -ge 0) { $v = $v.Substring(0, $i) }
    return $v
}
