<#
.SYNOPSIS
    收紧 task-arbiter 运行目录 ACL（T37 / 安全审计 P0-2）。

.DESCRIPTION
    背景（2026-12-02 实测）：E:\task-arbiter-v2 下 data / arbiters.db / bin 对（HARDCODE-OK 证据引用，非运行路径）
    Authenticated Users 有「修改（M）」→ 任意本机用户可改库、删库、篡改审计、
    替换凭据文件，甚至替换 `bin\arbiter.exe`（服务以 LocalSystem 跑它 = 拿 SYSTEM）。

    本脚本按「服务可执行 + 服务数据」的基线收紧（SID 动态派生，不写死用户名/路径）。
    T60 起**读权限也收紧**：敏感数据/凭据对 BUILTIN\Users 不可读（旧基线是 Users R/RX）。

      目录（存在才处理，断继承 /inheritance:r，移除基线外显式 ACE）：
        <数据目录>（data）       SYSTEM F + Administrators F（均 (OI)(CI)）
                                 + Users RX（**仅目录本身**，无 OI/CI：可进入/列出，
                                   但读不到目录里的文件；新建文件也不会继承 Users 读权限）
        data\backups            SYSTEM F + Administrators F（无 Users：备份是整库副本，
                                与 arbiter.db 同级敏感）
        data\logs / data\exports SYSTEM F + Administrators F + Users (OI)(CI)RX
                                （日志/脱敏导出本机可读，便于排查）
        <工作目录>\bin（服务可执行）、<工作目录>\logs（生产日志）
                                SYSTEM F + Administrators F + Users (OI)(CI)RX
        <工作目录> 根 + scripts\（仅 -IncludeRepoRoot）

      敏感文件（存在才处理，文件级、断继承）：
        arbiter.db / arbiter.db-wal / arbiter.db-shm
        lan-token.txt / force-kill-auth.json / service-addr.json /
        notify-channels.json（含 Server酱 SendKey）/ backup-key.bin（未来备份密钥）
        → 只保留 SYSTEM F + Administrators F，**没有 Users ACE**（不可读也不可写）。

      ⚠️ 影响与例外（T60）：
        - 服务以 SYSTEM 运行：数据/凭据照常读写；
        - 桌面端正常走本机服务 API（服务模式），不直接读 data；本地库模式请把
          ARBITER_DATA_DIR/ARBITER_DB 指向用户自己可写的目录（见 .NOTES）；
        - 本机开发/排查要直接读 data：**提权**执行，或把复制品放到
          ARBITER_DATA_DIR 指向的用户目录；普通用户不再能读 arbiter.db / 渠道文件；
        - 复核脚本 scripts\check-data-acl.ps1：生产 data 收紧后**需管理员**身份才能
          读 ACL；临时目录（owner=当前用户）不受此限。

      可选 -IncludeRepoRoot（**默认关**）：<工作目录> 根与 scripts\ 也收紧。
      这是**开发环境 P0 残余**：收紧后普通用户/agent 不能再往仓库写文件，只有
      管理员或提权任务（如 ArbiterDeploy 部署任务）能写。生产机建议开启；开发机
      保持默认，等部署/交付时再统一跑。

    工作目录推导：-DataDir 的父目录；默认 = 脚本所在仓库根，数据目录 = <仓库根>\data。
    生产部署把脚本放到 <工作目录>\scripts\ 下运行即可识别 data / bin / logs。

    硬约束：**不删除任何文件**，只改 ACL；不加 Authenticated Users 写权限；
    先记录 before（icacls 原样输出），改后记录 after；幂等。

    ⚠️ 必须**管理员**运行才会实际改 ACL（非管理员直接 exit 2，避免「成功并删掉
    当前用户 ACE 自锁」）。-DryRun 不受管理员限制（只读）。

