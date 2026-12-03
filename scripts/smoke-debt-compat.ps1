<#
  smoke-debt-compat.ps1 —— 恢复令牌（debt）三个端点的 v1 消费方冒烟测试

  用途：
    用真实 v2 二进制（临时库 + 随机端口）模拟 v1 消费方的读法，验证 T82 兼容层：
      1) _debt.ps1::Get-ArbiterDebts 读 $r.debts（GET /api/debts 必须是对象且带 debts/ledger/check）
      2) arbiter-executor.ps1 读 $due.due[].id / .snapshot.backends，且 v2 的 debt/freeRealGB 仍在
      3) /api/state.debts[] 带 repayable / repayHint / freeRealGB
    任何字段缺失 → FAIL（这些脚本读不到字段不会报错，只会静默失效，所以要显式断言）。

  谁调：
    人 / CI / 发版前手工冒烟。Go 单测（internal/api/debts_contract_test.go）与
    scripts/ab_compare.py 是常规门禁；本脚本是「真二进制 + 真 HTTP」的补充验证。

  参数：
    -ExePath <路径>   要测的 v2 可执行文件（默认取环境变量 ARBITER_V2_EXE，
                      否则 <仓库>\bin\arbiter.exe）。需要构建最新代码：
                        go build -o bin\arbiter.exe .\cmd\arbiter
    -KeepTemp         保留临时目录（默认跑完删除，便于排查时抓日志）

  依赖：
    PowerShell 5.1+。不需要管理员权限；只监听回环随机端口，不碰生产 8787 的 state。
    子进程用隔离的 PROGRAMDATA / LOCALAPPDATA，并在临时目录建独立 SQLite 库。

  输出：
    逐条 PASS/FAIL + 汇总行 RESULT=OK / RESULT=FAILED，失败时打印子进程 stderr 尾部。

  退出码：
    0 = 全部 PASS；1 = 有断言失败 / 二进制起不来
#>
param(
    [string]$ExePath = '',
    [switch]$KeepTemp
)

$ErrorActionPreference = 'Stop'

function Write-Step([string]$msg) { Write-Host ("  · " + $msg) -ForegroundColor Cyan }
$script:failed = 0

function Assert-True($cond, [string]$msg) {
    if ($cond) {
        Write-Host ("  PASS " + $msg) -ForegroundColor Green
    } else {
        Write-Host ("  FAIL " + $msg) -ForegroundColor Red
        $script:failed++
    }
}

function Test-HasProp($obj, [string]$name) {
    if ($null -eq $obj) { return $false }
    return (@($obj.PSObject.Properties.Name) -contains $name)
}

function Get-FreePort {
    $listener = New-Object System.Net.Sockets.TcpListener([System.Net.IPAddress]::Loopback, 0)
    $listener.Start()
    try {
        return ([System.Net.IPEndPoint]$listener.LocalEndpoint).Port
    } finally {
        $listener.Stop()
    }
}

# ---- 解析被测二进制 ----
if (-not $ExePath) { $ExePath = $env:ARBITER_V2_EXE }
if (-not $ExePath) {
    $ExePath = Join-Path (Split-Path -Parent $PSScriptRoot) 'bin\arbiter.exe'
}
if (-not (Test-Path -LiteralPath $ExePath)) {
    Write-Host ("找不到 v2 可执行文件：{0}" -f $ExePath) -ForegroundColor Red
    Write-Host '先构建：go build -o bin\arbiter.exe .\cmd\arbiter（或用 -ExePath 指定）'
    exit 1
}
$ExePath = (Resolve-Path -LiteralPath $ExePath).Path

$tmp = Join-Path ([IO.Path]::GetTempPath()) ('arbiter-debt-smoke-' + [guid]::NewGuid().ToString('N'))
$localAppData = Join-Path $tmp 'localappdata'
New-Item -ItemType Directory -Force -Path $localAppData | Out-Null
$dbPath = Join-Path $tmp 'v2.db'
$stdout = Join-Path $tmp 'stdout.log'
$stderr = Join-Path $tmp 'stderr.log'
$proc = $null
$port = Get-FreePort
$base = "http://127.0.0.1:$port"

Write-Host ("v2 冒烟：{0}（临时库 {1}）" -f $ExePath, $dbPath)

