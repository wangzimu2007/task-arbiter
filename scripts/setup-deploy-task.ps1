<#
  setup-deploy-task.ps1 —— 一次性提权设置（需要管理员）：
   1) 创建计划任务 ArbiterDeploy（当前用户、最高权限、无触发器，仅手动触发）：执行 scripts\deploy-elevated.ps1
   2) 迁移桌面端到 Program Files（T22 第七轮：安装位置必须在受保护祖先链下，用户不可写）
   3) 备份并删除旧安装目录（LOCALAPPDATA / 旧 Program Files），更新快捷方式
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

# 2) 迁移桌面端到 Program Files（T22 第七轮 P1-A：安装位置必须在受保护祖先链下）
#    顺序：停旧桌面 → 备份旧目录 → 安装/复制到 Program Files → 更新快捷方式 → 删旧目录
#          → fail-safe 收紧 ACL → 写身份 pin。任一步失败 → 非 0 退出、不写 pin。
$installer = Join-Path $repo 'cmd\desktop\build\bin\arbiter-amd64-installer.exe'
$legacyDirs = @(
  (Join-Path $env:LOCALAPPDATA 'Programs\wangzimu2007\arbiter'),
  (Join-Path $env:LOCALAPPDATA 'Programs\arbiter'),
  (Join-Path $env:ProgramFiles 'wangzimu2007\arbiter')
) | Where-Object { $_ -and (Test-Path $_) }
$targetDir = Join-Path $env:ProgramFiles 'arbiter'
$targetExe = Join-Path $targetDir 'arbiter.exe'

# 2.1) 停旧桌面（旧目录 / 新目录下的 arbiter.exe）
Get-CimInstance Win32_Process -Filter "Name='arbiter.exe'" | ForEach-Object {
  try {
    if ($_.ExecutablePath -and (($_.ExecutablePath -like "$targetDir\*") -or ($legacyDirs | Where-Object { $_.ExecutablePath -like (($_ + '\*')) }))) {
      Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue
      Log ("关闭桌面端 pid={0}" -f $_.ProcessId)
    }
  } catch { }
}
Start-Sleep -Milliseconds 600

# 2.2) 备份旧目录（ProgramData）——删除旧目录前必须先备份成功
if ($legacyDirs.Count -gt 0) {
  $backupRoot = Join-Path $env:ProgramData ('arbiter\backup\desktop-' + (Get-Date -Format yyyyMMdd-HHmmss))
  foreach ($dir in $legacyDirs) {
    try {
      New-Item -ItemType Directory -Force $backupRoot | Out-Null
      $srcTag = if ($dir -like "$env:ProgramFiles\*") { 'PF' } elseif ($dir -like "$env:LOCALAPPDATA\*") { 'LOCALAPPDATA' } else { 'OTHER' }
      $dest = Join-Path $backupRoot ($srcTag + '-' + (Split-Path -Leaf $dir))
      Copy-Item $dir $dest -Recurse -Force -ErrorAction Stop
      Log ("已备份旧安装目录：{0} → {1}" -f $dir, $dest)
    } catch {
      Log ("错误：备份旧安装目录失败（中止迁移、不删旧目录）：{0}" -f $_.Exception.Message)
      exit 1
    }
  }
}

# 2.3) 安装/复制到 Program Files（幂等：重复执行不会破坏现有安装）
New-Item -ItemType Directory -Force $targetDir | Out-Null
$sourceExe = $legacyDirs | ForEach-Object { Join-Path $_ 'arbiter.exe' } | Where-Object { Test-Path $_ } | Select-Object -First 1
if (Test-Path $installer) {
  Log '运行安装器（admin / 默认 Program Files，/S 静默）…'
  $p = Start-Process -FilePath $installer -ArgumentList '/S' -Wait -PassThru
  Log ("安装器退出码={0}" -f $p.ExitCode)
  if ($p.ExitCode -ne 0) { Log ("错误：安装器退出码={0}，中止迁移（不写 pin）" -f $p.ExitCode); exit 1 }
} elseif ($sourceExe) {
  Log ("复制旧安装到 Program Files：{0} → {1}" -f (Split-Path -Parent $sourceExe), $targetDir)
  Copy-Item (Join-Path (Split-Path -Parent $sourceExe) '*') $targetDir -Recurse -Force
  } elseif (Test-Path $targetExe) {
    Log 'Program Files 已有安装、且无安装器/旧目录：幂等跳过安装步骤（继续 ACL/pin）'
  } else {
    Log '错误：既没有安装器、也没有可迁移的旧安装，且 Program Files 下无现有安装；无法继续'
    exit 1
  }
