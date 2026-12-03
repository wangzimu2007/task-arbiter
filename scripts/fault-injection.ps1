<#
  fault-injection.ps1 —— 故障注入演练：把「服务/库/磁盘/通知/端口」弄坏，验证失败行为可观测（T73）

  覆盖场景（每个都用**临时实例 + 临时库 + 临时端口**，绝不碰生产）：
    S1 写库中途 kill -9：重启后库可读、单写者锁能接管、verify 通过（无半写）
    S2 库文件损坏/截断：`arbiter verify` 非 0；服务启动 fail-closed（明确报错退出）
    S3 备份目录不可写（用「backups 是普通文件」模拟）：备份失败可观测（审计事件 +
       状态里的 lastError），服务不崩、其它接口照常
    S4 通知渠道不可用：业务不受影响。默认在 ARBITER_NOTIFY_DISABLED=1 下验证
       「通知子系统失效不影响业务」；加 -AllowNotifyProbe 时额外用**临时数据目录里
       自建的一个本机死端点渠道**验证真实投递失败（仍不碰生产渠道文件）
    S5 端口被占：显式 -addr 明确报错退出（fail-closed）；-addr auto 自动换端口

  隔离边界：
    - ARBITER_DATA_DIR / 临时 cwd / 临时端口；
    - PROGRAMDATA 与 LOCALAPPDATA 也指向临时目录（令牌副本、desktop capability、
      service-addr.json 都落在临时目录，不覆盖生产机器级文件）；
    - 默认 ARBITER_NOTIFY_DISABLED=1；-AllowNotifyProbe 仅对「临时数据目录 + 本机
      死端点」那一个实例关闭（生产渠道文件不可能被读到：数据目录是临时的）。

  参数：
    -Exe <路径>           默认 $env:ARBITER_V2_EXE，再默认 <仓库根>\bin\arbiter.exe。
    -AllowNotifyProbe     额外跑 S4-B（真实通知失败路径，仍只用临时渠道文件）。
    -KeepTemp             保留各场景临时目录（排障用）。
    -TimeoutSec <秒>      单实例就绪等待上限（默认 30）。

  退出码：0 = 全部场景符合预期；1 = 有场景失败（进程与临时目录均已清理）。

  已知坑：
    - 「kill -9」在 Windows 上用 Stop-Process -Force 等价模拟（进程被强杀、无优雅退出）；
    - S3 的「目录不可写」用「路径是普通文件」模拟，不需要管理员改 ACL，语义等价
      （创建目录/写文件都会失败）；
    - S1 的写入压力用后台 PowerShell Job 持续 POST /api/tasks；任务只落在临时库；
    - 所有实例都带 -probe fake：不枚举真实 GPU/前台进程，结果与机器硬件无关。
#>
[CmdletBinding()]
param(
    [string]$Exe,
    [switch]$AllowNotifyProbe,
    [switch]$KeepTemp,
    [int]$TimeoutSec = 30
)

$ErrorActionPreference = 'Stop'
$repoRoot = Split-Path -Parent $PSScriptRoot
$script:failures = 0
$script:roots = New-Object System.Collections.Generic.List[string]

function Write-FI([string]$msg) { Write-Host ('[fi] ' + $msg) }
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
function Set-ProcessEnv([string]$name, [string]$value) {
    [Environment]::SetEnvironmentVariable($name, $value, 'Process')
}

# ---------- 可执行文件 ----------
if (-not $Exe -or $Exe.Trim() -eq '') {
    if ($env:ARBITER_V2_EXE -and $env:ARBITER_V2_EXE.Trim() -ne '') { $Exe = $env:ARBITER_V2_EXE }
    else { $Exe = Join-Path $repoRoot 'bin\arbiter.exe' }
}
if (-not (Test-Path -LiteralPath $Exe -PathType Leaf)) {
    Fail ('找不到 arbiter 可执行文件：{0}。用 -Exe 指定（本脚本不自动编译交付物）' -f $Exe)
}
$Exe = [IO.Path]::GetFullPath($Exe)

