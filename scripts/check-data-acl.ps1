<#
.SYNOPSIS
    只读复核 task-arbiter 运行目录 ACL 是否符合基线（T37 + T60）。

.DESCRIPTION
    只读脚本：不修改任何 ACL、不写任何文件（日志只输出到控制台）。
    检查目标与基线见 scripts\harden-data-acl.ps1：

      目录（存在才检查，必须已断继承、权限只来自基线 ACE）：
        <数据目录>（data）
            SYSTEM F + Administrators F（均带 (OI)(CI)）+ Users RX（**不带 OI/CI**：
            可进入/列出，但读不到目录里的文件，新建文件也不继承 Users 读权限）；
        data\backups
            SYSTEM F + Administrators F（无 Users：整库副本，与 arbiter.db 同级敏感）；
        data\logs / data\exports
            SYSTEM F + Administrators F + Users (OI)(CI)RX（本机可读的排查/导出材料）；
        <工作目录>\bin / <工作目录>\logs（存在才检查）
            SYSTEM F + Administrators F + Users (OI)(CI)RX；
        -IncludeRepoRoot 时再加工作目录根与 scripts\（同上）。

      敏感文件（存在才检查；文件级、无继承标记）：
        arbiter.db / arbiter.db-wal / arbiter.db-shm
        lan-token.txt / force-kill-auth.json / service-addr.json /
        notify-channels.json / backup-key.bin
        → 只允许 SYSTEM F + Administrators F；Users/Authenticated Users/Everyone 等
          宽泛主体**任何权限**都算违规（T60：读也不行）；其它主体只读 ACE 记为 INFO
          （例如以非 SYSTEM 账号跑服务时，秘密文件规则会保留该服务账号的只读 ACE）。

    与 T37 的差别：旧基线给「凭据文件」Users R、data 根 Users (OI)(CI)RX；T60 起
    读权限也收紧 —— data 根 Users 权限不再继承、敏感文件不给 Users 任何权限。

    前置：数据目录不存在视为「尚未初始化」通过（exit 0）。生产 data 收紧后普通用户
    读不到 ACL 是预期的，**复核需要管理员身份**；临时目录（owner = 当前用户）不受限。

    发现违规时返回非 0，便于计划任务/部署门禁调用。

.PARAMETER DataDir
    数据目录。默认从 $PSScriptRoot 推导仓库根 → <仓库根>\data；工作目录取它的父目录。

.PARAMETER IncludeRepoRoot
    与 harden 保持一致：额外检查工作目录根与 scripts\（默认不检查，保护开发写入）。

.EXAMPLE
    powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\check-data-acl.ps1

.EXAMPLE
    # 与 harden -VerifyOnly 等价的显式入口（生产 data 需管理员）
    powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\harden-data-acl.ps1 -VerifyOnly

.EXITCODES
    0 = 全部符合基线（或数据目录尚不存在，视为「未初始化」跳过）
    1 = 发现过宽/不完整权限（含读权限：Users 仍能读敏感文件）
    2 = 前置条件错误（-DataDir 不是目录 / 路径无法解析 / 读取根信息失败）
#>
[CmdletBinding()]
param(
    [string]$DataDir = '',
    [switch]$IncludeRepoRoot
)

$ErrorActionPreference = 'Stop'

# SID 全部动态推导；不写死用户名。
$SidSystem = 'S-1-5-18'             # NT AUTHORITY\SYSTEM
$SidAdmins = 'S-1-5-32-544'         # BUILTIN\Administrators
$SidUsers = 'S-1-5-32-545'          # BUILTIN\Users

# 「宽泛主体」= 天然包含任意/大多数交互用户的组。T60 要求敏感文件对它们不可读。
$script:BroadSubjectSids = @(
    'S-1-5-32-545', # BUILTIN\Users
    'S-1-5-32-546', # BUILTIN\Guests
    'S-1-5-11',     # NT AUTHORITY\Authenticated Users
    'S-1-1-0',      # Everyone
    'S-1-5-4',      # NT AUTHORITY\INTERACTIVE
    'S-1-2-0',      # NT AUTHORITY\LOCAL
    'S-1-2-1',      # NT AUTHORITY\CONSOLE LOGON
    'S-1-5-7'       # NT AUTHORITY\ANONYMOUS LOGON
)

