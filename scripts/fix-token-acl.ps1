<#
  fix-token-acl.ps1 —— 按运行身份重设局域网令牌文件的 ACL（需管理员）

  用途：
    data\lan-token.txt 等同密码。老版本是用 icacls 手工按用户名写死的，换机器、
    换登录用户或服务换账号后，要么读不到令牌、要么多授权。本脚本不写死任何用户名：
    服务账号从 Windows 服务配置取、当前用户从运行身份取，重新派生成最多 3 条 ACE：
      <服务账号>(F) / BUILTIN\Administrators(F) / <当前用户>(R)，
    同 SID 去重（服务以 LocalSystem 跑时"当前用户"=SYSTEM，最终 2 条），并切断继承。
    与 Go 侧 internal/apibase/token_acl_windows.go 的 hardenSecretFile 规则一致。

    ⚠️ T60 读权限收紧：数据目录这份令牌**不再给 BUILTIN\Users(R)**（普通交互用户
    读不到 data 下的秘密文件）。需要令牌的交互程序/脚本改读
    %PROGRAMDATA%\arbiter\lan-token.txt 那份机器级只读副本（Users R）。
    旧版脚本/文档里的「4 条 ACE」已作废；本脚本会顺手清掉残留的 Users ACE。

  谁调：
    部署/升级后手工跑一次；换服务账号或换登录用户后再跑一次。

  参数：
    -Path         令牌文件路径，默认 <仓库根>\data\lan-token.txt
    -ServiceName  Windows 服务名，默认 TaskArbiterV2

  依赖：
    Windows PowerShell 5.1；管理员权限（改 DACL 必须提权，非管理员直接退出 1）

  输出：
    动态派生的 SID + 最终 icacls 结果 + 校验结论

  退出码：
    0 成功且校验通过（无继承 + ACE 数与去重后的目标 SID 数一致，2 或 3 条）
    1 非管理员 / 令牌文件不存在 / 找不到服务账号
    2 icacls 命令失败或最终校验不通过

  已知坑：
    - 换用户后在 PowerShell 里拼 "*(R)" 时，变量后紧跟冒号要用 "*${sid}:(R)"，
      否则 `$sid:` 会被当成带作用域的变量名而报 ParserError。
    - /grant:r 只覆盖列出的主体，旧机器/旧用户留下的显式 ACE 不会自动消失，
      所以下面单独扫一遍并移除它们，保证最终恰好是目标集合（去重后 2 或 3 条）。
    - 为什么**不**加 BUILTIN\Users(R)（T60）：data 下的令牌等同密码，不再对普通交互
      用户开放读权限；交互用户需要令牌时读 %PROGRAMDATA%\arbiter\lan-token.txt
      那份机器级只读副本。旧版本留下的 Users ACE 会被本脚本清掉。
#>
[CmdletBinding()]
param(
    [string]$Path = (Join-Path $PSScriptRoot '..\data\lan-token.txt'),
    [string]$ServiceName = 'TaskArbiterV2'
)

$ErrorActionPreference = 'Stop'

function Fail([string]$Message) {
    Write-Host $Message -ForegroundColor Red
    exit 1
}

# ---------- 0) 管理员检查：改 DACL 必须提权 ----------
$identity = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = New-Object Security.Principal.WindowsPrincipal($identity)
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    Write-Host '需要管理员权限：修改文件 ACL 必须提权，当前会话不是管理员。' -ForegroundColor Red
    Write-Host ''
    Write-Host '请用「以管理员身份运行」打开 PowerShell 后执行：' -ForegroundColor Yellow
    Write-Host ('  powershell -NoProfile -ExecutionPolicy Bypass -File "{0}" -Path "{1}" -ServiceName {2}' -f $PSCommandPath, $Path, $ServiceName)
    exit 1
}

# ---------- 1) 解析目标文件 ----------
$resolvedPath = [IO.Path]::GetFullPath($Path)
if (-not (Test-Path -LiteralPath $resolvedPath -PathType Leaf)) {
    Fail ('令牌文件不存在：{0}{1}先启动一次服务或桌面端生成令牌，或用 -Path 指定实际路径。' -f $resolvedPath, [Environment]::NewLine)
}

# ---------- 2) 动态派生主体（不写死用户名/机器名） ----------
# 2.1 当前用户：直接取当前运行身份的 SID
$userSid = $identity.User.Value

# 2.2 服务账号：从服务配置读 StartName，再映射成 SID
$service = Get-CimInstance Win32_Service -Filter ('Name="{0}"' -f $ServiceName) -ErrorAction SilentlyContinue
if (-not $service) {
    Fail ('找不到 Windows 服务 {0}。{1}用 -ServiceName 指定实际服务名；服务还没安装时先安装服务。' -f $ServiceName, [Environment]::NewLine)
}
$serviceAccount = [string]$service.StartName
if ([string]::IsNullOrWhiteSpace($serviceAccount)) {
    Fail ('服务 {0} 的 StartName 为空，无法判定运行账号。' -f $ServiceName)
}

