<#
  soak-watchdog.ps1 —— soak 监控看门狗（T54）

  用途：
    soak-monitor.ps1 是一个普通 PowerShell 循环；2026-12-02 实测它可能被外部清理
    （进程消失但脚本本身没有退出逻辑）。本看门狗每 IntervalSec 秒检查一次是否有
    soak-monitor 进程在跑；没有且未到截止时间就重新拉起一个（独立 VBS 静默启动）。

  谁调：
    人 / 过夜流程：wscript.exe 静默启动本脚本，例如
      wscript.exe launch.vbs
    其中 VBS 执行：
      powershell.exe -NoProfile -ExecutionPolicy Bypass -File scripts\soak-watchdog.ps1
        -Hours 7 -IntervalSec 300 -OutDir <目录>

  参数：
    -Hours <double>        看门狗总时长（默认 7）
    -IntervalSec <int>     检查间隔秒（默认 300，最小 30）
    -OutDir <目录>         soak 监控输出目录（默认 deploy-artifacts\soak-watch-<时间戳>）
    -MonitorIntervalSec    传给 soak-monitor 的采样间隔（默认 300）
    -Base <url>            服务地址（默认 http://127.0.0.1:8787）

  输出：
    <OutDir>\watchdog.log —— 每次检查/拉起记录；soak 自身写 samples.jsonl。

  退出码：
    0 = 到达截止时间正常退出；1 = 参数/启动错误。

  已知坑：
    - 本脚本只负责“发现没有 soak-monitor 就拉起”，不判断采样是否健康；健康看 samples.jsonl。
    - 拉起使用 wscript+VBS（不创建控制台、不抢前台，AGENTS §6）。
    - 本脚本自身也可能被清理；它不是安全边界，只是提高过夜数据连续性。
#>
[CmdletBinding()]
param(
    [double]$Hours = 7,
    [int]$IntervalSec = 300,
    [string]$OutDir = '',
    [int]$MonitorIntervalSec = 300,
    [string]$Base = 'http://127.0.0.1:8787'
)

$ErrorActionPreference = 'Stop'
$repoRoot = Split-Path -Parent $PSScriptRoot
if ([string]::IsNullOrWhiteSpace($OutDir)) {
    $OutDir = Join-Path $repoRoot ('deploy-artifacts\soak-watch-' + (Get-Date -Format 'yyyyMMdd-HHmmss'))
}
New-Item -ItemType Directory -Force -Path $OutDir | Out-Null
$logPath = Join-Path $OutDir 'watchdog.log'
$monitorScript = Join-Path $PSScriptRoot 'soak-monitor.ps1'

function Write-WatchLog([string]$msg) {
    $line = ('{0} {1}' -f (Get-Date -Format 'yyyy-MM-dd HH:mm:ss'), $msg)
    Add-Content -Path $logPath -Value $line -Encoding UTF8
}

function Get-SoakMonitors {
    Get-CimInstance Win32_Process -Filter "Name='powershell.exe'" -ErrorAction SilentlyContinue |
        Where-Object { $_.CommandLine -and $_.CommandLine -match 'soak-monitor\.ps1' }
}

function Start-SoakMonitor {
    $vbs = Join-Path $env:TEMP ('soak-restart-' + [guid]::NewGuid().ToString('N') + '.vbs')
    $cmd = 'powershell.exe -NoProfile -ExecutionPolicy Bypass -File "' + $monitorScript + '"' +
        ' -Hours ' + [string]::Format([Globalization.CultureInfo]::InvariantCulture, '{0}', $Hours) +
        ' -IntervalSec ' + $MonitorIntervalSec +
        ' -Base ' + $Base +
        ' -OutDir "' + $OutDir + '"'
    $line = 'sh.Run "' + $cmd.Replace('"', '""') + '", 0, False'
    [IO.File]::WriteAllText($vbs, "Set sh = CreateObject(""WScript.Shell"")`r`n" + $line + "`r`n", [Text.Encoding]::ASCII)
    Start-Process -FilePath 'wscript.exe' -ArgumentList @(('"' + $vbs + '"')) | Out-Null
}

if (-not (Test-Path -LiteralPath $monitorScript)) {
    Write-WatchLog ("FATAL 缺少 " + $monitorScript)
    exit 1
}
if ($IntervalSec -lt 30) { $IntervalSec = 30 }
$deadline = (Get-Date).AddHours($Hours)
Write-WatchLog ("看门狗启动 hours={0} interval={1}s outDir={2}" -f $Hours, $IntervalSec, $OutDir)

while ((Get-Date) -lt $deadline) {
    try {
        $mons = @(Get-SoakMonitors)
        if ($mons.Count -eq 0) {
            Write-WatchLog '未发现 soak-monitor，重新拉起'
            Start-SoakMonitor
            Start-Sleep -Seconds 3
            $after = @(Get-SoakMonitors)
            Write-WatchLog ("拉起结果：monitor 进程数={0}" -f $after.Count)
        } else {
            Write-WatchLog ("ok monitor 进程数={0} pid={1}" -f $mons.Count, (($mons | ForEach-Object { $_.ProcessId }) -join ','))
        }
    } catch {
        Write-WatchLog ("检查异常（继续）：" + $_.Exception.Message)
    }
    Start-Sleep -Seconds $IntervalSec
}
Write-WatchLog '看门狗到达截止时间，退出'
exit 0
