<#
  git-credential-arbiter.ps1 —— 本机 Git 凭据 helper（Windows DPAPI）。
  为什么需要：GCM 会优先使用 GitHub CLI 的旧 token，导致新 token 不生效。
  读取当前用户 DPAPI 保护的 token（%LOCALAPPDATA%\arbiter\git-token.dpapi），不依赖 GCM/gh。
  参数：get / store / erase（git 凭据协议）。
  注意：token 只存在本机 DPAPI 文件中，不打印、不落日志；不要提交任何 token。
#>
param([string]$Action = 'get')
$ErrorActionPreference = 'SilentlyContinue'
try { Add-Type -AssemblyName System.Security -ErrorAction SilentlyContinue } catch { }
$tokFile = Join-Path $env:LOCALAPPDATA 'arbiter\git-token.dpapi'
if ($Action -eq 'get') {
  if (-not (Test-Path $tokFile)) { exit 1 }
  $enc = [IO.File]::ReadAllBytes($tokFile)
  $bytes = [Security.Cryptography.ProtectedData]::Unprotect($enc, $null, [Security.Cryptography.DataProtectionScope]::CurrentUser)
  $token = [Text.Encoding]::UTF8.GetString($bytes)
  if (-not $token) { exit 1 }
  [Console]::Out.WriteLine('username=wangzimu2007')
  [Console]::Out.WriteLine('password=' + $token)
  exit 0
} elseif ($Action -eq 'erase') {
  Remove-Item $tokFile -Force -ErrorAction SilentlyContinue
  exit 0
}
exit 0