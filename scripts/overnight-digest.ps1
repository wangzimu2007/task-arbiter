<#
  overnight-digest.ps1 —— 从 v1 的日志与 state 生成"夜间任务结果"的 markdown 表

  用途：隔夜报告第 2 节（六条夜间任务结果）不用手抄，直接跑这个脚本贴过去。

  数据源（只读）：
    - <v1 目录>\logs\wrap-YYYYMMDD.log    任务申请/租约/释放（v1 目录由 ArbiterTools.Get-V1Dir 解析）
    - GET 127.0.0.1:8787/api/state        任务状态与租约（端口可用 ARBITER_URL 覆盖）
    - <v1 目录>\deferred\*.json           延期记录（若存在）

  用法：
      .\scripts\overnight-digest.ps1                 # 今天
      .\scripts\overnight-digest.ps1 -Date 20261201  # 指定日期
      .\scripts\overnight-digest.ps1 -OutFile x.md   # 另存
#>
param(
    [string]$Date = (Get-Date -Format 'yyyyMMdd'),
    [string]$WrapLog = '',
    [string]$OutFile = '',
    [string]$Since = '03:30',   # 只统计这个时间窗内的记录（夜间任务窗，03:30 起以覆盖 Purge-Guard）
    [string]$Until = '09:00'
)

$ErrorActionPreference = 'Continue'
. (Join-Path $PSScriptRoot 'resolve-endpoint.ps1')
. (Join-Path $PSScriptRoot 'arbiter-paths.ps1')
if (-not $WrapLog) { $WrapLog = Join-Path (Get-V1WrapDir) "wrap-$Date.log" }

$lines = @()
$lines += "## 夜间任务结果（$Date，窗口 $Since–$Until）"
$lines += ''

$dayStart = [datetime]::ParseExact($Date, 'yyyyMMdd', $null)
$winFrom = $dayStart.Add([timespan]::Parse($Since))
$winTo = $dayStart.Add([timespan]::Parse($Until))

# 1) 从 wrap 日志提取每条任务的关键事件（只保留时间窗内）
$events = @{}
if (Test-Path $WrapLog) {
    foreach ($row in Get-Content $WrapLog -Encoding UTF8) {
        # 形如：[2026-12-01 04:10:02] [INFO] [Daily-All] 拿到租约 lease-xxxx
        if ($row -match '^\[(?<ts>[\d\-: ]+)\]\s+\[(?<lvl>\w+)\]\s+\[(?<task>[^\]]+)\]\s+(?<msg>.+)$') {
            $task = $Matches['task']; $ts = $Matches['ts']; $msg = $Matches['msg']; $lvl = $Matches['lvl']
            $when = [datetime]::MinValue
            if (-not [datetime]::TryParse($ts, [ref]$when)) { continue }
            if ($when -lt $winFrom -or $when -gt $winTo) { continue }
            if (-not $events.ContainsKey($task)) {
                $events[$task] = [ordered]@{ 任务 = $task; 首次 = $ts; 最后 = $ts; 申请 = ''; 租约 = ''; 结果 = ''; 错误 = 0; 关键 = (New-Object System.Collections.Generic.List[string]) }
            }
            $e = $events[$task]
            $e['最后'] = $ts
            if ($msg -match '申请成功|状态=(approved|pending)') { $e['申请'] = $msg }
            if ($msg -match '拿到租约') { $e['租约'] = $msg }
            if ($msg -match '已释放租约.*result=(\w+)') { $e['结果'] = $Matches[1] }
            if ($lvl -eq 'ERROR') { $e['错误'] = [int]$e['错误'] + 1 }
            if ($msg -match '拒绝|延期|失败|等租约|抢占') {
                if (-not $e['关键'].Contains($msg)) { $e['关键'].Add($msg) }
            }
        }
    }
}

if ($events.Count -gt 0) {
    $lines += '| 任务 | 首次 | 最后 | 结果 | 错误 | 关键信息 |'
    $lines += '|---|---|---|---|---|---|'
    foreach ($k in ($events.Keys | Sort-Object)) {
        $e = $events[$k]
        $note = if ($e['关键'].Count) { ($e['关键'] -join '；') } else { '' }
        $lines += ("| {0} | {1} | {2} | {3} | {4} | {5} |" -f $e['任务'], $e['首次'], $e['最后'], $e['结果'], $e['错误'], $note)
    }
} else {
    if (Test-Path $WrapLog) {
        $lines += "（日志存在，但 $Since–$Until 窗口内没有任务记录：$WrapLog）"
    } else {
        $lines += "（日志不存在：$WrapLog）"
    }
}

# 2) 当前 state 里的任务与租约
$lines += ''
$lines += '### 当前 state'
$lines += ''
try {
    $base = if ($env:ARBITER_URL) { $env:ARBITER_URL.TrimEnd('/') } else { try { Resolve-ArbiterUrl -Prefer v1 -TimeoutSec 2 } catch { '' } }
    $s = if ($base) { Invoke-RestMethod ($base + '/api/state') -TimeoutSec 8 } else { $null }
    if (-not $s) { throw "没有可用的 arbiter 地址" }
    $lines += ("- mode: **{0}**  week={1}  tasks={2}  leases={3}  debts={4}" -f `
        $s.mode, $s.currentWeek, @($s.tasks).Count, @($s.leases).Count, @($s.debts).Count)
    if (@($s.tasks).Count -gt 0) {
        $lines += ''
        $lines += '| 任务 | 状态 | 类型 | 创建 | 原因 |'
        $lines += '|---|---|---|---|---|'
        foreach ($t in $s.tasks) {
            # R3-V3 C16：外部消费 /api/state 时标题已脱敏为 [redacted]；用 ID 兜底而不是输出空/假标题。
            $tTitle = if ($t.title -and $t.title -ne '[redacted]') { $t.title } else { $t.id + '（标题未披露）' }
            $lines += ("| {0} | {1} | {2} | {3} | {4} |" -f $tTitle, $t.status, $t.kind, $t.createdAt, $t.reason)
        }
    }
    if (@($s.leases).Count -gt 0) {
        $lines += ''
        $lines += '| 租约 | 任务 | 到期 | 过期 |'
        $lines += '|---|---|---|---|'
        foreach ($l in $s.leases) {
            # R3-V3 C16：租约标题对外同样脱敏；回退显示租约 ID。
            $lTitle = if ($l.title -and $l.title -ne '[redacted]') { $l.title } else { $l.id + '（标题未披露）' }
            $lines += ("| {0} | {1} | {2} | {3} |" -f $l.id, $lTitle, $l.expiresAt, $l.expired)
        }
    }
} catch {
    $lines += "（v1 查询失败：$($_.Exception.Message)）"
}

# 3) 延期记录（v1 目录由 Get-V1Dir 解析，环境变量 ARBITER_V1_DIR 可覆盖）
$deferred = Join-Path (Get-V1Dir) 'deferred'
if (Test-Path $deferred) {
    $files = @(Get-ChildItem $deferred -Filter '*.json' -ErrorAction SilentlyContinue)
    $lines += ''
    $lines += ("延期记录：**{0}** 条" -f $files.Count)
    if ($files.Count -gt 0) {
        $files | Select-Object -First 10 | ForEach-Object { $lines += ("- {0}" -f $_.Name) }
    }
}

$text = ($lines -join "`n")
if ($OutFile) {
    [IO.File]::WriteAllText($OutFile, $text, (New-Object System.Text.UTF8Encoding($false)))
    Write-Host "已写入 $OutFile"
} else {
    Write-Output $text
}
exit 0
