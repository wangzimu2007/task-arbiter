<#
.SYNOPSIS
    只读复核 task-arbiter 运行目录 ACL 是否符合基线（T37 / 安全审计 P0-2）。

.DESCRIPTION
    只读脚本：不修改任何 ACL、不写任何文件（日志只输出到控制台）。
    检查目标与基线见 scripts\harden-data-acl.ps1：

      - 目录（存在才检查）：<数据目录> / data\logs / data\backups / data\exports /
        <工作目录>\bin / <工作目录>\logs；-IncludeRepoRoot 时再加工作目录根与 scripts\。
        必须已断继承，且只有 SYSTEM F + Administrators F + Users RX 三条 (OI)(CI) ACE；
      - 凭据/令牌文件（data 下 lan-token.txt / force-kill-auth.json /
        service-addr.json）：SYSTEM F + Administrators F + Users R（文件级、无继承标记）；
      - 任何「非 SYSTEM/Administrators 主体拿到写权限」都算过宽（尤其
        Authenticated Users / Everyone / 普通用户）。
      - `arbiter.db-wal` / `arbiter.db-shm` 是 SQLite 运行时文件，不单独设 ACL：
        它们继承 data 目录基线（Users RX 只读、SYSTEM/Administrators 可写），
        因此数据库能正常写；普通用户只能读、不能篡改。

    发现违规时返回非 0，便于计划任务/部署门禁调用。

.PARAMETER DataDir
    数据目录。默认从 $PSScriptRoot 推导仓库根 → <仓库根>\data；工作目录取它的父目录。

.PARAMETER IncludeRepoRoot
    与 harden 保持一致：额外检查工作目录根与 scripts\（默认不检查，保护开发写入）。

.EXAMPLE
    powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\check-data-acl.ps1

.EXAMPLE
    powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\check-data-acl.ps1 -DataDir (Join-Path $env:LOCALAPPDATA 'arbiter\data')

.EXITCODES
    0 = 全部符合基线（或目标目录尚不存在，视为「未初始化」跳过）
    1 = 发现过宽/不完整权限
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
$checked = 0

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

function Check-Dir {
    param([string]$Path, [string]$Why)
    $script:checked++
    Write-Host ('---- 目录：' + $Path + '（' + $Why + '） ----')
    $before = $script:violations.Count
    try {
        $acl = Get-Acl -LiteralPath $Path
    } catch {
        Add-Violation ('读取 ACL 失败：' + $Path + '：' + $_.Exception.Message)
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
            $hasBaseline[$SidUsers] = $true
            if (Test-HasWrite -Rights $a.Rights) {
                Add-Violation ('Users 拿到了写权限（应只有 RX）：' + $Path)
            }
            if (-not (Test-HasInheritedFlags -Ace $a.Ace -WantOiCi $true)) {
                Add-Violation ('Users 应带 (OI)(CI) 继承标记：' + $Path)
            }
        } else {
            # 其它主体：只要拿到写权限就算过宽（Authenticated Users / Everyone / 具体用户）。
            if (Test-HasWrite -Rights $a.Rights) {
                Add-Violation ('非基线主体有写权限：{0}（{1}，权限 {2}）' -f
                    $a.Name, $a.Sid, $a.Rights)
            } else {
                Add-Info ('额外只读主体（可接受但建议清理）：{0}（{1}）' -f $a.Name, $a.Sid)
            }
        }
    }
    foreach ($sid in @($SidSystem, $SidAdmins, $SidUsers)) {
        if (-not $hasBaseline[$sid]) {
            Add-Violation ('缺少基线 ACE：{0}（{1}）' -f $sid, $Path)
        }
    }
    if ($script:violations.Count -eq $before) {
        Add-Ok ('目录符合基线：' + $Path)
    }
}

