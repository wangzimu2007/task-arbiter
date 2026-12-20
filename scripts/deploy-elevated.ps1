<#
  deploy-elevated.ps1 —— 由计划任务 ArbiterDeploy（最高权限）执行；普通权限用 scripts\deploy.ps1 触发。
  白名单动作（不接受任意命令）：
    rebuildService = 停服务 → go build -o bin\arbiter.exe → 启服务 → 等健康
    replaceDesktop = 替换已安装桌面端（自动探测用户目录/Program Files；先备份；原进程在跑则先关再拉起）
    repackage      = 跑 scripts\package.ps1 -Nsis 重打包
  输入：scripts\deploy-request.json {rebuildService:bool, replaceDesktop:bool, repackage:bool}
  输出：scripts\deploy-result.json {ok, startedAt, finishedAt, steps:[...]}
  日志：logs\deploy-elevated.log（T61：按大小×份数轮转，默认 10MB×5，可用
        ARBITER_LOG_MAX_MB / ARBITER_LOG_KEEP 覆盖；0 = 关闭轮转）
  退出码：0 全部成功 / 1 有步骤失败
#>
$ErrorActionPreference = 'Continue'
$repo = Split-Path -Parent $PSScriptRoot
$logDir = Join-Path $repo 'logs'
New-Item -ItemType Directory -Force $logDir | Out-Null
$logFile = Join-Path $logDir 'deploy-elevated.log'

# ---------- T61 部署日志轮转（scripts\log-rotate.ps1，与 Go 侧同一套命名/环境变量） ----------
#
# 部署任务由计划任务串行执行，PowerShell 侧不需要跨进程锁；轮转失败只告警并继续
# 追加，绝不因为日志问题打断部署。配置：ARBITER_LOG_MAX_MB / ARBITER_LOG_KEEP。
. (Join-Path $PSScriptRoot 'log-rotate.ps1')
$script:LogRotation = Get-LogRotationLimits
Rotate-LogFile -Path $logFile -MaxBytes $script:LogRotation.MaxBytes -Keep $script:LogRotation.Keep

$steps = New-Object System.Collections.ArrayList
$svc = 'TaskArbiterV2'   # 服务名：pin reload 等步骤在 -SkipServiceRebuild 时也要用
function Log([string]$msg) {
  # 每次写前按大小判定：长时间部署中途也能轮转（失败不影响追加）。
  Rotate-LogFile -Path $logFile -MaxBytes $script:LogRotation.MaxBytes -Keep $script:LogRotation.Keep
  $line = "[{0}] {1}" -f (Get-Date -Format 'yyyy-MM-dd HH:mm:ss'), $msg
  Add-Content -Path $logFile -Value $line -Encoding UTF8
  Write-Host $line
}
function AddStep([string]$name, [bool]$ok, [string]$detail) { [void]$steps.Add(@{ name=$name; ok=$ok; detail=$detail }) }

$startedAt = (Get-Date).ToString('o')
Log '=== deploy-elevated start ==='

# 0) 上线硬前提（只读检查，**不阻断**部署：避免 ACL 检查本身把提权流程卡死/自锁）。
#    但 ACL 未收紧时部署/启用服务是不允许上线的，必须写进日志与步骤结果。
# 部署前先把 data 文件级 ACL 收紧（服务 checkpoint 会重建 WAL/SHM，旧文件 ACL 不继承；
# 否则预检会因新文件「继承未断」误报，而实际部署后 acl-post 又会修好）。幂等、失败只记录。
$hardenPre = Join-Path $PSScriptRoot 'harden-data-acl.ps1'
if (Test-Path -LiteralPath $hardenPre) {
  try {
    & powershell -NoProfile -ExecutionPolicy Bypass -File $hardenPre *> $null
    Log ("部署前 data ACL 收紧 exit=" + $LASTEXITCODE)
  } catch { Log ("警告：部署前 data ACL 收紧异常：" + $_.Exception.Message) }
}

