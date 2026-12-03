<#
  test-data-acl.ps1 —— T60 ACL 收紧的**临时目录**验证（不碰生产 data、不改任何生产 ACL）。

  验证内容：
    1) 不安全基线（Users 可写/可读）会被 check-data-acl.ps1 判违规（exit 1）；
    2) harden-data-acl.ps1 -DryRun 只打印、不修改 ACL；
    3) 用 harden 的基线函数在临时目录实际收紧后，check-data-acl.ps1 exit 0；
    4) 敏感文件（arbiter.db / notify-channels.json / 凭据）普通用户读不到；
       目录里新建的文件也不继承 Users 读权限（模拟 SQLite 新建 -wal / 渠道原子重写）；
    5) 基线幂等：重复收紧后仍 exit 0；
    6) 人为把 notify-channels.json 改回 Users 可读 → check 必须 exit 1（读权限也检查）；
    7) harden-data-acl.ps1 -VerifyOnly 在合规目录 exit 0、在违规目录 exit 1。

  实现说明：
    - 非管理员无法实际跑 harden 主流程（脚本设计为必须提权），所以这里用
      ARBITER_DATA_ACL_LIB_ONLY=1 dot-source 出 Set-DirectoryBaseline /
      Set-SecretFileBaseline 两个函数，在临时目录（owner = 当前用户）上直接调用；
      生产路径不受影响（主流程有管理员门禁）。
    - 临时目录里的文件 owner 是当前用户：即使没有 Users ACE，owner 仍有隐性
      READ_CONTROL/WRITE_DAC，所以脚本可以复核/还原 ACL；清理前会先把 ACL 放宽。

  用法：powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\test-data-acl.ps1
  退出码：0 全部通过 / 1 有失败
#>
$ErrorActionPreference = 'Stop'

$hardenScript = Join-Path $PSScriptRoot 'harden-data-acl.ps1'
$checkScript = Join-Path $PSScriptRoot 'check-data-acl.ps1'
if (-not (Test-Path -LiteralPath $hardenScript -PathType Leaf)) { throw ('缺少 ' + $hardenScript) }
if (-not (Test-Path -LiteralPath $checkScript -PathType Leaf)) { throw ('缺少 ' + $checkScript) }

# 把 harden 当函数库载入（它自己看到 ARBITER_DATA_ACL_LIB_ONLY=1 就只定义函数、不跑主流程）。
$env:ARBITER_DATA_ACL_LIB_ONLY = '1'
try {
    . $hardenScript
} finally {
    Remove-Item Env:ARBITER_DATA_ACL_LIB_ONLY -ErrorAction SilentlyContinue
}

$failures = 0
# BUILTIN\Users 的固定 SID（测试里造「不安全基线」用；与 harden/check 同一常量）。
$SidUsers = 'S-1-5-32-545'
function Assert-True([bool]$cond, [string]$what) {
    if ($cond) {
        Write-Host ('[OK] ' + $what) -ForegroundColor Green
    } else {
        Write-Host ('[FAIL] ' + $what) -ForegroundColor Red
        $script:failures++
    }
}

# Run-Check 跑只读复核脚本（显式 -DataDir 临时目录），返回退出码。
# 失败时回显 check 输出，方便定位违规项（成功时保持安静）。
function Run-Check([string]$dataDir, [switch]$RepoRoot) {
    $cliArgs = @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', $checkScript, '-DataDir', $dataDir)
    if ($RepoRoot) { $cliArgs += '-IncludeRepoRoot' }
    $out = & powershell @cliArgs 2>&1
    $code = $LASTEXITCODE
    if ($code -ne 0) {
        Write-Host ('[check exit=' + $code + '] ' + (($out | Out-String).Trim())) -ForegroundColor DarkYellow
    }
    return $code
}

# Run-HardenVerify 跑 harden -VerifyOnly（校验它确实转调 check 并透传退出码）。
function Run-HardenVerify([string]$dataDir) {
    $out = & powershell -NoProfile -ExecutionPolicy Bypass -File $hardenScript -DataDir $dataDir -VerifyOnly 2>&1
    $code = $LASTEXITCODE
    if ($code -ne 0) {
        Write-Host ('[harden -VerifyOnly exit=' + $code + '] ' + (($out | Out-String).Trim())) -ForegroundColor DarkYellow
    }
    return $code
}