.NOTES
    ⚠️ serve 模式若要让「当前用户」直接写数据目录（SQLite/日志），收紧后普通用户
    对 data 只有「进入/列出」（连读文件都不行）。那种部署请把 ARBITER_DATA_DIR 指向
    用户可写目录，例如：
        $env:ARBITER_DATA_DIR = Join-Path $env:LOCALAPPDATA 'arbiter\data'

    ⚠️ 旧的「只读查看」用法 `arbiter -db E:\task-arbiter-v2\data\arbiter.db ...`（HARDCODE-OK 文档示例）
    在 T37/T60 收紧后会失败：普通用户对 data 只有遍历权限、对库文件没有读权限，
    SQLite 还需要写 -wal/-shm。只读查看请用 `arbiter verify -db <路径>`（提权），
    或把库复制到用户可写目录（或设置 ARBITER_DATA_DIR）再打开。

    ⚠️ 收紧后普通用户仍能读 data\logs 与 data\exports（不含密钥的排查材料），但
    **读不到** arbiter.db、notify-channels.json、凭据文件与 data\backups。

    ⚠️ 本脚本默认**不**对生产目录执行；先 -DryRun 看命令，再由管理员/服务账户执行。

.PARAMETER DataDir
    数据目录。默认从 $PSScriptRoot 推导仓库根 → <仓库根>\data；工作目录取它的父目录。

.PARAMETER DryRun
    只打印将执行的 icacls 命令与当前 ACL，不修改任何 ACL（不需要管理员）。

.PARAMETER VerifyOnly
    只读验收：不改 ACL，转调 scripts\check-data-acl.ps1 并按它的退出码返回
    （0 = 符合基线，1 = 有过宽/缺失权限，2 = 前置条件错误）。
    与 -DryRun 互斥。生产 data 收紧后读 ACL 需要管理员身份（或对临时目录用 owner 身份）。
    本参数就是 PROGRESS/HANDOFF 里写的「harden-data-acl.ps1 -VerifyOnly」入口。

.PARAMETER IncludeRepoRoot
    额外收紧工作目录根与 scripts\（开发环境默认不收紧；生产/交付时再开）。

.PARAMETER Log
    可选日志文件路径；给了就把 before/after/命令输出追加写入（UTF-8 无 BOM）。
    ⚠️ 别指向被收紧的目录（收紧后当前用户失去写权限）。

.EXAMPLE
    powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\harden-data-acl.ps1 -DryRun

.EXAMPLE
    # 管理员执行（生产机，含 bin/logs，可选 -IncludeRepoRoot）
    powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\harden-data-acl.ps1 -IncludeRepoRoot -Log (Join-Path $env:TEMP 'arbiter-acl.log')

.EXITCODES
    0 = 成功（含 DryRun / 幂等重跑）
    2 = 前置条件失败（非管理员、数据目录不存在、没有可处理目标）或 icacls 执行失败
#>
[CmdletBinding()]
param(
    [string]$DataDir = '',
    [switch]$DryRun,
    [switch]$VerifyOnly,
    [switch]$IncludeRepoRoot,
    [string]$Log = ''
)

$ErrorActionPreference = 'Stop'

# 函数在「只作为库被 dot-source」时也要能用（scripts\test-data-acl.ps1 的临时目录验证），
# 所以这两个脚本级变量在函数定义前就初始化；主流程解析完路径后会再覆盖 $script:Log。
$script:DryRun = [bool]$DryRun
$script:Log = ''

# ---------- 基础设施 ----------

function Write-Log {
    param([string]$Message, [string]$Level = 'INFO')
    $line = '[{0}] [{1}] {2}' -f (Get-Date).ToString('yyyy-MM-dd HH:mm:ss'), $Level, $Message
    Write-Host $line
    if ($script:Log) {
        try {
            [IO.File]::AppendAllText($script:Log, $line + "`r`n", (New-Object Text.UTF8Encoding($false)))
        } catch {
            Write-Host ('[WARN] 写日志失败（不影响 ACL 操作）：{0}' -f $_.Exception.Message)
        }
    }
}

# SID 全部动态推导（Windows 内置账户/组的固定 SID），不写死用户名。
$SidSystem = 'S-1-5-18'         # NT AUTHORITY\SYSTEM
$SidAdmins = 'S-1-5-32-544'     # BUILTIN\Administrators
$SidUsers = 'S-1-5-32-545'      # BUILTIN\Users

