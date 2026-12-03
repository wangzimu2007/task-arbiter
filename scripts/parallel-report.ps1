<#
  parallel-report.ps1 —— 读 logs\parallel-*.csv，出"v1 vs v2 并行观察"小结

  判定口径（重要）：
    【必须一致】mode / calendar / reserved / currentWeek —— 只受时间表影响
    【预期分叉】tasks / leases / debts —— v2 用的是导入时的快照，不跑任务，
                 v1 有活动后数量必然不同；只统计"分叉了几次"，不当故障

  用法：
      .\scripts\parallel-report.ps1                      # 看最新的
      .\scripts\parallel-report.ps1 -Csv logs\x.csv      # 指定文件
  退出码：0 总是（只读报告）
#>
param([string]$Csv = '')

$ErrorActionPreference = 'Continue'
$root = Split-Path -Parent $PSScriptRoot
if (-not $Csv) {
    $latest = Get-ChildItem (Join-Path $root 'logs') -Filter 'parallel-*.csv' -ErrorAction SilentlyContinue |
              Sort-Object LastWriteTime -Descending | Select-Object -First 1
    if (-not $latest) { Write-Host '没有找到 parallel-*.csv' -ForegroundColor Yellow; exit 0 }
    $Csv = $latest.FullName
}

$rows = @(Import-Csv $Csv)
if ($rows.Count -eq 0) { Write-Host "没有数据：$Csv" -ForegroundColor Yellow; exit 0 }

$must = @(
    @{ k = 'mode'; label = 'mode' },
    @{ k = 'cal';  label = 'calendar' },
    @{ k = 'resv'; label = 'reserved' },
    @{ k = 'week'; label = 'currentWeek' }
)
$expected = @(
    @{ k = 'tasks';  label = 'tasks' },
    @{ k = 'leases'; label = 'leases' },
    @{ k = 'debts';  label = 'debts' }
)

function Compare-Col($cols, $rows) {
    $out = @()
    foreach ($c in $cols) {
        $bad = 0
        foreach ($r in $rows) {
            if ("$($r."v1_$($c.k)")" -ne "$($r."v2_$($c.k)")") { $bad++ }
        }
        $ok = $rows.Count - $bad
        $pct = if ($rows.Count) { [math]::Round(100.0 * $ok / $rows.Count, 1) } else { 0 }
        $out += [pscustomobject]@{ 字段 = $c.label; 一致 = "$ok/$($rows.Count)"; 百分比 = $pct; 次数 = $bad }
    }
    return $out
}

Write-Host "并行观察小结：$Csv" -ForegroundColor Cyan
Write-Host ("  采样点：{0} 个，{1} → {2}" -f $rows.Count, $rows[0].time, $rows[-1].time)
Write-Host ''

Write-Host '  【必须一致】时间表派生' -ForegroundColor DarkGray
Compare-Col $must $rows | Format-Table -AutoSize | Out-String | Write-Host

Write-Host '  【预期分叉】活动派生（v2 不跑任务，数量本就不同）' -ForegroundColor DarkGray
Compare-Col $expected $rows | Format-Table -AutoSize | Out-String | Write-Host

$vramDeltas = @()
foreach ($r in $rows) {
    if ($r.v1_vramFree -and $r.v2_vramFree -and $r.v1_vramFree -ne 'ERR' -and $r.v2_vramFree -ne 'ERR') {
        $vramDeltas += [math]::Abs([double]$r.v1_vramFree - [double]$r.v2_vramFree)
    }
}
if ($vramDeltas.Count -gt 0) {
    $avg = [math]::Round(($vramDeltas | Measure-Object -Average).Average, 2)
    $max = [math]::Round(($vramDeltas | Measure-Object -Maximum).Maximum, 2)
    Write-Host ("  vramFree 抖动：平均 {0} GB，最大 {1} GB（两边采样时刻不同，属正常）" -f $avg, $max)
}

$mustBad = 0
foreach ($c in $must) {
    foreach ($r in $rows) { if ("$($r."v1_$($c.k)")" -ne "$($r."v2_$($c.k)")") { $mustBad++ } }
}

# 刷新点：最近一次重导之后的行，活动字段才真正可比
$evFile = Join-Path $root 'logs\parallel-events.log'
if (Test-Path $evFile) {
    $events = @(Get-Content $evFile -Encoding utf8 | Where-Object { $_ })
    if ($events.Count -gt 0) {
        $lastEv = $events[-1]
        $m = [regex]::Match($lastEv, '^(?<ts>[\d\-: ]+)')
        if ($m.Success) {
            $ts = $m.Groups['ts'].Value.Trim()
            $after = @($rows | Where-Object { $_.time -ge $ts })
            Write-Host ''
            Write-Host ("  刷新事件：{0} 次，最近一次 {1}" -f $events.Count, $ts) -ForegroundColor DarkGray
            if ($after.Count -gt 0) {
                $okCnt = 0
                foreach ($r in $after) {
                    if ("$($r.v1_tasks)" -eq "$($r.v2_tasks)" -and "$($r.v1_leases)" -eq "$($r.v2_leases)") { $okCnt++ }
                }
                Write-Host ("  刷新后采样 {0} 个，其中 tasks/leases 完全一致 {1} 个" -f $after.Count, $okCnt) -ForegroundColor DarkGray
            }
        }
    }
}
Write-Host ''
if ($mustBad -eq 0) {
    Write-Host '结论：时间表派生字段全程一致（切换前的核心判据）。' -ForegroundColor Green
} else {
    Write-Host ("结论：时间表派生字段有 {0} 处不一致，需要逐条排查。" -f $mustBad) -ForegroundColor Yellow
}
$last = $rows[-1]
Write-Host ''
Write-Host '  最后一个采样点：' -ForegroundColor DarkGray
Write-Host ("    v1: mode={0} tasks={1} leases={2} week={3}" -f $last.v1_mode, $last.v1_tasks, $last.v1_leases, $last.v1_week)
Write-Host ("    v2: mode={0} tasks={1} leases={2} week={3}" -f $last.v2_mode, $last.v2_tasks, $last.v2_leases, $last.v2_week)
exit 0
