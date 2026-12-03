<#
  deploy.ps1 —— 普通权限部署入口：写请求 → 触发计划任务 ArbiterDeploy（最高权限）→ 等结果。
  用法：powershell -File scripts\deploy.ps1 [-SkipServiceRebuild] [-SkipDesktop] [-Repackage]
  依赖：已运行过 scripts\setup-deploy-task.ps1（一次性 UAC，创建 ArbiterDeploy 任务）
  退出码：0 成功 / 1 失败 / 2 任务不存在或超时
#>
param([switch]$SkipServiceRebuild, [switch]$SkipDesktop, [switch]$Repackage,
      [switch]$Force, [int]$WaitIdleMinutes = 15, [int]$IdleSeconds = 45)
$repo = Split-Path -Parent $PSScriptRoot
$reqPath = Join-Path $repo 'scripts\deploy-request.json'
$resPath = Join-Path $repo 'scripts\deploy-result.json'
$taskName = 'ArbiterDeploy'

# 优先用计划任务（若存在）；任务已被删除时回退到「UAC 提权直接执行 deploy-elevated.ps1」。
# 为什么保留回退：2026-12-02 起生产不再常驻提权任务（消除脚本改写→提权执行的面），
# 但本机 UAC 为静默模式（ConsentPromptBehaviorAdmin=0），直接 RunAs 仍可无感完成部署。
$taskOk = $true
$t = & schtasks /query /tn $taskName 2>$null
if ($LASTEXITCODE -ne 0) {
  $taskOk = $false
  Write-Host "未找到计划任务 $taskName，将改用 UAC 提权直接执行 deploy-elevated.ps1" -ForegroundColor Yellow
}

$req = @{ rebuildService = (-not $SkipServiceRebuild); replaceDesktop = (-not $SkipDesktop); repackage = [bool]$Repackage }
[IO.File]::WriteAllText($reqPath, ($req | ConvertTo-Json), (New-Object Text.UTF8Encoding($false)))
if (Test-Path $resPath) { Remove-Item $resPath -Force }

# --- 空闲闸：用户在用电脑或 arbiter 有活跃租约时，等空闲再部署；超时则不动（不打断用户） ---
Add-Type -Name DeployIdle -Namespace ArbDeploy -MemberDefinition @"
[StructLayout(LayoutKind.Sequential)] public struct LASTINPUTINFO { public uint cbSize; public uint dwTime; }
[DllImport("user32.dll")] public static extern bool GetLastInputInfo(ref LASTINPUTINFO plii);
[DllImport("kernel32.dll")] public static extern uint GetTickCount();
"@
function Get-IdleSeconds {
  $li = New-Object ArbDeploy.DeployIdle+LASTINPUTINFO
  $li.cbSize = [uint32][System.Runtime.InteropServices.Marshal]::SizeOf($li)
  [ArbDeploy.DeployIdle]::GetLastInputInfo([ref]$li) | Out-Null
  return ([ArbDeploy.DeployIdle]::GetTickCount() - $li.dwTime) / 1000.0
}
function Get-ActiveLeases {
  try { $st = Invoke-RestMethod 'http://127.0.0.1:8787/api/state' -TimeoutSec 3; return @($st.leases).Count } catch { return 0 }
}
$deadline = (Get-Date).AddMinutes($WaitIdleMinutes)
if (-not $Force) {
  while ($true) {
    $idle = Get-IdleSeconds
    $leases = Get-ActiveLeases
    if ($idle -ge $IdleSeconds -and $leases -eq 0) { break }
    if ((Get-Date) -ge $deadline) {
      Write-Host ("系统正在使用（键鼠空闲 {0:N1}s / 活跃租约 {1}），{2} 分钟内未等到空闲，本次不部署。" -f $idle, $leases, $WaitIdleMinutes) -ForegroundColor Yellow
      Write-Host '需要强制部署请加 -Force。' -ForegroundColor Yellow
      exit 3
    }
    Start-Sleep -Seconds 15
  }
  Write-Host ("系统空闲（键鼠 {0:N1}s / 租约 0），开始部署…" -f $idle)
}

$deadline = (Get-Date).AddMinutes(6)
if ($taskOk) {
  Write-Host "触发 $taskName …"
  & schtasks /run /tn $taskName | Out-Null
  if ($LASTEXITCODE -ne 0) { Write-Host "触发失败" -ForegroundColor Red; exit 1 }
  while ((Get-Date) -lt $deadline) {
    Start-Sleep -Milliseconds 700
    $running = (& schtasks /query /tn $taskName /fo LIST 2>$null) -join "`n"
    if (Test-Path $resPath) { break }
    if ($running -match 'Ready|就绪') { if (Test-Path $resPath) { break } }
  }
} else {
  Write-Host "提权执行 deploy-elevated.ps1（UAC 静默）…"
  $p = Start-Process powershell -ArgumentList '-NoProfile','-ExecutionPolicy','Bypass','-File',(Join-Path $PSScriptRoot 'deploy-elevated.ps1') -Verb RunAs -PassThru -Wait
  if ($p.ExitCode -ne 0) { Write-Host "提权执行退出码=$($p.ExitCode)（看 logs\deploy-elevated.log）" -ForegroundColor Red }
}
if (-not (Test-Path $resPath)) { Write-Host "超时：未等到结果（看 logs\deploy-elevated.log）" -ForegroundColor Yellow; exit 2 }
$res = Get-Content $resPath -Raw -Encoding UTF8 | ConvertFrom-Json
$res.steps | ForEach-Object { Write-Host ("  [{0}] {1}  {2}" -f $(if ($_.ok) { 'OK' } else { 'FAIL' }), $_.name, $_.detail) }

# 2026-12-03 独立复验：不信任 elevated 自报，安装位必须等于构建产物
$verifyOk = $true
if (-not $SkipDesktop) {
  $built = Join-Path $repo 'cmd\desktop\build\bin\arbiter.exe'
  $installed = Join-Path $env:ProgramFiles 'arbiter\arbiter.exe'
  if ((Test-Path -LiteralPath $built) -and (Test-Path -LiteralPath $installed)) {
    $bh = (Get-FileHash -LiteralPath $built -Algorithm SHA256).Hash
    $ih = (Get-FileHash -LiteralPath $installed -Algorithm SHA256).Hash
    if ($bh -ne $ih) {
      Write-Host ("部署断言失败：安装位 SHA256 与构建不一致（built={0} installed={1}）" -f $bh, $ih) -ForegroundColor Red
      $verifyOk = $false
    } else {
      $uiText = [Text.Encoding]::UTF8.GetString([IO.File]::ReadAllBytes($installed))
      if (-not ($uiText.Contains('foldFailed') -or $uiText.Contains('data-retry'))) {
        Write-Host '部署断言失败：安装位缺少预期 UI 标记（foldFailed/data-retry）' -ForegroundColor Red
        $verifyOk = $false
      } else {
        Write-Host ('部署指纹复验通过：sha256={0}；UI 标记存在' -f $ih) -ForegroundColor Green
      }
    }
  } else {
    Write-Host '部署断言失败：构建产物或安装位不存在' -ForegroundColor Red
    $verifyOk = $false
  }
}

if ($res.ok -and $verifyOk) { Write-Host "部署完成 ✓" -ForegroundColor Green; exit 0 } else { Write-Host "部署有失败步骤或指纹复验失败 ✗（见 logs\deploy-elevated.log）" -ForegroundColor Red; exit 1 }