function Format-Args {
    param([string[]]$ArgList)
    ($ArgList | ForEach-Object {
        if ($_ -match '\s') { '"' + $_ + '"' } else { $_ }
    }) -join ' '
}

# 执行一条 icacls（DryRun 时只打印）。返回 icacls 的退出码。
function Invoke-Icacls {
    param([string[]]$ArgList, [string]$Why)
    $cmdline = 'icacls.exe ' + (Format-Args $ArgList)
    if ($script:DryRun) {
        Write-Log ("[DryRun] " + $cmdline)
        return 0
    }
    Write-Log ("执行：" + $cmdline)
    $output = & icacls.exe @ArgList 2>&1
    $code = $LASTEXITCODE
    foreach ($line in @($output)) {
        if ($null -ne $line -and "$line".Trim() -ne '') {
            Write-Log ("icacls> " + "$line".Trim()) 'DEBUG'
        }
    }
    if ($code -ne 0) {
        Write-Log ("icacls 失败（exit={0}，目的：{1}）" -f $code, $Why) 'ERROR'
    }
    return $code
}

# 打印当前 ACL（只读）。DryRun 与正式执行都先记录 before。
function Show-Acl {
    param([string]$Path, [string]$Tag)
    Write-Log ("当前 ACL（{0}）：{1}" -f $Tag, $Path)
    $output = & icacls.exe $Path 2>&1
    $code = $LASTEXITCODE
    foreach ($line in @($output)) {
        if ($null -ne $line -and "$line".Trim() -ne '') {
            Write-Log ("  " + "$line".Trim()) 'ACL'
        }
    }
    if ($code -ne 0) {
        Write-Log ("读取 ACL 失败（exit={0}）：{1}" -f $code, $Path) 'ERROR'
    }
}

# 清理「非基线」显式 ACE（Authenticated Users / Everyone / 具体用户等）。
#
# /inheritance:r 只去掉**继承来的** ACE；有人手工加过显式授权时会残留，所以这里
# 枚举当前 DACL，把三个基线主体之外的所有 Allow/Deny ACE 都移除（按 SID，不按用户名）。
# 返回失败条数（调用方累加进 $failed）。
function Remove-NonBaselineAces {
    param([string]$Path)
    $baseline = @($SidSystem, $SidAdmins, $SidUsers)
    try {
        $acl = Get-Acl -LiteralPath $Path
    } catch {
        Write-Log ('读取 ACL 失败，跳过非基线清理：{0}：{1}' -f $Path, $_.Exception.Message) 'WARN'
        return 0
    }
    $fail = 0
    $removed = 0
    foreach ($ace in @($acl.Access)) {
        $sid = ''
        try {
            $sid = $ace.IdentityReference.Translate(
                [System.Security.Principal.SecurityIdentifier]).Value
        } catch {
            continue
        }
        if ([string]::IsNullOrEmpty($sid) -or ($baseline -contains $sid)) { continue }
        $perm = if ($ace.AccessControlType -eq
            [System.Security.AccessControl.AccessControlType]::Allow) { '/remove:g' } else { '/remove:d' }
        $code = Invoke-Icacls -ArgList @($Path, $perm, ('*' + $sid)) -Why ('清理非基线 ACE ' + $sid)
        if ($code -ne 0) { $fail++ } else { $removed++ }
    }
    if ($removed -gt 0) {
        Write-Log ('已清理 {0} 条非基线 ACE：{1}' -f $removed, $Path)
    } else {
        Write-Log ('无非基线显式 ACE：{0}' -f $Path) 'SKIP'
    }
    return $fail
}

