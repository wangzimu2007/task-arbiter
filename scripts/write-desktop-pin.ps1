<#
  write-desktop-pin.ps1 —— 写 T22 身份层的桌面端身份 pin。
  谁调：scripts\deploy-elevated.ps1（替换桌面端 exe 后）、scripts\setup-deploy-task.ps1（迁移完成后）。
  参数：-ExePath <桌面端 exe 绝对路径>；-ProgramDataDir / -LocalAppDataDir 可覆盖（演练/测试用）。
  做什么：先验证安装目录/exe ACL 已收紧（不可被非管理员改写，否则**拒绝写 pin**）→ 算 exe 的 SHA-256
          → 原子写 {path,sha256,updatedAt} → 收紧 pin 文件 ACL（SYSTEM/Admins F + Users R）。`n          优先写 %PROGRAMDATA%\arbiter\desktop-exe.json（服务以 LocalSystem 跑时读这里）；
          写不进去回落 %LOCALAPPDATA%\arbiter\desktop-exe.json（普通用户跑 serve 的场景）。
  输出：最后一行 "PIN <路径> sha256=<前12位>…"；退出码 0 成功 / 1 失败。
  依赖：Windows PowerShell 5.1、icacls。
  坑：icacls 用 *S-1-5-* SID 而不是本地化组名；pin 是 JSON（路径+哈希，不是机密），
      Users 只读、Admins 可写；服务按 mtime 重载，替换 exe 后必须重新跑本脚本。
#>
[CmdletBinding()]
param(
  [Parameter(Mandatory = $true)][string]$ExePath,
  [string]$ProgramDataDir = $env:PROGRAMDATA,
  [string]$LocalAppDataDir = $env:LOCALAPPDATA
)
$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'install-acl-lib.ps1')
function Fail([string]$msg) { Write-Error $msg; exit 1 }
try {
  if (-not (Test-Path -LiteralPath $ExePath -PathType Leaf)) { Fail "桌面端 exe 不存在：$ExePath" }
  $exe = (Resolve-Path -LiteralPath $ExePath).Path
  # 第五/七轮复审（P1-2 / P1-A）：fail-safe —— pin 目标（含**所有祖先目录**）必须不可被
  # 非管理员改写，否则拒绝写 pin。LOCALAPPDATA 等用户可写安装位置会被直接拒绝：
  # 生产安装位置必须是 Program Files（祖先链全部 SYSTEM/Administrators/TrustedInstaller 所有）。
  $installDir = Split-Path -Parent $exe
  $chain = Get-PathChainReport -Path $exe
  if (-not $chain.ok) {
    Fail ('安装路径的祖先链可被非管理员改写，拒绝写 pin（请把桌面端安装到 Program Files）：' + ($chain.reasons -join ' | '))
  }
  $hash = (Get-FileHash -LiteralPath $exe -Algorithm SHA256).Hash.ToLowerInvariant()
  $payload = [ordered]@{
    path      = $exe
    sha256    = $hash
    updatedAt = (Get-Date).ToUniversalTime().ToString('yyyy-MM-ddTHH:mm:ssZ')
  } | ConvertTo-Json -Compress
  $dirs = @()
  if ($ProgramDataDir) { $dirs += (Join-Path $ProgramDataDir 'arbiter') }
  if ($LocalAppDataDir) { $dirs += (Join-Path $LocalAppDataDir 'arbiter') }
  if ($dirs.Count -eq 0) { Fail 'PROGRAMDATA / LOCALAPPDATA 都为空，无法确定 pin 落点' }
  $written = $null
  foreach ($dir in $dirs) {
    try {
      New-Item -ItemType Directory -Force -Path $dir | Out-Null
      $target = Join-Path $dir 'desktop-exe.json'
      $tmp = Join-Path $dir ('.desktop-exe.json.tmp-' + [guid]::NewGuid().ToString('N'))
      [IO.File]::WriteAllText($tmp, $payload, (New-Object Text.UTF8Encoding($false)))
      Move-Item -LiteralPath $tmp -Destination $target -Force
      $written = $target
      break
    } catch { continue }
  }
  if (-not $written) { Fail '写 desktop-exe.json 失败（ProgramData / LOCALAPPDATA 都不可写）' }
  # ACL：SYSTEM / Administrators 完全控制、Users 只读（与 capability 文件同口径；用 SID 防止本地化组名）。
  & icacls $written /inheritance:r /grant:r '*S-1-5-18:(F)' '*S-1-5-32-544:(F)' '*S-1-5-32-545:(R)' | Out-Null
  Write-Output ("PIN {0} sha256={1}…" -f $written, $hash.Substring(0, 12))
  exit 0
} catch {
  Write-Error ("写桌面端 pin 失败：{0}" -f $_.Exception.Message)
  exit 1
}