$aclCheck = Join-Path $PSScriptRoot 'check-data-acl.ps1'
$aclOk = $true
$aclDetail = 'skipped'
if (Test-Path -LiteralPath $aclCheck) {
  try {
    $aclOut = & powershell -NoProfile -ExecutionPolicy Bypass -File $aclCheck 2>&1
    $aclCode = $LASTEXITCODE
    $aclOk = ($aclCode -eq 0)
    $aclDetail = if ($aclOk) { 'ok' } else { 'ACL 未达标（禁止上线；部署不阻断）' }
    Log ("ACL 基线检查 exit={0}（上线硬前提）" -f $aclCode)
    if (-not $aclOk) {
      Log '!!! 警告：ACL 未收紧 / 不合基线，禁止上线！先跑 harden-data-acl.ps1 -IncludeRepoRoot 并确认 check exit 0。'
      foreach ($line in @($aclOut)) { Log ("  acl> " + "$line") }
    }
  } catch {
    $aclOk = $false
    $aclDetail = 'ACL 检查异常（上线前须人工复核）'
    Log ("警告：ACL 基线检查异常（部署继续，但上线前须复核）：{0}" -f $_.Exception.Message)
  }
} else {
  $aclOk = $false
  $aclDetail = '缺少 check-data-acl.ps1（无法验证 ACL）'
  Log '警告：缺少 scripts\check-data-acl.ps1，无法验证 ACL 基线'
}
AddStep 'acl-check' $aclOk $aclDetail

# 1) 读请求（缺省：只做桌面端替换）
$reqPath = Join-Path $repo 'scripts\deploy-request.json'
$req = @{ rebuildService = $false; replaceDesktop = $true; repackage = $false }
if (Test-Path $reqPath) {
  try {
    $raw = Get-Content $reqPath -Raw -Encoding UTF8 | ConvertFrom-Json
    if ($null -ne $raw.rebuildService) { $req.rebuildService = [bool]$raw.rebuildService }
    if ($null -ne $raw.replaceDesktop) { $req.replaceDesktop = [bool]$raw.replaceDesktop }
    if ($null -ne $raw.repackage) { $req.repackage = [bool]$raw.repackage }
  } catch { Log ("警告：请求 JSON 解析失败，用缺省：{0}" -f $_.Exception.Message) }
}
Log ("请求：rebuildService={0} replaceDesktop={1} repackage={2}" -f $req.rebuildService, $req.replaceDesktop, $req.repackage)

$goEnvReady = $false
function Ensure-Go {
  if ($script:goEnvReady) { return }
  $cands = @()
  if ($env:GO_HOME) { $cands += (Join-Path $env:GO_HOME 'bin') }
  # 常见安装位置兜底（可用 PATH/GO_HOME 覆盖；HARDCODE-OK：仅候选，不强制）
  foreach ($d in @('E:\Go\go\bin','E:\Go\bin','C:\Go\bin',"$env:ProgramFiles\Go\bin", "${env:ProgramFiles(x86)}\Go\bin")) { if (Test-Path (Join-Path $d 'go.exe')) { $cands += $d } } # HARDCODE-OK
  $go = Get-Command go -ErrorAction SilentlyContinue
  if ($go) { $cands += (Split-Path -Parent $go.Source) }
  if ($cands.Count -gt 0) {
    $env:PATH = (($cands | Select-Object -Unique) -join ';') + ';' + $env:PATH
    # GOCACHE/GOMODCACHE 交给 go 自身持久化配置（go env），不要在这里覆盖，避免用到缺模块的缓存
  }
  $script:goEnvReady = $true
}