# ---------- 临时目录与种子库 ----------
function New-ScenarioRoot([string]$name) {
    $root = Join-Path $env:TEMP ('arbiter-fi-' + $name + '-' + [guid]::NewGuid().ToString('N').Substring(0, 8))
    $data = Join-Path $root 'data'
    New-Item -ItemType Directory -Force -Path $data | Out-Null
    $script:roots.Add($root)
    return @{ Root = $root; Data = $data; DB = (Join-Path $data 'arbiter.db') }
}

# New-SeedDB 用 `arbiter import` 建一个可写档（aiAccessMode=readwrite）的临时库。
# 为什么要 readwrite：默认 readonly 档会 403 /api/backup、/api/restore；演练要测这些
# 写路径，必须在**临时库**里显式放开（不影响生产库）。
function New-SeedDB([hashtable]$ctx) {
    $seed = Join-Path $ctx.Root 'seed-state.json'
    $json = @{
        schemaVersion = 1
        settings      = @{ aiAccessMode = 'readwrite'; termStart = '2026-08-24' }
        tasks         = @(@{ id = 'fi-seed'; title = 'fault-injection-seed'; status = 'done'; resources = @{} })
    } | ConvertTo-Json -Depth 8
    [IO.File]::WriteAllText($seed, $json, (New-Object System.Text.UTF8Encoding($false)))
    & $Exe import -from $seed -db $ctx.DB | Out-Null
    if ($LASTEXITCODE -ne 0) { Fail ('种子库导入失败：{0}' -f $ctx.DB) }
}

function Get-FreePort {
    $listener = [Net.Sockets.TcpListener]::new([Net.IPAddress]::Loopback, 0)
    $listener.Start()
    $port = $listener.LocalEndpoint.Port
    $listener.Stop()
    return $port
}

