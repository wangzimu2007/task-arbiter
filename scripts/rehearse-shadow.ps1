<#
  rehearse-shadow.ps1 —— 阶段 2：写路径影子

  作用：对已经以 -shadow 模式启动的 v2 发一批"典型写请求"，验证
        1) v2 能把它们记进 logs/shadow-writes.log
        2) 副本库没有被改动（影子=只记录不生效）

  前置：
      $env:ARBITER_NOTIFY_DISABLED = '1'  # 演练实例绝不真发通知
.\bin\arbiter.exe serve -addr 127.0.0.1:8788 -db data\shadow.db -workdir $env:TEMP\arbiter-shadow-rehearse -shadow

  用法：
      .\scripts\rehearse-shadow.ps1 [-BaseUrl http://127.0.0.1:8788] [-DbPath data\shadow.db]

  退出码：0 全部符合预期；1 有不符合项
#>
param(
    [string]$BaseUrl = 'http://127.0.0.1:8788',
    [string]$DbPath = 'data\shadow.db'
)

$ErrorActionPreference = 'Continue'
$root = Split-Path -Parent $PSScriptRoot
Push-Location $root

function Post([string]$path, $body) {
    $json = if ($body) { $body | ConvertTo-Json -Compress -Depth 5 } else { '{}' }
    try {
        return Invoke-RestMethod -Uri ($BaseUrl + $path) -Method Post `
            -ContentType 'application/json; charset=utf-8' -Body $json -TimeoutSec 10
    } catch {
        return @{ error = $_.Exception.Message }
    }
}

$before = (Invoke-RestMethod ($BaseUrl + '/api/state') -TimeoutSec 8).tasks.Count
$logPath = Join-Path $root 'logs\shadow-writes.log'
$logBefore = if (Test-Path $logPath) { (Get-Content $logPath).Count } else { 0 }

Write-Host "影子演练开始（base=$BaseUrl）" -ForegroundColor Cyan
Write-Host "  当前 tasks=$before，影子日志现有 $logBefore 行"

# 模拟 13 个任务会打的请求（顺序贴近真实：建任务 → 申请 → 续租 → 释放）
$t1 = Post '/api/tasks' @{ title = '影子演练-任务A'; resources = @{ cpu = 1 }; durationMin = 5; manual = $true }
Write-Host "  POST /api/tasks        → $($t1 | ConvertTo-Json -Compress)"
$id = 'shadow-task-1'
Write-Host "  POST /api/acquire      → $((Post '/api/acquire' @{ id = $id; ttlMin = 5 }) | ConvertTo-Json -Compress)"
Write-Host "  POST /api/renew        → $((Post '/api/renew' @{ id = $id }) | ConvertTo-Json -Compress)"
Write-Host "  POST /api/release      → $((Post '/api/release' @{ id = $id; result = 'ok' }) | ConvertTo-Json -Compress)"
Write-Host "  POST /api/calendar     → $((Post '/api/calendar' @{ title = '影子课'; days = @(2); start = '10:00'; end = '11:00' }) | ConvertTo-Json -Compress)"
Write-Host "  POST /api/signin/done  → $((Post '/api/signin/done' @{ windowId = 'shadow-w' }) | ConvertTo-Json -Compress)"

# 验收 1：影子日志增长
$logAfter = if (Test-Path $logPath) { (Get-Content $logPath).Count } else { 0 }
$grew = $logAfter - $logBefore
Write-Host "`n验收 1：影子日志 $logBefore → $logAfter（新增 $grew 行）" -NoNewline
if ($grew -ge 6) { Write-Host "  ✅" -ForegroundColor Green } else { Write-Host "  ❌ 期望 ≥6" -ForegroundColor Red }

# 验收 2：副本库没变
$after = (Invoke-RestMethod ($BaseUrl + '/api/state') -TimeoutSec 8)
Write-Host "验收 2：tasks $before → $($after.tasks.Count)（影子模式应不变）" -NoNewline
if ($after.tasks.Count -eq $before) { Write-Host "  ✅" -ForegroundColor Green } else { Write-Host "  ❌ 库被改了！" -ForegroundColor Red }

# 验收 3：读接口仍然真实可用
Write-Host "验收 3：GET /api/state 正常返回 mode=$($after.mode) registry=$($after.registry.Count)" -ForegroundColor Green

"`n影子日志最后 3 行："
if (Test-Path $logPath) { Get-Content $logPath -Tail 3 | ForEach-Object { "  $_" } }

Pop-Location
if ($grew -ge 6 -and $after.tasks.Count -eq $before) { exit 0 } else { exit 1 }
