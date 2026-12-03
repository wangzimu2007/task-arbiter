<#
.SYNOPSIS
    task-arbiter 每日只读巡检：健康/就绪、任务/租约、失败任务、soak、部署指纹、磁盘。

.DESCRIPTION
    只读汇总，不修改服务/数据/计划任务；不创建计划任务。默认打印 Markdown 到 stdout。
    用法：
      powershell -File scripts\daily-health.ps1
      powershell -File scripts\daily-health.ps1 -OutFile docs\daily-health.md
      powershell -File scripts\daily-health.ps1 -NoWrite   # 显式只打印

调用方
    人工每日巡检；cron/外部调度由使用者自行配置（本脚本不创建）。

依赖
    arbiter 服务默认 http://127.0.0.1:8787；可用 ARBITER_URL 覆盖。
    PowerShell 5.1；只读 GET，不调用写端点。

输出
    Markdown 摘要；-OutFile 时写文件（显式 UTF-8 BOM）。

退出码
    0  巡检完成（有 WARN 也返回 0）
    1  health 或 ready 不可用（需要处理）
    2  参数/环境错误

已知坑
    - /api/state 可能含少量敏感字段（LAN 等）；本脚本只打印聚合值，不打印 token/路径。
    - 最新 soak 目录可能正在写；解析坏行跳过并标注。
#>
[CmdletBinding()]
param(
    [string]$OutFile = '',
    [switch]$NoWrite
)

$ErrorActionPreference = 'Continue'
$repo = Split-Path -Parent $PSScriptRoot
$base = if ($env:ARBITER_URL) { $env:ARBITER_URL.TrimEnd('/') } else { 'http://127.0.0.1:8787' }

function Try-Json([string]$url) {
    try { return Invoke-RestMethod -Uri $url -Method Get -TimeoutSec 8 } catch { return $null }
}

$health = Try-Json ($base + '/api/health')
$ready  = Try-Json ($base + '/api/ready')
$state  = Try-Json ($base + '/api/state')
$fatal = $false
if (-not $health -or $health.ok -ne $true) { $fatal = $true }
if (-not $ready) { $fatal = $true }

$lines = New-Object System.Collections.ArrayList
[void]$lines.Add('# task-arbiter 每日巡检')
[void]$lines.Add('')
[void]$lines.Add(('- 时间：{0}' -f (Get-Date -Format 'yyyy-MM-dd HH:mm:ss')))
[void]$lines.Add(('- 服务：{0}' -f $base))
if ($health) {
    [void]$lines.Add(('- health：pid={0} ok={1} uptime={2}s' -f $health.pid, $health.ok, $health.uptimeSec))
} else {
    [void]$lines.Add('- health：**不可用**')
}
if ($ready) {
    [void]$lines.Add(('- ready：ok={0}' -f $ready.ok))
} else {
    [void]$lines.Add('- ready：**不可用**')
}