try {
    # ---- 启动隔离实例（PROGRAMDATA=空 + LOCALAPPDATA 指到临时目录，不污染机器级目录）----
    $oldProgramData = $env:PROGRAMDATA
    $oldLocalAppData = $env:LOCALAPPDATA
    $oldAllow = $env:ARBITER_ALLOW_UNVERIFIED_DESKTOP
    try {
        $env:PROGRAMDATA = ''
        $env:LOCALAPPDATA = $localAppData
        # 仅测试环境：本脚本不是桌面端 exe，跳过「进程身份」校验（cap 仍然必须正确）。
        $env:ARBITER_ALLOW_UNVERIFIED_DESKTOP = '1'
        $proc = Start-Process -FilePath $ExePath -PassThru -WindowStyle Hidden `
            -RedirectStandardOutput $stdout -RedirectStandardError $stderr `
            -ArgumentList @('serve', '-addr', "127.0.0.1:$port", '-db', $dbPath, '-probe', 'fake')
    } finally {
        $env:PROGRAMDATA = $oldProgramData
        $env:LOCALAPPDATA = $oldLocalAppData
        $env:ARBITER_ALLOW_UNVERIFIED_DESKTOP = $oldAllow
    }

    # ---- 等健康检查 ----
    $ready = $false
    for ($i = 0; $i -lt 150; $i++) {
        if ($proc.HasExited) { break }
        try {
            $null = Invoke-RestMethod -Uri "$base/api/health" -TimeoutSec 1
            $ready = $true
            break
        } catch {
            Start-Sleep -Milliseconds 200
        }
    }
    Assert-True $ready 'v2 临时实例启动（/api/health 通过）'
    if (-not $ready) {
        Write-Host '--- stderr 尾部 ---' -ForegroundColor Yellow
        Get-Content -LiteralPath $stderr -ErrorAction SilentlyContinue | Select-Object -Last 20
        exit 1
    }

    # ---- 打开读写模式（默认 readonly；写 settings 要桌面标记 + capability）----
    $capPath = Join-Path $localAppData 'arbiter\desktop-cap.txt'
    $cap = ''
    for ($i = 0; $i -lt 50; $i++) {
        if (Test-Path -LiteralPath $capPath) {
            $cap = (Get-Content -LiteralPath $capPath -Raw -Encoding UTF8).Trim()
            if ($cap) { break }
        }
        Start-Sleep -Milliseconds 100
    }
    if (-not $cap) {
        Write-Host '读不到 desktop-cap.txt（settings 初始化会 403）' -ForegroundColor Red
        exit 1
    }
    $desktopHeaders = @{
        'X-Arbiter-Client'      = 'desktop'
        'X-Arbiter-Desktop-Cap' = $cap
    }
    $settingsBody = @{ aiAccessMode = 'readwrite' } | ConvertTo-Json -Compress
    $null = Invoke-RestMethod -Uri "$base/api/settings" -Method Post `
        -ContentType 'application/json; charset=utf-8' -Body $settingsBody -Headers $desktopHeaders -TimeoutSec 5

    # ---- 1) 模拟 _debt.ps1::New-ArbiterDebt 建令牌（带 snapshot）----
    Write-Step '建令牌（带 snapshot，模拟 _debt.ps1）'
    $createPayload = @{
        holder     = 'arbiter'
        holderName = 'vram-prep'
        resource   = @{
            kind = 'vram'; amountGB = 5; backend = 'chat'
            model = 'strata:iq3_s'; port = 18081; label = '聊天'
        }
        snapshot   = @{ backends = @(@{ kind = 'chat'; model = 'strata:iq3_s' }) }
    } | ConvertTo-Json -Depth 8 -Compress
    $created = Invoke-RestMethod -Uri "$base/api/debts" -Method Post `
        -ContentType 'application/json; charset=utf-8' -Body $createPayload -TimeoutSec 10
    $debtId = [string]$created.debt.id
    Assert-True ([bool]$debtId) ("建令牌成功 id=" + $debtId)

    # ---- 2) 模拟 Get-ArbiterDebts：$r = GET /api/debts; @($r.debts) ----
    Write-Step 'GET /api/debts（_debt.ps1::Get-ArbiterDebts 读法）'
    $list = Invoke-RestMethod -Uri "$base/api/debts" -TimeoutSec 10
    Assert-True (Test-HasProp $list 'debts') '响应有 debts 键（v1 是对象，不是裸数组）'
    Assert-True (Test-HasProp $list 'ledger') '响应有 ledger 键'
    Assert-True (Test-HasProp $list 'check') '响应有 check 键'
    $debts = @($list.debts)
    Assert-True ($debts.Count -ge 1) ('@($r.debts) 至少 1 条，实际 ' + $debts.Count)
    if ($debts.Count -ge 1) {
        $d = $debts[0]
        Assert-True ([string]$d.id -eq $debtId) 'debts[0].id 与建令牌 id 一致'
        Assert-True (Test-HasProp $d 'snapshot') 'debts[0] 有 snapshot（v1 原始对象形状）'
        Assert-True (@($d.snapshot.backends).Count -ge 1) 'debts[0].snapshot.backends 非空'
        Assert-True (Test-HasProp $d 'staleAfterMin') 'debts[0] 有 staleAfterMin（v1 契约字段）'
        Assert-True ([string]$d.state -eq 'open') 'debts[0].state = open'
    }
    Assert-True (Test-HasProp $list.check $debtId) 'check 里有该令牌 id'
    if (Test-HasProp $list.check $debtId) {
        $chk = $list.check.$debtId
        Assert-True (Test-HasProp $chk 'repayable') 'check[id].repayable 存在'
        Assert-True (Test-HasProp $chk 'hint') 'check[id].hint 存在（v1 键名是 hint）'
        Assert-True (Test-HasProp $chk 'freeRealGB') 'check[id].freeRealGB 存在'
    }
    Assert-True ($list.ledger.vram.reservedGB -eq 5) 'ledger.vram.reservedGB = 5（借出已入账）'

    # ---- 3) 模拟 arbiter-executor.ps1：$due.due，读 $d.id / $d.snapshot.backends ----
    Write-Step 'GET /api/debts/due（executor 读 $d.id / $d.snapshot.backends）'
    $due = Invoke-RestMethod -Uri "$base/api/debts/due" -TimeoutSec 10
    $items = @($due.due)
    Assert-True ($items.Count -ge 1) ('due 至少 1 条，实际 ' + $items.Count)
    if ($items.Count -ge 1) {
        $item = $items[0]
        $v1Keys = @('id', 'resource', 'snapshot', 'hint')
        $missingV1 = @($v1Keys | Where-Object { -not (Test-HasProp $item $_) })
        Assert-True ($missingV1.Count -eq 0) ('due[0] 保留全部 v1 字段（缺：' + ($missingV1 -join ',') + '）')
        $v2Keys = @('debt', 'freeRealGB')
        $missingV2 = @($v2Keys | Where-Object { -not (Test-HasProp $item $_) })
        Assert-True ($missingV2.Count -eq 0) ('due[0] 保留全部 v2 字段（缺：' + ($missingV2 -join ',') + '）')
        Assert-True ([string]$item.id -eq $debtId) 'due[0].id 与令牌 id 一致（executor 靠它销账）'
        Assert-True (@($item.snapshot.backends).Count -ge 1) 'due[0].snapshot.backends 非空（executor 靠它恢复显存）'
        Assert-True ([string]$item.debt.id -eq $debtId) 'due[0].debt.id（v2 新字段）一致'
        Assert-True ($null -ne $item.freeRealGB) 'due[0].freeRealGB（v2 新字段）存在'
    }

    # ---- 4) /api/state.debts[] 三个读时计算字段 ----
    Write-Step 'GET /api/state 的 debts[]（v1 读时计算字段）'
    $state = Invoke-RestMethod -Uri "$base/api/state" -TimeoutSec 10
    $stateDebts = @($state.debts)
    Assert-True ($stateDebts.Count -ge 1) ('state.debts 至少 1 条，实际 ' + $stateDebts.Count)
    if ($stateDebts.Count -ge 1) {
        $sd = $stateDebts[0]
        $missing = @(@('repayable', 'repayHint', 'freeRealGB') | Where-Object { -not (Test-HasProp $sd $_) })
        Assert-True ($missing.Count -eq 0) ('state.debts[0] 三个计算字段都在（缺：' + ($missing -join ',') + '）')
        Assert-True ([bool]$sd.repayable -eq $true) 'state.debts[0].repayable = true'
    }
} catch {
    Write-Host ("异常：" + $_.Exception.Message) -ForegroundColor Red
    $script:failed++
    $stderrPath = Join-Path $tmp 'stderr.log'
    if (Test-Path -LiteralPath $stderrPath) {
        Write-Host '--- stderr 尾部 ---' -ForegroundColor Yellow
        Get-Content -LiteralPath $stderrPath | Select-Object -Last 20
    }
} finally {
    if ($proc -and -not $proc.HasExited) {
        try { $null = $proc.Kill() } catch { }
        try { $null = $proc.WaitForExit(5000) } catch { }
    }
    if (-not $KeepTemp) {
        Start-Sleep -Milliseconds 200
        Remove-Item -LiteralPath $tmp -Recurse -Force -ErrorAction SilentlyContinue
    } else {
        Write-Host ("临时目录保留：" + $tmp)
    }
}

if ($script:failed -eq 0) {
    Write-Host 'RESULT=OK（令牌兼容层三端点字段齐全）' -ForegroundColor Green
    exit 0
}
Write-Host ("RESULT=FAILED（" + $script:failed + " 项断言失败）") -ForegroundColor Red
exit 1
