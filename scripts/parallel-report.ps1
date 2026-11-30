<#
  parallel-report.ps1 —— 读 logs\parallel-*.csv，出一份"v1 vs v2 并行观察"小结

  用法：
      .\scripts\parallel-report.ps1                      # 看今天的
      .\scripts\parallel-report.ps1 -Csv logs\x.csv      # 指定文件
  退出码：0
#>
param(
    [string]$Csv = ''
)

$ErrorActionPreference = 'Continue'
$root = Split-Path -Parent $PSScriptRoot
if (-not $Csv) {
    $latest = Get-ChildItem (Join-Path $root 'logs') -Filter 'parallel-*.csv' -ErrorAction SilentlyContinue |
              Sort-Object LastWriteTime -Descending | Select-Object -First 1
    if (-not $latest) { Write-Host '没有找到 parallel-*.csv' -ForegroundColor Yellow; exit 0 }
    $Csv = $latest.FullName
}

$rows = @(Import-Csv $Csv)
if (-not $rows -or $rows.Count -eq 0) { Write-Host "没有数据：$Csv" -ForegroundColor Yellow; exit 0 }

$cols = @(
    @{ k = 'mode';  label = 'mode' },
    @{ k = 'tasks'; label = 'tasks' },
    @{ k = 'leases'; label = 'leases' },
    @{ k = 'debts'; label = 'debts' },
    @{ k = 'cal';   label = 'calendar' },
    @{ k = 'resv';  label = 'reserved' },
    @{ k = 'week';  label = 'currentWeek' }
)

$mismatch = @{}
foreach ($c in $cols) { $mismatch[$c.label] = 0 }

$last = $rows[-1]
foreach ($r in $rows) {
    foreach ($c in $cols) {
        $a = $r."v1_$($c.k)"
        $b = $r."v2_$($c.k)"
        if ("$a" -ne "$b") { $mismatch[$c.label]++ }
    }
}

$vramDeltas = @()
foreach ($r in $rows) {
    if ($r.v1_vramFree -and $r.v2_vramFree -and $r.v1_vramFree -ne 'ERR' -and $r.v2_vramFree -ne 'ERR') {
        $vramDeltas += [math]::Abs([double]$r.v1_vramFree - [double]$r.v2_vramFree)
    }
}

Write-Host "并行观察小结：$Csv" -ForegroundColor Cyan
Write-Host ("  采样点：{0} 个，{1} → {2}" -f $rows.Count, $rows[0].time, $last.time)
Write-Host ''
Write-Host '  字段一致率：'
foreach ($c in $cols) {
    $bad = $mismatch[$c.label]
    $ok = $rows.Count - $bad
    $pct = if ($rows.Count) { [math]::Round(100.0 * $ok / $rows.Count, 1) } else { 0 }
    $color = if ($bad -eq 0) { 'Green' } else { 'Yellow' }
    Write-Host ("    {0,-12} {1}/{2} 一致（{3}%）" -f $c.label, $ok, $rows.Count, $pct) -ForegroundColor $color
}
if ($vramDeltas.Count -gt 0) {
    $avg = [math]::Round(($vramDeltas | Measure-Object -Average).Average, 2)
    $max = [math]::Round(($vramDeltas | Measure-Object -Maximum).Maximum, 2)
    Write-Host ''
    Write-Host ("  vramFree 差值：平均 {0} GB，最大 {1} GB（两边采样时刻不同，正常有零点几的抖动）" -f $avg, $max)
}

Write-Host ''
if (($mismatch.Values | Measure-Object -Sum).Sum -eq 0) {
    Write-Host '结论：所有稳定字段全程一致。' -ForegroundColor Green
} else {
    Write-Host '结论：存在不一致，逐项见上表。' -ForegroundColor Yellow
}
Write-Host ''
Write-Host '  最后一个采样点：' -ForegroundColor DarkGray
Write-Host ("    v1: mode={0} tasks={1} leases={2} week={3}" -f $last.v1_mode, $last.v1_tasks, $last.v1_leases, $last.v1_week)
Write-Host ("    v2: mode={0} tasks={1} leases={2} week={3}" -f $last.v2_mode, $last.v2_tasks, $last.v2_leases, $last.v2_week)
exit 0
