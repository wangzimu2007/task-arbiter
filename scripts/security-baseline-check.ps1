<#
  security-baseline-check.ps1 —— 只读检查本机 task-arbiter 的安全基线（T68）

  用途：
    发版/部署前后、事故初查时，一条命令看清「本机安全基线」是否成立：
      服务账号 / 监听地址 / 数据目录 ACL / 令牌与渠道文件权限 /
      日志与备份目录 / Windows Defender 状态 / 当前安全档位 / 产物签名状态。
    输出 PASS / WARN / FAIL，FAIL 表示与基线不符（或无法证明相符）。

  谁调：
    人（管理员或普通用户）；发版评审（docs/SECURITY-REVIEW-CHECKLIST.md）；
    事故响应（docs/SECURITY-RUNBOOK.md §0）。

  硬约束：
    **只读**。不改 ACL、不写文件、不启停服务、不改设置；唯一副作用是 GET 本机 API。
    不写死本机绝对路径：工作目录/数据目录/端口从参数、环境变量、SCM 服务配置、
    ProgramData 发布文件推导。

  参数：
    -DataDir <path>       数据目录（默认：$env:ARBITER_DATA_DIR → 服务 -db 的父目录 →
                          <-WorkDir>\data）
    -WorkDir <path>       工作目录（默认：SCM 服务 -workdir → 本脚本上一级）
    -Port <int>           服务端口（默认：服务 -addr 字面量 → ProgramData service-addr.json →
                          数据目录 addr.txt → 8787）
    -ServiceName <name>   SCM 服务名，默认 TaskArbiterV2
    -ApiBase <url>        API 基址（默认 http://127.0.0.1:<Port>）
    -IncludeRepoRoot      传给 check-data-acl.ps1：连仓库根/scripts 一起校验（生产建议）
    -Json                 机器可读输出（CI/评审单留证）

  输出：
    逐项 [PASS]/[WARN]/[FAIL] + 汇总 + 结论；-Json 时输出结构化 JSON。
    令牌/密钥值绝不打印（只检查文件权限与存在性）。

  退出码：
    0 = 无 FAIL（可能有 WARN，需逐条看说明）
    1 = 至少一项 FAIL（与基线不符 / 无法证明）
    2 = 参数或运行环境错误（无法定位数据目录等致命问题）

  依赖：
    Windows PowerShell 5.1（运行时约定）；get-Acl / Get-NetTCPConnection /
    Get-CimInstance / Get-AuthenticodeSignature 为系统自带；Windows Defender 取不到时降级 WARN。
    check-data-acl.ps1 存在时委托它做 ACL 强校验（它需要管理员才能读生产 ACL；
    非管理员会降级为 WARN，而不是假装通过）。

  已知坑：
    - 生产 data 在 T60 收紧后普通用户读不到 secret 文件内容，但**读 ACL**通常仍可；
      读不到 ACL 时本脚本给 WARN（不会 FAIL），要强校验请用管理员跑 -Json 并存证。
    - 未签名是当前已知缺口（T65）：产物签名检查给 WARN 而不是 FAIL；
      「已签名但无效」才是 FAIL。
    - 端口用 auto 的服务：真实端口看 ProgramData\arbiter\service-addr.json（服务停止时会删）。
    - 本脚本不替 check-data-acl.ps1 做完整判定；两者结论不一致时以 check-data-acl 为准。
#>
[CmdletBinding()]
param(
    [string]$DataDir = '',
    [string]$WorkDir = '',
    [int]$Port = 0,
    [string]$ServiceName = 'TaskArbiterV2',
    [string]$ApiBase = '',
    [switch]$IncludeRepoRoot,
    [switch]$Json
)

$ErrorActionPreference = 'Continue'

if ($Port -lt 0 -or $Port -gt 65535) {
    Write-Host "参数错误：-Port 必须在 1..65535（或 0=自动）" -ForegroundColor Red
    exit 2
}

$repoRoot = Split-Path -Parent $PSScriptRoot
$programData = $env:ProgramData
if (-not $programData) { $programData = [Environment]::GetFolderPath('CommonApplicationData') }
$programDataArbiter = ''
if ($programData) { $programDataArbiter = Join-Path $programData 'arbiter' }

