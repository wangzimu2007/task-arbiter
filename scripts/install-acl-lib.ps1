# install-acl-lib.ps1 —— T22 身份层部署用的 ACL 判定库（被 dot-source，不单独执行）
#
# 用途：
#   harden-install-acl.ps1 在收紧后做「显式校验」；write-desktop-pin.ps1 在写 pin 前
#   确认安装目录/exe 不能被非管理员身份改写（fail-safe：ACL 没收紧就不写 pin）。
#
# 判定口径（与 Go 端 internal/apibase/desktop_acl_windows.go 保持一致）：
#   1. owner 必须是 SYSTEM / Administrators / TrustedInstaller
#      （Windows 上 owner 隐式拥有 WRITE_DAC，owner 是普通用户就等于可写）；
#   2. DACL 里任何 Allow + 写权限的 ACE，其主体不得是上述受信主体之外的身份；
#   3. 目录要求 DACL 已断继承（AreAccessRulesProtected = true）。
#
# 依赖：Windows PowerShell 5.1；Get-Acl。
# 注意：本库只读判定，不修改 ACL。

$script:TrustedAclOwnerSids = @(
  'S-1-5-18',        # NT AUTHORITY\SYSTEM
  'S-1-5-32-544',    # BUILTIN\Administrators
  # TrustedInstaller（Windows 资源保护服务）
  'S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464'
)

# CREATOR OWNER / OWNER RIGHTS：其权限作用于「对象的创建者/所有者」，而 owner 已单独校验；
# 在目录上它们只影响新建子对象（Users 若有创建权限会被上面的写 ACE 单独抓出）。
$script:ConditionalTrusteeSids = @('S-1-3-0', 'S-1-3-4')

# ConvertTo-SidString —— 把 NTAccount 名（可能本地化）翻译成 SID；失败返回空串。
function ConvertTo-SidString {
  param($Identity)
  try {
    return (New-Object System.Security.Principal.NTAccount([string]$Identity)).Translate(
      [System.Security.Principal.SecurityIdentifier]).Value
  } catch { return '' }
}

# Get-PathAclReport —— 返回 {ok, reasons[], ownerSid, protected}。
#
# RequireNoInheritance：目录是否要求 DACL 已断继承（安装目录为 true，普通文件为 false）。
function Get-PathAclReport {
  param([string]$Path, [bool]$RequireNoInheritance = $false)
  $report = [pscustomobject]@{ ok = $false; reasons = @(); ownerSid = ''; protected = $false }
  try { $acl = Get-Acl -LiteralPath $Path -ErrorAction Stop }
  catch {
    $report.reasons = @('ACL 读取失败：' + $_.Exception.Message)
    return $report
  }
  $report.ownerSid = ConvertTo-SidString $acl.Owner
  $report.protected = [bool]$acl.AreAccessRulesProtected
  if ($script:TrustedAclOwnerSids -notcontains $report.ownerSid) {
    $report.reasons += ('owner 不是 SYSTEM/Administrators/TrustedInstaller：' + [string]$acl.Owner)
  }
  if ($RequireNoInheritance -and -not $report.protected) {
    $report.reasons += '目录 DACL 仍允许继承（未断继承）'
  }
  # 写权限位（FileSystemRights 数值）——只列**写性质**的位，不能把 FullControl/Modify
  # 这种「含读权限的聚合值」整体当掩码（否则 ReadAndExecute & FullControl != 0 会误报）：
  #   WriteData/CreateFiles 0x2、AppendData/CreateDirectories 0x4、WriteExtendedAttributes 0x10、
  #   DeleteSubdirectoriesAndFiles 0x40、WriteAttributes 0x100、Delete 0x10000、
  #   ChangePermissions 0x40000、TakeOwnership 0x80000。（Synchronize 0x100000 不是写权限，勿列入）
  # FullControl(0x1F01FF)/Modify(0x1301BF)/Write(0x116) 含上述写位，会被 -band 覆盖；
  # GenericWrite(0x40000000)/GenericAll(0x10000000) 另外显式判断。
  $writeFlags = 0x2 -bor 0x4 -bor 0x10 -bor 0x40 -bor 0x100 -bor
    0x10000 -bor 0x40000 -bor 0x80000
  foreach ($rule in $acl.Access) {
    if ($rule.AccessControlType -ne [System.Security.AccessControl.AccessControlType]::Allow) { continue }
    $rights = [int]$rule.FileSystemRights
    $hasWrite = (($rights -band $writeFlags) -ne 0) -or (($rights -band 0x50000000) -ne 0)
    if (-not $hasWrite) { continue }   # 只读 ACE 不关心主体（含无法翻译名称的内置能力 SID）
    $sid = ConvertTo-SidString $rule.IdentityReference.Value
    if (-not $sid) {
      # 有写权限但主体翻译不出来 → 保守视为非受信（fail-closed）。
      $report.reasons += ('写权限 ACE 的主体无法解析：' + [string]$rule.IdentityReference.Value)
      continue
    }
    if ($script:TrustedAclOwnerSids -contains $sid) { continue }
    if ($script:ConditionalTrusteeSids -contains $sid) { continue }
    $report.reasons += ('非受信主体有写权限：' + [string]$rule.IdentityReference.Value +
      ' (' + [string]$rule.FileSystemRights + ')')
  }
  $report.ok = ($report.reasons.Count -eq 0)
  return $report
}