$repoRoot = Split-Path -Parent $PSScriptRoot
try {
    if ([string]::IsNullOrWhiteSpace($DataDir)) {
        $workdir = $repoRoot
        $DataDir = Join-Path $workdir 'data'
    } else {
        $DataDir = [IO.Path]::GetFullPath($DataDir)
        $workdir = Split-Path -Parent $DataDir
    }
    $DataDir = [IO.Path]::GetFullPath($DataDir)
    if ([string]::IsNullOrWhiteSpace($workdir)) { $workdir = $repoRoot }
    $workdir = [IO.Path]::GetFullPath($workdir)
} catch {
    Write-Host ('[ERROR] 路径参数无法解析：{0}' -f $_.Exception.Message) -ForegroundColor Red
    exit 2
}

# 前置条件：-DataDir 指向一个文件时明确报错（exit 2），不要静默当成「未初始化」。
if (Test-Path -LiteralPath $DataDir -PathType Leaf) {
    Write-Host ('[ERROR] -DataDir 指向的是文件，不是目录：{0}' -f $DataDir) -ForegroundColor Red
    exit 2
}

$violations = New-Object System.Collections.ArrayList
$script:checked = 0

function Add-Violation {
    param([string]$Message)
    [void]$script:violations.Add($Message)
    Write-Host ('[VIOLATION] ' + $Message) -ForegroundColor Red
}

function Add-Ok {
    param([string]$Message)
    Write-Host ('[OK] ' + $Message) -ForegroundColor Green
}

function Add-Info {
    param([string]$Message)
    Write-Host ('[INFO] ' + $Message)
}

# 写权限位（任意一位都算「能改」）。
#
# 只取**原子写位**：Write/Modify/FullControl 是聚合值（本身就包含读位），拿它们做
# 位与会把纯读的 R/RX 误判成可写 —— 2026-12-02 实测踩过这个坑。
$script:WriteMask = [System.Security.AccessControl.FileSystemRights]0
foreach ($name in @('WriteData', 'AppendData', 'WriteExtendedAttributes',
        'WriteAttributes', 'Delete', 'DeleteSubdirectoriesAndFiles',
        'ChangePermissions', 'TakeOwnership')) {
    $script:WriteMask = $script:WriteMask -bor (
        [System.Security.AccessControl.FileSystemRights]$name)
}
$script:FullControl = [System.Security.AccessControl.FileSystemRights]'FullControl'

function Test-HasWrite {
    param($Rights)
    return (([int]$Rights -band [int]$script:WriteMask) -ne 0)
}

function Test-HasFullControl {
    param($Rights)
    return (([int]$Rights -band [int]$script:FullControl) -eq [int]$script:FullControl)
}

function Test-HasInheritedFlags {
    param($Ace, [bool]$WantOiCi)
    $oi = [System.Security.AccessControl.InheritanceFlags]::ObjectInherit
    $ci = [System.Security.AccessControl.InheritanceFlags]::ContainerInherit
    $flags = $Ace.InheritanceFlags
    $hasOi = (([int]($flags -band $oi)) -ne 0)
    $hasCi = (([int]($flags -band $ci)) -ne 0)
    if ($WantOiCi) { return ($hasOi -and $hasCi) }
    return ((-not $hasOi) -and (-not $hasCi))
}

function Test-IsBroadSubject {
    param([string]$Sid)
    return ($script:BroadSubjectSids -contains $Sid)
}

# 返回 path 上 Allow ACE 的 { Sid, Name, Rights, Ace } 列表。
function Get-AllowAces {
    param([string]$Path)
    $acl = Get-Acl -LiteralPath $Path
    $out = New-Object System.Collections.ArrayList
    foreach ($ace in $acl.Access) {
        if ($ace.AccessControlType -ne [System.Security.AccessControl.AccessControlType]::Allow) {
            continue
        }
        $sid = ''
        try {
            $sid = $ace.IdentityReference.Translate(
                [System.Security.Principal.SecurityIdentifier]).Value
        } catch {
            $sid = $ace.IdentityReference.Value
        }
        [void]$out.Add([pscustomobject]@{
                Sid    = $sid
                Name   = $ace.IdentityReference.Value
                Rights = $ace.FileSystemRights
                Ace    = $ace
            })
    }
    return $out
}