$checks = New-Object System.Collections.ArrayList

function Add-Check([string]$Item, [string]$Status, [string]$Detail) {
    $null = $checks.Add([pscustomobject]@{ item = $Item; status = $Status; detail = $Detail })
}

function Write-CheckLine([string]$Item, [string]$Status, [string]$Detail) {
    $tag = '[' + $Status + ']'
    $color = 'Gray'
    if ($Status -eq 'PASS') { $color = 'Green' }
    elseif ($Status -eq 'WARN') { $color = 'Yellow' }
    elseif ($Status -eq 'FAIL') { $color = 'Red' }
    Write-Host ($tag.PadRight(7) + $Item.PadRight(14) + ' : ' + $Detail) -ForegroundColor $color
}

# ---------- 只读 API 访问（严格模式下自动带 ProgramData 令牌副本；令牌不打印） ----------
function Get-ProgramDataToken {
    if (-not $programDataArbiter) { return $null }
    $p = Join-Path $programDataArbiter 'lan-token.txt'
    try {
        if (Test-Path -LiteralPath $p) {
            $t = (Get-Content -LiteralPath $p -Raw -ErrorAction Stop).Trim()
            if ($t) { return $t }
        }
    } catch { }
    return $null
}

function Invoke-ArbiterJson([string]$Path) {
    $uri = $ApiBase.TrimEnd('/') + $Path
    try {
        return Invoke-RestMethod -Uri $uri -Method Get -TimeoutSec 3 -ErrorAction Stop
    } catch { }
    $token = Get-ProgramDataToken
    if ($token) {
        try {
            return Invoke-RestMethod -Uri $uri -Method Get -TimeoutSec 3 `
                -Headers @{ 'X-Arbiter-Token' = $token } -ErrorAction Stop
        } catch { }
    }
    return $null
}

# ---------- 路径/端口推导（不写死本机路径） ----------
function Get-ServiceCommandLine([string]$Name) {
    try {
        $svc = Get-CimInstance Win32_Service -Filter ("Name='" + $Name + "'") -ErrorAction Stop
        if ($svc) { return [string]$svc.PathName }
    } catch { }
    return ''
}

function Get-ArgValue([string]$CommandLine, [string]$Name) {
    if (-not $CommandLine) { return '' }
    $pattern = '(?i)' + [regex]::Escape($Name) + '\s+(?:"([^"]+)"|(\S+))'
    $m = [regex]::Match($CommandLine, $pattern)
    if (-not $m.Success) { return '' }
    if ($m.Groups[1].Success) { return $m.Groups[1].Value }
    return $m.Groups[2].Value
}

function Resolve-DataDir([string]$cl) {
    if ($DataDir) { return $DataDir }
    if ($env:ARBITER_DATA_DIR) { return $env:ARBITER_DATA_DIR }
    $wd = $WorkDir
    if (-not $wd) { $wd = Get-ArgValue $cl '-workdir' }
    if (-not $wd) { $wd = $repoRoot }
    $db = Get-ArgValue $cl '-db'
    if ($db) {
        $p = $db
        if (-not [IO.Path]::IsPathRooted($p)) { $p = Join-Path $wd $p }
        try { return (Split-Path -Parent ([IO.Path]::GetFullPath($p))) } catch { }
    }
    return (Join-Path $wd 'data')
}

function Resolve-WorkDir([string]$cl) {
    if ($WorkDir) { return $WorkDir }
    $wd = Get-ArgValue $cl '-workdir'
    if ($wd) { return $wd }
    return $repoRoot
}

function Resolve-Port([string]$cl, [string]$dataDir) {
    if ($Port -gt 0) { return $Port }
    $addr = Get-ArgValue $cl '-addr'
    if ($addr -and $addr -ne 'auto') {
        $m = [regex]::Match($addr, ':(\d+)$')
        if ($m.Success) { return [int]$m.Groups[1].Value }
    }
    # ProgramData 发布文件（base/addr 字段）
    if ($programDataArbiter) {
        $p = Join-Path $programDataArbiter 'service-addr.json'
        try {
            if (Test-Path -LiteralPath $p) {
                $pub = Get-Content -LiteralPath $p -Raw | ConvertFrom-Json
                if ($pub.addr -and ($pub.addr -match ':(\d+)$')) { return [int]$Matches[1] }
            }
        } catch { }
    }
    # 数据目录 addr.txt（"host:port"）
    if ($dataDir) {
        $p = Join-Path $dataDir 'addr.txt'
        try {
            if (Test-Path -LiteralPath $p) {
                $a = (Get-Content -LiteralPath $p -Raw -ErrorAction Stop).Trim()
                if ($a -match ':(\d+)$') { return [int]$Matches[1] }
            }
        } catch { }
    }
    return 8787
}

# ---------- ACL 辅助（只读） ----------
function Get-AccessRules([string]$Path) {
    try {
        if (-not (Test-Path -LiteralPath $Path)) { return $null }
        $acl = Get-Acl -LiteralPath $Path -ErrorAction Stop
        return @($acl.Access)
    } catch {
        return $null
    }
}

function Test-BroadPrincipal([string]$Identity) {
    if (-not $Identity) { return $false }
    return ($Identity -match '(?i)(\\Users$|^Users$|Authenticated Users|Everyone|S-1-1-0|S-1-5-11|S-1-5-32-545)')
}

function Get-RightsText($Rule) {
    try { return [string]$Rule.FileSystemRights } catch { return '' }
}

function Test-AnyBroadAce([object[]]$Rules) {
    if (-not $Rules) { return $false }
    foreach ($r in $Rules) {
        if ($r.AccessControlType -eq 'Allow' -and (Test-BroadPrincipal ([string]$r.IdentityReference))) {
            $rights = Get-RightsText $r
            if ($rights) { return $true }
        }
    }
    return $false
}

function Test-BroadWriteAce([object[]]$Rules) {
    if (-not $Rules) { return $false }
    foreach ($r in $Rules) {
        if ($r.AccessControlType -ne 'Allow') { continue }
        if (-not (Test-BroadPrincipal ([string]$r.IdentityReference))) { continue }
        $rights = Get-RightsText $r
        if ($rights -match '(?i)Write|Modify|FullControl|Delete|TakeOwnership|ChangePermissions|CreateFiles|AppendData') {
            return $true
        }
    }
    return $false
}

function Get-BriefOutput([string]$Text, [int]$Max = 220) {
    if (-not $Text) { return '' }
    $t = ($Text -replace '\s+', ' ').Trim()
    if ($t.Length -gt $Max) { return $t.Substring(0, $Max) + '…' }
    return $t
}

# ---------- 1) 服务账号 / 状态 ----------
$svcCmd = Get-ServiceCommandLine $ServiceName
$svcInfo = $null
try { $svcInfo = Get-CimInstance Win32_Service -Filter ("Name='" + $ServiceName + "'") -ErrorAction Stop } catch { }

if (-not $svcInfo) {
    Add-Check '服务账号' 'WARN' ("SCM 服务 '$ServiceName' 不存在：本机可能未装服务（用 -ServiceName 指定），跳过账号/状态检查")
    Add-Check '服务状态' 'WARN' '服务不存在'
} else {
    $acct = [string]$svcInfo.StartName
    if ($acct -eq 'LocalSystem' -or $acct -match '(?i)^NT AUTHORITY\\SYSTEM$') {
        Add-Check '服务账号' 'PASS' 'LocalSystem（当前生产基线；专用账号方案见 docs/SERVICE-ACCOUNT.md）'
    } elseif (-not $acct) {
        Add-Check '服务账号' 'WARN' '读不到 StartName'
    } else {
        Add-Check '服务账号' 'WARN' ("非 LocalSystem：$acct —— 属计划中的专用账号方案，需按 docs/SERVICE-ACCOUNT.md 完成 ACL/DPAPI/强杀语义验证后才算通过")
    }
    if ([string]$svcInfo.State -eq 'Running') {
        Add-Check '服务状态' 'PASS' ('Running；pid=' + $svcInfo.ProcessId)
    } else {
        Add-Check '服务状态' 'WARN' ('State=' + $svcInfo.State + '（服务未运行，API/端口检查可能失败）')
    }
}

$resolvedWorkDir = Resolve-WorkDir $svcCmd
$resolvedDataDir = Resolve-DataDir $svcCmd
$resolvedPort = Resolve-Port $svcCmd $resolvedDataDir
if (-not $ApiBase) { $ApiBase = 'http://127.0.0.1:' + $resolvedPort }

# ---------- 2) 监听地址 ----------
$listeners = @()
try {
    $listeners = @(Get-NetTCPConnection -State Listen -ErrorAction Stop |
        Where-Object { $_.LocalPort -eq $resolvedPort })
} catch { }

if ($listeners.Count -eq 0) {
    Add-Check '监听地址' 'WARN' ("端口 " + $resolvedPort + " 无监听（服务未运行/端口不对；用 -Port 指定）")
} else {
    $addrs = @($listeners | ForEach-Object { [string]$_.LocalAddress } | Sort-Object -Unique)
    $nonLoop = @($addrs | Where-Object { $_ -notmatch '^(127\.|::1$)' })
    $presetsForListen = Invoke-ArbiterJson '/api/security/presets'
    $lanAccess = $null
    if ($presetsForListen -and $presetsForListen.settings) { $lanAccess = $presetsForListen.settings.lanAccess }
    if ($nonLoop.Count -eq 0) {
        Add-Check '监听地址' 'PASS' ("仅回环：" + ($addrs -join ', ') + ':' + $resolvedPort)
    } elseif ($lanAccess -eq $true) {
        Add-Check '监听地址' 'WARN' ("非回环绑定（" + ($addrs -join ', ') + "）：lanAccess=true 时预期；确认防火墙只对专用网络放行、令牌未外泄")
    } elseif ($lanAccess -eq $false) {
        Add-Check '监听地址' 'FAIL' ("非回环绑定（" + ($addrs -join ', ') + "）但 lanAccess=false：配置异常或被改，应只绑 127.0.0.1")
    } else {
        Add-Check '监听地址' 'WARN' ("非回环绑定（" + ($addrs -join ', ') + "），且读不到 lanAccess 设置，无法判定是否预期")
    }
}

# ---------- 3) 数据目录 ACL（委托 check-data-acl.ps1 做基线判定） ----------
$aclScript = Join-Path $PSScriptRoot 'check-data-acl.ps1'
$dataDirExists = $false
try { $dataDirExists = Test-Path -LiteralPath $resolvedDataDir } catch { }

if (-not $dataDirExists) {
    Add-Check '数据目录 ACL' 'WARN' ("数据目录不存在：" + $resolvedDataDir + "（未初始化；用 -DataDir 指定）")
} elseif (Test-Path -LiteralPath $aclScript) {
    # 注意：必须用哈希表 splat（数组 splat 会把 '-DataDir' 当位置参数值传进去）。
    # 又因为 check-data-acl.ps1 用 Write-Host 输出（PS5.1 无法用管道捕获），这里起
    # 子 powershell 进程跑，拿它的 stdout + 退出码；子进程同样只读。
    $aclOut = ''
    $aclCode = -1
    try {
        $aclCmd = '& ' + "'" + $aclScript + "'" + ' -DataDir ' + "'" + $resolvedDataDir + "'"
        if ($IncludeRepoRoot) { $aclCmd += ' -IncludeRepoRoot' }
        $aclOut = & powershell -NoProfile -ExecutionPolicy Bypass -Command $aclCmd 2>&1 | Out-String
        $aclCode = $LASTEXITCODE
    } catch {
        $aclOut = $_.Exception.Message
        $aclCode = -1
    }
    $aclHints = @(($aclOut -split "\r?\n") | Where-Object { $_ -match 'VIOLATION|违规|检查了|FAIL' } |
        Select-Object -First 3)
    $aclBrief = Get-BriefOutput (($aclHints -join ' ; ')) 260
    if ($aclCode -eq 0) {
        Add-Check '数据目录 ACL' 'PASS' 'check-data-acl.ps1 exit 0（T37/T60 基线符合）'
    } elseif ($aclCode -eq 1) {
        Add-Check '数据目录 ACL' 'FAIL' ('check-data-acl.ps1 exit 1：' + ($aclBrief))
    } elseif ($aclCode -eq 2) {
        Add-Check '数据目录 ACL' 'WARN' ('check-data-acl.ps1 exit 2（需管理员或路径不可解析）：' + ($aclBrief))
    } else {
        Add-Check '数据目录 ACL' 'WARN' ('check-data-acl.ps1 执行异常（code=' + $aclCode + '）：' + ($aclBrief))
    }
} else {
    Add-Check '数据目录 ACL' 'WARN' ('找不到 check-data-acl.ps1（' + $aclScript + '），无法做基线判定')
}

# ---------- 4) 秘密文件权限（数据目录：Users 任何权限 = FAIL；T60） ----------
function Add-SecretFileCheck([string]$Item, [string]$Path, [string]$MissingDetail) {
    if (-not (Test-Path -LiteralPath $Path)) {
        Add-Check $Item 'WARN' $MissingDetail
        return
    }
    $rules = Get-AccessRules $Path
    if ($null -eq $rules) {
        Add-Check $Item 'WARN' ("无法读取 ACL（需管理员？）：" + $Path)
        return
    }
    if (Test-AnyBroadAce $rules) {
        $who = @($rules | Where-Object {
                $_.AccessControlType -eq 'Allow' -and (Test-BroadPrincipal ([string]$_.IdentityReference))
            } | ForEach-Object { [string]$_.IdentityReference } | Sort-Object -Unique)
        Add-Check $Item 'FAIL' ("宽泛主体仍有权限（T60 基线要求没有 Users/R）：" + ($who -join ', '))
        return
    }
    Add-Check $Item 'PASS' '无 Users/Authenticated Users/Everyone ACE（T60 基线）'
}

Add-SecretFileCheck '局域网令牌' (Join-Path $resolvedDataDir 'lan-token.txt') `
    '数据目录无 lan-token.txt（未开局域网/严格模式时正常）'
Add-SecretFileCheck '强杀密码文件' (Join-Path $resolvedDataDir 'force-kill-auth.json') `
    '未配置强杀密码（功能默认关，正常）'
Add-SecretFileCheck '通知渠道文件' (Join-Path $resolvedDataDir 'notify-channels.json') `
    '未配置通知渠道（默认不发，正常）'

# ProgramData 机器级令牌副本：预期 SYSTEM/Admins 全权 + Users 只读；Users 可写 = FAIL
$sharedToken = ''
if ($programDataArbiter) { $sharedToken = Join-Path $programDataArbiter 'lan-token.txt' }
if ($sharedToken -and (Test-Path -LiteralPath $sharedToken)) {
    $rules = Get-AccessRules $sharedToken
    if ($null -eq $rules) {
        Add-Check '令牌共享副本' 'WARN' '无法读取 ACL（需管理员？）'
    } elseif (Test-BroadWriteAce $rules) {
        Add-Check '令牌共享副本' 'FAIL' ('ProgramData 令牌副本对宽泛主体可写（可被替换）：' + $sharedToken)
    } elseif (Test-AnyBroadAce $rules) {
        Add-Check '令牌共享副本' 'PASS' 'ProgramData 副本对 Users 只读（严格模式交互读取所需）'
    } else {
        Add-Check '令牌共享副本' 'WARN' 'ProgramData 副本没有 Users 读权限：严格模式下交互脚本可能读不到令牌'
    }
} else {
    Add-Check '令牌共享副本' 'WARN' '无 ProgramData\arbiter\lan-token.txt（服务未开严格模式/未生成时正常）'
}

# ---------- 5) 日志 / 备份目录 ----------
$backupsDir = Join-Path $resolvedDataDir 'backups'
if (Test-Path -LiteralPath $backupsDir) {
    $rules = Get-AccessRules $backupsDir
    if ($null -eq $rules) {
        Add-Check '备份目录' 'WARN' '无法读取 ACL（需管理员？）'
    } elseif (Test-AnyBroadAce $rules) {
        Add-Check '备份目录' 'FAIL' '备份目录对宽泛主体可读/可写（备份=整库副本，T60 要求无 Users）'
    } else {
        Add-Check '备份目录' 'PASS' '无 Users ACE（备份与主库同级敏感）'
    }
} else {
    Add-Check '备份目录' 'WARN' '尚无备份目录/备份（未启用或未做过手动备份）'
}

$logDirChecks = @(
    @{ name = '数据目录日志'; path = (Join-Path $resolvedDataDir 'logs') },
    @{ name = '工作目录日志'; path = (Join-Path $resolvedWorkDir 'logs') }
)
foreach ($lc in $logDirChecks) {
    if (-not (Test-Path -LiteralPath $lc.path)) {
        Add-Check $lc.name 'WARN' ('目录不存在：' + $lc.path)
        continue
    }
    $rules = Get-AccessRules $lc.path
    if ($null -eq $rules) {
        Add-Check $lc.name 'WARN' '无法读取 ACL（需管理员？）'
    } elseif (Test-BroadWriteAce $rules) {
        Add-Check $lc.name 'FAIL' '日志目录对宽泛主体可写（可被塞/删日志）'
    } else {
        Add-Check $lc.name 'PASS' '存在且宽泛主体只读（排查材料，T37 基线）'
    }
}

# ---------- 6) Windows Defender 状态 ----------
$mp = $null
try { $mp = Get-MpComputerStatus -ErrorAction Stop } catch { }
if (-not $mp) {
    Add-Check 'Defender' 'WARN' 'Get-MpComputerStatus 不可用（无 Defender/被策略禁用/权限不足）'
} elseif ($mp.RealTimeProtectionEnabled -and $mp.AntivirusEnabled) {
    Add-Check 'Defender' 'PASS' ('实时保护开启；AntivirusEnabled=True')
} else {
    Add-Check 'Defender' 'WARN' ('实时保护/Antivirus 未开启：RealTimeProtection=' + $mp.RealTimeProtectionEnabled + '，Antivirus=' + $mp.AntivirusEnabled + '（若用第三方 AV 请记录）')
}

# ---------- 7) 当前安全档位（GET /api/security/presets） ----------
$presets = Invoke-ArbiterJson '/api/security/presets'
if (-not $presets) {
    Add-Check '安全档位' 'WARN' ('API 不可达（' + $ApiBase + '）：服务未运行/端口不对/严格模式缺令牌')
} else {
    $current = [string]$presets.current
    $label = [string]$presets.currentLabel
    $ai = ''
    $strict = $null
    $lan = $null
    if ($presets.settings) {
        $ai = [string]$presets.settings.aiAccessMode
        $strict = $presets.settings.localAuthRequired
        $lan = $presets.settings.lanAccess
    }
    $triad = 'aiAccessMode=' + $ai + ', localAuthRequired=' + $strict + ', lanAccess=' + $lan
    switch ($current) {
        'local-readonly' { Add-Check '安全档位' 'PASS' ('local-readonly（推荐默认）；' + $triad) }
        'offline' { Add-Check '安全档位' 'PASS' ('offline（最严；本机脚本需令牌）；' + $triad) }
        'local-write' { Add-Check '安全档位' 'WARN' ('local-write：AI 代理可写本机数据；' + $triad) }
        'lan-readonly' { Add-Check '安全档位' 'WARN' ('lan-readonly：局域网开放（只读≠防外泄）；' + $triad) }
        'lan-write' { Add-Check '安全档位' 'WARN' ('lan-write：局域网开放且可写，令牌泄露=控制权；' + $triad) }
        default { Add-Check '安全档位' 'WARN' ('custom（' + $label + '）：当前组合不在预设表；' + $triad) }
    }
    if ($ai -eq 'readwrite' -and $current -ne 'lan-write' -and $current -ne 'local-write') {
        Add-Check '访问模式偏离' 'WARN' 'aiAccessMode=readwrite 但不在可写档位：确认是否为有意的显式覆盖'
    }
}

# ---------- 8) 产物签名（T65；未签名=WARN 已知缺口，签名无效=FAIL） ----------
function Add-SignatureCheck([string]$Item, [string]$Path) {
    if (-not (Test-Path -LiteralPath $Path)) {
        Add-Check $Item 'WARN' ('文件不存在，无法验证：' + $Path)
        return
    }
    try {
        $sig = Get-AuthenticodeSignature -LiteralPath $Path -ErrorAction Stop
    } catch {
        Add-Check $Item 'WARN' ('签名读取失败：' + $_.Exception.Message)
        return
    }
    $status = [string]$sig.Status
    if ($status -eq 'Valid') {
        $subject = ''
        if ($sig.SignerCertificate) { $subject = [string]$sig.SignerCertificate.Subject }
        $ts = '无时间戳'
        if ($sig.TimeStamperCertificate) { $ts = '含时间戳' }
        Add-Check $Item 'PASS' ('签名有效（' + $ts + '）：' + (Get-BriefOutput $subject 120))
    } elseif ($status -eq 'NotSigned') {
        Add-Check $Item 'WARN' '未签名（已知缺口 T65：无证书；发布说明需如实告知 SmartScreen 可能告警）'
    } else {
        Add-Check $Item 'FAIL' ('签名状态=' + $status + '（不是 NotSigned，说明签名坏/被改/不受信任）')
    }
}

$svcExe = Join-Path (Join-Path $resolvedWorkDir 'bin') 'arbiter.exe'
Add-SignatureCheck '服务二进制签名' $svcExe

$desktopExe = ''
if ($programDataArbiter) {
    $pinPath = Join-Path $programDataArbiter 'desktop-exe.json'
    try {
        if (Test-Path -LiteralPath $pinPath) {
            $pin = Get-Content -LiteralPath $pinPath -Raw | ConvertFrom-Json
            if ($pin.path) { $desktopExe = [string]$pin.path }
        }
    } catch { }
}
if (-not $desktopExe -and $env:ProgramFiles) {
    $desktopExe = Join-Path $env:ProgramFiles 'arbiter\arbiter.exe'
}
Add-SignatureCheck '桌面端签名' $desktopExe

# ---------- 汇总 ----------
$pass = @($checks | Where-Object { $_.status -eq 'PASS' }).Count
$warn = @($checks | Where-Object { $_.status -eq 'WARN' }).Count
$fail = @($checks | Where-Object { $_.status -eq 'FAIL' }).Count
$verdict = 'PASS'
if ($fail -gt 0) { $verdict = 'FAIL' } elseif ($warn -gt 0) { $verdict = 'PASS-WITH-WARN' }

if (-not $Json) {
    Write-Host ''
    Write-Host 'task-arbiter 安全基线自检（只读，T68）' -ForegroundColor Cyan
    Write-Host ('工作目录 : ' + $resolvedWorkDir)
    Write-Host ('数据目录 : ' + $resolvedDataDir)
    Write-Host ('服务     : ' + $ServiceName + '；API ' + $ApiBase + '（端口 ' + $resolvedPort + '）')
    Write-Host ('时间     : ' + (Get-Date -Format 'yyyy-MM-dd HH:mm:ss'))
    Write-Host ('-' * 78)
    foreach ($c in $checks) { Write-CheckLine $c.item $c.status $c.detail }
    Write-Host ('-' * 78)
    Write-Host ('汇总: PASS ' + $pass + ' / WARN ' + $warn + ' / FAIL ' + $fail) -ForegroundColor Cyan
    if ($verdict -eq 'FAIL') {
        Write-Host '结论: FAIL —— 与安全基线不符或无法证明，处置见 docs/SECURITY-RUNBOOK.md' -ForegroundColor Red
    } elseif ($verdict -eq 'PASS-WITH-WARN') {
        Write-Host '结论: PASS-WITH-WARN —— 无 FAIL；WARN 需逐条确认（未签名/无备份等可能是已知状态）' -ForegroundColor Yellow
    } else {
        Write-Host '结论: PASS' -ForegroundColor Green
    }
} else {
    $payload = [pscustomobject]@{
        time      = (Get-Date -Format 'o')
        service   = $ServiceName
        workDir   = $resolvedWorkDir
        dataDir   = $resolvedDataDir
        apiBase   = $ApiBase
        port      = $resolvedPort
        checks    = @($checks)
        summary   = [pscustomobject]@{ pass = $pass; warn = $warn; fail = $fail }
        verdict   = $verdict
    }
    $payload | ConvertTo-Json -Depth 6
}

if ($fail -gt 0) { exit 1 }
exit 0