function Check-File {
    param([string]$Path)
    $script:checked++
    Write-Host ('---- 凭据文件：' + $Path + ' ----')
    $before = $script:violations.Count
    try {
        $acl = Get-Acl -LiteralPath $Path
    } catch {
        Add-Violation ('读取 ACL 失败：' + $Path + '：' + $_.Exception.Message)
        return
    }
    if (-not $acl.AreAccessRulesProtected) {
        Add-Violation ('凭据文件继承未断：' + $Path +
            ' —— 应文件级收紧（SYSTEM F + Administrators F + Users R）')
    }
    $aces = Get-AllowAces -Path $Path
    $hasBaseline = @{ $SidSystem = $false; $SidAdmins = $false; $SidUsers = $false }
    foreach ($a in $aces) {
        if ($a.Sid -eq $SidSystem -or $a.Sid -eq $SidAdmins) {
            if (-not (Test-HasFullControl -Rights $a.Rights)) {
                Add-Violation ('{0} 权限应为 F（文件级）：{1}' -f $a.Name, $Path)
            } elseif (-not (Test-HasInheritedFlags -Ace $a.Ace -WantOiCi $false)) {
                Add-Violation ('{0} 不该带 OI/CI 继承标记：{1}' -f $a.Name, $Path)
            } else {
                $hasBaseline[$a.Sid] = $true
            }
        } elseif ($a.Sid -eq $SidUsers) {
            $hasBaseline[$SidUsers] = $true
            if (Test-HasWrite -Rights $a.Rights) {
                Add-Violation ('Users 对凭据文件拿到了写权限（应只有 R）：' + $Path)
            }
            if (-not (Test-HasInheritedFlags -Ace $a.Ace -WantOiCi $false)) {
                Add-Violation ('Users ACE 不该带 OI/CI 继承标记：' + $Path)
            }
        } else {
            if (Test-HasWrite -Rights $a.Rights) {
                Add-Violation ('非基线主体对凭据文件有写权限：{0}（{1}）' -f
                    $a.Name, $a.Sid)
            } else {
                Add-Info ('额外只读主体（可接受但建议清理）：{0}（{1}）' -f $a.Name, $a.Sid)
            }
        }
    }
    foreach ($sid in @($SidSystem, $SidAdmins, $SidUsers)) {
        if (-not $hasBaseline[$sid]) {
            Add-Violation ('缺少基线 ACE：{0}（{1}）' -f $sid, $Path)
        }
    }
    if ($script:violations.Count -eq $before) {
        Add-Ok ('凭据文件符合基线：' + $Path)
    }
}

# ---------- 主流程 ----------

Write-Host ('==== task-arbiter 运行目录 ACL 复核（只读）====')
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
    param([string]$Path, [string]$Why)
    $full = [IO.Path]::GetFullPath($Path)
    if ($seen.ContainsKey($full)) { return }
    if (Test-Path -LiteralPath $full -PathType Container) {
        $seen[$full] = $true
        [void]$dirTargets.Add([pscustomobject]@{ Path = $full; Why = $Why })
    } else {
        Write-Host ('[INFO] 跳过不存在的目录：' + $full + '（' + $Why + '）')
    }
}
Add-DirTarget $DataDir '数据目录'
Add-DirTarget (Join-Path $DataDir 'logs') '数据目录/日志'
Add-DirTarget (Join-Path $DataDir 'backups') '数据目录/备份'
Add-DirTarget (Join-Path $DataDir 'exports') '数据目录/导出'

# P2-1：与 harden 同一门禁——只有工作目录看起来是部署根（bin\arbiter.exe 存在）
# 才检查兄弟 bin/logs；否则 -DataDir 指向任意临时目录时别误查 %TEMP%\logs。
$serviceExe = Join-Path $workdir 'bin\arbiter.exe'
$hasServiceExe = Test-Path -LiteralPath $serviceExe -PathType Leaf
$looksLikeRepo = (Test-Path -LiteralPath (Join-Path $workdir 'go.mod') -PathType Leaf) -and
    (Test-Path -LiteralPath (Join-Path $workdir 'scripts') -PathType Container)
if ($hasServiceExe) {
    Add-DirTarget (Join-Path $workdir 'bin') '服务可执行目录'
    Add-DirTarget (Join-Path $workdir 'logs') '生产日志目录'
} else {
    Write-Host ('[INFO] 跳过 bin/logs：未发现 {0}（-DataDir 的父目录不一定是部署根）' -f $serviceExe)
}
if ($IncludeRepoRoot) {
    if ($hasServiceExe -or $looksLikeRepo) {
        Add-DirTarget $workdir '工作目录根（-IncludeRepoRoot）'
        Add-DirTarget (Join-Path $workdir 'scripts') '脚本目录（-IncludeRepoRoot）'
    } else {
        Write-Host ('[INFO] 跳过 -IncludeRepoRoot：{0} 既没有 bin\arbiter.exe 也不是仓库根' -f $workdir)
    }
}

foreach ($item in $dirTargets) {
    Check-Dir -Path $item.Path -Why $item.Why
}

$fileChecked = 0
foreach ($name in @('lan-token.txt', 'force-kill-auth.json', 'service-addr.json')) {
    $path = Join-Path $DataDir $name
    if (Test-Path -LiteralPath $path -PathType Leaf) {
        Check-File -Path $path
        $fileChecked++
    } else {
        Write-Host ('[INFO] 跳过不存在的凭据文件：' + $path)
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
    Write-Host '修复：以管理员/服务账户运行 scripts\harden-data-acl.ps1（先 -DryRun 预览）。'
    exit 1
}

Write-Host ('检查了 {0} 项，全部符合 ACL 基线。' -f $script:checked) -ForegroundColor Green
Write-Host '提示：只读脚本只检查「写权限」；读权限的进一步收紧（凭据文件 DPAPI/keychain）属后续加固。'
exit 0
