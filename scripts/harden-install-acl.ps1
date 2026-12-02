# harden-install-acl.ps1 —— T22 身份层：收紧桌面端安装目录 ACL 并**显式校验**。
#
# 谁调：scripts\deploy-elevated.ps1（替换桌面端 exe 后）、scripts\setup-deploy-task.ps1（迁移后）。
# 顺序约定（fail-safe）：本脚本成功（exit 0）之后，调用方才允许写 desktop-exe.json pin。
#
# 做什么（必须提权运行）：
#   1. 拒绝 reparse point（junction/symlink）路径链：防止 ACL 收紧到被重定向的目录；
#   2. takeown /F <dir> /R /A（owner=Administrators）；
#   3. icacls <dir> /inheritance:r /grant:r "SYSTEM:(OI)(CI)F" "Administrators:(OI)(CI)F"
#      "Users:(OI)(CI)RX"（Users 只能读/执行）；
#   4. 显式校验：owner 受信、DACL 断继承、没有非受信主体的写权限（见 install-acl-lib.ps1）。
#
# 参数：
#   -Path <string>  必填，桌面端安装目录（含 exe）
#   -DryRun         只打印当前 ACL 判定与将要执行的命令，不修改
#   -VerifyOnly     只读验收：检查目标目录是否已「收紧 + 祖先链受信」。**仅用于收紧后的验收/
# 演练**（同时要求目标目录 DACL 已断继承），不是通用祖先链检查器；
# 未收紧的用户目录（LOCALAPPDATA 等）必然 exit 12，属预期。
#
# 输出：成功最后一行 "ACL-OK <dir>"。
# 退出码：0 成功 / 2 参数错误 / 10 takeown 失败 / 11 icacls 失败 / 12 校验失败 / 13 路径被重定向
# 已知坑：
#   · 必须提权（takeown/icacls 改系统 ACL）；普通权限运行会以非 0 退出而不是假装成功。
#   · -VerifyOnly 只用于「收紧之后」的验收：它额外要求目标目录已断继承，对普通用户目录
#     会直接 exit 12（预期），不是通用的祖先链检查器。
#   · 收紧后桌面端仍可运行、用户可读；但**以后升级必须走提权部署**（用户不能再替换 exe）。
#   · 本脚本只处理**安装目录**；pin 文件在 %PROGRAMDATA%\arbiter，由 write-desktop-pin.ps1 单独收紧。

[CmdletBinding()]
param(
  [Parameter(Mandatory = $true)][string]$Path,
  [switch]$DryRun,
  [switch]$VerifyOnly
)
$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'install-acl-lib.ps1')

function Fail([int]$code, [string]$msg) { [Console]::Error.WriteLine($msg); exit $code }

# 1) 路径解析 + reparse point 拒绝（防 junction 重定向）
if (-not (Test-Path -LiteralPath $Path -PathType Container)) { Fail 2 ("安装目录不存在：$Path") }
$dir = (Resolve-Path -LiteralPath $Path).Path
$reparse = Get-ReparsePointsInPath $dir
if ($reparse.Count -gt 0) { Fail 13 ('路径链含 reparse point（junction/symlink），拒绝收紧：' + ($reparse -join '; ')) }

$before = Get-PathAclReport -Path $dir -RequireNoInheritance $true
if ($VerifyOnly) {
  # 只读校验（部署前演练/验收用）：当前路径的 ACL 与祖先链是否已满足受信要求。
  $chainCheck = Get-PathChainReport -Path $dir
  if ((-not $before.ok) -or (-not $chainCheck.ok)) {
    Write-Output ('VERIFY-FAIL dir=' + $dir)
    foreach ($r in @($before.reasons) + @($chainCheck.reasons)) { Write-Output ('  ' + $r) }
    exit 12
  }
  Write-Output ('VERIFY-OK dir=' + $dir)
  exit 0
}
if ($DryRun) {
  Write-Output ('DRYRUN dir=' + $dir)
  Write-Output ('DRYRUN current-ok=' + [string]$before.ok + ' reasons=' + (($before.reasons) -join ' | '))
  Write-Output 'DRYRUN takeown /F <dir> /R /A'
  Write-Output 'DRYRUN icacls <dir> /inheritance:r /grant:r *S-1-5-18:(OI)(CI)F *S-1-5-32-544:(OI)(CI)F *S-1-5-32-545:(OI)(CI)RX'
  Write-Output 'DRYRUN verify: owner trusted + DACL protected + no non-trusted write ACE'
  exit 0
}

# 2) takeown（检查退出码）
$takeownOut = & takeown /F $dir /R /A 2>&1
$takeownCode = $LASTEXITCODE
if ($takeownCode -ne 0) {
  Fail 10 ('takeown 失败（exit=' + $takeownCode + '）：' + (($takeownOut | Select-Object -Last 3) -join ' '))
}

# 3) icacls（检查退出码）
$icaclsOut = & icacls $dir /inheritance:r /grant:r '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F' '*S-1-5-32-545:(OI)(CI)RX' 2>&1
$icaclsCode = $LASTEXITCODE
if ($icaclsCode -ne 0) {
  Fail 11 ('icacls 失败（exit=' + $icaclsCode + '）：' + (($icaclsOut | Select-Object -Last 3) -join ' '))
}

# 4) 显式校验（owner 受信 / 断继承 / 无非受信写 ACE）
$after = Get-PathAclReport -Path $dir -RequireNoInheritance $true
if (-not $after.ok) {
  Fail 12 ('ACL 收紧后校验失败：' + ($after.reasons -join ' | '))
}
# 5) 第七轮（P1-A/P1-B）：整条祖先链必须不可被非管理员改写（LOCALAPPDATA 等会被拒绝）。
#    注意：本步骤要求调用方提供的安装目录位于受保护祖先链下（生产 = Program Files）。
$chain = Get-PathChainReport -Path $dir
if (-not $chain.ok) {
  Fail 12 ('安装目录祖先链不可信（需迁移到 Program Files 等受保护位置）：' + ($chain.reasons -join ' | '))
}
Write-Output ('ACL-OK ' + $dir)
exit 0
