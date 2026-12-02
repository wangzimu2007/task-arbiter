<#
  check-hardcodes.ps1 —— 防回归：扫描仓库里写死的本机绝对路径

  为什么需要：
    AGENTS §3 规定代码/脚本禁止写死本机绝对路径（盘符路径、用户名、机器名）。
    写死会让项目换机器/换目录就崩，也会把个人用户名带进发布物。
    本脚本是门禁：scripts\\package.ps1 打包前会自动调用（-SkipHardcodeCheck 可跳过）。

  检查范围：
    仓库内 .go / .ps1 / .psm1 / .psd1 / .py / .nsi / .nsh / .json
    排除目录：.git、dist、node_modules、frontend\\wailsjs、cmd\\desktop\\build\\bin
    排除文件：*.test.js
    默认跳过 *_test.go（Go 测试夹具允许绝对路径，见 docs/HARDCODES.md；-IncludeTests 强制扫）

  检测规则：
    R1 盘符绝对路径：  [A-Za-z]:\\（排除 HKLM:\\、HKCU:\\ 这类注册表盘符）
    R2 用户名：        [盘符]:\\Users\\<名字>  或  /Users/<名字>
    R3 机器名：        LAPTOP-<字母数字>（至少 4 位）

  白名单（任一命中即跳过整行）：
    1) 同一行出现 HARDCODE-OK（任意注释形式）
    2) scripts\\hardcodes-allowlist.txt 里每行一个正则（# 开头与空行忽略）

  用法：
      .\\scripts\\check-hardcodes.ps1                  # 逐条列出命中
      .\\scripts\\check-hardcodes.ps1 -Quiet           # 只给汇总
      .\\scripts\\check-hardcodes.ps1 -IncludeTests    # 连 Go 测试夹具一起扫
      .\\scripts\\check-hardcodes.ps1 -Root <目录>     # 扫指定目录（默认仓库根）

  参数：
      -Root <路径>     要扫描的根目录（默认本脚本的上一级 = 仓库根）
      -Quiet           只输出汇总，不逐条列命中
      -IncludeTests    把 *_test.go 也纳入（默认当测试夹具豁免）

  退出码：
      0 没有未白名单命中
      1 有未白名单命中（或扫描根目录不存在）
#>
param(
    [string]$Root = '',
    [switch]$Quiet,
    [switch]$IncludeTests
)

$ErrorActionPreference = 'Stop'

if (-not $Root) { $Root = Split-Path -Parent $PSScriptRoot }
if (-not (Test-Path -LiteralPath $Root)) {
    Write-Host ("找不到扫描目录：{0}" -f $Root) -ForegroundColor Red
    exit 1
}
$Root = (Resolve-Path -LiteralPath $Root).Path

# ---- 扫描范围 ----
$extensions = @('.go', '.ps1', '.psm1', '.psd1', '.py', '.nsi', '.nsh', '.json')
$excludeFragments = @('/.git/', '/dist/', '/deploy-artifacts/', '/node_modules/', '/frontend/wailsjs/', '/cmd/desktop/build/bin/')

function Test-Excluded([string]$rel) {
    $norm = '/' + ($rel -replace '\\', '/') + '/'
    foreach ($frag in $excludeFragments) {
        if ($norm.Contains($frag)) { return $true }
    }
    # 部署/测试运行产物（每次重写，且已在 .gitignore）：不是源码里的写死路径
  if ($rel -match 'scripts[\\/](deploy-result|deploy-request)\.json$') { return $true }
  if ($rel -like '*.test.js') { return $true }
    if (-not $IncludeTests -and $rel -like '*_test.go') { return $true }
    return $false
}

# ---- 检测规则 ----
$rules = @(
    @{ Name = 'R1 盘符路径'; Regex = [regex]::new('(?<![A-Za-z0-9])[A-Za-z]:\\', 'IgnoreCase') },
    @{ Name = 'R2 用户名';   Regex = [regex]::new('(?:[A-Za-z]:\\Users\\|/Users/)[A-Za-z0-9._-]+', 'IgnoreCase') },
    @{ Name = 'R3 机器名';   Regex = [regex]::new('LAPTOP-[A-Za-z0-9]{4,}', 'IgnoreCase') }
)

# ---- 白名单：allowlist 文件（每行一个正则，# 开头与空行忽略）----
$allowFile = Join-Path $PSScriptRoot 'hardcodes-allowlist.txt'
$allowRules = @()
if (Test-Path -LiteralPath $allowFile) {
    foreach ($rawLine in [IO.File]::ReadAllLines($allowFile, [Text.Encoding]::UTF8)) {
        $t = $rawLine.Trim()
        if (-not $t -or $t.StartsWith('#')) { continue }
        try {
            $allowRules += [regex]::new($t, 'IgnoreCase')
        } catch {
            Write-Host ("警告：白名单正则无效，已忽略：{0}" -f $t) -ForegroundColor Yellow
        }
    }
}

# ---- 遍历文件 ----
$files = @(Get-ChildItem -LiteralPath $Root -Recurse -File -Force -ErrorAction SilentlyContinue |
    Where-Object { $extensions -contains $_.Extension.ToLower() } |
    Where-Object { -not (Test-Excluded $_.FullName.Substring($Root.Length).TrimStart('\')) })

$hits = 0        # 未白名单命中（行数）
$skipped = 0     # 白名单跳过（行数）
$scanned = 0     # 实际读过的文件数

foreach ($f in $files) {
    $rel = $f.FullName.Substring($Root.Length).TrimStart('\')
    $lines = $null
    try {
        $lines = [IO.File]::ReadAllLines($f.FullName, [Text.Encoding]::UTF8)
    } catch {
        Write-Host ("警告：读取失败，已跳过：{0}（{1}）" -f $rel, $_.Exception.Message) -ForegroundColor Yellow
        continue
    }
    $scanned++

    for ($i = 0; $i -lt $lines.Count; $i++) {
        $line = $lines[$i]
        $matched = New-Object System.Collections.Generic.List[string]
        $ruleNames = New-Object System.Collections.Generic.List[string]
        foreach ($rule in $rules) {
            $ms = $rule.Regex.Matches($line)
            if ($ms.Count -eq 0) { continue }
            $ruleNames.Add($rule.Name) | Out-Null
            foreach ($m in $ms) {
                if (-not $matched.Contains($m.Value)) { $matched.Add($m.Value) | Out-Null }
            }
        }
        if ($matched.Count -eq 0) { continue }

        # 白名单 1：同一行 HARDCODE-OK
        if ($line -match 'HARDCODE-OK') { $skipped++; continue }
        # 白名单 2：allowlist 正则命中整行
        $allowed = $false
        foreach ($ar in $allowRules) {
            if ($ar.IsMatch($line)) { $allowed = $true; break }
        }
        if ($allowed) { $skipped++; continue }

        $hits++
        if (-not $Quiet) {
            $where = '{0}:{1}' -f $rel, ($i + 1)
            Write-Host ("{0}  [{1}] {2}" -f $where, ($ruleNames -join '/'), ($matched -join ' | ')) -ForegroundColor Yellow
        }
    }
}

# ---- 汇总 ----
if ($hits -eq 0) {
    Write-Host ("OK 扫描 {0} 个文件，未发现未白名单的写死路径（白名单跳过 {1} 处）" -f $scanned, $skipped) -ForegroundColor Green
    exit 0
}
Write-Host ("共 {0} 处未白名单命中（另有 {1} 处白名单跳过）；修掉，或在同一行加 HARDCODE-OK / 进 hardcodes-allowlist.txt" -f $hits, $skipped) -ForegroundColor Red
exit 1
