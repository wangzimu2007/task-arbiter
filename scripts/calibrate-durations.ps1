<#
  calibrate-durations.ps1 —— 用实测耗时校准登记表里的 durationMin

  背景：
    durationMin 原本是拍脑袋估的，会随版本/季节漂移（2026-12-01 实测：8 条任务里
    6 条真实耗时不到预估的 1/10）。这个脚本从真实运行日志里统计耗时，给出建议值。

  数据源：
    1) v1 的 wrap 日志：<v1 目录>\logs\wrap-*.log（`执行结束 ... 耗时=X秒`；v1 目录由 Get-V1Dir 解析）
    2) v2 的 durations.csv：<repo>\logs\durations.csv（v2 释放租约时追加）

  建议算法（保守）：
    durationMin = max(1, ceil(最大实测耗时 × 1.2))
    —— 用"见过的最慢一次"再留 20% 余量。理由：TTL 是兜底不是等待时间（跑完立即释放），
       估短了会导致长任务中途丢租约，估长了没有代价。
       历史日志里混有试跑（0.2 秒那种），用最大值天然把它们滤掉。

  用法：
    .\scripts\calibrate-durations.ps1                  # 只看建议（dry-run）
    .\scripts\calibrate-durations.ps1 -Days 30         # 用最近 30 天日志
    .\scripts\calibrate-durations.ps1 -Apply           # 写回 8787 登记表
    .\scripts\calibrate-durations.ps1 -Apply -Only 'Salvage','Signin-Morning'

  退出码：0 成功（含"没有样本"）；1 参数/写入失败
#>
param(
    [int]$Days = 14,
    [int]$MinSamples = 3,   # 样本少于此数只给建议、不写回（试跑会污染单样本）
    [switch]$Apply,
    [string[]]$Only = @(),
    [string]$Base = '',   # 登记表所在 arbiter（空=自动探测）
    [string]$StatsBase = '',   # /api/duration-stats 所在实例（空=自动探测 v2；v1 没有这个端点）
    [string]$WrapDir = ''   # 空=自动探测 v1 目录
)

$ErrorActionPreference = 'Continue'
. (Join-Path $PSScriptRoot 'arbiter-paths.ps1')
if (-not $WrapDir) { $WrapDir = Get-V1WrapDir }
. (Join-Path $PSScriptRoot 'resolve-endpoint.ps1')
if (-not $Base) { $Base = Resolve-ArbiterUrl -Prefer v1 }
if (-not $StatsBase) {
    try { $StatsBase = Resolve-ArbiterUrl -Prefer v2 -ExcludePorts @(8787) } catch { $StatsBase = $Base }
}
$root = Split-Path -Parent $PSScriptRoot

function Get-Median([double[]]$v) {
    if ($v.Count -eq 0) { return $null }
    $s = $v | Sort-Object
    $n = $s.Count
    if ($n % 2 -eq 1) { return [double]$s[[int](($n - 1) / 2)] }
    return ([double]$s[$n / 2 - 1] + [double]$s[$n / 2]) / 2
}

function Get-P75([double[]]$v) {
    if ($v.Count -eq 0) { return $null }
    $s = @($v | Sort-Object)
    $idx = [int][math]::Ceiling(0.75 * $s.Count) - 1
    if ($idx -lt 0) { $idx = 0 }
    return [double]$s[$idx]
}

$samples = @{}   # name -> list[double] minutes（日志回退路径用）
$apiMap  = @{}   # name -> API 聚合结果（优先）

# 首选：问 v2 的 /api/duration-stats（算法只在服务端一处，脚本不用再解析日志）
$apiUsed = $false
try {
    $ds = Invoke-RestMethod "$StatsBase/api/duration-stats" -TimeoutSec 5
    if ($ds.ok -and @($ds.items).Count -gt 0) {
        foreach ($it in @($ds.items)) { $apiMap[$it.name] = $it }
        $apiUsed = $true
        Write-Host ("数据源：$StatsBase/api/duration-stats（$(@($ds.items).Count) 个任务，$($ds.rows) 行样本，全部历史）") -ForegroundColor DarkGray
    }
} catch {
    Write-Host "（/api/duration-stats 不可用，回退解析日志：$($_.Exception.Message)）" -ForegroundColor DarkGray
}