$warn = New-Object System.Collections.ArrayList
if ($state) {
    $tasks = @($state.tasks)
    $failed = @($tasks | Where-Object { $_.status -eq 'failed' })
    $reported = @($tasks | Where-Object { $_.status -eq 'done' -and $_.reportedFailure })
    [void]$lines.Add(('- 模式：{0}；任务={1}；租约={2}；待批准={3}；failed={4}；报告失败={5}' -f `
        $state.mode, $tasks.Count, @($state.leases).Count, @($state.pending).Count, $failed.Count, $reported.Count))
    if ($failed.Count -gt 0) { [void]$warn.Add(('存在 {0} 个 failed 任务，去任务页检查/重试' -f $failed.Count)) }
    if ($reported.Count -gt 0) { [void]$warn.Add(('存在 {0} 个 done+reportedFailure 任务，可在失败任务区重试' -f $reported.Count)) }
} else {
    [void]$lines.Add('- state：**不可用**')
}

# 最新 soak：样本数、health/ready 失败、pid、时长
$soakDir = Get-ChildItem (Join-Path $repo 'deploy-artifacts') -Directory -Filter 'soak-*' -ErrorAction SilentlyContinue |
    Sort-Object LastWriteTime -Descending | Select-Object -First 1
if ($soakDir) {
    $sf = Join-Path $soakDir.FullName 'samples.jsonl'
    $n = 0; $bad = 0; $hFail = 0; $rFail = 0; $first = ''; $last = ''; $pidValue = ''
    if (Test-Path -LiteralPath $sf) {
        foreach ($line in Get-Content -LiteralPath $sf -Encoding UTF8 -ErrorAction SilentlyContinue) {
            if (-not $line.Trim()) { continue }
            try {
                $o = $line | ConvertFrom-Json
                if ($o -and $o.at) {
                    $n++
                    if (-not $first) { $first = [string]$o.at }
                    $last = [string]$o.at
                    $pidValue = [string]$o.pid
                    if ($o.healthOk -ne $true) { $hFail++ }
                    if ($o.ready -ne $true) { $rFail++ }
                } else { $bad++ }
            } catch { $bad++ }
        }
    }
    [void]$lines.Add(('- soak：{0}；样本={1} 坏行={2}；healthFail={3} readyFail={4}；pid={5}' -f $soakDir.Name, $n, $bad, $hFail, $rFail, $pidValue))
    [void]$lines.Add(('  - 覆盖：{0} → {1}' -f $first, $last))
    if ($hFail -gt 0 -or $rFail -gt 0 -or $bad -gt 0) { [void]$warn.Add(('soak 有失败/坏行：health={0} ready={1} bad={2}' -f $hFail, $rFail, $bad)) }
}

# 部署指纹：构建 vs 安装
$built = Join-Path $repo 'cmd\desktop\build\bin\arbiter.exe'
$installed = Join-Path $env:ProgramFiles 'arbiter\arbiter.exe'
if ((Test-Path -LiteralPath $built) -and (Test-Path -LiteralPath $installed)) {
    $bh = (Get-FileHash -LiteralPath $built -Algorithm SHA256).Hash
    $ih = (Get-FileHash -LiteralPath $installed -Algorithm SHA256).Hash
    $same = ($bh -eq $ih)
    [void]$lines.Add(('- 桌面指纹：build={0} installed={1} same={2}' -f $bh.Substring(0,16), $ih.Substring(0,16), $same))
    if (-not $same) { [void]$warn.Add('桌面构建与安装位不一致（需要部署）') }
} else {
    [void]$lines.Add('- 桌面指纹：构建或安装位缺失')
    [void]$warn.Add('桌面构建/安装位缺失')
}

# 磁盘
$disks = Get-PSDrive -PSProvider FileSystem -ErrorAction SilentlyContinue | Where-Object { $_.Name -in @('C','D','E') }
foreach ($d in $disks) {
    $freeGB = [math]::Round($d.Free / 1GB, 1)
    [void]$lines.Add(('- 磁盘 {0}: 剩余 {1} GB' -f $d.Name, $freeGB))
    if ($freeGB -lt 20) { [void]$warn.Add(('磁盘 {0} 剩余仅 {1} GB，建议清理' -f $d.Name, $freeGB)) }
}

[void]$lines.Add('')
if ($warn.Count -gt 0) {
    [void]$lines.Add('## 警告')
    foreach ($w in $warn) { [void]$lines.Add(('- ' + $w)) }
} else {
    [void]$lines.Add('## 结论')
    [void]$lines.Add('- 无警告')
}
if ($fatal) { [void]$lines.Add(''); [void]$lines.Add('> **health/ready 不可用，需立即处理**') }

$text = $lines -join "`n"
Write-Host $text
if ($OutFile -and -not $NoWrite) {
    $outPath = $OutFile
    if (-not [IO.Path]::IsPathRooted($outPath)) { $outPath = Join-Path $repo $outPath }
    $dir = Split-Path -Parent $outPath
    if ($dir) { New-Item -ItemType Directory -Force -Path $dir | Out-Null }
    [IO.File]::WriteAllText($outPath, $text + "`n", (New-Object Text.UTF8Encoding($true)))
    Write-Host ('已写入：' + $outPath)
}
if ($fatal) { exit 1 }
exit 0
