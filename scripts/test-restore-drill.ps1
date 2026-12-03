<#
  test-restore-drill.ps1 —— 恢复演练：用临时实例把一份备份真的恢复回来，验证「备份能用」（T72）

  为什么需要：
    「备份文件存在」不等于「备份能恢复」。本脚本在隔离环境里走完整链路：
      临时实例（临时库/临时端口/cwd 临时目录）→ 恢复备份 → 关键 API 检查
      → 停进程 → `arbiter verify` 校验库 → 清理。
    任何一步失败都说明备份或恢复链路不可用，必须当成线上事故处理。

  隔离边界（绝不碰生产库/生产服务/机器级运行时文件）：
    - 临时的 ARBITER_DATA_DIR、临时 SQLite、临时 cwd、临时端口；
    - PROGRAMDATA / LOCALAPPDATA 也指向临时目录：令牌副本、desktop capability、
      service-addr.json 都落在临时目录，不覆盖生产服务的机器级文件；
    - ARBITER_NOTIFY_DISABLED=1：演练过程绝不对外发通知。

  参数：
    -Exe <路径>           arbiter 可执行文件；默认 $env:ARBITER_V2_EXE，
                          再默认 <仓库根>\bin\arbiter.exe（不自动编译，避免动交付物）。
    -SourceBackup <文件>  要恢复的备份文件；默认依次找：
                          1) ARBITER_DATA_DIR\backups 里最新的 arbiter-*.db；
                          2) <仓库根>\data\backups 里最新的；
                          3) 都没有时在临时实例里现场造一份（自造样本，仍然完整走
                             「备份 → 恢复 → verify」链路，适合 CI/新机器）。
    -KeepTemp             保留临时目录（排障用；默认演练结束删除）。
    -TimeoutSec <秒>      等待服务就绪的超时（默认 30）。
    -SourceKeyFile <文件>  外部备份是「机器密钥加密」时，把它对应的 backup-key.bin
                          复制进临时数据目录（同机演练场景）。缺省会自动在
                          `<源数据目录>\backup-key.bin` 找（源备份位于 */backups/ 下时）。
    -Passphrase <口令>     外部备份是「口令加密」时的解密口令（跨机场景）；
                          也可用环境变量 ARBITER_BACKUP_PASSPHRASE 提供，避免 argv 留痕。

  T50 加密兼容（必须知道）：
    - 备份默认加密（ABK1）。**机器密钥模式的备份只能在同一台机器/同一份
      backup-key.bin 上恢复**：本脚本会把源密钥复制进隔离实例，绝不会在找不到
      密钥时假装成功——找不到就明确失败并提示改用 -SourceKeyFile/口令备份；
    - 口令加密备份（`POST /api/backup {"passphrase":...}` 或 `arbiter backup decrypt`
      跨机迁移场景）用 -Passphrase / 环境变量传入，恢复请求会带 passphrase；
    - 明文旧备份不需要任何密钥，脚本自动识别。

  退出码：0 = 演练全部通过；1 = 有失败（已清理进程；临时目录默认也清理）。

  已知坑：
    - 只接受本功能命名的备份（arbiter-*/pre-restore-*.db），恢复端点本身也是这个校验；
    - 恢复端点属于写操作：脚本会先用 `arbiter import` 写入一个 aiAccessMode=readwrite
      的种子库（只影响临时库），否则默认 readonly 档会 403；
    - 停进程用 Stop-Process（等价 kill），随后 verify 通过也顺便证明「非优雅退出后
      库仍然可读」；WAL 恢复由 SQLite 负责；
    - 临时实例启动时会立即检查自动备份（T59），机器密钥必须在**启动之前**复制好，
      否则实例会先生成一份自己的新密钥，源备份就再也解不开了（本脚本已按此顺序）。