if (-not (Test-Path $targetExe)) { Log ("错误：Program Files 下未找到 {0}" -f $targetExe); exit 1 }

# 2.4) 更新快捷方式（桌面 + 用户/公共开始菜单）指向新 exe，然后删除旧目录
$shell = New-Object -ComObject WScript.Shell
$shortcutRoots = @(
  ([Environment]::GetFolderPath('Desktop')),
  (Join-Path $env:APPDATA 'Microsoft\Windows\Start Menu\Programs'),
  (Join-Path $env:ProgramData 'Microsoft\Windows\Start Menu\Programs')
)
foreach ($rootPath in $shortcutRoots) {
  if (-not $rootPath -or -not (Test-Path $rootPath)) { continue }
  Get-ChildItem $rootPath -Recurse -Filter '*.lnk' -ErrorAction SilentlyContinue | ForEach-Object {
    try {
      $sc = $shell.CreateShortcut($_.FullName)
      $tp = $sc.TargetPath
      if (-not $tp) { return }
      foreach ($d in $legacyDirs) {
        if ($tp -like ($d.TrimEnd('\') + '\*')) {
          $sc.TargetPath = $targetExe
          $sc.WorkingDirectory = $targetDir
          $sc.Save()
          Log ("更新快捷方式：{0}" -f $_.FullName)
          break
        }
      }
    } catch { }
  }
}
foreach ($dir in $legacyDirs) {
  if ($dir.TrimEnd('\').Equals($targetDir.TrimEnd('\'), [StringComparison]::OrdinalIgnoreCase)) { continue }
  try {
    Remove-Item $dir -Recurse -Force -ErrorAction Stop
    Log ("已删除旧安装目录：{0}" -f $dir)
  } catch {
    Log ("警告：旧安装目录删除失败（可手动删）：{0}" -f $_.Exception.Message)
  }
}

# 2.5) fail-safe 收紧 ACL → 校验 → 写身份 pin（顺序固定）
$installDir = Split-Path -Parent $targetExe
$hardenScript = Join-Path $repo 'scripts\harden-install-acl.ps1'
if (-not (Test-Path $hardenScript)) { Log ('错误：缺 ' + $hardenScript); exit 1 }
$hardenOut = & powershell -NoProfile -ExecutionPolicy Bypass -File $hardenScript -Path $installDir 2>&1
$hardenCode = $LASTEXITCODE
Log ("安装目录 ACL：" + (($hardenOut | Select-Object -Last 1)))
if ($hardenCode -ne 0) {
  Log ("错误：安装目录 ACL 收紧/校验失败（exit=$hardenCode），不写 pin；退出")
  exit 1
}
$pinScript = Join-Path $repo 'scripts\write-desktop-pin.ps1'
if (-not (Test-Path $pinScript)) { Log ('错误：缺 ' + $pinScript); exit 1 }
$pinOut = & powershell -NoProfile -ExecutionPolicy Bypass -File $pinScript -ExePath $targetExe 2>&1
$pinCode = $LASTEXITCODE
Log ("身份 pin：" + (($pinOut | Select-Object -Last 1)))
if ($pinCode -ne 0) { Log ("错误：写身份 pin 失败（exit=$pinCode）；退出"); exit 1 }
# 4) 自检：任务可查询 + 新 exe 存在
$q = & schtasks /query /tn ArbiterDeploy 2>$null
Log ("任务可查询：{0}" -f ($LASTEXITCODE -eq 0))
Log ("新桌面端存在：{0}" -f ($(if ($targetExe) { Test-Path $targetExe } else { $false })))
Log '=== setup-deploy-task done ==='