# ---- 1) v1 wrap 日志（仅当 API 不可用时）----
if (-not $apiUsed) {
$cut = (Get-Date).AddDays(-$Days)
$logs = Get-ChildItem $WrapDir -Filter 'wrap-*.log' -EA SilentlyContinue | Where-Object { $_.LastWriteTime -ge $cut }
# 按「开始执行 → 执行结束」成对解析；含 DryRun 的块整块丢弃，
# 否则试跑的 耗时=0 会把中位数拉成 0（2026-12-01 就踩过）。
foreach ($f in $logs) {
    $curName = $null
    $curDry = $false
    foreach ($line in (Get-Content $f.FullName -Encoding UTF8)) {
        if ($line -match '\[INFO\]\s+\[(?<name>[^\]]+)\]\s+开始执行') {
            $curName = $Matches['name']
            $curDry = $false
            continue
        }
        if ($line -match 'DryRun') { $curDry = $true; continue }
        if ($line -match '\[INFO\]\s+\[(?<name>[^\]]+)\]\s+执行结束.*耗时=(?<sec>[\d.]+)秒') {
            $name = $Matches['name']
            $min = [double]$Matches['sec'] / 60.0
            $skip = $curDry -or ($null -ne $curName -and $curName -ne $name)
            if (-not $skip) {
                if (-not $samples.ContainsKey($name)) { $samples[$name] = New-Object System.Collections.Generic.List[double] }
                $samples[$name].Add($min)
            }
            $curName = $null
            $curDry = $false
        }
    }
}

$csv = Join-Path $root 'logs\durations.csv'
if (Test-Path $csv) {
    foreach ($r in (Import-Csv $csv -Encoding UTF8)) {
        $name = $r.title
        if (-not $name) { continue }
        $min = [double]$r.actualMin
        if ($min -lt 0) { continue }
        if (-not $samples.ContainsKey($name)) { $samples[$name] = New-Object System.Collections.Generic.List[double] }
        $samples[$name].Add($min)
    }
}
}

if ($samples.Count -eq 0 -and $apiMap.Count -eq 0) {
    Write-Host "没有找到任何耗时样本（/api/duration-stats、wrap 日志、v2 CSV 都没有）" -ForegroundColor Yellow
    exit 0
}

# ---- 3) 现有登记表 ----
try {
    $state = Invoke-RestMethod "$Base/api/state" -TimeoutSec 8
} catch {
    Write-Host "连不上 $Base：$($_.Exception.Message)" -ForegroundColor Red
    exit 1
}
$registry = @{}
foreach ($e in $state.registry) { $registry[$e.name] = $e }

# ---- 4) 出建议 ----
$rows = @()
$names = if ($apiMap.Count -gt 0) { $apiMap.Keys } else { $samples.Keys }
foreach ($name in ($names | Sort-Object)) {
    $fromApi = $apiMap.ContainsKey($name)
    if ($fromApi) {
        $it = $apiMap[$name]
        $count = [int]$it.samples
        $med = [double]$it.medianMin
        $maxMin = [double]$it.maxMin
        $suggest = [int]$it.suggestedMin
    } else {
        $vals = [double[]]$samples[$name].ToArray()
        $count = $vals.Count
        $med = Get-Median $vals
        $maxMin = ($vals | Measure-Object -Maximum).Maximum
        $suggest = [int][math]::Max(1, [math]::Ceiling($maxMin * 1.2))
    }
    $cur = $null; $exists = $false
    if ($registry.ContainsKey($name)) { $cur = $registry[$name].durationMin; $exists = $true }
    $rows += [pscustomobject]@{
        任务       = $name
        样本       = $count
        中位数分钟 = [math]::Round($med, 2)
        最大分钟   = [math]::Round($maxMin, 2)
        当前估计   = $(if ($exists) { $cur } else { '（不在登记表）' })
        建议值     = $suggest
        倍数       = $(if ($exists -and $cur -gt 0) { [math]::Round($cur / [math]::Max($suggest, 0.01), 1) } else { '' })
        可写回     = $(if ($count -ge $MinSamples) { '是' } else { "样本不足(<$MinSamples)" })
    }
}

if ($apiUsed) {
    Write-Host "耗时校准建议（样本=全部历史，算法：ceil(最大实测 × 1.2)，最小 1 分钟）" -ForegroundColor Cyan
} else {
    Write-Host "耗时校准建议（样本近 $Days 天，算法：ceil(最大实测 × 1.2)，最小 1 分钟；日志回退路径）" -ForegroundColor Cyan
}
$rows | Format-Table -AutoSize | Out-String | Write-Host

if (-not $Apply) {
    Write-Host '这是 dry-run；要写回登记表请加 -Apply' -ForegroundColor DarkGray
    exit 0
}

# ---- 5) 写回 ----
$target = $rows | Where-Object {
    $_.当前估计 -ne '（不在登记表）' -and $_.建议值 -ne $_.当前估计 -and
    $_.可写回 -eq '是' -and
    ($Only.Count -eq 0 -or $Only -contains $_.任务)
}
if (-not @($target).Count) { Write-Host '没有需要更新的条目' -ForegroundColor Green; exit 0 }

foreach ($r in @($target)) {
    $e = $registry[$r.任务]
    $body = @{
        name = $e.name; title = $e.title; resources = @($e.resources)
        durationMin = $r.建议值; priority = $e.priority; preapproved = $e.preapproved
        kind = $e.kind; enabled = $e.enabled
    } | ConvertTo-Json -Compress
    try {
        $resp = Invoke-RestMethod "$Base/api/registry" -Method Post -ContentType 'application/json; charset=utf-8' -Body $body -TimeoutSec 10
        Write-Host ("  {0}: {1} → {2}" -f $r.任务, $r.当前估计, $resp.entry.durationMin) -ForegroundColor Green
    } catch {
        Write-Host ("  {0} 写入失败：{1}" -f $r.任务, $_.Exception.Message) -ForegroundColor Red
    }
}

Write-Host '校准完成' -ForegroundColor Green
exit 0
