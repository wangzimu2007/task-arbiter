<#
  setup-git-credentials.ps1 —— 一键配置「本机全局可用」的 GitHub Git 凭据（DPAPI 保护，所有仓库/会话复用）。
  用途：token 轮换、新机器初始化、或其它对话/会话需要 Git 推送时统一入口。
  用法：
    # 1) 先把 token 复制到剪贴板（GitHub → Settings → Developer settings → Tokens）
    powershell -NoProfile -ExecutionPolicy Bypass -File scripts\setup-git-credentials.ps1
    # 2) 可选参数
    -Username <名>        默认 wangzimu2007
    -KeepClipboard        验证成功后也不清空剪贴板（默认清空）
    -SkipApiCheck         跳过 GitHub API scope 校验（离线时用，不推荐）
    -ConfigureGh          同步 gh CLI（需要 token 带 read:org；失败只告警）
  依赖：Windows PowerShell 5.1、Git；网络访问 api.github.com（校验 scope 用）。
  输出：只打印掩码信息（长度/前缀/scope），不打印 token；成功写 DPAPI 文件并配置全局 git helper。
  退出码：0 成功；1 参数/校验失败；2 环境不满足。
  安全：token 存 %LOCALAPPDATA%\arbiter\git-token.dpapi（当前用户 DPAPI）；同用户进程可解密，属本机信任边界；不要提交该文件。
#>
param(
  [string]$Username = 'wangzimu2007',
  [switch]$KeepClipboard,
  [switch]$SkipApiCheck,
  [switch]$ConfigureGh
)
$ErrorActionPreference = 'Stop'
try { Add-Type -AssemblyName System.Security -ErrorAction Stop } catch { }
try { Add-Type -AssemblyName System.Windows.Forms -ErrorAction Stop } catch { }

Write-Host '==> 读取剪贴板 token'
$token = (Get-Clipboard -Raw -ErrorAction SilentlyContinue)
if ($null -eq $token) { $token = [System.Windows.Forms.Clipboard]::GetText() }
$token = ($token -as [string]).Trim()
if (-not $token) { Write-Host '剪贴板为空：请先复制 GitHub token'; exit 1 }
$isTok = $token -match '^(ghp_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{30,})$'
if (-not $isTok) { Write-Host '剪贴板内容不是 GitHub token 格式（ghp_/github_pat_），已中止；未清空剪贴板'; exit 1 }
Write-Host ("   长度={0} 前缀={1}…" -f $token.Length, $token.Substring(0, [Math]::Min(7, $token.Length)))

if (-not $SkipApiCheck) {
  Write-Host '==> 校验 token 与 scope'
  try {
    $r = Invoke-WebRequest 'https://api.github.com/' -Headers @{ Authorization = "token $token"; 'User-Agent' = 'arbiter-setup' } -UseBasicParsing -TimeoutSec 20
    $scopes = [string]$r.Headers['x-oauth-scopes']
    Write-Host ("   HTTP={0} scopes={1}" -f $r.StatusCode, $scopes)
    if ($scopes -notmatch '(^|,\s*)repo(,|$)') { Write-Host '   警告：scope 不含 repo，可能无法推送代码' }
    if ($scopes -notmatch 'workflow') { Write-Host '   警告：scope 不含 workflow，无法推送 .github/workflows/ 变更' }
  } catch {
    Write-Host ("   API 校验失败：{0}；可加 -SkipApiCheck 跳过" -f $_.Exception.Message)
    exit 1
  }
}

Write-Host '==> 写入 DPAPI 凭据'
$dir = Join-Path $env:LOCALAPPDATA 'arbiter'
New-Item -ItemType Directory -Force $dir | Out-Null
$tokFile = Join-Path $dir 'git-token.dpapi'
$json = (@{ username = $Username; token = $token } | ConvertTo-Json -Compress)
$enc = [Security.Cryptography.ProtectedData]::Protect([Text.Encoding]::UTF8.GetBytes($json), $null, [Security.Cryptography.DataProtectionScope]::CurrentUser)
[IO.File]::WriteAllBytes($tokFile, $enc)
& icacls $tokFile /inheritance:r /grant:r "$($env:USERNAME):(R,W)" 2>&1 | Out-Null
Write-Host ("   {0}（{1} B，当前用户 DPAPI）" -f $tokFile, $enc.Length)