# 服务内置账号固定映射到 Windows 内置 SID（系统常量，不是写死某个用户）
$wellKnownServiceSids = @{
    'LocalSystem'                 = 'S-1-5-18'
    'NT AUTHORITY\LocalSystem'    = 'S-1-5-18'
    'LocalService'                = 'S-1-5-19'
    'NT AUTHORITY\LocalService'   = 'S-1-5-19'
    'NetworkService'              = 'S-1-5-20'
    'NT AUTHORITY\NetworkService' = 'S-1-5-20'
}
$serviceSid = $null
if ($wellKnownServiceSids.ContainsKey($serviceAccount)) {
    $serviceSid = $wellKnownServiceSids[$serviceAccount]
} else {
    # 域账号/本地普通账号：用 NTAccount → SID 翻译，账号名本身不做任何假设
    try {
        $serviceSid = (New-Object System.Security.Principal.NTAccount($serviceAccount)).Translate([System.Security.Principal.SecurityIdentifier]).Value
    } catch {
        Fail ('服务 {0} 的运行账号 {1} 无法解析成 SID：{2}' -f $ServiceName, $serviceAccount, $_.Exception.Message)
    }
}

# 2.3 管理员组：Windows 内置 SID（BUILTIN\Administrators）。
#     T60 起不再授权 BUILTIN\Users（数据目录秘密文件对普通用户不可读）。
$adminsSid = 'S-1-5-32-544'

# 同 SID 只留一次：服务以 LocalSystem 跑时 $userSid 与 $serviceSid 相同 → 2 条
$targetSids = @($serviceSid, $adminsSid, $userSid) | Select-Object -Unique

Write-Host ('目标文件   ：{0}' -f $resolvedPath)
Write-Host ('服务账号   ：{0}（{1}）' -f $serviceAccount, $serviceSid)
Write-Host ('当前用户   ：{0}（{1}）' -f $identity.Name, $userSid)
Write-Host ('管理员组   ：BUILTIN\Administrators（{0}）' -f $adminsSid)
Write-Host 'T60 读权限 ：不授权 BUILTIN\Users（交互用户改读 %PROGRAMDATA%\arbiter\lan-token.txt）'
Write-Host ''

# 变量后紧跟冒号必须写成 ${sid}，否则 PowerShell 把 "$sid:" 当成作用域变量名
$svcGrant = '*{0}:(F)' -f $serviceSid
$adminsGrant = '*{0}:(F)' -f $adminsSid
$userGrant = '*{0}:(R)' -f $userSid

# ---------- 3) 收紧：/inheritance:r 切断继承，/grant:r 覆盖目标主体的 ACE ----------
# 注意：$userGrant 与 $svcGrant 可能指向同一个 SID（LocalSystem），icacls 会去重/合并。
& icacls $resolvedPath /inheritance:r /grant:r $svcGrant $adminsGrant $userGrant | Out-Host
if ($LASTEXITCODE -ne 0) {
    Fail ('icacls 收紧失败，退出码 {0}' -f $LASTEXITCODE)
}

# 3.1 清掉旧机器/旧用户留下的显式 ACE（/grant:r 不会替它们清理）
$currentAcl = Get-Acl -LiteralPath $resolvedPath
$straySids = @()
foreach ($rule in $currentAcl.Access) {
    $ruleSid = $rule.IdentityReference.Translate([System.Security.Principal.SecurityIdentifier]).Value
    if ($targetSids -notcontains $ruleSid) { $straySids += $ruleSid }
}
$straySids = @($straySids | Select-Object -Unique)
if ($straySids.Count -gt 0) {
    Write-Host ('清理多余 ACE：{0}' -f ($straySids -join ', ')) -ForegroundColor Yellow
    foreach ($sid in $straySids) {
        # 删除刚才确认存在的 ACE 不会失败；先按允许型删，残留（拒绝型）再按 /remove:d 删。
        & icacls $resolvedPath /remove:g ('*{0}' -f $sid) | Out-Null
        $stillThere = @((Get-Acl -LiteralPath $resolvedPath).Access | Where-Object {
                $_.IdentityReference.Translate([System.Security.Principal.SecurityIdentifier]).Value -eq $sid
            })
        if ($stillThere.Count -gt 0) {
            & icacls $resolvedPath /remove:d ('*{0}' -f $sid) | Out-Null
        }
    }
    Write-Host ''
}

# ---------- 4) 校验：无继承 + ACE 数与目标 SID 数一致 + 每个目标主体都在 ----------
$finalAcl = Get-Acl -LiteralPath $resolvedPath
if (-not $finalAcl.AreAccessRulesProtected) {
    Fail '校验失败：DACL 仍在继承父目录权限（/inheritance:r 未生效）。'
}
if ($finalAcl.Access.Count -ne $targetSids.Count) {
    Fail ('校验失败：应为 {0} 条 ACE（去重后的目标主体数），实际 {1} 条。' -f $targetSids.Count, $finalAcl.Access.Count)
}
$finalSids = @($finalAcl.Access | ForEach-Object {
        $_.IdentityReference.Translate([System.Security.Principal.SecurityIdentifier]).Value
    } | Select-Object -Unique)
foreach ($sid in $targetSids) {
    if ($finalSids -notcontains $sid) {
        Fail ('校验失败：最终 ACL 里缺少 {0} 的 ACE。' -f $sid)
    }
}

# ---------- 5) 打印最终结果 ----------
Write-Host '最终 ACL：'
& icacls $resolvedPath
if ($LASTEXITCODE -ne 0) {
    Fail ('读取最终 ACL 失败，退出码 {0}' -f $LASTEXITCODE)
}
Write-Host ''
Write-Host ('OK 已按运行身份收紧：无继承 + {0} 条 ACE（服务账号 F / BUILTIN\Administrators F / 当前用户 R，同 SID 去重；T60 不授权 BUILTIN\Users）' -f $targetSids.Count) -ForegroundColor Green
exit 0