# 2) 服务重建 + 重启
if ($req.rebuildService) {
  try {
    Ensure-Go
    $svc = 'TaskArbiterV2'
    Log '停止服务…'
    & sc.exe stop $svc | Out-Null
    for ($i=0; $i -lt 120; $i++) { if ((Get-Service $svc -ErrorAction SilentlyContinue).Status -eq 'Stopped') { break }; Start-Sleep -Milliseconds 250 }
    Log ("服务状态：{0}" -f (Get-Service $svc -ErrorAction SilentlyContinue).Status)
    Log '构建 bin\arbiter.exe…'
    Push-Location $repo
    # 部署构建注入 buildinfo（health/metrics/arbiter version 可核对部署版本）。
    # 复用 release-lib 的 Get-GoLdflags，避免手写 module 路径；失败则保持裸构建。
    $ldflags = ''
    try {
      . (Join-Path $PSScriptRoot 'release-lib.ps1')
      $ldflags = Get-GoLdflags
      Log ("buildinfo ldflags：{0}" -f $ldflags)
    } catch {
      Log ("buildinfo ldflags 生成失败，回退裸构建：{0}" -f $_.Exception.Message)
    }
    if ($ldflags) {
      $o = & go build -ldflags $ldflags -o (Join-Path $repo 'bin\arbiter.exe') ./cmd/arbiter 2>&1
    } else {
      $o = & go build -o (Join-Path $repo 'bin\arbiter.exe') ./cmd/arbiter 2>&1
    }
    $code = $LASTEXITCODE
    Pop-Location
    Log ("构建退出码={0} 输出={1}" -f $code, (($o | Select-Object -First 5) -join ' '))
    if ($code -ne 0) { AddStep 'build' $false 'go build 失败' }
    else {
        $gpuScriptSrc = Join-Path $repo 'scripts\gpu-process-memory.ps1'
        $gpuScriptDstDir = Join-Path $repo 'bin\scripts'
        New-Item -ItemType Directory -Force -Path $gpuScriptDstDir | Out-Null
        Copy-Item -LiteralPath $gpuScriptSrc -Destination (Join-Path $gpuScriptDstDir 'gpu-process-memory.ps1') -Force
        Log 'GPU 观测脚本已复制到 bin\scripts（与 bin\arbiter.exe 同源）'
        Log '启动服务…'
      & sc.exe start $svc | Out-Null
      for ($i=0; $i -lt 120; $i++) { if ((Get-Service $svc -ErrorAction SilentlyContinue).Status -eq 'Running') { break }; Start-Sleep -Milliseconds 250 }
      $healthy = $false
      for ($k=0; $k -lt 120; $k++) {
        Start-Sleep -Milliseconds 500
        try { $h = Invoke-RestMethod 'http://127.0.0.1:8787/api/health' -TimeoutSec 2; $healthy = $true; Log ("健康 pid={0}" -f $h.pid); break } catch { }
      }
      AddStep 'service' $healthy ($(if ($healthy) { 'rebuilt+restarted' } else { 'health 超时' }))
    }
  } catch { AddStep 'service' $false $_.Exception.Message; Log ("服务步骤异常：{0}" -f $_.Exception.Message) }
}