# 目录基线（T37 + T60）：断继承 + SYSTEM/Administrators 可写 + 按 UsersMode 处理 Users。
#
# UsersMode：
#   Inherit  —— Users (OI)(CI)RX：目录下文件可读（data\logs / data\exports / bin / logs）
#   Traverse —— Users RX（无 OI/CI）：可进入/列出目录，但读不到文件、新建文件不继承 Users
#               （data 根：让 WAL/SHM/notify-channels.json 等新文件天然对 Users 不可读）
#   None     —— 没有 Users ACE：连进入/列出都不行（data\backups：整库副本）
#
# 返回失败命令数（调用方累加进 exit code）；幂等。
function Set-DirectoryBaseline {
    param(
        [string]$Path,
        [string]$UsersMode = 'Inherit'
    )
    if ($UsersMode -notin @('Inherit', 'Traverse', 'None')) {
        throw ('未知 UsersMode：' + $UsersMode)
    }
    Write-Log ('---- 目录：{0}（Users={1}）----' -f $Path, $UsersMode)
    Show-Acl -Path $Path -Tag 'before'

    $fail = 0
    # 1) 断继承（保留显式 ACE，去掉从父目录继承来的权限）。
    $code = Invoke-Icacls -ArgList @($Path, '/inheritance:r') -Why '断继承'
    if ($code -ne 0) { $fail++ }

    # 2) 先清掉三个基线主体已有的显式 ACE。原因：icacls /grant:r 对「同 SID 但继承
    #    标记不同」的旧 ACE 不会稳定替换（实测会并存一条 Users:(OI)(CI)(M) 和一条
    #    Users:(RX)，check 会判 Users 仍有过宽权限），所以先 /remove:g 再按基线授权。
    $code = Invoke-Icacls -ArgList @($Path, '/remove:g',
        ('*' + $SidSystem), ('*' + $SidAdmins), ('*' + $SidUsers)) -Why '清除基线主体旧 ACE'
    if ($code -ne 0) { $fail++ }

    # 3) 用 /grant:r 一次性写入三个内置主体的显式授权（幂等）。
    $grants = @(
        ('*' + $SidSystem + ':(OI)(CI)F'),
        ('*' + $SidAdmins + ':(OI)(CI)F')
    )
    switch ($UsersMode) {
        'Inherit' { $grants += ('*' + $SidUsers + ':(OI)(CI)RX') }
        'Traverse' { $grants += ('*' + $SidUsers + ':RX') }
        'None' { }
    }
    $code = Invoke-Icacls -ArgList (@($Path, '/grant:r') + $grants) -Why ('写入目录基线 ACE（Users=' + $UsersMode + '）')
    if ($code -ne 0) { $fail++ }

    # 3) 清理非基线显式 ACE（断继承只去继承来的；手工加过的显式授权要一并移除）。
    $code = Remove-NonBaselineAces -Path $Path
    if ($code -gt 0) { $fail += $code }

    Show-Acl -Path $Path -Tag 'after'
    return $fail
}

# 敏感文件基线（T60）：断继承 + SYSTEM F + Administrators F，**不给 Users 任何权限**。
#
# 与旧「凭据文件」基线的区别：旧基线给 Users R（交互用户可读），T60 起 data 下的
# 数据库/渠道密钥/凭据文件都不能被普通用户读（含写）。
# 返回失败命令数；幂等。
function Set-SecretFileBaseline {
    param([string]$Path)
    Write-Log ('---- 敏感文件：{0} ----' -f $Path)
    Show-Acl -Path $Path -Tag 'before'

    $fail = 0
    $code = Invoke-Icacls -ArgList @($Path, '/inheritance:r') -Why '敏感文件断继承'
    if ($code -ne 0) { $fail++ }

    # 同目录基线：先清基线主体旧 ACE，避免「同 SID 不同继承标记」的旧授权残留。
    $code = Invoke-Icacls -ArgList @($Path, '/remove:g',
        ('*' + $SidSystem), ('*' + $SidAdmins), ('*' + $SidUsers)) -Why '清除敏感文件旧基线 ACE'
    if ($code -ne 0) { $fail++ }

    $grants = @(
        ('*' + $SidSystem + ':F'),
        ('*' + $SidAdmins + ':F')
    )
    $code = Invoke-Icacls -ArgList (@($Path, '/grant:r') + $grants) -Why '敏感文件基线 ACE（SYSTEM/Administrators）'
    if ($code -ne 0) { $fail++ }

    $code = Remove-NonBaselineAces -Path $Path
    if ($code -gt 0) { $fail += $code }

    Show-Acl -Path $Path -Tag 'after'
    return $fail
}

