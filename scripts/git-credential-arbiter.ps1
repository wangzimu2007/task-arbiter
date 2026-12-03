<#
  git-credential-arbiter.ps1 —— 用户级 Git 凭据 helper（Windows DPAPI，适用于所有仓库/会话）。
  数据：%LOCALAPPDATA%\arbiter\git-token.dpapi（当前用户 DPAPI 保护；JSON {username,token}）。
  为什么：GCM 会优先用 GitHub CLI 的旧 token / 交互失败，导致新 token 不生效。
  配置：git config --global credential.https://github.com.helper "!powershell -NoProfile -ExecutionPolicy Bypass -File \"$LOCALAPPDATA/arbiter/git-credential-arbiter.ps1\""
  协议：get / store / erase；store 由安装脚本负责，这里只实现 get/erase。
  注意：token 不打印、不落日志；如需轮换运行 scripts\setup-git-credentials.ps1。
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
