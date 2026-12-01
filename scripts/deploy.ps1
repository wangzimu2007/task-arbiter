<#
  deploy.ps1 —— 普通权限部署入口：写请求 → 触发计划任务 ArbiterDeploy（最高权限）→ 等结果。
  用法：powershell -File scripts\deploy.ps1 [-SkipServiceRebuild] [-SkipDesktop] [-Repackage]
  依赖：已运行过 scripts\setup-deploy-task.ps1（一次性 UAC，创建 ArbiterDeploy 任务）
  退出码：0 成功 / 1 失败 / 2 任务不存在或超时
#>
param([switch]$SkipServiceRebuild, [switch]$SkipDesktop, [switch]$Repackage)
$repo = Split-Path -Parent $PSScriptRoot
$reqPath = Join-Path $repo 'scripts\deploy-request.json'
$resPath = Join-Path $repo 'scripts\deploy-result.json'
$taskName = 'ArbiterDeploy'

$t = & schtasks /query /tn $taskName 2>$null
if ($LASTEXITCODE -ne 0) { Write-Host "未找到计划任务 $taskName，请先以管理员运行 scripts\setup-deploy-task.ps1" -ForegroundColor Red; exit 2 }

$req = @{ rebuildService = (-not $SkipServiceRebuild); replaceDesktop = (-not $SkipDesktop); repackage = [bool]$Repackage }
[IO.File]::WriteAllText($reqPath, ($req | ConvertTo-Json), (New-Object Text.UTF8Encoding($false)))
if (Test-Path $resPath) { Remove-Item $resPath -Force }
Write-Host "触发 $taskName …"
& schtasks /run /tn $taskName | Out-Null
if ($LASTEXITCODE -ne 0) { Write-Host "触发失败" -ForegroundColor Red; exit 1 }

$deadline = (Get-Date).AddMinutes(6)
while ((Get-Date) -lt $deadline) {
  Start-Sleep -Milliseconds 700
  $running = (& schtasks /query /tn $taskName /fo LIST 2>$null) -join "`n"
  if (Test-Path $resPath) { break }
  if ($running -match 'Ready|就绪') { if (Test-Path $resPath) { break } }
}
if (-not (Test-Path $resPath)) { Write-Host "超时：未等到结果（看 logs\deploy-elevated.log）" -ForegroundColor Yellow; exit 2 }
$res = Get-Content $resPath -Raw -Encoding UTF8 | ConvertFrom-Json
$res.steps | ForEach-Object { Write-Host ("  [{0}] {1}  {2}" -f $(if ($_.ok) { 'OK' } else { 'FAIL' }), $_.name, $_.detail) }
if ($res.ok) { Write-Host "部署完成 ✓" -ForegroundColor Green; exit 0 } else { Write-Host "部署有失败步骤 ✗（见 logs\deploy-elevated.log）" -ForegroundColor Red; exit 1 }