# 测试钩子：scripts\test-data-acl.ps1 只把本文件当函数库 dot-source（在临时目录上
# 直接调用上面两个函数），设置 ARBITER_DATA_ACL_LIB_ONLY=1 后到此为止，不跑主流程。
# 生产路径不受影响（环境变量默认不存在）。
if ($env:ARBITER_DATA_ACL_LIB_ONLY -eq '1') { return }

# ---------- 参数与前置 ----------

$repoRoot = Split-Path -Parent $PSScriptRoot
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

if (-not [string]::IsNullOrWhiteSpace($Log)) {
    $Log = [IO.Path]::GetFullPath($Log)
    $logDir = Split-Path -Parent $Log
    if ($logDir -and -not (Test-Path -LiteralPath $logDir)) {
        New-Item -ItemType Directory -Force -Path $logDir | Out-Null
    }
    $script:Log = $Log
}

$script:DryRun = [bool]$DryRun

# -VerifyOnly：只读验收（不改 ACL），转调只读复核脚本并透传退出码。
# 放在管理员门禁之前：验收本身不改权限，不需要管理员（但生产 data 收紧后读 ACL 需要，
# 见 .PARAMETER VerifyOnly）。
if ($VerifyOnly) {
    if ($script:DryRun) {
        Write-Log '-VerifyOnly 与 -DryRun 互斥：VerifyOnly 只做验收，DryRun 只打印命令。' 'ERROR'
        exit 2
    }
    $checkScript = Join-Path $PSScriptRoot 'check-data-acl.ps1'
    if (-not (Test-Path -LiteralPath $checkScript -PathType Leaf)) {
        Write-Log ('缺少复核脚本：{0}' -f $checkScript) 'ERROR'
        exit 2
    }
    Write-Log '==== VerifyOnly：只读验收（转调 check-data-acl.ps1，不修改任何 ACL）===='
    $checkArgs = @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', $checkScript, '-DataDir', $DataDir)
    if ($IncludeRepoRoot) { $checkArgs += '-IncludeRepoRoot' }
    & powershell @checkArgs
    exit $LASTEXITCODE
}

# 管理员门禁：不改 ACL 的 DryRun 不受限；实际收紧必须管理员，否则拒绝执行，
# 绝不能出现「已删掉当前用户 ACE、后续命令失败」的半完成状态。
$identity = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = New-Object Security.Principal.WindowsPrincipal($identity)
$isAdmin = $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)

Write-Log '==== task-arbiter 运行目录 ACL 收紧（T37/T60）===='
Write-Log ('工作目录：{0}' -f $workdir)
Write-Log ('数据目录：{0}' -f $DataDir)
Write-Log ('模式：{0}' -f $(if ($script:DryRun) { 'DryRun（只打印，不修改）' } else { '实际执行' }))
Write-Log ('SID：SYSTEM={0} Administrators={1} Users={2}' -f $SidSystem, $SidAdmins, $SidUsers)
Write-Log 'T60 读权限收紧：敏感文件只留 SYSTEM/Administrators；data 根 Users 仅可进入/列出；data\backups 无 Users。'

if (-not $script:DryRun -and -not $isAdmin) {
    Write-Log '拒绝执行：实际收紧 ACL 需要管理员权限（当前不是管理员）。' 'ERROR'
    Write-Log '为什么：收紧会移除当前用户对目录/敏感文件的 ACE；非管理员执行很容易半途失败并自锁。' 'ERROR'
    Write-Log '正确做法：以管理员/服务账户运行；或先 -DryRun 预览 / -VerifyOnly 只读验收。' 'ERROR'
    Write-Log '部署场景：由提权任务（如 ArbiterDeploy）执行，普通用户不可写后部署脚本仍可写。' 'ERROR'
    exit 2
}