$root = Join-Path $env:TEMP ('arbiter-acl-test-' + [guid]::NewGuid().ToString('N').Substring(0, 8))
$data = Join-Path $root 'data'
$allDirs = New-Object System.Collections.ArrayList
$allFiles = New-Object System.Collections.ArrayList

try {
    New-Item -ItemType Directory -Force -Path $data | Out-Null
    foreach ($sub in @('logs', 'backups', 'exports')) {
        $p = Join-Path $data $sub
        New-Item -ItemType Directory -Force -Path $p | Out-Null
        [void]$allDirs.Add($p)
    }
    [void]$allDirs.Add($data)
    $secretFiles = @('lan-token.txt', 'force-kill-auth.json', 'service-addr.json',
        'notify-channels.json', 'arbiter.db', 'arbiter.db-wal')
    foreach ($name in $secretFiles) {
        $p = Join-Path $data $name
        [IO.File]::WriteAllText($p, ('secret-' + $name))
        [void]$allFiles.Add($p)
    }
    # 故意留一个不存在且未来才有的文件名，验证「存在才处理」的跳过逻辑。
    [void]$allFiles.Add((Join-Path $data 'backup-key.bin'))

    # ---------- 1) 不安全基线：Users 可写/可读 → check 必须 exit 1 ----------
    & icacls $data /grant ('*' + $SidUsers + ':(OI)(CI)M') | Out-Null
    $code = Run-Check $data
    Assert-True ($code -eq 1) ('不安全基线被判违规（exit=1，实际 ' + $code + '）')

    # ---------- 2) -DryRun 只打印、不改 ACL ----------
    $beforeAcl = (& icacls $data) -join "`n"
    $dryOut = & powershell -NoProfile -ExecutionPolicy Bypass -File $hardenScript -DataDir $data -DryRun 2>&1
    $dryCode = $LASTEXITCODE
    $afterAcl = (& icacls $data) -join "`n"
    Assert-True ($dryCode -eq 0) ('DryRun 正常退出（0，实际 ' + $dryCode + '）')
    Assert-True ($beforeAcl -eq $afterAcl) 'DryRun 不修改任何 ACL'
    $dryText = ($dryOut | Out-String)
    Assert-True ($dryText -match 'notify-channels\.json') 'DryRun 输出包含 notify-channels.json 目标'
    Assert-True ($dryText -match 'arbiter\.db') 'DryRun 输出包含 arbiter.db 目标'
    Assert-True ($dryText -match 'backup-key\.bin') 'DryRun 输出包含 backup-key.bin（存在才处理）'

    # ---------- 3) 用基线函数收紧（先文件、后目录：目录收紧后非管理员访问子项会受限） ----------
    foreach ($f in $allFiles) {
        if (Test-Path -LiteralPath $f -PathType Leaf) {
            $n = Set-SecretFileBaseline -Path $f
            Assert-True ($n -eq 0) ('敏感文件收紧成功：' + (Split-Path $f -Leaf))
        }
    }
    # 顺序：先子目录、最后 data 根（data 根收紧成 Traverse 后仍可遍历，但先做子目录更稳）。
    foreach ($d in @((Join-Path $data 'logs'), (Join-Path $data 'exports'), (Join-Path $data 'backups'))) {
        $mode = if ((Split-Path $d -Leaf) -eq 'backups') { 'None' } else { 'Inherit' }
        $n = Set-DirectoryBaseline -Path $d -UsersMode $mode
        Assert-True ($n -eq 0) ('子目录收紧成功：' + (Split-Path $d -Leaf) + '（Users=' + $mode + '）')
    }
    $n = Set-DirectoryBaseline -Path $data -UsersMode 'Traverse'
    Assert-True ($n -eq 0) ('data 根收紧成功（Users=Traverse）')

    # ---------- 4) 收紧后：check exit 0、违规被清零 ----------
    $code = Run-Check $data
    Assert-True ($code -eq 0) ('收紧后 check 通过（0，实际 ' + $code + '）')
    $code = Run-HardenVerify $data
    Assert-True ($code -eq 0) ('harden -VerifyOnly 通过（0，实际 ' + $code + '）')

    # 敏感文件内容不可读（当前用户对敏感文件无读权限 → 预期拒绝）。
    $readDenied = $false
    try {
        $null = [IO.File]::ReadAllText((Join-Path $data 'arbiter.db'))
    } catch {
        $readDenied = $true
    }
    Assert-True $readDenied 'arbiter.db 对普通用户不可读'
    $readDenied = $false
    try {
        $null = [IO.File]::ReadAllText((Join-Path $data 'notify-channels.json'))
    } catch {
        $readDenied = $true
    }
    Assert-True $readDenied 'notify-channels.json 对普通用户不可读'

    # 新建文件不继承 Users 读权限（T60 持久性）：收紧后的 data 根给 Users 的 ACE
    # 必须**不带 OI/CI** —— 服务（SYSTEM）以后新建的 SQLite -wal/-shm、原子重写后的
    # notify-channels.json 只会继承 SYSTEM/Administrators，不会继承 Users 读权限。
    # 普通用户本来就不能在收紧后的 data 根建文件（这也顺带证明了「不可写」），
    # 所以这里直接断言继承形态，而不是尝试以普通用户身份造文件。
    $dataAcl = Get-Acl -LiteralPath $data
    $usersAceFlags = $null
    foreach ($ace in $dataAcl.Access) {
        try {
            $sid = $ace.IdentityReference.Translate([System.Security.Principal.SecurityIdentifier]).Value
        } catch { continue }
        if ($sid -eq $SidUsers) { $usersAceFlags = $ace.InheritanceFlags }
    }
    Assert-True ($null -ne $usersAceFlags) 'data 根保留 Users 的进入/列出 ACE'
    Assert-True ($usersAceFlags -eq [System.Security.AccessControl.InheritanceFlags]::None) 'data 根的 Users ACE 不带 OI/CI（新文件不会继承读权限）'

    # ---------- 5) 幂等 ----------
    $null = Set-DirectoryBaseline -Path $data -UsersMode 'Traverse'
    $null = Set-DirectoryBaseline -Path (Join-Path $data 'backups') -UsersMode 'None'
    $null = Set-SecretFileBaseline -Path (Join-Path $data 'notify-channels.json')
    $code = Run-Check $data
    Assert-True ($code -eq 0) ('重复收紧幂等（0，实际 ' + $code + '）')

    # ---------- 6) 读权限回归：把渠道文件改回 Users 可读 → check 必须 exit 1 ----------
    & icacls (Join-Path $data 'notify-channels.json') /grant ('*' + $SidUsers + ':R') | Out-Null
    $code = Run-Check $data
    Assert-True ($code -eq 1) ('notify-channels.json 被改回 Users 可读后 check 报违规（1，实际 ' + $code + '）')
    $code = Run-HardenVerify $data
    Assert-True ($code -eq 1) ('harden -VerifyOnly 同步报违规（1，实际 ' + $code + '）')
} finally {
    # ---------- 清理：先把 ACL 放宽（owner 有隐性 WRITE_DAC），再删临时目录 ----------
    if (Test-Path -LiteralPath $data -PathType Container) {
        $me = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
        foreach ($f in $allFiles) {
            if (Test-Path -LiteralPath $f -PathType Leaf) {
                & icacls $f /grant ('*' + $me + ':F') | Out-Null
            }
        }
        foreach ($d in $allDirs) {
            if (Test-Path -LiteralPath $d -PathType Container) {
                & icacls $d /grant ('*' + $me + ':(OI)(CI)F') | Out-Null
            }
        }
        & icacls $data /grant ('*' + $me + ':(OI)(CI)F') | Out-Null
    }
    Remove-Item -LiteralPath $root -Recurse -Force -ErrorAction SilentlyContinue
    if (Test-Path -LiteralPath $root) {
        Write-Host ('[WARN] 临时目录未能完全删除（可手工清理）：' + $root) -ForegroundColor Yellow
    }
}

if ($failures -gt 0) {
    Write-Host ('失败 {0} 项' -f $failures) -ForegroundColor Red
    exit 1
}
Write-Host 'T60 临时目录 ACL 验证全部通过' -ForegroundColor Green
exit 0