# 3) 替换桌面端
if ($req.replaceDesktop) {
  try {
    $src = Join-Path $repo 'cmd\desktop\build\bin\arbiter.exe'
    # T22 第七轮（P1-A）：桌面端固定安装到 Program Files（祖先链全部受保护、Users 不可写）。
    # 旧版本可能装在 LOCALAPPDATA / Program Files\wangzimu2007，本步骤会**幂等迁移**：
    # 停旧进程 → 备份旧目录到 ProgramData → 复制新 exe 到 Program Files → 更新快捷方式 → 删旧目录。
    $targetDir = Join-Path $env:ProgramFiles 'arbiter'
    $target = Join-Path $targetDir 'arbiter.exe'
    $legacyDirs = @(
      (Join-Path $env:LOCALAPPDATA 'Programs\wangzimu2007\arbiter'),
      (Join-Path $env:LOCALAPPDATA 'Programs\arbiter'),
      (Join-Path $env:ProgramFiles 'wangzimu2007\arbiter')
    ) | Where-Object { $_ -and (Test-Path $_) }

    function Update-ArbiterShortcuts([string[]]$FromDirs, [string]$ToExe) {
      $shell = New-Object -ComObject WScript.Shell
      $roots = @(
        ([Environment]::GetFolderPath('Desktop')),
        (Join-Path $env:APPDATA 'Microsoft\Windows\Start Menu\Programs'),
        (Join-Path $env:ProgramData 'Microsoft\Windows\Start Menu\Programs')
      )
      foreach ($root in $roots) {
        if (-not $root -or -not (Test-Path $root)) { continue }
        Get-ChildItem $root -Recurse -Filter '*.lnk' -ErrorAction SilentlyContinue | ForEach-Object {
          try {
            $sc = $shell.CreateShortcut($_.FullName)
            $tp = $sc.TargetPath
            if (-not $tp) { return }
            foreach ($d in $FromDirs) {
              if ($tp -like (($d.TrimEnd('\')) + '\*')) {
                $sc.TargetPath = $ToExe
                $sc.WorkingDirectory = (Split-Path -Parent $ToExe)
                $sc.Save()
                Log ("更新快捷方式：{0} → {1}" -f $_.FullName, $ToExe)
                break
              }
            }
          } catch { }
        }
      }
    }

    if (-not (Test-Path $src)) { AddStep 'desktop' $false "缺构建产物 $src" }
    else {
      Log ("源构建产物：{0}" -f $src)
      Log ("目标安装位置：{0}" -f $target)
      $running = Get-CimInstance Win32_Process -Filter "Name='arbiter.exe'" | Where-Object {
        $_.ExecutablePath -and (($_.ExecutablePath -like "$targetDir\*") -or ($legacyDirs | Where-Object { $_.ExecutablePath -like (($_ + '\*')) }))
      }
      $wasRunning = [bool]$running
      if ($running) {
        $running | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }
        Start-Sleep -Milliseconds 800
        Log ("已关闭旧桌面端进程数：{0}" -f @($running).Count)
      }
      New-Item -ItemType Directory -Force $targetDir | Out-Null
      if (Test-Path $target) {
        $bak = "$target.bak-$(Get-Date -Format yyyyMMdd-HHmmss)"
        Copy-Item $target $bak -Force
        Log ("备份原桌面端：{0}" -f $bak)
      }
      # 2026-12-03：只保留最近 5 份 .bak-*；更旧的移到 deploy-artifacts（不删除）
      $bakDir = Join-Path $repo 'deploy-artifacts\old-desktop-backs'
      $baks = @(Get-ChildItem ($target + '.bak-*') -ErrorAction SilentlyContinue | Sort-Object LastWriteTime -Descending)
      if ($baks.Count -gt 5) {
        New-Item -ItemType Directory -Force $bakDir | Out-Null
        $baks | Select-Object -Skip 5 | ForEach-Object {
          try { Move-Item -LiteralPath $_.FullName -Destination (Join-Path $bakDir $_.Name) -Force -ErrorAction Stop }
          catch { Log ('警告：旧桌面备份轮转失败：' + $_.Exception.Message) }
        }
        Log ('桌面备份轮转：保留 {0} 份，移走 {1} 份' -f [Math]::Min(5,$baks.Count), [Math]::Max(0,$baks.Count-5))
      }
      # 源文件稳定性检查：连续两次间隔 1s 大小/时间戳一致才复制（避免构建中途拿到半成品）
      $stable = $false
      for ($i = 0; $i -lt 8; $i++) {
        $a = Get-Item $src
        Start-Sleep -Seconds 1
        $b = Get-Item $src
        if ($a.Length -eq $b.Length -and $a.LastWriteTimeUtc -eq $b.LastWriteTimeUtc) { $stable = $true; break }
      }
      if (-not $stable) { Log '警告：构建产物 8 秒内仍在变化，仍尝试复制' }
      Copy-Item $src $target -Force
      Log ("桌面端已复制到 Program Files：{0}（{1} B）" -f $target, (Get-Item $target).Length)
      # 2026-12-03 部署硬断言：安装文件必须与构建产物完全一致，且内嵌 UI 标记存在
      $srcHash = (Get-FileHash -LiteralPath $src -Algorithm SHA256).Hash
      $dstHash = (Get-FileHash -LiteralPath $target -Algorithm SHA256).Hash
      if ($srcHash -ne $dstHash) { throw ("桌面端复制后 SHA256 不一致：src=$srcHash dst=$dstHash") }
      $raw = [IO.File]::ReadAllBytes($target)
      $uiText = [Text.Encoding]::UTF8.GetString($raw)
      $uiOk = ($uiText.Contains('foldFailed') -or $uiText.Contains('data-retry'))
      if (-not $uiOk) { throw '桌面端缺少预期 UI 标记（foldFailed/data-retry）' }
      AddStep 'desktop-verify' $true ("sha256=" + $srcHash + "; ui=ok")
      Log ("桌面端 SHA256 校验通过：{0}；UI 标记存在" -f $srcHash)

      # 迁移：备份旧安装目录（ProgramData）后删除，并更新所有旧快捷方式指向新路径。
      if ($legacyDirs.Count -gt 0) {
        $backupRoot = Join-Path $env:ProgramData ('arbiter\backup\desktop-' + (Get-Date -Format yyyyMMdd-HHmmss))
        foreach ($dir in $legacyDirs) {
          try {
            New-Item -ItemType Directory -Force $backupRoot | Out-Null
            $leaf = Split-Path -Leaf $dir
            $srcTag = if ($dir -like "$env:ProgramFiles\*") { 'PF' } elseif ($dir -like "$env:LOCALAPPDATA\*") { 'LOCALAPPDATA' } else { 'OTHER' }
            $dest = Join-Path $backupRoot ($srcTag + '-' + $leaf)
            Copy-Item $dir $dest -Recurse -Force -ErrorAction Stop
            Log ("已备份旧安装目录：{0} → {1}" -f $dir, $dest)
            Remove-Item $dir -Recurse -Force -ErrorAction Stop
            Log ("已删除旧安装目录：{0}" -f $dir)
          } catch { Log ("警告：旧安装目录备份/删除失败（需手动处理）：{0}" -f $_.Exception.Message) }
        }
        Update-ArbiterShortcuts -FromDirs $legacyDirs -ToExe $target
      }
      # 快捷方式可能已丢失/未创建：**只保留一个**（优先沿用已有的 task-arbiter.lnk，
      # 已有 arbiter.lnk 也沿用；两个都没有才新建 task-arbiter.lnk）。
      $deskDir = [Environment]::GetFolderPath('Desktop')
      $preferred = Join-Path $deskDir 'task-arbiter.lnk'
      $alt = Join-Path $deskDir 'arbiter.lnk'
      $existingLnk = @($preferred, $alt) | Where-Object { Test-Path $_ } | Select-Object -First 1
      $shell = New-Object -ComObject WScript.Shell
      if ($existingLnk) {
        $sc = $shell.CreateShortcut($existingLnk); $sc.TargetPath = $target
        $sc.WorkingDirectory = $targetDir; $sc.Save()
        Log ("沿用已有桌面快捷方式：{0}" -f $existingLnk)
      } else {
        $sc = $shell.CreateShortcut($preferred); $sc.TargetPath = $target
        $sc.WorkingDirectory = $targetDir; $sc.Save()
        Log ("新建桌面快捷方式：{0}" -f $preferred)
      }
      # 桌面端延后到身份 pin 就绪后再拉起（消除启动初期 image_hash_mismatch 403 窗口）
      AddStep 'desktop' $true "installed=$target"
    }
    if (-not (Test-Path $src)) {
      Log '缺构建产物：跳过 ACL/pin 步骤（不触碰既有安装，避免误记失败步骤）'
      AddStep 'desktop-acl' $false 'skipped: missing build artifact'
      AddStep 'desktop-pin' $false 'skipped: missing build artifact'
    } else {
      # T22 第五轮（复审 P1-2）：部署 fail-safe 顺序 —— 先收紧安装目录 ACL 并**显式校验**，
      # 通过后才写身份 pin。任一步失败：不写 pin、失败步骤记入结果，部署整体 ok=false/非 0 退出。
      $installDir = Split-Path -Parent $target
      $pinOk = $false
      $hardenScript = Join-Path $repo 'scripts\harden-install-acl.ps1'
      $aclOk = $false
      if (Test-Path $hardenScript) {
        try {
          $hardenOut = & powershell -NoProfile -ExecutionPolicy Bypass -File $hardenScript -Path $installDir 2>&1
          $hardenCode = $LASTEXITCODE
          $hardenLine = ($hardenOut | Select-Object -Last 1)
          if ($hardenCode -eq 0) {
            $aclOk = $true
            Log ("安装目录 ACL 已收紧并校验：" + $hardenLine)
            AddStep 'desktop-acl' $true "$hardenLine"
          } else {
            Log ("错误：安装目录 ACL 收紧/校验失败（exit=$hardenCode）：" + ($hardenOut -join ' '))
            AddStep 'desktop-acl' $false ("exit=$hardenCode " + ($hardenOut -join ' '))
          }
        } catch {
          Log ("错误：安装目录 ACL 步骤异常：" + $_.Exception.Message)
          AddStep 'desktop-acl' $false $_.Exception.Message
        }
      } else {
        Log ("错误：缺 " + $hardenScript + "，无法收紧安装目录 ACL")
        AddStep 'desktop-acl' $false 'missing harden-install-acl.ps1'
      }
      if (-not $aclOk) {
        # fail-safe：ACL 未收紧绝不写 pin（否则服务端自检会拒绝桌面身份，且误导排障）。
        Log 'ACL 未收紧：跳过写身份 pin（fail-safe，桌面端将 fail-closed）'
        AddStep 'desktop-pin' $false 'skipped: ACL not hardened'
      } else {
        $pinScript = Join-Path $repo 'scripts\write-desktop-pin.ps1'
        if (Test-Path $pinScript) {
          $pinOut = & powershell -NoProfile -ExecutionPolicy Bypass -File $pinScript -ExePath $target 2>&1
          $pinCode = $LASTEXITCODE
          $pinLine = ($pinOut | Select-Object -Last 1)
          if ($pinCode -eq 0) {
            $pinOk = $true
            Log ("身份 pin：" + $pinLine)
            AddStep 'desktop-pin' $true "$pinLine"
            # pin 就绪后重启服务以加载新身份 pin（避免服务用旧 pin 校验新 exe 的窗口）。
            # 注意：必须验证 **pid 真的变了**，否则 sc stop 失败时健康检查仍返回旧进程，
            # 会误报“重启成功”（2026-12-02 实测：pin 已换但服务仍用旧 pin → 桌面 403）。
            try {
              $oldPid = $null
              try { $oldPid = (Invoke-RestMethod 'http://127.0.0.1:8787/api/health' -TimeoutSec 2).pid } catch { }
              & sc.exe stop $svc | Out-Null
              $stopped = $false
              for ($si = 0; $si -lt 120; $si++) {
                Start-Sleep -Milliseconds 500
                if ((& sc.exe query $svc 2>$null) -match 'STOPPED') { $stopped = $true; break }
              }
              $svcOk = $false
              $newPid = $null
              if (-not $stopped) {
                Log '错误：服务 60s 内未停止（SCM 未到 STOPPED），放弃重启（避免双实例/旧 pin 继续服务）'
              } else {
                & sc.exe start $svc | Out-Null
                for ($ri = 0; $ri -lt 120; $ri++) {
                  Start-Sleep -Milliseconds 500
                  try {
                    $hj = Invoke-RestMethod 'http://127.0.0.1:8787/api/health' -TimeoutSec 2
                    $newPid = $hj.pid
                    if ($oldPid -eq $null -or $newPid -ne $oldPid) { $svcOk = $true; break }
                  } catch { }
                }
              }
              Log ("服务重启以加载新 pin：ok=" + $svcOk + " oldPid=" + $oldPid + " newPid=" + $newPid)
              AddStep 'service-reload-pin' $svcOk ("restarted to load new desktop pin (oldPid=$oldPid newPid=$newPid)")
              # 服务重启会重新创建 WAL/SHM：重启后必须再收紧 data 文件级 ACL 并复检，
              # 否则 check-data-acl 会因新文件继承未断失败（2026-12-02 实测）。
              if ($svcOk) {
                try {
                  $hardenData = Join-Path $repo 'scripts\harden-data-acl.ps1'
                  $chkData = Join-Path $repo 'scripts\check-data-acl.ps1'
                  if (Test-Path $hardenData) {
                    & powershell -NoProfile -ExecutionPolicy Bypass -File $hardenData *> $null
                    Log ("重启后 data ACL 收紧 exit=" + $LASTEXITCODE)
                  }
                  if (Test-Path $chkData) {
                    & powershell -NoProfile -ExecutionPolicy Bypass -File $chkData *> $null
                    $postAclOk = ($LASTEXITCODE -eq 0)
                    AddStep 'acl-post' $postAclOk ("check exit=" + $LASTEXITCODE)
                    Log ("重启后 data ACL 复检 exit=" + $LASTEXITCODE)
                  }
                } catch { Log ("警告：重启后 ACL 收紧/复检异常：" + $_.Exception.Message) }
              }
            } catch {
              Log ("警告：服务重启加载 pin 失败：" + $_.Exception.Message)
              AddStep 'service-reload-pin' $false $_.Exception.Message
            }
          } else {
            Log ("错误：写身份 pin 失败（桌面端将 fail-closed）：" + ($pinOut -join ' '))
            AddStep 'desktop-pin' $false ($pinOut -join ' ')
          }
        } else {
          Log ("错误：缺 " + $pinScript + "，桌面端身份 pin 未写（桌面端将 fail-closed）")
          AddStep 'desktop-pin' $false 'missing write-desktop-pin.ps1'
        }
      }
      if ($pinOk) {
        if ($wasRunning) { Start-Process -FilePath $target -WorkingDirectory $targetDir | Out-Null; Log '已重新拉起桌面端（pin 已就绪）' }
      } else {
        Log '身份 pin 未就绪：不拉起桌面端（桌面端将 fail-closed；修复 ACL/pin 后重跑部署）'
      }
    }
  } catch { AddStep 'desktop' $false $_.Exception.Message; Log ("桌面端步骤异常：{0}" -f $_.Exception.Message) }
}

# 4) 重打包
if ($req.repackage) {
  try {
    $pkg = Join-Path $repo 'scripts\package.ps1'
    $o = & powershell -NoProfile -ExecutionPolicy Bypass -File $pkg -Nsis 2>&1
    $code = $LASTEXITCODE
    Log ("打包退出码={0}" -f $code)
    ($o | Select-Object -Last 6) | ForEach-Object { Log ("  " + $_) }
    AddStep 'package' ($code -eq 0) "exit=$code"
  } catch { AddStep 'package' $false $_.Exception.Message }
}

$ok = ($steps | Where-Object { -not $_.ok }).Count -eq 0
$result = @{ ok = $ok; startedAt = $startedAt; finishedAt = (Get-Date).ToString('o'); steps = $steps }
[IO.File]::WriteAllText((Join-Path $repo 'scripts\deploy-result.json'), ($result | ConvertTo-Json -Depth 5), (New-Object Text.UTF8Encoding($false)))
Log ("=== deploy-elevated done ok={0} ===" -f $ok)
exit $(if ($ok) { 0 } else { 1 })
