<#
  setup-deploy-task.ps1 —— 一次性提权设置（需要管理员）：
   1) 创建计划任务 ArbiterDeploy（当前用户、最高权限、无触发器，仅手动触发）：执行 scripts\deploy-elevated.ps1
   2) 迁移桌面端到用户可写目录（%LOCALAPPDATA%\Programs），以后替换不再需要 UAC
   3) 清理旧的 Program Files 安装与指向它的快捷方式
  日志：%ProgramData%\arbiter\setup-deploy-task.log
  用法：右键以管理员运行，或由 lead 通过 UAC 调用。
#>
$ErrorActionPreference = 'Continue'
$repo = Split-Path -Parent $PSScriptRoot
$logDir = Join-Path $env:ProgramData 'arbiter'
New-Item -ItemType Directory -Force $logDir | Out-Null
$logFile = Join-Path $logDir 'setup-deploy-task.log'
function Log([string]$msg) { $line = "[{0}] {1}" -f (Get-Date -Format 'yyyy-MM-dd HH:mm:ss'), $msg; Add-Content -Path $logFile -Value $line -Encoding UTF8; Write-Host $line }
Log '=== setup-deploy-task start ==='
$elevScript = Join-Path $repo 'scripts\deploy-elevated.ps1'
if (-not (Test-Path $elevScript)) { Log "缺 $elevScript"; exit 1 }

# 1) 计划任务（最高权限，无触发器）
$tr = 'powershell.exe -NoProfile -ExecutionPolicy Bypass -File "' + $elevScript + '"'
& schtasks /create /tn ArbiterDeploy /tr $tr /sc once /st 23:59 /rl highest /f | Out-Null
if ($LASTEXITCODE -eq 0) { Log '计划任务 ArbiterDeploy 创建成功（最高权限）' } else { Log "创建计划任务失败 exit=$LASTEXITCODE" }

# 2) 迁移桌面端到用户目录：静默跑 user-scope 安装包
$installer = Join-Path $repo 'cmd\desktop\build\bin\arbiter-amd64-installer.exe'
$oldDir = Join-Path $env:ProgramFiles 'wangzimu2007\arbiter'
$oldExe = Join-Path $oldDir 'arbiter.exe'
Get-CimInstance Win32_Process -Filter "Name='arbiter.exe'" | ForEach-Object {
  try {
    if ($_.ExecutablePath -and ($_.ExecutablePath -like "$oldDir*")) { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue; Log ("关闭旧桌面端 pid={0}" -f $_.ProcessId) }
  } catch { }
}
Start-Sleep -Milliseconds 500
if (Test-Path $installer) {
  Log '静默安装到用户目录（user scope，不需要 UAC）…'
  $p = Start-Process -FilePath $installer -ArgumentList '/S' -Wait -PassThru
  Log ("安装器退出码={0}" -f $p.ExitCode)
} else { Log "缺安装器 $installer（跳过迁移）" }

$newCandidates = @(
  (Join-Path $env:LOCALAPPDATA 'Programs\wangzimu2007\arbiter\arbiter.exe'),
  (Join-Path $env:LOCALAPPDATA 'Programs\arbiter\arbiter.exe')
)
$newExe = $newCandidates | Where-Object { Test-Path $_ } | Select-Object -First 1
Log ("新安装位置：{0}" -f ($(if ($newExe) { $newExe } else { '未找到' })))

# 3) 清理旧目录与旧快捷方式
if ($newExe -and (Test-Path $oldDir)) {
  Get-ChildItem "$env:APPDATA\Microsoft\Windows\Start Menu\Programs" -Recurse -Filter '*.lnk' -ErrorAction SilentlyContinue | ForEach-Object {
    $sh = New-Object -ComObject WScript.Shell
    $t = $sh.CreateShortcut($_.FullName).TargetPath
    if ($t -like "$oldDir*") { Remove-Item $_.FullName -Force -ErrorAction SilentlyContinue; Log ("删除旧开始菜单快捷方式：{0}" -f $_.Name) }
  }
  foreach ($lnk in @((Join-Path ([Environment]::GetFolderPath('Desktop')) 'task-arbiter.lnk'), (Join-Path ([Environment]::GetFolderPath('Desktop')) 'arbiter.lnk'))) {
    if (Test-Path $lnk) { $sh = New-Object -ComObject WScript.Shell; if ($sh.CreateShortcut($lnk).TargetPath -like "$oldDir*") { Remove-Item $lnk -Force; Log ("删除旧桌面快捷方式：{0}" -f $lnk) } }
  }
  try { Remove-Item $oldDir -Recurse -Force -ErrorAction Stop; Log '已删除旧 Program Files 安装' } catch { Log ("旧目录删除失败（可手动删）：{0}" -f $_.Exception.Message) }
}

# 4) 自检：任务可查询 + 新 exe 存在
$q = & schtasks /query /tn ArbiterDeploy 2>$null
Log ("任务可查询：{0}" -f ($LASTEXITCODE -eq 0))
Log ("新桌面端存在：{0}" -f ($(if ($newExe) { Test-Path $newExe } else { $false })))
Log '=== setup-deploy-task done ==='