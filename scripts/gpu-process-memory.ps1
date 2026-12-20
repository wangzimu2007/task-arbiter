#Requires -Version 5.1
<#
.SYNOPSIS
      输出 Windows GPU Process Memory 的 per-process local/dedicated-commit/shared 用量（best-effort）。
.DESCRIPTION
      使用系统性能计数器 GPU Process Memory；不是 nvidia-smi 的 per-process（WDDM 下常为 N/A）。
      Local Usage 是物理驻留量，主口径；Dedicated Usage 是 WDDM commit/预约量，可能超过整卡，不是实占。
      仅用于观测/告警，不用于强制准入；无法关闭 NVIDIA sysmem fallback。
.NOTES
    退出码：0 输出 JSON；2 计数器不可用。
#>
[CmdletBinding()]
param()
$ErrorActionPreference = 'Stop'
try {
    $set = Get-Counter -ListSet 'GPU Process Memory' -ErrorAction Stop
} catch {
    [pscustomobject]@{ ok = $false; error = 'GPU Process Memory counters unavailable' } | ConvertTo-Json -Compress
    exit 2
}
  $paths = @(
      '\GPU Process Memory(*)\Local Usage',
      '\GPU Process Memory(*)\Dedicated Usage',
      '\GPU Process Memory(*)\Shared Usage'
  )
try {
    $samples = (Get-Counter -Counter $paths -MaxSamples 1 -ErrorAction Stop).CounterSamples
} catch {
    [pscustomobject]@{ ok = $false; error = $_.Exception.Message } | ConvertTo-Json -Compress
    exit 2
}
$byPid = @{}
foreach ($s in $samples) {
    if ($s.InstanceName -notmatch '^pid_(\d+)_') { continue }
    $pidNum = [int]$Matches[1]
      if (-not $byPid.ContainsKey($pidNum)) {
          $byPid[$pidNum] = [pscustomobject]@{ pid = $pidNum; process = $null; localMiB = 0.0; dedicatedCommittedMiB = 0.0; sharedMiB = 0.0 }
      }
      $row = $byPid[$pidNum]
      if ($s.Path -like '*Local Usage') { $row.localMiB = [math]::Round($s.CookedValue / 1MB, 2) }
      elseif ($s.Path -like '*Dedicated Usage') { $row.dedicatedCommittedMiB = [math]::Round($s.CookedValue / 1MB, 2) }
      elseif ($s.Path -like '*Shared Usage') { $row.sharedMiB = [math]::Round($s.CookedValue / 1MB, 2) }
}
foreach ($pidNum in $byPid.Keys) {
    try {
        $p = Get-Process -Id $pidNum -ErrorAction Stop
        $byPid[$pidNum].process = $p.ProcessName
    } catch {}
}
  $commitTotal = [math]::Round((@($byPid.Values) | Measure-Object -Property dedicatedCommittedMiB -Sum).Sum, 2)
  $adapterTotal = $null
  try {
      $smi = @(& nvidia-smi --query-gpu=memory.total --format=csv,noheader,nounits 2>$null)
      if ($smi.Count -gt 0 -and $smi[0] -match '^\s*\d+(\.\d+)?\s*$') { $adapterTotal = [double]$smi[0] }
  } catch {}
  $commitWarning = $null
  if ($null -ne $adapterTotal -and $commitTotal -gt $adapterTotal) {
      $commitWarning = "Dedicated Usage 合计 $commitTotal MiB 超过适配器总量 $adapterTotal MiB；它是 WDDM commit/预约量（可超卖、不是实占），请勿用于判断实际占用。实际总量看 nvidia-smi 或 GPU Adapter Memory。"
  }
  $rows = @($byPid.Values | Sort-Object -Property @{Expression = { $_.localMiB }; Descending = $true }, @{Expression = { $_.dedicatedCommittedMiB }; Descending = $true }, @{Expression = { $_.pid }; Descending = $false })
  [pscustomobject]@{
      ok = $true
      source = 'Windows GPU Process Memory counters (WDDM best-effort)'
      note = 'localMiB=Local Usage 实际驻留（主口径）；dedicatedCommittedMiB=Dedicated Usage WDDM 预约/commit 量（可超整卡，不是实占）；sharedMiB=共享系统内存。仅观测/告警，不能替代 nvidia-smi 账本，也不能强制关闭 sysmem fallback。'
      commitTotalMiB = $commitTotal
      adapterTotalMiB = $adapterTotal
      commitWarning = $commitWarning
      processes = $rows
  } | ConvertTo-Json -Depth 5 -Compress
exit 0