# 目录检查。UsersMode 与 harden 的 Set-DirectoryBaseline 一一对应：
#   Inherit  —— Users (OI)(CI)RX（data\logs / data\exports / bin / logs / repo 根）
#   Traverse —— Users RX 且不带 OI/CI（data 根：可进入/列出，但文件不可读、不继承）
#   None     —— 不能有 Users ACE（data\backups：Users 连目录都进不去）
function Check-Dir {
    param([string]$Path, [string]$Why, [string]$UsersMode = 'Inherit')
    $script:checked++
    Write-Host ('---- 目录：' + $Path + '（' + $Why + '） ----')
    $before = $script:violations.Count
    try {
        $acl = Get-Acl -LiteralPath $Path
    } catch {
        Add-Violation ('读取 ACL 失败：' + $Path + '：' + $_.Exception.Message +
            '（生产 data 收紧后需管理员身份复核；临时目录 owner=当前用户则不受限）')
        return
    }
    if (-not $acl.AreAccessRulesProtected) {
        Add-Violation ('继承未断（AreAccessRulesProtected=false）：' + $Path +
            ' —— 父目录的 Authenticated Users 修改权会继续传下来，跑 scripts\harden-data-acl.ps1')
    }
    $aces = Get-AllowAces -Path $Path
    if ($aces.Count -eq 0) {
        Add-Violation ('没有任何显式 Allow ACE（半完成状态）：' + $Path)
        return
    }
    $hasBaseline = @{ $SidSystem = $false; $SidAdmins = $false; $SidUsers = $false }
    foreach ($a in $aces) {
        if ($a.Sid -eq $SidSystem) {
            if (-not (Test-HasFullControl -Rights $a.Rights)) {
                Add-Violation ('SYSTEM 权限应为 F：' + $Path)
            } elseif (-not (Test-HasInheritedFlags -Ace $a.Ace -WantOiCi $true)) {
                Add-Violation ('SYSTEM 应带 (OI)(CI) 继承标记：' + $Path)
            } else {
                $hasBaseline[$SidSystem] = $true
            }
        } elseif ($a.Sid -eq $SidAdmins) {
            if (-not (Test-HasFullControl -Rights $a.Rights)) {
                Add-Violation ('Administrators 权限应为 F：' + $Path)
            } elseif (-not (Test-HasInheritedFlags -Ace $a.Ace -WantOiCi $true)) {
                Add-Violation ('Administrators 应带 (OI)(CI) 继承标记：' + $Path)
            } else {
                $hasBaseline[$SidAdmins] = $true
            }
        } elseif ($a.Sid -eq $SidUsers) {
            if ($UsersMode -eq 'None') {
                Add-Violation ('该目录不应给 Users 任何 ACE（应为 SYSTEM/Administrators only）：' + $Path)
                continue
            }
            $hasBaseline[$SidUsers] = $true
            if (Test-HasWrite -Rights $a.Rights) {
                Add-Violation ('Users 拿到了写权限（应只有 RX）：' + $Path)
            }
            if ($UsersMode -eq 'Traverse') {
                if (-not (Test-HasInheritedFlags -Ace $a.Ace -WantOiCi $false)) {
                    Add-Violation ('data 根/backups 目录的 Users 权限不应带 OI/CI（否则新文件会继承读权限）：' + $Path)
                }
            } else {
                if (-not (Test-HasInheritedFlags -Ace $a.Ace -WantOiCi $true)) {
                    Add-Violation ('Users 应带 (OI)(CI) 继承标记：' + $Path)
                }
            }
        } else {
            # 其它主体：宽泛主体拿到任何权限（尤其读）都算过宽；其余主体有写权限才算过宽。
            if ((Test-IsBroadSubject -Sid $a.Sid) -or (Test-HasWrite -Rights $a.Rights)) {
                Add-Violation ('非基线主体有权限：{0}（{1}，权限 {2}）' -f
                    $a.Name, $a.Sid, $a.Rights)
            } else {
                Add-Info ('额外只读主体（可接受但建议清理）：{0}（{1}）' -f $a.Name, $a.Sid)
            }
        }
    }
    $requiredSids = @($SidSystem, $SidAdmins)
    if ($UsersMode -ne 'None') { $requiredSids += $SidUsers }
    foreach ($sid in $requiredSids) {
        if (-not $hasBaseline[$sid]) {
            Add-Violation ('缺少基线 ACE：{0}（{1}）' -f $sid, $Path)
        }
    }
    if ($script:violations.Count -eq $before) {
        Add-Ok ('目录符合基线：' + $Path)
    }
}

