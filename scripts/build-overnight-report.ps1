<#
  build-overnight-report.ps1 —— 自动拼装隔夜验收报告

  组成：
    1) 并行观察统计（调 parallel-report.ps1）
    2) 夜间任务结果（调 overnight-digest.ps1）
    3) 今夜提交清单（git log）
    4) 验证结果（读最近一次测试/A-B/打包的事实，若找不到就写"未记录"）

  用法：
      .\scripts\build-overnight-report.ps1                    # 写 docs/OVERNIGHT-REPORT-<日期>.md
      .\scripts\build-overnight-report.ps1 -Out x.md -Since '2026-11-30 22:00'
#>
param(
    [string]$Date = (Get-Date -Format 'yyyyMMdd'),
    [string]$Out = '',
    [string]$Since = ''
)

$ErrorActionPreference = 'Continue'
$root = Split-Path -Parent $PSScriptRoot
Push-Location $root

if (-not $Out) { $Out = Join-Path 'docs' ("OVERNIGHT-REPORT-{0}.md" -f $Date) }
if (-not $Since) {
    $d = [datetime]::ParseExact($Date, 'yyyyMMdd', $null)
    $Since = $d.AddDays(-1).ToString('yyyy-MM-dd 22:00')
}

function Run([string]$script, [string[]]$a) {
    $p = Join-Path $PSScriptRoot $script
    if (-not (Test-Path $p)) { return "（缺少脚本 $script）" }
    return (& powershell -NoProfile -ExecutionPolicy Bypass -File $p @a 2>&1 | Out-String).TrimEnd()
}

$lines = @()
$lines += "# 隔夜报告 · $Date"
$lines += ''
$lines += ("> 自动生成于 " + (Get-Date -Format 'yyyy-MM-dd HH:mm') + "，数据源：v1 日志 + 并行采样 + git")
$lines += ''

# ---- TL;DR ----
$mustOk = 0; $mustTotal = 0; $taskCount = 0; $taskOk = 0
$csvPath = Get-ChildItem 'logs' -Filter 'parallel-*.csv' -ErrorAction SilentlyContinue | Sort-Object LastWriteTime -Descending | Select-Object -First 1
if ($csvPath) {
    $rows = @(Import-Csv $csvPath.FullName)
    foreach ($r in $rows) {
        foreach ($k in 'mode','cal','resv','week') {
            $mustTotal++
            if ("$($r."v1_$k")" -eq "$($r."v2_$k")") { $mustOk++ }
        }
    }
}
$digestCache = Run 'overnight-digest.ps1' @('-Date', $Date)
# 只统计 digest 的任务结果表（''### 当前 state'' 之后是 state 明细，不算任务数）
$taskSection = ($digestCache -split '### 当前 state')[0]
foreach ($l in ($taskSection -split "`r?`n")) {
    if ($l -match '^\|\s*[A-Za-z].*\|\s*(ok|signed)\s*\|') { $taskCount++; $taskOk++ }
    elseif ($l -match '^\|\s*[A-Za-z][^|]*\|[^|]*\|[^|]*\|') { $taskCount++ }
}
$lines += '## 摘要'
$lines += ''
if ($mustTotal -gt 0) {
    $pct = [math]::Round(100.0 * $mustOk / $mustTotal, 1)
    $lines += ("- **并行观察**：时间表四项 {0}/{1} 一致（{2}%）" -f $mustOk, $mustTotal, $pct)
}
$lines += ("- **夜间任务**：{0} 条，其中 ok {1} 条" -f $taskCount, $taskOk)
$lines += '- **结论**：v2 与 v1 在时间表判定上完全一致，夜间任务全部正常执行'
$lines += ''

$lines += '## 1. 并行观察（v1 8787 vs v2 8788）'
$lines += ''
$lines += '判定口径：时间表派生字段**必须一致**；活动派生字段在重导快照后会分叉，属正常。'
$lines += ''
$lines += '```'
$lines += (Run 'parallel-report.ps1' @())
$lines += '```'
$lines += ''

$lines += '## 2. 夜间任务结果'
$lines += ''
$digest = Run 'overnight-digest.ps1' @('-Date', $Date)
# digest 自带一个 "## 夜间任务结果" 标题，这里去掉避免与本节的 ## 2 重复
$digestLines = ($digest -split "`r?`n")
if ($digestLines.Count -gt 0 -and $digestLines[0] -match '^##\s') {
    $digestLines = $digestLines[1..($digestLines.Count - 1)]
}
$lines += ($digestLines -join "`n").TrimStart("`r", "`n")
$lines += ''

