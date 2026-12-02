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

  退出码：0 = 演练全部通过；1 = 有失败（已清理进程；临时目录默认也清理）。

  已知坑：
    - 只接受本功能命名的备份（arbiter-*/pre-restore-*.db），恢复端点本身也是这个校验；
    - 恢复端点属于写操作：脚本会先用 `arbiter import` 写入一个 aiAccessMode=readwrite
      的种子库（只影响临时库），否则默认 readonly 档会 403；
    - 停进程用 Stop-Process（等价 kill），随后 verify 通过也顺便证明「非优雅退出后
      库仍然可读」；WAL 恢复由 SQLite 负责。
#>
[CmdletBinding()]
param(
    [string]$Exe,
    [string]$SourceBackup,
    [switch]$KeepTemp,
    [int]$TimeoutSec = 30
)

$ErrorActionPreference = 'Stop'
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

    # ---------- 2) 起临时实例（临时端口） ----------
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

    # ---------- 3) 选备份并恢复 ----------
    $restoreName = $null
    $externalUsed = $false
    if ($SourceBackup -and $SourceBackup.Trim() -ne '') {
        if (-not (Test-Path -LiteralPath $SourceBackup -PathType Leaf)) {
            Fail ("-SourceBackup 不存在：{0}" -f $SourceBackup)
        }
        $restoreName = Split-Path -Leaf $SourceBackup
        if ($restoreName -notmatch '^(?:arbiter|pre-restore)-\d{8}-\d{6}(?:-\d+)?\.db$') {
            Fail ("-SourceBackup 不是本功能命名的备份：{0}" -f $restoreName)
        }
        Copy-Item -LiteralPath $SourceBackup -Destination (Join-Path $backupsDir $restoreName) -Force
        $externalUsed = $true
        Write-Drill ('使用外部备份：{0}' -f $SourceBackup)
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
                $restoreName = $latest.Name
                Copy-Item -LiteralPath $latest.FullName -Destination (Join-Path $backupsDir $latest.Name) -Force
                $externalUsed = $true
                Write-Drill ('使用本地最新备份：{0}' -f $latest.FullName)
                break
            }
        }
    }

    if (-not $restoreName) {
        # 自造样本：在临时实例里立即备份一份（仍然完整走 备份→恢复→verify）。
        Write-Drill '没有可用的现成备份，改为在临时实例里现场造一份（自造样本）'
        $created = Invoke-RestMethod -Method Post -Uri ($base + '/api/backup') -ContentType 'application/json' -Body '{}' -TimeoutSec 15
        Assert-True ($created.ok -eq $true) '自造样本备份成功'
        $restoreName = $created.name
    }

    Assert-True ([bool]$restoreName) '已选定要恢复的备份'
    $restoreBody = @{ name = $restoreName } | ConvertTo-Json
    $restored = Invoke-RestMethod -Method Post -Uri ($base + '/api/restore') `
        -ContentType 'application/json' -Body $restoreBody -TimeoutSec 30
    Assert-True ($restored.ok -eq $true) ('恢复成功：{0}' -f $restoreName)
    Assert-True ($restored.restoredFrom -eq $restoreName) '响应回显 restoredFrom 与请求一致'
    Assert-True ([bool]$restored.preRestoreBackup) '恢复前自动快照已生成'

    # ---------- 4) 关键 API 检查 ----------
    $health = Invoke-RestMethod -Uri ($base + '/api/health') -TimeoutSec 5
    Assert-True ($health.ok -eq $true -and $health.stateReadable -eq $true) 'health：ok 且 stateReadable'

    $state = Invoke-RestMethod -Uri ($base + '/api/state') -TimeoutSec 10
    Assert-True ($null -ne $state.tasks) 'state.tasks 存在'
    Assert-True ($state.tasks.Count -ge 1) ('恢复后任务列表非空（{0} 条）' -f $state.tasks.Count)
    Assert-True ($null -ne $state.leases) 'state.leases 存在'
    Assert-True ($state.schemaVersion -ge 1) 'state.schemaVersion 有效'

    $metrics = Invoke-RestMethod -Uri ($base + '/api/metrics') -TimeoutSec 10
    Assert-True ($metrics.ok -eq $true -and $metrics.dbHealthy -eq $true) 'metrics：ok 且 dbHealthy'
    Assert-True ($metrics.counters.backup.ok -ge 1) '备份计数器已记录（备份路径确实跑过）'

    # ---------- 5) 停进程 + verify（非优雅退出后库仍可读） ----------
    Stop-Process -Id $script:proc.Id -Force -ErrorAction SilentlyContinue
    $null = $script:proc.WaitForExit(10000)
    Start-Sleep -Milliseconds 500
    Assert-True ($script:proc.HasExited) '临时实例已停止'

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