# 敏感文件检查（T60）：只允许 SYSTEM F + Administrators F；宽泛主体任何 ACE 都违规。
function Check-File {
    param([string]$Path, [string]$Why)
    $script:checked++
    Write-Host ('---- 敏感文件：' + $Path + '（' + $Why + '） ----')
    $before = $script:violations.Count
    try {
        $acl = Get-Acl -LiteralPath $Path
    } catch {
        Add-Violation ('读取 ACL 失败：' + $Path + '：' + $_.Exception.Message +
            '（生产 data 收紧后需管理员身份复核）')
        return
    }
    if (-not $acl.AreAccessRulesProtected) {
        Add-Violation ('敏感文件继承未断：' + $Path +
            ' —— 应文件级收紧为 SYSTEM F + Administrators F（不给 Users 读）')
    }
    $aces = Get-AllowAces -Path $Path
    if ($aces.Count -eq 0) {
        Add-Violation ('没有任何显式 Allow ACE（半完成状态）：' + $Path)
        return
    }
    $hasSystem = $false
    $hasAdmins = $false
    foreach ($a in $aces) {
        if ($a.Sid -eq $SidSystem) {
            if (-not (Test-HasFullControl -Rights $a.Rights)) {
                Add-Violation ('SYSTEM 权限应为 F（文件级）：' + $Path)
            } elseif (-not (Test-HasInheritedFlags -Ace $a.Ace -WantOiCi $false)) {
                Add-Violation ('SYSTEM 不该带 OI/CI 继承标记：' + $Path)
            } else {
                $hasSystem = $true
            }
        } elseif ($a.Sid -eq $SidAdmins) {
            if (-not (Test-HasFullControl -Rights $a.Rights)) {
                Add-Violation ('Administrators 权限应为 F（文件级）：' + $Path)
            } elseif (-not (Test-HasInheritedFlags -Ace $a.Ace -WantOiCi $false)) {
                Add-Violation ('Administrators 不该带 OI/CI 继承标记：' + $Path)
            } else {
                $hasAdmins = $true
            }
        } elseif (Test-IsBroadSubject -Sid $a.Sid) {
            # T60 核心：Users / Authenticated Users / Everyone 等宽泛主体对敏感文件
            # 不能有任何 Allow ACE（读也不行）。
            Add-Violation ('宽泛主体仍可访问敏感文件：{0}（{1}，权限 {2}）—— T60 要求 Users 不可读' -f
                $a.Name, $a.Sid, $a.Rights)
        } else {
            if (Test-HasWrite -Rights $a.Rights) {
                Add-Violation ('非基线主体对敏感文件有写权限：{0}（{1}，权限 {2}）' -f
                    $a.Name, $a.Sid, $a.Rights)
            } else {
                Add-Info ('额外只读主体（如非 SYSTEM 服务账号，可接受）：{0}（{1}）' -f
                    $a.Name, $a.Sid)
            }
        }
    }
    if (-not $hasSystem) { Add-Violation ('缺少 SYSTEM 的 F ACE：' + $Path) }
    if (-not $hasAdmins) { Add-Violation ('缺少 Administrators 的 F ACE：' + $Path) }
    if ($script:violations.Count -eq $before) {
        Add-Ok ('敏感文件符合基线：' + $Path)
    }
}

# ---------- 主流程 ----------

Write-Host ('==== task-arbiter 运行目录 ACL 复核（只读，T37/T60）====')
Write-Host ('工作目录：' + $workdir)
Write-Host ('数据目录：' + $DataDir)

if (-not (Test-Path -LiteralPath $DataDir -PathType Container)) {
    Write-Host ('[INFO] 数据目录不存在（尚未初始化？）：' + $DataDir)
    Write-Host '[INFO] 没有数据目录可检查，视为通过（exit 0）。'
    exit 0
}

$dirTargets = New-Object System.Collections.ArrayList
$seen = @{}
function Add-DirTarget {
    param([string]$Path, [string]$Why, [string]$UsersMode = 'Inherit')
    $full = [IO.Path]::GetFullPath($Path)
    if ($seen.ContainsKey($full)) { return }
    if (Test-Path -LiteralPath $full -PathType Container) {
        $seen[$full] = $true
        [void]$dirTargets.Add([pscustomobject]@{ Path = $full; Why = $Why; UsersMode = $UsersMode })
    } else {
        Write-Host ('[INFO] 跳过不存在的目录：' + $full + '（' + $Why + '）')
    }
}
Add-DirTarget $DataDir '数据目录（Users 仅可进入/列出）' 'Traverse'
Add-DirTarget (Join-Path $DataDir 'logs') '数据目录/日志' 'Inherit'
Add-DirTarget (Join-Path $DataDir 'backups') '数据目录/备份（整库副本，Users 不可读）' 'None'
Add-DirTarget (Join-Path $DataDir '.backup-tmp') '数据目录/备份临时明文（T50，Users 不可读）' 'None'
Add-DirTarget (Join-Path $DataDir 'exports') '数据目录/导出' 'Inherit'