# 数据目录必须存在：它既是主目标，也是工作目录推导依据；不存在就明确失败，
# 绝不「猜」到父目录下同名 bin/logs 去做 ACL（可能是别的程序）。
if (-not (Test-Path -LiteralPath $DataDir -PathType Container)) {
    Write-Log ('数据目录不存在：{0}' -f $DataDir) 'ERROR'
    Write-Log '如果只是还没初始化，先启动一次服务/桌面端生成数据目录，或显式传 -DataDir。' 'ERROR'
    exit 2
}

# ---------- 目标收集 ----------
# 目录基线：数据目录相关 + 服务可执行 bin/ 生产日志 logs/；
# -IncludeRepoRoot 时才把工作目录根与 scripts/ 纳入（开发环境默认不收紧）。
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
        Write-Log ('跳过不存在的目录：{0}（{1}）' -f $full, $Why) 'SKIP'
    }
}

# T60：data 根用 Traverse —— Users 可进入/列出，但读不到文件；服务/SYSTEM 新建的
# WAL/SHM、notify-channels.json 等不会继承 Users 读权限。backups 是整库副本 → 无 Users。
Add-DirTarget $DataDir '数据目录（Users 仅可进入/列出；文件不可读）' 'Traverse'
Add-DirTarget (Join-Path $DataDir 'logs') '数据目录/日志（排查材料，本机可读）' 'Inherit'
Add-DirTarget (Join-Path $DataDir 'backups') '数据目录/备份（整库副本，Users 不可读）' 'None'
Add-DirTarget (Join-Path $DataDir '.backup-tmp') '数据目录/备份临时明文（T50 秘密目录，Users 不可读）' 'None'
Add-DirTarget (Join-Path $DataDir 'exports') '数据目录/导出（脱敏导出，本机可读）' 'Inherit'

# P2-1：只有工作目录「看起来是部署根」时才把兄弟 bin/logs 当目标。
# 否则 -DataDir 指向 %TEMP%\xxx 之类的任意目录时，会把 %TEMP%\logs 这种无关目录
# 当成「生产日志」去收紧。判定依据 = <workdir>\bin\arbiter.exe 存在（部署根的唯一硬证据）。
$serviceExe = Join-Path $workdir 'bin\arbiter.exe'
$hasServiceExe = Test-Path -LiteralPath $serviceExe -PathType Leaf
$looksLikeRepo = (Test-Path -LiteralPath (Join-Path $workdir 'go.mod') -PathType Leaf) -and
    (Test-Path -LiteralPath (Join-Path $workdir 'scripts') -PathType Container)
if ($hasServiceExe) {
    Add-DirTarget (Join-Path $workdir 'bin') '服务可执行目录'
    Add-DirTarget (Join-Path $workdir 'logs') '生产日志目录'
} else {
    Write-Log ('跳过 bin/logs：未发现 {0}（-DataDir 的父目录不一定是部署根，不猜兄弟目录）' -f $serviceExe) 'SKIP'
}
if ($IncludeRepoRoot) {
    if ($hasServiceExe -or $looksLikeRepo) {
        Write-Log '⚠️ -IncludeRepoRoot：工作目录根与 scripts\ 也会收紧（开发/agent 写入将需要管理员）。' 'WARN'
        Add-DirTarget $workdir '工作目录根（-IncludeRepoRoot）'
        Add-DirTarget (Join-Path $workdir 'scripts') '脚本目录（-IncludeRepoRoot）'
    } else {
        Write-Log ('跳过 -IncludeRepoRoot：{0} 既没有 bin\arbiter.exe 也不是仓库根（没有 go.mod+scripts），不收紧父目录。' -f $workdir) 'SKIP'
    }
} else {
    Write-Log '工作目录根 / scripts\ 未纳入（默认保护开发写入；生产交付时用 -IncludeRepoRoot）。' 'SKIP'
}