# Start-TempInstance 起一个完全隔离的临时实例；返回 process/base/log 路径。
# 环境变量在 Start-Process 之前设置、之后立刻恢复（子进程继承的是设置时的值）。
function Start-TempInstance([hashtable]$ctx, [string]$Addr, [switch]$AllowNotify) {
    $savedPD = $env:PROGRAMDATA
    $savedLAD = $env:LOCALAPPDATA
    $savedData = $env:ARBITER_DATA_DIR
    $savedNotify = $env:ARBITER_NOTIFY_DISABLED

    Set-ProcessEnv 'PROGRAMDATA' (Join-Path $ctx.Root 'ProgramData')
    Set-ProcessEnv 'LOCALAPPDATA' (Join-Path $ctx.Root 'LocalAppData')
    Set-ProcessEnv 'ARBITER_DATA_DIR' $ctx.Data
    if ($AllowNotify) { [Environment]::SetEnvironmentVariable('ARBITER_NOTIFY_DISABLED', $null, 'Process') }
    else { Set-ProcessEnv 'ARBITER_NOTIFY_DISABLED' '1' }

    $tag = [guid]::NewGuid().ToString('N').Substring(0, 6)
    $outLog = Join-Path $ctx.Root ('serve-' + $tag + '.out.log')
    $errLog = Join-Path $ctx.Root ('serve-' + $tag + '.err.log')
    $proc = Start-Process -FilePath $Exe `
        -ArgumentList @('serve', '-db', $ctx.DB, '-addr', $Addr, '-probe', 'fake') `
        -WorkingDirectory $ctx.Root -PassThru -WindowStyle Hidden `
        -RedirectStandardOutput $outLog -RedirectStandardError $errLog

    Set-ProcessEnv 'PROGRAMDATA' $savedPD
    Set-ProcessEnv 'LOCALAPPDATA' $savedLAD
    Set-ProcessEnv 'ARBITER_DATA_DIR' $savedData
    Set-ProcessEnv 'ARBITER_NOTIFY_DISABLED' $savedNotify

    $base = $null
    if ($Addr -match '^127\.0\.0\.1:(\d+)$') { $base = 'http://' + $Addr }
    return @{ Process = $proc; Base = $base; OutLog = $outLog; ErrLog = $errLog }
}

function Wait-Health([hashtable]$inst, [int]$timeoutSec) {
    $deadline = (Get-Date).AddSeconds($timeoutSec)
    while ((Get-Date) -lt $deadline) {
        if ($inst.Process.HasExited) { return $false }
        try {
            $h = Invoke-RestMethod -Uri ($inst.Base + '/api/health') -TimeoutSec 2
            if ($h.ok -eq $true) { return $true }
        }
        catch { }
        Start-Sleep -Milliseconds 250
    }
    return $false
}

function Stop-TempInstance([hashtable]$inst) {
    if (-not $inst -or -not $inst.Process) { return }
    if (-not $inst.Process.HasExited) {
        Stop-Process -Id $inst.Process.Id -Force -ErrorAction SilentlyContinue
        $null = $inst.Process.WaitForExit(10000)
    }
}

# Invoke-Api 发请求并返回 @{ Code; Body; Error }；4xx/5xx 不抛异常（故障场景要看状态码）。
function Invoke-Api([string]$base, [string]$path, [string]$method = 'GET', [string]$body = $null) {
    $result = @{ Code = 0; Body = $null; Error = '' }
    try {
        $params = @{ Uri = ($base + $path); Method = $method; TimeoutSec = 15; ErrorAction = 'Stop' }
        if ($body) {
            $params['ContentType'] = 'application/json'
            $params['Body'] = $body
        }
        $result.Body = Invoke-RestMethod @params
        $result.Code = 200
    }
    catch {
        $resp = $null
        try {
            $resp = $_.Exception.Response
            if (-not $resp -and $_.Exception.InnerException) { $resp = $_.Exception.InnerException.Response }
        }
        catch { }
        if ($resp) {
            $result.Code = [int]$resp.StatusCode
            try {
                $reader = New-Object System.IO.StreamReader($resp.GetResponseStream())
                $result.Error = $reader.ReadToEnd()
            }
            catch { }
        }
        else {
            $result.Error = $_.Exception.Message
        }
    }
    return $result
}

function Wait-Condition([scriptblock]$test, [int]$timeoutSec) {
    $deadline = (Get-Date).AddSeconds($timeoutSec)
    while ((Get-Date) -lt $deadline) {
        if (& $test) { return $true }
        Start-Sleep -Milliseconds 250
    }
    return $false
}

# Invoke-ExeCapture 用 .NET Process 同步跑一个「预期很快失败退出」的命令，返回
# ExitCode/Stdout/Stderr。为什么不用 Start-Process -PassThru：PowerShell 5.1 下
# 「带输出重定向 + 进程自行退出」时 Process.ExitCode 偶尔读不到（$null），而退出码
# 正是 fail-closed 场景要断言的证据。
function Invoke-ExeCapture {
    param(
        [string[]]$ArgumentList,
        [string]$WorkingDirectory,
        [hashtable]$Environment = @{},
        [int]$TimeoutMs = 20000
    )
    $psi = New-Object System.Diagnostics.ProcessStartInfo
    $psi.FileName = $Exe
    $psi.Arguments = (($ArgumentList | ForEach-Object { '"' + ([string]$_).Replace('"', '\"') + '"' }) -join ' ')
    $psi.WorkingDirectory = $WorkingDirectory
    $psi.UseShellExecute = $false
    $psi.RedirectStandardOutput = $true
    $psi.RedirectStandardError = $true
    $psi.CreateNoWindow = $true
    foreach ($k in $Environment.Keys) {
        if ($null -eq $Environment[$k]) { [void]$psi.EnvironmentVariables.Remove($k) }
        else { $psi.EnvironmentVariables[$k] = [string]$Environment[$k] }
    }
    $p = New-Object System.Diagnostics.Process
    $p.StartInfo = $psi
    [void]$p.Start()
    $stdoutTask = $p.StandardOutput.ReadToEndAsync()
    $stderrTask = $p.StandardError.ReadToEndAsync()
    if (-not $p.WaitForExit($TimeoutMs)) {
        try { $p.Kill() } catch { }
        return @{ ExitCode = $null; TimedOut = $true; Stdout = ''; Stderr = '' }
    }
    $p.WaitForExit()
    return @{
        ExitCode = $p.ExitCode
        TimedOut = $false
        Stdout   = [string]$stdoutTask.Result
        Stderr   = [string]$stderrTask.Result
    }
}

# IsolatedEnv 返回临时实例的环境变量（PROGRAMDATA/LOCALAPPDATA/DATA_DIR/通知开关）。
function IsolatedEnv([hashtable]$ctx, [switch]$AllowNotify) {
    $env = @{
        PROGRAMDATA      = (Join-Path $ctx.Root 'ProgramData')
        LOCALAPPDATA     = (Join-Path $ctx.Root 'LocalAppData')
        ARBITER_DATA_DIR = $ctx.Data
    }
    if ($AllowNotify) { $env['ARBITER_NOTIFY_DISABLED'] = $null }
    else { $env['ARBITER_NOTIFY_DISABLED'] = '1' }
    return $env
}

# Remove-TempRoot 删除场景临时目录（先复位 ACL + 带重试）。
#
# 为什么要先 icacls /reset：临时实例会把 data\lan-token.txt 等按「秘密文件」收紧 ACL
# （当前用户只有读权限），直接 Remove-Item 会 Access denied 并留下垃圾目录。当前用户
# 是文件所有者，拥有隐式 WRITE_DAC，/reset 可以把 ACL 还原成继承后再删。
# 为什么要重试：刚 Stop-Process 的实例可能还持有 cwd / 日志句柄几十毫秒。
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
    Write-Host ('[warn] 临时目录未能删除（可手工清理）：' + $path) -ForegroundColor Yellow
}

# =====================================================================
# S1：写库中途 kill -9 → 重启后库可读、锁能接管、无半写
# =====================================================================
function Scenario-WriteKill([hashtable]$ctx) {
    Write-FI 'S1 写库中途 kill -9'
    New-SeedDB $ctx
    $port = Get-FreePort
    $inst = Start-TempInstance $ctx ('127.0.0.1:' + $port)
    Assert-True (Wait-Health $inst $TimeoutSec) 'S1 实例就绪'

    # 后台持续写任务（临时库；模拟「正在写」的窗口）
    $job = Start-Job -ScriptBlock {
        param($base)
        $i = 0
        while ($i -lt 400) {
            try {
                $payload = @{ title = ('fi-write-' + $i); resources = @('cpu'); kind = 'file' } | ConvertTo-Json
                Invoke-RestMethod -Method Post -Uri ($base + '/api/tasks') -ContentType 'application/json' -Body $payload -TimeoutSec 2 | Out-Null
            }
            catch { }
            $i++
        }
    } -ArgumentList $inst.Base
    Start-Sleep -Milliseconds 900

    Stop-Process -Id $inst.Process.Id -Force -ErrorAction SilentlyContinue
    $null = $inst.Process.WaitForExit(10000)
    Stop-Job $job -ErrorAction SilentlyContinue
    Remove-Job $job -Force -ErrorAction SilentlyContinue
    Assert-True ($inst.Process.HasExited) 'S1 进程被强制终止（模拟 kill -9）'

    # 重启同一个库：单写者锁必须能接管（上次进程死掉，内核已释放句柄）
    $port2 = Get-FreePort
    $inst2 = Start-TempInstance $ctx ('127.0.0.1:' + $port2)
    Assert-True (Wait-Health $inst2 $TimeoutSec) 'S1 重启成功（锁接管、服务可读）'

    $health = Invoke-Api $inst2.Base '/api/health'
    Assert-True ($health.Code -eq 200 -and $health.Body.stateReadable -eq $true) 'S1 重启后 health.stateReadable=true'

    $state = Invoke-Api $inst2.Base '/api/state'
    Assert-True ($state.Code -eq 200 -and $null -ne $state.Body.tasks) 'S1 重启后 state 可读（任务数组存在）'

    # 再取一次写锁（重启实例已持有），然后停掉它跑 verify —— 证明没有半写。
    Stop-TempInstance $inst2
    $verifyOut = & $Exe verify -db $ctx.DB 2>&1
    Assert-True ($LASTEXITCODE -eq 0) ('S1 kill 后库 verify 通过（实际退出码 {0}）' -f $LASTEXITCODE)
    Assert-True (([string]::Join(' ', $verifyOut)).Trim().Length -gt 0) 'S1 verify 有可读输出'
}

# =====================================================================
# S2：库文件损坏/截断 → verify 非 0；服务启动 fail-closed
# =====================================================================
function Scenario-CorruptDB([hashtable]$ctx) {
    Write-FI 'S2 库文件截断/损坏'
    New-SeedDB $ctx
    $corrupt = Join-Path $ctx.Data 'arbiter-corrupt.db'
    Copy-Item -LiteralPath $ctx.DB -Destination $corrupt -Force

    $fs = [IO.File]::Open($corrupt, [IO.FileMode]::Open, [IO.FileAccess]::ReadWrite)
    try {
        $len = [Math]::Max(1, [int]($fs.Length / 2))
        $fs.SetLength($len)
    }
    finally { $fs.Close() }
    Assert-True ($len -gt 0) ('S2 已把库截断到一半（{0} 字节）' -f $len)

    $verifyOut = & $Exe verify -db $corrupt 2>&1
    $verifyCode = $LASTEXITCODE
    Assert-True ($verifyCode -ne 0) ('S2 verify 对损坏库返回非 0（实际 {0}）' -f $verifyCode)
    Assert-True (([string]::Join(' ', $verifyOut)).Trim().Length -gt 0) 'S2 verify 有失败原因输出'

    # 服务启动行为：必须明确失败退出（fail-closed），不能假装启动成功。
    $port = Get-FreePort
    $badRun = Invoke-ExeCapture -ArgumentList @('serve', '-db', $corrupt, '-addr', ('127.0.0.1:' + $port), '-probe', 'fake') `
        -WorkingDirectory $ctx.Root -Environment (IsolatedEnv $ctx) -TimeoutMs 20000
    Assert-True (-not $badRun.TimedOut) 'S2 服务对损坏库 fail-closed（进程自行退出）'
    Assert-True ($null -ne $badRun.ExitCode -and $badRun.ExitCode -ne 0) ('S2 失败退出码非 0（实际 {0}）' -f $badRun.ExitCode)
    Assert-True ($badRun.Stderr.Trim().Length -gt 0) 'S2 启动失败有明确日志（stderr 非空）'
}

