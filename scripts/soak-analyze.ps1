<#
  soak-analyze.ps1 —— 分析 soak 采样（T54）

  用途：
    读取 soak-monitor.ps1 产出的 samples.jsonl，自动算出：
      - 采样数 / 覆盖时长 / 实际间隔（中位数、最大间隔、断档次数）
      - 服务重启（pid 变化次数、每个 pid 的起止时间）
      - health/ready 失败次数
      - 内存 / 句柄 / goroutine / tasks / dbBytes 的 min/max/avg 趋势
      - 结论（PASS / WARN / FAIL）：FAIL=有 health 失败或断档超过 2 个间隔；WARN=有重启

  用途场景：
    早报 / T54 长跑报告；不依赖服务在线（只读文件）。

  用法：
    powershell -File scripts\soak-analyze.ps1
    powershell -File scripts\soak-analyze.ps1 -Samples <samples.jsonl> -Out docs\SOAK-ANALYSIS.md
    powershell -File scripts\soak-analyze.ps1 -Json

  参数：
    -Samples <path>  采样文件；默认取 deploy-artifacts 下最新的 soak-*/samples.jsonl
    -Out <path>      输出 Markdown 文件（相对仓库根；可选）
    -Json            以 JSON 输出（便于脚本消费）
    -IntervalSec     预期采样间隔（默认 300）

  退出码：
    0 = 分析完成（无论结论）；1 = 没找到样本/解析失败。

  已知坑：
    - samples.jsonl 里一行一个 JSON，坏行跳过并计数；
    - 重启/部署会让“连续运行”断档：结论会标 WARN 并列出 pid 变化；
    - 只看采样事实，不判断业务正确性。
#>
[CmdletBinding()]
param(
    [string]$Samples = '',
    [string]$Out = '',
    [switch]$Json,
    [int]$IntervalSec = 300
)

$ErrorActionPreference = 'Stop'
$repoRoot = Split-Path -Parent $PSScriptRoot

function Fail([string]$msg) {
    Write-Host ('FAIL ' + $msg)
    exit 1
}

if ([string]::IsNullOrWhiteSpace($Samples)) {
    $cand = Get-ChildItem (Join-Path $repoRoot 'deploy-artifacts') -Directory -Filter 'soak-*' -ErrorAction SilentlyContinue |
        Sort-Object LastWriteTime -Descending | Select-Object -First 1
    if (-not $cand) { Fail ' deploy-artifacts 下没有 soak-* 目录' }
    $Samples = Join-Path $cand.FullName 'samples.jsonl'
}
if (-not (Test-Path -LiteralPath $Samples)) { Fail (' 找不到采样文件：' + $Samples) }

$rows = New-Object System.Collections.ArrayList
$bad = 0
foreach ($line in Get-Content -LiteralPath $Samples -Encoding UTF8) {
    $line = $line.Trim()
    if (-not $line) { continue }
    try {
        $obj = $line | ConvertFrom-Json
        if ($null -ne $obj -and $obj.at) { [void]$rows.Add($obj) }
        else { $bad++ }
    } catch { $bad++ }
}
if ($rows.Count -eq 0) { Fail ' 没有可解析的采样行' }

function To-Date([string]$s) {
    try { return [datetime]::Parse($s) } catch { return $null }
}
$times = @($rows | ForEach-Object { To-Date ([string]$_.at) } | Where-Object { $_ })
if ($times.Count -lt 2) {
    $span = 0.0
} else {
    $span = ($times[-1] - $times[0]).TotalMinutes
}
$gaps = @()
for ($i = 1; $i -lt $times.Count; $i++) {
    $g = ($times[$i] - $times[$i - 1]).TotalSeconds
    if ($g -gt 0) { $gaps += $g }
}

function Stat($values) {
    $arr = @($values | Where-Object { $null -ne $_ })
    if ($arr.Count -eq 0) { return $null }
    $m = $arr | Measure-Object -Minimum -Maximum -Average
    return [ordered]@{ min = [math]::Round($m.Minimum, 1); max = [math]::Round($m.Maximum, 1); avg = [math]::Round($m.Average, 1); n = $arr.Count }
}

$healthFail = @($rows | Where-Object { $_.healthOk -ne $true }).Count
$readyFail = @($rows | Where-Object { $_.ready -ne $true }).Count
$pids = @($rows | ForEach-Object { [string]$_.pid } | Where-Object { $_ } | Select-Object -Unique)
$pidSpans = @()
foreach ($p in $pids) {
    $pr = @($rows | Where-Object { [string]$_.pid -eq $p })
    $pidSpans += [ordered]@{
        pid   = $p
        first = [string]$pr[0].at
        last  = [string]$pr[-1].at
        count = $pr.Count
    }
}
$maxGap = if ($gaps.Count) { ($gaps | Measure-Object -Maximum).Maximum } else { 0 }
$gapBreaks = @($gaps | Where-Object { $_ -gt ($IntervalSec * 2) }).Count
$intervalSorted = @($gaps | Sort-Object)
$medianGap = if ($intervalSorted.Count) { $intervalSorted[[int]($intervalSorted.Count / 2)] } else { 0 }

$verdict = 'PASS'
if ($healthFail -gt 0 -or $readyFail -gt 0 -or $gapBreaks -gt 0) { $verdict = 'FAIL' }
elseif ($pids.Count -gt 1) { $verdict = 'WARN' }