# 敏感文件（存在才处理；文件级 ACE，无 OI/CI）：T60 起对 BUILTIN\Users 完全不可读。
#   - 凭据/密钥：lan-token.txt / force-kill-auth.json / service-addr.json /
#     notify-channels.json（含 Server酱 SendKey）/ backup-key.bin（未来备份密钥）；
#   - 数据库：arbiter.db 与 SQLite 运行时文件 -wal/-shm（可能含最近写入的敏感数据）。
# 这些文件由服务（SYSTEM）创建/重写；桌面端正常走 API，不直接读。
$secretFileNames = @(
    'lan-token.txt',
    'force-kill-auth.json',
    'service-addr.json',
    'notify-channels.json',
    'backup-key.bin'
)
$sensitiveFileNames = @('arbiter.db', 'arbiter.db-wal', 'arbiter.db-shm', 'arbiter.db-journal')
$fileTargets = New-Object System.Collections.ArrayList
foreach ($name in $secretFileNames) {
    $path = Join-Path $DataDir $name
    if (Test-Path -LiteralPath $path -PathType Leaf) {
        [void]$fileTargets.Add([pscustomobject]@{ Path = $path; Why = '凭据/密钥文件' })
    } else {
        Write-Log ('跳过不存在的凭据/密钥文件：{0}' -f $path) 'SKIP'
    }
}
foreach ($name in $sensitiveFileNames) {
    $path = Join-Path $DataDir $name
    if (Test-Path -LiteralPath $path -PathType Leaf) {
        [void]$fileTargets.Add([pscustomobject]@{ Path = $path; Why = '敏感数据库文件' })
    } else {
        Write-Log ('跳过不存在的数据库文件：{0}' -f $path) 'SKIP'
    }
}

if ($dirTargets.Count -eq 0 -and $fileTargets.Count -eq 0) {
    Write-Log ('没有任何可处理目标（数据目录 {0} 不存在？）。' -f $DataDir) 'ERROR'
    Write-Log '如果只是还没初始化，先启动一次服务/桌面端生成数据目录，或显式传 -DataDir。' 'ERROR'
    exit 2
}

Write-Log ('目标：{0} 个目录、{1} 个敏感/凭据文件。' -f $dirTargets.Count, $fileTargets.Count)

$failed = 0

# ---------- 目录：断继承 + 基线 ACE（Users 模式见 Add-DirTarget 调用处） ----------
foreach ($item in $dirTargets) {
    $code = Set-DirectoryBaseline -Path $item.Path -UsersMode $item.UsersMode
    if ($code -gt 0) { $failed += $code }
}

# ---------- 敏感/凭据文件：文件级 SYSTEM/Administrators，无 Users ----------
foreach ($item in $fileTargets) {
    Write-Log ('目标类型：{0}' -f $item.Why)
    $code = Set-SecretFileBaseline -Path $item.Path
    if ($code -gt 0) { $failed += $code }
}

# ---------- 收尾提示 ----------
Write-Log '==== 完成 ===='
if ($script:DryRun) {
    Write-Log 'DryRun 完成：以上命令未实际执行。确认无误后由管理员去掉 -DryRun 再跑。'
}
Write-Log ('提示：T60 收紧后普通用户读不到 arbiter.db / notify-channels.json / 凭据文件 / ' +
    'data\backups；本机开发/排查请提权，或把数据复制到 ARBITER_DATA_DIR 指向的用户目录。')
Write-Log ('提示：serve/桌面本地库模式若需用「当前用户」读写数据目录，请设置 ARBITER_DATA_DIR ' +
    '指向用户可写目录，例如：$env:ARBITER_DATA_DIR = Join-Path $env:LOCALAPPDATA ''arbiter\data''。' +
    '正常生产用服务模式时桌面端只走 API，不直接读 data。')
Write-Log '提示：只读复核用 scripts\check-data-acl.ps1 或本脚本 -VerifyOnly（发现过宽/缺失权限返回非 0）。'
Write-Log '提示：部署脚本需要写 bin/ 时，由 ArbiterDeploy 等提权任务执行（普通用户收紧后不可写）。'

if ($failed -gt 0) {
    Write-Log ('有 {0} 条 icacls 命令失败：请确认以管理员/服务账户运行，并检查目标是否被占用。' -f $failed) 'ERROR'
    exit 2
}
exit 0