# =====================================================================
# S3：备份目录不可写 → 备份失败可观测（审计 + state.lastError），服务不崩
# =====================================================================
function Scenario-BackupUnwritable([hashtable]$ctx) {
    Write-FI 'S3 备份目录不可写（backups 是普通文件）'
    New-SeedDB $ctx
    # 用「backups 是普通文件」模拟目录不可写：创建目录/写文件都会失败，且不需要管理员。
    $fakeBackups = Join-Path $ctx.Data 'backups'
    New-Item -ItemType Directory -Force -Path $fakeBackups | Out-Null
    Remove-Item -LiteralPath $fakeBackups -Recurse -Force
    [IO.File]::WriteAllText($fakeBackups, 'not a directory')

    $port = Get-FreePort
    $inst = Start-TempInstance $ctx ('127.0.0.1:' + $port)
    Assert-True (Wait-Health $inst $TimeoutSec) 'S3 实例仍正常启动'

    # 启动时的自动备份检查会失败；等它写入审计与 state。
    $sawFail = Wait-Condition ({
            try {
                $st = Invoke-RestMethod -Uri ($inst.Base + '/api/state') -TimeoutSec 3
                return ($st.backupAuto.lastRunOK -eq $false)
            }
            catch { return $false }
        }) 15
    Assert-True $sawFail 'S3 state.backupAuto.lastRunOK=false（失败暴露给状态接口）'

    $audit = Invoke-Api $inst.Base '/api/audit?kind=backup_auto_failed&limit=5'
    $auditCount = 0
    if ($audit.Code -eq 200 -and $audit.Body.items) { $auditCount = @($audit.Body.items).Count }
    Assert-True ($auditCount -ge 1) ('S3 审计有 backup_auto_failed 事件（{0} 条）' -f $auditCount)

    # 通知路径也被触发（默认 kill-switch 下跳过，但计数器可证「通知子系统被调用过」）。
    $metrics = Invoke-Api $inst.Base '/api/metrics'
    $skipNotify = 0
    if ($metrics.Code -eq 200 -and $metrics.Body.counters.notify.byReason) {
        $skipNotify = [int]$metrics.Body.counters.notify.byReason.notify_disabled
    }
    Assert-True ($skipNotify -ge 1) ('S3 通知被触发并记录跳过原因（notify_disabled={0}）' -f $skipNotify)

    # 手动备份也失败，但服务不崩、其它接口照常。
    $manual = Invoke-Api $inst.Base '/api/backup' 'POST' '{}'
    Assert-True ($manual.Code -eq 500) ('S3 手动备份返回 500（实际 {0}）' -f $manual.Code)
    $health = Invoke-Api $inst.Base '/api/health'
    Assert-True ($health.Code -eq 200 -and $health.Body.ok -eq $true) 'S3 备份失败后服务仍健康（不崩）'
    Stop-TempInstance $inst
}