#>
[CmdletBinding()]
[Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSAvoidUsingPlainTextForPassword', '', Justification = '演练脚本；口令优先读环境变量 ARBITER_BACKUP_PASSPHRASE；API payload 需明文')]
param(
    [string]$Exe,
    [string]$SourceBackup,
    [switch]$KeepTemp,
    [int]$TimeoutSec = 30,
    [string]$SourceKeyFile,
    [string]$Passphrase
)

$ErrorActionPreference = 'Stop'
try { [Console]::OutputEncoding = [Text.Encoding]::UTF8 } catch { }  # 提权/中文控制台下解析 arbiter CLI 的中文输出需要 UTF-8
$repoRoot = Split-Path -Parent $PSScriptRoot
$script:failures = 0

function Write-Drill([string]$msg) { Write-Host ('[drill] ' + $msg) }
function Assert-True([bool]$cond, [string]$what) {
    if ($cond) {
        Write-Host ('[OK]   ' + $what) -ForegroundColor Green
    }
    else {
        Write-Host ('[FAIL] ' + $what) -ForegroundColor Red
        $script:failures++
    }
}
function Fail([string]$msg) {
    Write-Host ('[FAIL] ' + $msg) -ForegroundColor Red
    exit 1
}

# ---------- 可执行文件 ----------
if (-not $Exe -or $Exe.Trim() -eq '') {
    if ($env:ARBITER_V2_EXE -and $env:ARBITER_V2_EXE.Trim() -ne '') {
        $Exe = $env:ARBITER_V2_EXE
    }
    else {
        $Exe = Join-Path $repoRoot 'bin\arbiter.exe'
    }
}
if (-not (Test-Path -LiteralPath $Exe -PathType Leaf)) {
    Fail ("找不到 arbiter 可执行文件：{0}。用 -Exe 指定，或先构建到 bin\arbiter.exe（本脚本不自动编译交付物）" -f $Exe)
}
$Exe = [IO.Path]::GetFullPath($Exe)

# ---------- 临时目录与隔离环境 ----------
$root = Join-Path $env:TEMP ('arbiter-restore-drill-' + [guid]::NewGuid().ToString('N').Substring(0, 8))
$dataDir = Join-Path $root 'data'
$backupsDir = Join-Path $dataDir 'backups'
$dbPath = Join-Path $dataDir 'arbiter.db'
New-Item -ItemType Directory -Force -Path $dataDir, $backupsDir | Out-Null

$savedEnv = @{
    PROGRAMDATA            = $env:PROGRAMDATA
    LOCALAPPDATA           = $env:LOCALAPPDATA
    ARBITER_DATA_DIR       = $env:ARBITER_DATA_DIR
    ARBITER_NOTIFY_DISABLED = $env:ARBITER_NOTIFY_DISABLED
}
$env:PROGRAMDATA = Join-Path $root 'ProgramData'
$env:LOCALAPPDATA = Join-Path $root 'LocalAppData'
$env:ARBITER_DATA_DIR = $dataDir
$env:ARBITER_NOTIFY_DISABLED = '1'

$proc = $null
$base = $null

function Wait-Health([string]$url, [int]$timeoutSec) {
    $deadline = (Get-Date).AddSeconds($timeoutSec)
    while ((Get-Date) -lt $deadline) {
        if ($script:proc -and $script:proc.HasExited) { return $false }
        try {
            $h = Invoke-RestMethod -Uri ($url + '/api/health') -TimeoutSec 2
            if ($h.ok -eq $true) { return $true }
        }
        catch { }
        Start-Sleep -Milliseconds 250
    }
    return $false
}

# Remove-TempRoot 删除演练临时目录（先复位 ACL + 带重试）。
#
# 为什么要先 icacls /reset：临时实例会把 data\lan-token.txt 等按「秘密文件」收紧 ACL
# （当前用户只有读权限），直接 Remove-Item 会 Access denied 并留下垃圾目录。当前用户
# 是文件所有者，拥有隐式 WRITE_DAC，/reset 可以把 ACL 还原成继承后再删。
function Remove-TempRoot([string]$path) {
    if (-not $path -or -not (Test-Path -LiteralPath $path)) { return }
    try {
        if (Get-Command icacls.exe -ErrorAction SilentlyContinue) {
            & icacls.exe $path /reset /T /C /Q 2>&1 | Out-Null
        }
    }
    catch { }
    for ($i = 0; $i -lt 6; $i++) {
        try {
            Remove-Item -LiteralPath $path -Recurse -Force -ErrorAction Stop
            return
        }
        catch {
            Start-Sleep -Milliseconds 300
        }
    }
    Write-Drill ('[warn] 临时目录未能删除（可手工清理）：' + $path)
}

try {
    # ---------- 1) 造种子库（临时库 + readwrite 档，供恢复端点使用） ----------
    $seedPath = Join-Path $root 'seed-state.json'
    $seed = @{
        schemaVersion = 1
        settings      = @{ aiAccessMode = 'readwrite'; termStart = '2026-08-24' }
        tasks         = @(@{ id = 'drill-seed'; title = 'restore-drill-seed'; status = 'done'; resources = @{} })
    } | ConvertTo-Json -Depth 8
    [IO.File]::WriteAllText($seedPath, $seed, (New-Object System.Text.UTF8Encoding($false)))

    & $Exe import -from $seedPath -db $dbPath | Out-Null
    Assert-True ($LASTEXITCODE -eq 0) '种子库导入成功'
    Assert-True (Test-Path -LiteralPath $dbPath -PathType Leaf) '临时库已创建'

    # ---------- 2) 选备份 + 准备密钥（必须在临时实例启动之前） ----------
    # T50：备份默认加密。机器密钥模式的备份只有「同一份 backup-key.bin」才能恢复；
    # 必须在启动临时实例之前把外部备份和它需要的密钥/口令准备好 —— 否则实例启动时的
    # 自动备份（T59）会先生成一份新 backup-key.bin，源备份就永远解不开了。
    $restoreName = $null
    $externalUsed = $false
    $restorePassphrase = $null
    $sourcePath = $null
    $selfMade = $false
    if ($SourceBackup -and $SourceBackup.Trim() -ne '') {
        if (-not (Test-Path -LiteralPath $SourceBackup -PathType Leaf)) {
            Fail ("-SourceBackup 不存在：{0}" -f $SourceBackup)
        }
        $sourcePath = [IO.Path]::GetFullPath($SourceBackup)
        $restoreName = Split-Path -Leaf $sourcePath
        if ($restoreName -notmatch '^(?:arbiter|pre-restore)-\d{8}-\d{6}(?:-\d+)?\.db$') {
            Fail ("-SourceBackup 不是本功能命名的备份：{0}" -f $restoreName)
        }
        Copy-Item -LiteralPath $sourcePath -Destination (Join-Path $backupsDir $restoreName) -Force
        $externalUsed = $true
        Write-Drill ('使用外部备份：{0}' -f $sourcePath)
    }
    else {
        # 本地默认 backups 目录里找最新的
        $candidates = @()
        if ($savedEnv.ARBITER_DATA_DIR) {
            $candidates += (Join-Path $savedEnv.ARBITER_DATA_DIR 'backups')
        }
        $candidates += (Join-Path $repoRoot 'data\backups')
        foreach ($dir in $candidates) {
            if (-not (Test-Path -LiteralPath $dir -PathType Container)) { continue }
            $latest = Get-ChildItem -LiteralPath $dir -File -ErrorAction SilentlyContinue |
                Where-Object { $_.Name -match '^arbiter-\d{8}-\d{6}(?:-\d+)?\.db$' } |
                Sort-Object -Property Name -Descending |
                Select-Object -First 1
            if ($latest) {
                $sourcePath = $latest.FullName
                $restoreName = $latest.Name
                Copy-Item -LiteralPath $sourcePath -Destination (Join-Path $backupsDir $restoreName) -Force
                $externalUsed = $true
                Write-Drill ('使用本地最新备份：{0}' -f $sourcePath)
                break
            }
        }
    }

    # 外部备份若是加密的：先判类型（T50 ABK1），再准备机器密钥 / 口令。
    if ($sourcePath) {
        $infoText = (& $Exe backup info -in $sourcePath 2>&1 | Out-String)
        if ($LASTEXITCODE -ne 0) {
            Fail ("无法识别备份加密类型（arbiter backup info 退出码 {0}）：{1}" -f $LASTEXITCODE, $infoText.Trim())
        }
        if ($infoText -match '明文') {
            Write-Drill '明文备份：无需密钥/口令'
        }
        elseif ($infoText -match '密钥模式 passphrase') {
            if (-not $Passphrase -and $env:ARBITER_BACKUP_PASSPHRASE) {
                $Passphrase = $env:ARBITER_BACKUP_PASSPHRASE
            }
            if (-not $Passphrase -or $Passphrase.Trim() -eq '') {
                Fail '外部备份是口令加密的：请用 -Passphrase（或环境变量 ARBITER_BACKUP_PASSPHRASE）提供口令'
            }
            $restorePassphrase = $Passphrase
            Write-Drill '口令加密备份：恢复请求将携带 passphrase（不写入日志/不落盘）'
        }
        elseif ($infoText -match '密钥模式 machine') {
            $keyCandidate = $null
            if ($SourceKeyFile -and $SourceKeyFile.Trim() -ne '') {
                if (-not (Test-Path -LiteralPath $SourceKeyFile -PathType Leaf)) {
                    Fail ("-SourceKeyFile 不存在：{0}" -f $SourceKeyFile)
                }
                $keyCandidate = [IO.Path]::GetFullPath($SourceKeyFile)
            }
            else {
                # 源备份在 <源数据目录>\backups\ 下时，默认取同一数据目录的 backup-key.bin。
                $srcDataDir = Split-Path -Parent (Split-Path -Parent $sourcePath)
                if ($srcDataDir) {
                    $guess = Join-Path $srcDataDir 'backup-key.bin'
                    if (Test-Path -LiteralPath $guess -PathType Leaf) { $keyCandidate = $guess }
                }
            }
            if (-not $keyCandidate) {
                Fail ('外部备份是机器密钥加密的，但找不到对应 backup-key.bin：' +
                    '同机演练请用 -SourceKeyFile 指定源密钥；跨机请改用口令加密备份并用 -Passphrase')
            }
            Copy-Item -LiteralPath $keyCandidate -Destination (Join-Path $dataDir 'backup-key.bin') -Force
            Write-Drill ('已复制机器密钥：{0} → 临时数据目录（启动前就绪）' -f $keyCandidate)
        }
        else {
            Fail ("无法识别备份加密类型（arbiter backup info 输出异常）：{0}" -f $infoText.Trim())
        }
    }

    # ---------- 3) 起临时实例（临时端口） ----------
    $listener = [Net.Sockets.TcpListener]::new([Net.IPAddress]::Loopback, 0)
    $listener.Start()
    $port = $listener.LocalEndpoint.Port
    $listener.Stop()
    $base = 'http://127.0.0.1:' + $port

    $outLog = Join-Path $root 'serve.out.log'
    $errLog = Join-Path $root 'serve.err.log'
    $script:proc = Start-Process -FilePath $Exe `
        -ArgumentList @('serve', '-db', $dbPath, '-addr', ('127.0.0.1:' + $port), '-probe', 'fake') `
        -WorkingDirectory $root -PassThru -WindowStyle Hidden `
        -RedirectStandardOutput $outLog -RedirectStandardError $errLog

    Assert-True (Wait-Health $base $TimeoutSec) '临时实例 /api/health 就绪'

    # ---------- 4) 恢复 ----------
    if (-not $restoreName) {
        # 自造样本：在临时实例里立即备份一份（仍然完整走 备份→恢复→verify）。
        Write-Drill '没有可用的现成备份，改为在临时实例里现场造一份（自造样本）'
        $created = Invoke-RestMethod -Method Post -Uri ($base + '/api/backup') -ContentType 'application/json' -Body '{}' -TimeoutSec 15
        Assert-True ($created.ok -eq $true) '自造样本备份成功'
        $restoreName = $created.name
        $selfMade = $true
    }

    Assert-True ([bool]$restoreName) '已选定要恢复的备份'
    $restorePayload = @{ name = $restoreName }
    if ($restorePassphrase) { $restorePayload.passphrase = $restorePassphrase }
    $restoreBody = $restorePayload | ConvertTo-Json
    $restored = Invoke-RestMethod -Method Post -Uri ($base + '/api/restore') `
        -ContentType 'application/json' -Body $restoreBody -TimeoutSec 30
    Assert-True ($restored.ok -eq $true) ('恢复成功：{0}' -f $restoreName)
    Assert-True ($restored.restoredFrom -eq $restoreName) '响应回显 restoredFrom 与请求一致'
    Assert-True ([bool]$restored.preRestoreBackup) '恢复前自动快照已生成'

    # ---------- 5) 关键 API 检查 ----------
    $health = Invoke-RestMethod -Uri ($base + '/api/health') -TimeoutSec 5
    Assert-True ($health.ok -eq $true -and $health.stateReadable -eq $true) 'health：ok 且 stateReadable'

    $state = Invoke-RestMethod -Uri ($base + '/api/state') -TimeoutSec 10
    Assert-True ($null -ne $state.tasks) 'state.tasks 存在'
    if ($selfMade) {
        # 自造样本是从 seed（1 条任务）拍的，恢复后必须看得到内容。
        Assert-True ($state.tasks.Count -ge 1) ('恢复后任务列表非空（{0} 条）' -f $state.tasks.Count)
    }
    else {
        # 外部备份的内容由备份本身决定（可能是空库）：只要求可读，不强制非空。
        Write-Drill ('外部备份内容：tasks={0}（不强制非空，数据由备份决定）' -f $state.tasks.Count)
        Assert-True ($null -ne $state.tasks) '外部备份：state.tasks 可读'
    }
    Assert-True ($null -ne $state.leases) 'state.leases 存在'
    Assert-True ($state.schemaVersion -ge 1) 'state.schemaVersion 有效'

    $metrics = Invoke-RestMethod -Uri ($base + '/api/metrics') -TimeoutSec 10
    Assert-True ($metrics.ok -eq $true -and $metrics.dbHealthy -eq $true) 'metrics：ok 且 dbHealthy'
    if ($selfMade) {
        # 自造样本场景：本次实例确实拍过快照，计数器必须记录。
        Assert-True ($metrics.counters.backup.ok -ge 1) '备份计数器已记录（备份路径确实跑过）'
    }
    else {
        # 外部备份场景：实例启动时可能因「已有最新备份」跳过自动备份，计数器为 0 正常。
        Write-Drill ('外部备份：本次实例未自行拍快照，counters.backup.ok={0}（正常）' -f $metrics.counters.backup.ok)
        Assert-True ($null -ne $metrics.counters) 'metrics.counters 可读'
    }

    # ---------- 6) 停进程 + verify（非优雅退出后库仍可读） ----------
    Stop-Process -Id $script:proc.Id -Force -ErrorAction SilentlyContinue
    $null = $script:proc.WaitForExit(10000)
    Start-Sleep -Milliseconds 500
    Assert-True ($script:proc.HasExited) '临时实例已停止'

# 6.5) 旧 schema 迁移：恢复旧备份（如 v1）后，DB 还是旧 schema；verify 按当前版本校验会失败。
# 生产恢复流程同样是「重启服务 → Open 时自动迁移」。这里在隔离实例里显式演练一次：
# 重启临时实例让 Open 执行迁移，再停掉，然后 verify 必须通过。
$script:proc = Start-Process -FilePath $Exe `
  -ArgumentList @('serve', '-db', $dbPath, '-addr', ('127.0.0.1:' + $port), '-probe', 'fake') `
  -WorkingDirectory $root -PassThru -WindowStyle Hidden `
  -RedirectStandardOutput $outLog -RedirectStandardError $errLog
Assert-True (Wait-Health $base $TimeoutSec) '临时实例重启（旧 schema 自动迁移窗口）'
Start-Sleep -Milliseconds 300
Stop-Process -Id $script:proc.Id -Force -ErrorAction SilentlyContinue
$null = $script:proc.WaitForExit(10000)
Start-Sleep -Milliseconds 500
Assert-True ($script:proc.HasExited) '迁移后的临时实例已停止'


    $verifyOut = & $Exe verify -db $dbPath 2>&1
    $verifyCode = $LASTEXITCODE
    Assert-True ($verifyCode -eq 0) ('arbiter verify 退出码 0（实际 {0}）：{1}' -f $verifyCode, (($verifyOut | Out-String).Trim()))
    Assert-True ((Test-Path -LiteralPath $dbPath -PathType Leaf) -and ((Get-Item -LiteralPath $dbPath).Length -gt 0)) '恢复后的库文件非空'

    if ($externalUsed) {
        Write-Drill ('演练用备份来源：{0}' -f $restoreName)
    }
}
catch {
    Write-Host ('[FAIL] 演练异常：' + $_.Exception.Message) -ForegroundColor Red
    $script:failures++
}
finally {
    if ($script:proc -and -not $script:proc.HasExited) {
        Stop-Process -Id $script:proc.Id -Force -ErrorAction SilentlyContinue
        $null = $script:proc.WaitForExit(10000)
    }
    # 恢复环境变量（脚本进程退出后本来就不影响父进程，但保持可读性）
    $env:PROGRAMDATA = $savedEnv.PROGRAMDATA
    $env:LOCALAPPDATA = $savedEnv.LOCALAPPDATA
    $env:ARBITER_DATA_DIR = $savedEnv.ARBITER_DATA_DIR
    $env:ARBITER_NOTIFY_DISABLED = $savedEnv.ARBITER_NOTIFY_DISABLED

    if ($KeepTemp) {
        Write-Drill ('保留临时目录：{0}' -f $root)
    }
    else {
        Remove-TempRoot $root
    }
}

if ($script:failures -gt 0) {
    Write-Host ('[FAIL] 恢复演练失败：{0} 项不通过' -f $script:failures) -ForegroundColor Red
    exit 1
}
Write-Host '[PASS] 恢复演练通过：备份可恢复、verify 通过、关键 API 正常' -ForegroundColor Green
exit 0