Write-Host '==> 安装 helper 脚本'
$helper = @'
<#
  git-credential-arbiter.ps1 —— 用户级 Git 凭据 helper（Windows DPAPI，适用于所有仓库/会话）。
  数据：%LOCALAPPDATA%\arbiter\git-token.dpapi（JSON {username,token}，当前用户 DPAPI 保护）。
  由 scripts\setup-git-credentials.ps1 安装/轮换；不要手工编辑 token 文件。
#>
param([string]$Action = 'get')
$ErrorActionPreference = 'SilentlyContinue'
try { Add-Type -AssemblyName System.Security -ErrorAction SilentlyContinue } catch { }
$tokFile = Join-Path $env:LOCALAPPDATA 'arbiter\git-token.dpapi'
if ($Action -eq 'get') {
  if (-not (Test-Path $tokFile)) { exit 1 }
  try {
    $enc = [IO.File]::ReadAllBytes($tokFile)
    $plain = [Text.Encoding]::UTF8.GetString([Security.Cryptography.ProtectedData]::Unprotect($enc, $null, [Security.Cryptography.DataProtectionScope]::CurrentUser))
  } catch { exit 1 }
  if (-not $plain) { exit 1 }
  $username = 'wangzimu2007'; $token = $plain.Trim()
  if ($token.StartsWith('{')) {
    try { $o = $token | ConvertFrom-Json; $username = $o.username; $token = $o.token } catch { exit 1 }
  }
  if (-not $token) { exit 1 }
  [Console]::Out.WriteLine('username=' + $username)
  [Console]::Out.WriteLine('password=' + $token)
  exit 0
} elseif ($Action -eq 'erase') {
  Remove-Item $tokFile -Force -ErrorAction SilentlyContinue
  exit 0
}
exit 0
'@
$helperPath = Join-Path $dir 'git-credential-arbiter.ps1'
[IO.File]::WriteAllText($helperPath, $helper, (New-Object Text.UTF8Encoding($true)))
Write-Host "   $helperPath"

Write-Host '==> 配置全局 Git（github.com 专用 helper）'
$helperCmd = '!powershell -NoProfile -ExecutionPolicy Bypass -File "$LOCALAPPDATA/arbiter/git-credential-arbiter.ps1"'
& git config --global --unset-all 'credential.https://github.com.helper' 2>$null
& git config --global --add 'credential.https://github.com.helper' $helperCmd
& git config --global credential.ghAuth false
Write-Host '   已设置 credential.https://github.com.helper + credential.ghAuth=false'

Write-Host '==> 验证（独立临时目录，模拟其它会话）'
$probe = Join-Path $env:TEMP ('gitcred-' + [guid]::NewGuid().ToString('N').Substring(0, 6))
New-Item -ItemType Directory -Force $probe | Out-Null
Push-Location $probe
try {
  $fill = "protocol=https`nhost=github.com`n`n" | git credential fill 2>&1
  $pw = ($fill | Where-Object { $_ -match '^password=' } | ForEach-Object { ($_ -split '=', 2)[1] })
  $un = ($fill | Where-Object { $_ -match '^username=' } | ForEach-Object { ($_ -split '=', 2)[1] })
  if ($pw -eq $token) { Write-Host ("   OK：username={0} token 长度={1}" -f $un, $pw.Length) }
  else { Write-Host '   FAIL：取到的凭据与写入的不一致'; exit 1 }
} finally { Pop-Location; Remove-Item $probe -Recurse -Force -ErrorAction SilentlyContinue }

if ($ConfigureGh) {
  Write-Host '==> 同步 gh CLI（需要 read:org）'
  $gh = Get-Command gh -ErrorAction SilentlyContinue
  if ($gh) {
    $token | & gh auth login --with-token -h github.com 2>&1 | ForEach-Object { Write-Host "   $_" }
    if ($LASTEXITCODE -ne 0) { Write-Host '   警告：gh 同步失败（token 缺 read:org 常见）；Git 不受影响' }
  } else { Write-Host '   gh 未安装，跳过' }
}

if (-not $KeepClipboard) {
  [System.Windows.Forms.Clipboard]::Clear()
  Write-Host '==> 已清空剪贴板'
}
Write-Host '==> 完成：本机所有仓库/会话的 GitHub 推送都会走该 DPAPI 凭据。'
exit 0