# =====================================================================
# S4：通知渠道不可用 → 业务不受影响
# =====================================================================
function Scenario-NotifyUnavailable([hashtable]$ctx) {
    Write-FI 'S4-A 通知子系统禁用（NOTIFY_DISABLED=1）时业务不受影响'
    New-SeedDB $ctx
    $fakeBackups = Join-Path $ctx.Data 'backups'
    New-Item -ItemType Directory -Force -Path $fakeBackups | Out-Null
    Remove-Item -LiteralPath $fakeBackups -Recurse -Force
    [IO.File]::WriteAllText($fakeBackups, 'not a directory')

    $port = Get-FreePort
    $inst = Start-TempInstance $ctx ('127.0.0.1:' + $port)
    Assert-True (Wait-Health $inst $TimeoutSec) 'S4-A 实例就绪'

    $task = Invoke-Api $inst.Base '/api/tasks' 'POST' (@{ title = 'fi-notify-probe'; resources = @('cpu'); kind = 'file' } | ConvertTo-Json)
    Assert-True ($task.Code -eq 200) ('S4-A 业务写操作照常成功（{0}）' -f $task.Code)

    $ok = Wait-Condition ({
            try {
                $m = Invoke-RestMethod -Uri ($inst.Base + '/api/metrics') -TimeoutSec 3
                return ([int]$m.counters.notify.byReason.notify_disabled -ge 1)
            }
            catch { return $false }
        }) 15
    Assert-True $ok 'S4-A 通知被调用但按 kill-switch 跳过（notify_disabled 计数 >=1）'

    $health = Invoke-Api $inst.Base '/api/health'
    Assert-True ($health.Code -eq 200 -and $health.Body.ok -eq $true) 'S4-A 通知不可用不影响服务健康'
    $state = Invoke-Api $inst.Base '/api/state'
    Assert-True ($state.Code -eq 200) 'S4-A 通知不可用不影响 state 读取'
    Stop-TempInstance $inst

    if (-not $AllowNotifyProbe) {
        Write-FI 'S4-B 跳过（加 -AllowNotifyProbe 才跑：用临时数据目录里的本机死端点验证真实投递失败）'
        return
    }

    Write-FI 'S4-B 真实通知渠道不可达（临时数据目录 + 本机死端点，仅此实例关闭 kill-switch）'
    $ctxB = New-ScenarioRoot 'notify'
    New-SeedDB $ctxB
    $channelsPath = Join-Path $ctxB.Data 'notify-channels.json'
    $channels = @{
        version  = 1
        channels = @(@{
                id = 'fi-dead-endpoint'; type = 'webhook'; name = 'fi-dead'; enabled = $true
                minSeverity = 'info'
                config      = @{ url = 'https://127.0.0.1:1/hook' }
            })
    } | ConvertTo-Json -Depth 8
    [IO.File]::WriteAllText($channelsPath, $channels, (New-Object System.Text.UTF8Encoding($false)))
    # 备份目录坏掉 → 触发 backup_failed 通知（critical）→ 投递死端点必失败。
    $fakeBackupsB = Join-Path $ctxB.Data 'backups'
    New-Item -ItemType Directory -Force -Path $fakeBackupsB | Out-Null
    Remove-Item -LiteralPath $fakeBackupsB -Recurse -Force
    [IO.File]::WriteAllText($fakeBackupsB, 'not a directory')

    $port2 = Get-FreePort
    $inst2 = Start-TempInstance $ctxB ('127.0.0.1:' + $port2) -AllowNotify
    Assert-True (Wait-Health $inst2 $TimeoutSec) 'S4-B 实例就绪（仅临时数据目录）'

    $failed = Wait-Condition ({
            try {
                $m = Invoke-RestMethod -Uri ($inst2.Base + '/api/metrics') -TimeoutSec 3
                return ([int]$m.counters.notify.failed -ge 1)
            }
            catch { return $false }
        }) 20
    Assert-True $failed 'S4-B 通知投递失败被计数（notify.failed >=1）'

    $taskB = Invoke-Api $inst2.Base '/api/tasks' 'POST' (@{ title = 'fi-after-notify-fail'; resources = @('cpu'); kind = 'file' } | ConvertTo-Json)
    Assert-True ($taskB.Code -eq 200) 'S4-B 通知投递失败后业务写操作照常成功'
    $healthB = Invoke-Api $inst2.Base '/api/health'
    Assert-True ($healthB.Code -eq 200 -and $healthB.Body.ok -eq $true) 'S4-B 通知投递失败后服务仍健康'
    Stop-TempInstance $inst2
    # S4-B 自己建了第二个临时根目录（主循环只清理 S4 的），这里单独清理。
    if (-not $KeepTemp) { Remove-TempRoot $ctxB.Root }
    else { Write-FI ('保留临时目录：{0}' -f $ctxB.Root) }
}