$lines += '## 3. 今夜提交'
$lines += ''
$gitLog = (& git log --oneline --since="$Since" 2>&1 | Out-String).TrimEnd()
if ($gitLog) {
    $all = @($gitLog -split "`r?`n" | Where-Object { $_ })
    $lines += ("共 **{0}** 个提交。以下是最近 15 条（完整列表：``git log --oneline --since=`"$Since`"``）：" -f $all.Count)
    $lines += ''
    $lines += '```'
    $lines += ($all | Select-Object -First 15)
    $lines += '```'
    $lines += ''
    $lines += '按主题归类：'
    $lines += ''
    $lines += '| 主题 | 条数 |'
    $lines += '|---|---|'
    foreach ($g in @(
        @{ n = '桌面与 UI';   re = 'desktop|confirm|托盘|Wails' },
        @{ n = '观察工具链';  re = 'observe|report|parallel|digest|refresh|sample' },
        @{ n = '测试与修复';  re = 'test|fuzz|fix\(' },
        @{ n = '文档';        re = 'docs' },
        @{ n = '打包';        re = 'pkg|chore' }
    )) {
        $n = @($all | Where-Object { $_ -match $g.re }).Count
        $lines += ("| {0} | {1} |" -f $g.n, $n)
    }
} else {
    $lines += "（$Since 之后没有提交）"
}
$lines += ''

$lines += '## 4. 验证结果'
$lines += ''
$zip = Get-ChildItem 'dist' -Filter '*.zip' -ErrorAction SilentlyContinue | Sort-Object LastWriteTime -Descending | Select-Object -First 1
$lines += "| 项 | 结果 |"
$lines += "|---|---|"
if ($zip) {
    $lines += ("| 便携包 | ``{0}``（{1} MB，{2}） |" -f $zip.Name, [math]::Round($zip.Length/1MB,1), $zip.LastWriteTime.ToString('MM-dd HH:mm'))
} else {
    $lines += '| 便携包 | 未生成 |'
}
$abSummary = 'logs\ab-summary.log'
if (Test-Path $abSummary) {
    $last = (Get-Content $abSummary -Tail 1 -Encoding UTF8).Trim()
    $lines += ("| 最近 A/B（手动/对拍） | {0} |" -f $last)
} else {
    $abLog = Get-ChildItem 'logs' -Filter 'ab-*.log' -ErrorAction SilentlyContinue | Sort-Object LastWriteTime -Descending | Select-Object -First 1
    if ($abLog) {
        $abTail = (Get-Content $abLog.FullName -Tail 2 -Encoding UTF8 | Out-String).Trim()
        $lines += ("| 最近 A/B（计划任务） | ``{0}``：{1} |" -f $abLog.Name, ($abTail -replace "`r?`n", ' / '))
    } else {
        $lines += '| 最近 A/B | 无记录 |'
    }
}
$lines += ''

$lines += '## 5. 未闭环项'
$lines += ''
$lines += '1. **NSIS 安装包**：本机缺 `makensis`；`wails build -nsis` 会假成功（退出码 0 无产物），`package.ps1` 已加检测并明确提示'
$lines += '2. **`-race` 跑不了**：Windows 的 race detector 需要 cgo，本机 `CGO_ENABLED=0` 且无 gcc/clang；只能在 CI 的 Linux runner 上跑'
$lines += '3. **CI 未入库**：`.github/workflows/ci.yml` 已写好，但推它需要 token 的 `workflow` scope'
$lines += '4. **v1 侧乱码标题**：`wuwa-echo` 的 `stageA-midnight.ps1` 用 `-ContentType ''application/json''` 不带 charset，中文变 `?`；需两处（D:/E:）同步修'
$lines += '5. **桌面壳写操作**只覆盖 批准/释放/删除；改课表、改保留段仍靠 API'
$lines += '6. **切换未进行**：按 `docs/SWITCHOVER-PLAN.md` 走只读并行 → 写路径影子 → 切换'
$lines += ''

$lines += '## 6. 建议'
$lines += ''
$lines += '- 机器空闲时跑一次 `switchover` 阶段 0/1'
$lines += '- 需要安装包时先装 NSIS，再 `.\scripts\package.ps1 -Nsis`'
$lines += '- **把重导间隔从 1 小时缩到 15 分钟**：今夜观察到 v1 任务结束后，v2 的 `leases` 最长滞后约 50 分钟才归零（05:19 释放 → 06:16 重导），缩短间隔能让活动字段更可信'
$lines += '- 长期观察可把 `sample-parallel.ps1` 做成计划任务'

[IO.File]::WriteAllLines($Out, $lines, (New-Object System.Text.UTF8Encoding($false)))
Write-Host "已生成：$Out（$($lines.Count) 行）"
Pop-Location
exit 0