# 稳态段（最后 50% 样本）：避免把启动预热误读成泄漏。给 mean/min/max/首末差/每小时斜率。
$steadyRows = @($rows | Select-Object -Skip ([int][Math]::Floor($rows.Count / 2)))
$steady = @{}
if ($steadyRows.Count -ge 2) {
    foreach ($k in @('workingSetMB', 'handles', 'goroutines', 'tasks', 'dbBytes')) {
        $vals = @($steadyRows | ForEach-Object { $_.$k } | Where-Object { $null -ne $_ })
        if ($vals.Count -lt 2) { continue }
        $st = Stat $vals
        $delta = [double]$vals[-1] - [double]$vals[0]
        $firstT = To-Date ([string]$steadyRows[0].at)
        $lastT = To-Date ([string]$steadyRows[-1].at)
        $mins = if ($firstT -and $lastT) { ($lastT - $firstT).TotalMinutes } else { 0 }
        $slope = if ($mins -gt 0) { [math]::Round($delta / ($mins / 60), 2) } else { 0 }
        $steady[$k] = [ordered]@{ min=$st.min; max=$st.max; avg=$st.avg; n=$st.n; delta=[math]::Round($delta,1); slopePerHour=$slope }
    }
}

$report = [ordered]@{
    samplesFile = Resolve-Path -LiteralPath $Samples | ForEach-Object { $_.Path }
    samples     = $rows.Count
    badLines    = $bad
    firstAt     = if ($times.Count) { $times[0].ToString('o') } else { '' }
    lastAt      = if ($times.Count) { $times[-1].ToString('o') } else { '' }
    spanMinutes = [math]::Round($span, 1)
    expectedIntervalSec = $IntervalSec
    medianIntervalSec = [math]::Round($medianGap, 1)
    maxIntervalSec = [math]::Round($maxGap, 1)
    gapBreaks   = $gapBreaks
    healthFail  = $healthFail
    readyFail   = $readyFail
    restarts    = [math]::Max(0, $pids.Count - 1)
    pids        = $pidSpans
    workingSetMB = Stat ($rows | ForEach-Object { $_.workingSetMB })
    handles      = Stat ($rows | ForEach-Object { $_.handles })
    goroutines   = Stat ($rows | ForEach-Object { $_.goroutines })
    tasks        = Stat ($rows | ForEach-Object { $_.tasks })
    dbBytes      = Stat ($rows | ForEach-Object { $_.dbBytes })
    verdict     = $verdict
    steady      = $steady
}

if ($Json) {
    $report | ConvertTo-Json -Depth 6
} else {
    $lines = @()
    $lines += '# Soak 采样分析'
    $lines += ''
    $lines += ('- 样本：{0} 条（坏行 {1}）' -f $report.samples, $report.badLines)
    $lines += ('- 覆盖：{0} → {1}（{2} 分钟）' -f $report.firstAt, $report.lastAt, $report.spanMinutes)
    $lines += ('- 间隔：中位 {0}s / 最大 {1}s；断档（> {2}s）{3} 次' -f $report.medianIntervalSec, $report.maxIntervalSec, ($IntervalSec * 2), $report.gapBreaks)
    $lines += ('- health 失败 {0} 次 / ready 失败 {1} 次' -f $report.healthFail, $report.readyFail)
    $lines += ('- 服务 pid：{0} 个（重启 {1} 次）' -f $pids.Count, $report.restarts)
    foreach ($p in $pidSpans) { $lines += ('  - pid {0}：{1} 条，{2} → {3}' -f $p.pid, $p.count, $p.first, $p.last) }
    foreach ($k in @('workingSetMB', 'handles', 'goroutines', 'tasks', 'dbBytes')) {
        $st = $report[$k]
        if ($st) { $lines += ('- {0}：min {1} / avg {2} / max {3}（{4} 点）' -f $k, $st.min, $st.avg, $st.max, $st.n) }
    }
    if ($steady.Count -gt 0) {
        $lines += '- 稳态段（最后 50% 样本）：'
        foreach ($k in @('workingSetMB', 'handles', 'goroutines', 'tasks', 'dbBytes')) {
            if (-not $steady.ContainsKey($k)) { continue }
            $s = $steady[$k]
            $lines += ('  - {0}：min {1} / avg {2} / max {3}；首末差 {4}；斜率 {5}/h（{6} 点）' -f $k, $s.min, $s.avg, $s.max, $s.delta, $s.slopePerHour, $s.n)
        }
    }
    $lines += ''
    $lines += ('结论：**{0}**' -f $report.verdict)
    if ($report.verdict -ne 'PASS') {
        $lines += ''
        $lines += '> WARN/FAIL 说明：覆盖窗口内发生过服务重启或采样断档/health 失败；「连续运行」需要从最终稳定实例重新计时。'
    }
    $text = $lines -join "`n"
    Write-Host $text
    if ($Out) {
        $outPath = $Out
        if (-not [IO.Path]::IsPathRooted($outPath)) { $outPath = Join-Path $repoRoot $outPath }
        $dir = Split-Path -Parent $outPath
        if ($dir) { New-Item -ItemType Directory -Force -Path $dir | Out-Null }
        [IO.File]::WriteAllText($outPath, $text + "`n", (New-Object Text.UTF8Encoding($false)))
        Write-Host ('已写入：' + $outPath)
    }
}
exit 0