# P2-1：与 harden 同一门禁——只有工作目录看起来是部署根（bin\arbiter.exe 存在）
# 才检查兄弟 bin/logs；否则 -DataDir 指向任意临时目录时别误查 %TEMP%\logs。
$serviceExe = Join-Path $workdir 'bin\arbiter.exe'
$hasServiceExe = Test-Path -LiteralPath $serviceExe -PathType Leaf
$looksLikeRepo = (Test-Path -LiteralPath (Join-Path $workdir 'go.mod') -PathType Leaf) -and
    (Test-Path -LiteralPath (Join-Path $workdir 'scripts') -PathType Container)
if ($hasServiceExe) {
    Add-DirTarget (Join-Path $workdir 'bin') '服务可执行目录' 'Inherit'
    Add-DirTarget (Join-Path $workdir 'logs') '生产日志目录' 'Inherit'
} else {
    Write-Host ('[INFO] 跳过 bin/logs：未发现 {0}（-DataDir 的父目录不一定是部署根）' -f $serviceExe)
}
if ($IncludeRepoRoot) {
    if ($hasServiceExe -or $looksLikeRepo) {
        Add-DirTarget $workdir '工作目录根（-IncludeRepoRoot）' 'Inherit'
        Add-DirTarget (Join-Path $workdir 'scripts') '脚本目录（-IncludeRepoRoot）' 'Inherit'
    } else {
        Write-Host ('[INFO] 跳过 -IncludeRepoRoot：{0} 既没有 bin\arbiter.exe 也不是仓库根' -f $workdir)
    }
}

foreach ($item in $dirTargets) {
    Check-Dir -Path $item.Path -Why $item.Why -UsersMode $item.UsersMode
}

$fileChecked = 0
$secretFileNames = @(
    'lan-token.txt',
    'force-kill-auth.json',
    'service-addr.json',
    'notify-channels.json',
    'backup-key.bin'
)
$sensitiveFileNames = @('arbiter.db', 'arbiter.db-wal', 'arbiter.db-shm', 'arbiter.db-journal')
foreach ($name in $secretFileNames) {
    $path = Join-Path $DataDir $name
    if (Test-Path -LiteralPath $path -PathType Leaf) {
        Check-File -Path $path -Why '凭据/密钥文件'
        $fileChecked++
    } else {
        Write-Host ('[INFO] 跳过不存在的凭据/密钥文件：' + $path)
    }
}
foreach ($name in $sensitiveFileNames) {
    $path = Join-Path $DataDir $name
    if (Test-Path -LiteralPath $path -PathType Leaf) {
        Check-File -Path $path -Why '敏感数据库文件'
        $fileChecked++
    } else {
        Write-Host ('[INFO] 跳过不存在的数据库文件：' + $path)
    }
}

Write-Host ''
if ($dirTargets.Count -eq 0 -and $fileChecked -eq 0) {
    Write-Host '[INFO] 没有可检查的目标（数据目录尚未初始化？），视为通过。'
    exit 0
}
if ($violations.Count -gt 0) {
    Write-Host ('检查了 {0} 项，发现 {1} 条违规：' -f $script:checked, $violations.Count) -ForegroundColor Red
    foreach ($v in $violations) { Write-Host ('  - ' + $v) -ForegroundColor Red }
    Write-Host '修复：以管理员/服务账户运行 scripts\harden-data-acl.ps1（先 -DryRun 预览、-VerifyOnly 验收）。'
    exit 1
}

Write-Host ('检查了 {0} 项，全部符合 ACL 基线（含 T60 读权限）。' -f $script:checked) -ForegroundColor Green
Write-Host '提示：T60 起普通用户读不到 arbiter.db / notify-channels.json / 凭据文件；本机排查请提权或设 ARBITER_DATA_DIR。'
exit 0