# =====================================================================
# S5：端口被占 → 显式 -addr 明确报错；-addr auto 换端口
# =====================================================================
function Scenario-PortBusy([hashtable]$ctx) {
    Write-FI 'S5 端口被占'
    New-SeedDB $ctx
    $listener = [Net.Sockets.TcpListener]::new([Net.IPAddress]::Loopback, 0)
    $listener.Start()
    $busyPort = $listener.LocalEndpoint.Port
    try {
        $port = $busyPort
        $busyRun = Invoke-ExeCapture -ArgumentList @('serve', '-db', $ctx.DB, '-addr', ('127.0.0.1:' + $port), '-probe', 'fake') `
            -WorkingDirectory $ctx.Root -Environment (IsolatedEnv $ctx) -TimeoutMs 20000
        Assert-True (-not $busyRun.TimedOut) 'S5 显式 -addr 被占时 fail-closed（进程退出）'
        Assert-True ($null -ne $busyRun.ExitCode -and $busyRun.ExitCode -ne 0) ('S5 端口被占退出码非 0（实际 {0}）' -f $busyRun.ExitCode)
        Assert-True ($busyRun.Stderr.Trim().Length -gt 0) 'S5 端口被占有明确错误日志'
    }
    finally { $listener.Stop() }

    # -addr auto：自动跳到没被占的候选端口（8788 起，绝不碰生产 8787）。
    $autoCtx = @{ Root = $ctx.Root; Data = $ctx.Data; DB = $ctx.DB }
    # auto 模式下 base 未知：从隔离的 PROGRAMDATA 里读公布的 service-addr.json。
    $savedPD = $env:PROGRAMDATA
    $savedLAD = $env:LOCALAPPDATA
    $savedData = $env:ARBITER_DATA_DIR
    $savedNotify = $env:ARBITER_NOTIFY_DISABLED
    Set-ProcessEnv 'PROGRAMDATA' (Join-Path $ctx.Root 'ProgramDataAuto')
    Set-ProcessEnv 'LOCALAPPDATA' (Join-Path $ctx.Root 'LocalAppDataAuto')
    Set-ProcessEnv 'ARBITER_DATA_DIR' $ctx.Data
    Set-ProcessEnv 'ARBITER_NOTIFY_DISABLED' '1'
    $outLog = Join-Path $ctx.Root 'serve-auto.out.log'
    $errLog = Join-Path $ctx.Root 'serve-auto.err.log'
    $autoProc = Start-Process -FilePath $Exe `
        -ArgumentList @('serve', '-db', $ctx.DB, '-addr', 'auto', '-probe', 'fake') `
        -WorkingDirectory $ctx.Root -PassThru -WindowStyle Hidden `
        -RedirectStandardOutput $outLog -RedirectStandardError $errLog
    Set-ProcessEnv 'PROGRAMDATA' $savedPD
    Set-ProcessEnv 'LOCALAPPDATA' $savedLAD
    Set-ProcessEnv 'ARBITER_DATA_DIR' $savedData
    Set-ProcessEnv 'ARBITER_NOTIFY_DISABLED' $savedNotify

    $addrFile = Join-Path $ctx.Root 'ProgramDataAuto\arbiter\service-addr.json'
    $autoState = @{ Base = $null }
    $discovered = Wait-Condition ({
            if (Test-Path -LiteralPath $addrFile) {
                try {
                    $rec = Get-Content -LiteralPath $addrFile -Raw | ConvertFrom-Json
                    if ($rec.base) {
                        # 用哈希表引用把结果带出闭包（不要用 $script:：.GetNewClosure() 里
                        # $script: 指向闭包自己的模块作用域，外层读不到）。
                        $autoState.Base = [string]$rec.base
                        return $true
                    }
                }
                catch { }
            }
            return $false
        }) 20
    $autoBase = $autoState.Base
    Assert-True $discovered ('S5 -addr auto 公布了实际端口（{0}）' -f $autoBase)
    if ($discovered) {
        $autoInst = @{ Process = $autoProc; Base = $autoBase; OutLog = $outLog; ErrLog = $errLog }
        Assert-True (Wait-Health $autoInst $TimeoutSec) 'S5 -addr auto 自动换端口后服务可用'
        if ($autoBase -match ':(\d+)$') {
            Assert-True ([int]$Matches[1] -ne $busyPort) ('S5 auto 换到了别的端口（{0} != 被占的 {1}）' -f $Matches[1], $busyPort)
        }
        else {
            Assert-True $false ('S5 auto 返回的地址无法解析端口：{0}' -f $autoBase)
        }
    }
    Stop-TempInstance @{ Process = $autoProc }
}

# =====================================================================
# 主流程
# =====================================================================
Write-FI ('使用可执行文件：{0}' -f $Exe)
$scenarios = @(
    @{ Name = 'S1-write-kill'; Run = { param($c) Scenario-WriteKill $c } },
    @{ Name = 'S2-corrupt-db'; Run = { param($c) Scenario-CorruptDB $c } },
    @{ Name = 'S3-backup-unwritable'; Run = { param($c) Scenario-BackupUnwritable $c } },
    @{ Name = 'S4-notify-unavailable'; Run = { param($c) Scenario-NotifyUnavailable $c } },
    @{ Name = 'S5-port-busy'; Run = { param($c) Scenario-PortBusy $c } }
)

foreach ($s in $scenarios) {
    $ctx = New-ScenarioRoot $s.Name
    try {
        & $s.Run $ctx
    }
    catch {
        Write-Host ('[FAIL] {0} 异常：{1}' -f $s.Name, $_.Exception.Message) -ForegroundColor Red
        $script:failures++
    }
    # 场景结束确保没有残留进程（按临时目录路径兜底杀：只杀本脚本起的 exe 进程）
    $alive = @(Get-Process -Name 'arbiter' -ErrorAction SilentlyContinue | Where-Object { $_.Path -eq $Exe })
    foreach ($p in $alive) { Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue }
    if (-not $KeepTemp) {
        Remove-TempRoot $ctx.Root
    }
    else {
        Write-FI ('保留临时目录：{0}' -f $ctx.Root)
    }
}

if ($script:failures -gt 0) {
    Write-Host ('[FAIL] 故障注入演练失败：{0} 项不符合预期' -f $script:failures) -ForegroundColor Red
    exit 1
}
Write-Host '[PASS] 故障注入演练通过：5 个场景行为全部符合预期' -ForegroundColor Green
exit 0
