<#
  rehearse-wrap.ps1 —— 阶段 3：用 v1 原版 wrap-task 打 v2

  作用：不改 v1 任何代码，靠 wrap-task.ps1 自带的 -BaseUrl 把"真实 wrapper 流量"
        导到 v2（8788），用 -DryRun 只走租约、不执行目标脚本。

  为什么这一步重要：
    v2 至今只接过 A/B 脚本发的请求，没接过真实 wrapper。这一步验证
    「登记表读取 → 申请 → 拿租约 → 续租 → 释放」整条链路在 v2 上闭合。

  用法：
      .\scripts\rehearse-wrap.ps1                      # 默认打 8788
      .\scripts\rehearse-wrap.ps1 -BaseUrl http://127.0.0.1:8788

  退出码：0 全部任务闭环成功；1 有失败
#>
#Requires -Version 5.1
param(
    [string]$BaseUrl = 'http://127.0.0.1:8788',
    [string]$WrapTask = '',   # 空=自动探测
    [string[]]$Tasks = @('M7A-Relic', 'ZZZ-Stop', 'MuMu-Close')
)

$ErrorActionPreference = 'Continue'
. (Join-Path $PSScriptRoot 'arbiter-paths.ps1')
if (-not $WrapTask) { $WrapTask = Get-V1WrapTask }

if (-not (Test-Path $WrapTask)) { Write-Host "找不到 $WrapTask" -ForegroundColor Red; exit 1 }

# 前置：目标服务必须活着，且要知道它当前的任务数
try {
    $before = Invoke-RestMethod ($BaseUrl + '/api/state') -TimeoutSec 8
} catch {
    Write-Host "连不上 $BaseUrl：$($_.Exception.Message)" -ForegroundColor Red
    exit 1
}

$tasksBefore = @($before.tasks).Count
Write-Host "演练目标：$BaseUrl（当前 tasks=$tasksBefore leases=$(@($before.leases).Count)）" -ForegroundColor Cyan

$fail = 0
foreach ($t in $Tasks) {
    Write-Host "`n--- $t ---" -ForegroundColor Yellow
    # -DryRun：只申请/释放租约，不执行目标脚本；命令用 cmd.exe 保证路径合法
    $argList = @(
        '-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', $WrapTask,
        '-Task', $t, '-Command', "$env:SystemRoot\System32\cmd.exe",
        '-DryRun', '-BaseUrl', $BaseUrl, '-AcquireTimeoutMin', '1'
    )
    $out = & powershell @argList 2>&1 | Out-String
    $code = $LASTEXITCODE
    $out -split "`r?`n" | Where-Object { $_ -match '申请|租约|释放|登记|fail|错误|拒绝' } |
        Select-Object -First 6 | ForEach-Object { "  $_" }
    # fail-open 说明 arbiter 交互失败，不能算通过（v1 语义是"照跑"，但演练目的是验证链路）
    $failOpen = $out -match 'fail-open'
    if ($code -eq 0 -and -not $failOpen) { Write-Host "  退出码=0 ✅" -ForegroundColor Green }
    elseif ($failOpen) { Write-Host "  ❌ 走了 fail-open（arbiter 交互失败，未验证链路）" -ForegroundColor Red; $fail++ }
    else { Write-Host "  退出码=$code ❌" -ForegroundColor Red; $fail++ }
}

# 验收：任务数增加、租约归零
Start-Sleep -Seconds 1
$after = Invoke-RestMethod ($BaseUrl + '/api/state') -TimeoutSec 8
$tasksAfter = @($after.tasks).Count
$leasesAfter = @($after.leases).Count
$added = $tasksAfter - $tasksBefore

Write-Host "`n===== 验收 =====" -ForegroundColor Cyan
Write-Host ("  tasks: {0} → {1}（新增 {2}，期望 {3}）" -f $tasksBefore, $tasksAfter, $added, $Tasks.Count) -NoNewline
if ($added -eq $Tasks.Count) { Write-Host "  ✅" -ForegroundColor Green } else { Write-Host "  ⚠️" -ForegroundColor Yellow }
Write-Host ("  leases 归零：{0}" -f $leasesAfter) -NoNewline
if ($leasesAfter -eq 0) { Write-Host "  ✅" -ForegroundColor Green } else { Write-Host "  ❌ 有租约泄漏" -ForegroundColor Red; $fail++ }

if ($fail -eq 0) { Write-Host "`n阶段 3 演练通过" -ForegroundColor Green; exit 0 }
Write-Host "`n阶段 3 有 $fail 项失败" -ForegroundColor Red
exit 1