# Get-ReparsePointsInPath —— 返回路径链（含自身）里所有 reparse point（junction/symlink）目录。
#
# 用于部署前拒绝「安装目录被 junction 重定向」的路径；返回空数组 = 路径链干净。
function Get-ReparsePointsInPath {
  param([string]$Path)
  $bad = @()
  try { $full = [IO.Path]::GetFullPath($Path) } catch { return @($Path) }
  $di = New-Object IO.DirectoryInfo($full)
  while ($null -ne $di) {
    if (($di.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0) { $bad += $di.FullName }
    $di = $di.Parent
  }
  return $bad
}

# ---------------------------------------------------------------------------
# 第七轮（复审 P1-A/P1-B）：**整条祖先链**可信判定（与 Go 端 desktop_acl_windows.go 对齐）
#
# 为什么：pin 路径的祖先目录若可被同用户改写，攻击者可以「改名已收紧的安装目录 → 原路径放
# payload 启动 → 再把原目录改回来」，此时进程镜像路径仍是 pin 路径、叶子文件哈希也对得上。
# 所以从盘根到叶子每一级都必须：
#   - owner = SYSTEM / Administrators / TrustedInstaller；
#   - 无 reparse point；
#   - 目录级：无非受信主体的 DELETE / WRITE_DAC / WRITE_OWNER / FILE_DELETE_CHILD（含 GENERIC_*）；
#   - 叶子文件：无非受信主体的内容/属性/ACL/DELETE 写权限；
#   - 叶子文件 NumberOfLinks = 1（硬链接可指向别处内容）。
# CREATOR OWNER / OWNER RIGHTS 豁免（只对创建者/所有者生效，owner 已单独要求受信）。
# INHERIT_ONLY 的 ACE 不影响本对象（例：盘符根目录上 Authenticated Users (OI)(CI)(IO)(M)）。
#
# 结论：LOCALAPPDATA 下安装天然不满足（用户可写），生产必须 Program Files。
# ---------------------------------------------------------------------------

# Test-HardLinkedFile —— 叶子文件是否有多于 1 个硬链接（fsutil 不可用时按 fail-closed 处理）。
function Test-HardLinkedFile {
  param([string]$Path)
  $fsutil = Join-Path $env:SystemRoot 'System32\fsutil.exe'
  if (-not (Test-Path -LiteralPath $fsutil)) { return $true }
  $lines = @(& $fsutil hardlink list $Path 2>$null)
  if ($LASTEXITCODE -ne 0) { return $true }
  return ($lines.Count -gt 1)
}

# Get-ChainLevelReport —— 单级路径判定（目录用改名/删除口径，叶子文件用内容写口径）。
function Get-ChainLevelReport {
  param([string]$Path, [bool]$IsFile)
  $reasons = @()
  try {
    $item = Get-Item -LiteralPath $Path -Force -ErrorAction Stop
  } catch {
    return @('路径不存在或无法读取：' + $Path)
  }
  if (($item.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0) {
    $reasons += ('存在 reparse point（junction/symlink）：' + $Path)
  }
  try { $acl = Get-Acl -LiteralPath $Path -ErrorAction Stop }
  catch { return @('ACL 读取失败：' + $Path + '：' + $_.Exception.Message) }
  $ownerSid = ConvertTo-SidString $acl.Owner
  if ($script:TrustedAclOwnerSids -notcontains $ownerSid) {
    $reasons += ('owner 不是 SYSTEM/Administrators/TrustedInstaller：' + $Path + ' → ' + [string]$acl.Owner)
  }
  # 写权限位同 Get-PathAclReport；目录级只看「能改名/删除/重设 ACL/删子项」的位。
  $writeFlags = 0x2 -bor 0x4 -bor 0x10 -bor 0x40 -bor 0x100 -bor 0x10000 -bor 0x40000 -bor 0x80000
  $dirFlags = 0x40 -bor 0x10000 -bor 0x40000 -bor 0x80000
  $broadMask = 0x50000000
  foreach ($rule in $acl.Access) {
    if ($rule.AccessControlType -ne [System.Security.AccessControl.AccessControlType]::Allow) { continue }
    # INHERIT_ONLY 的 ACE 只作用于将来创建的子对象，不赋予本对象权限。
    if (($rule.PropagationFlags -band [System.Security.AccessControl.PropagationFlags]::InheritOnly) -ne 0) { continue }
    $rights = [int]$rule.FileSystemRights
    $flags = $writeFlags
    if (-not $IsFile) { $flags = $dirFlags }
    $hasWrite = (($rights -band $flags) -ne 0) -or (($rights -band $broadMask) -ne 0)
    if (-not $hasWrite) { continue }
    $sid = ConvertTo-SidString $rule.IdentityReference.Value
    if (-not $sid) {
      $reasons += ('写权限 ACE 主体无法解析：' + $Path + ' → ' + [string]$rule.IdentityReference.Value)
      continue
    }
    if ($script:TrustedAclOwnerSids -contains $sid) { continue }
    if ($script:ConditionalTrusteeSids -contains $sid) { continue }
    $reasons += ('非受信主体持有可改写权限：' + $Path + ' → ' + [string]$rule.IdentityReference.Value +
      ' (' + [string]$rule.FileSystemRights + ')')
  }
  return $reasons
}

# Get-PathChainReport —— 从盘根到叶子逐级判定；返回 {ok, reasons[]}。
function Get-PathChainReport {
  param([string]$Path)
  $report = [pscustomobject]@{ ok = $false; reasons = @() }
  try { $full = [IO.Path]::GetFullPath($Path) } catch { $report.reasons = @('路径非法：' + $Path); return $report }
  # 构造祖先链：根 → … → 叶子。
  $levels = New-Object System.Collections.Generic.List[string]
  $cur = $full
  while ($cur) {
    $levels.Insert(0, $cur)
    $parent = Split-Path -Parent $cur
    if (-not $parent -or $parent -eq $cur) { break }
    $cur = $parent
  }
  for ($i = 0; $i -lt $levels.Count; $i++) {
    $isFile = ($i -eq $levels.Count - 1) -and (Test-Path -LiteralPath $levels[$i] -PathType Leaf)
    $levelReasons = Get-ChainLevelReport -Path $levels[$i] -IsFile $isFile
    foreach ($r in $levelReasons) { $report.reasons += $r }
  }
  if (Test-Path -LiteralPath $full -PathType Leaf) {
    if (Test-HardLinkedFile -Path $full) {
      $report.reasons += ('叶子文件存在硬链接（NumberOfLinks>1）：' + $full)
    }
  }
  $report.ok = ($report.reasons.Count -eq 0)
  return $report
}
