<#
  resolve-endpoint.ps1 —— 端口解析（被其它脚本 dot-source）

  为什么需要它：
    以前每个脚本各写死 8787/8788。机器上端口一变（v1 换端口、v2 用 -addr auto、
    或者临时演练实例占了 8788），这些脚本就集体失灵。这里统一"探测"。

  解析顺序：
    1) 环境变量 ARBITER_URL（最高优先，手工覆盖用）
    2) data\addr.txt（arbiter 启动时写的实际地址）
    3) 按 Prefer 排序的候选端口：v1 → 8787 优先；v2 → addr.txt/8788 优先
    4) 8790–8799 兜底
  只返回第一个 /api/health（或 /api/state）能通的地址。

  用法：
      . "$PSScriptRoot\resolve-endpoint.ps1"
      $url = Resolve-ArbiterUrl -Prefer v2
#>

function Test-ArbiterUrl {
    param([string]$Url, [int]$TimeoutSec = 2)
    foreach ($path in '/api/health', '/api/state') {
        try {
            $null = Invoke-RestMethod -Uri ($Url.TrimEnd('/') + $path) -TimeoutSec $TimeoutSec -ErrorAction Stop
            return $true
        } catch { }
    }
    return $false
}

function Resolve-ArbiterUrl {
    param(
        [ValidateSet('v1', 'v2', 'auto')][string]$Prefer = 'auto',
        [int]$TimeoutSec = 2,
        [int[]]$ExcludePorts = @()
    )

    if ($env:ARBITER_URL) { return $env:ARBITER_URL.TrimEnd('/') }

    $root = Split-Path -Parent $PSScriptRoot
    $ordered = New-Object System.Collections.Generic.List[string]

    $addrFile = Join-Path $root 'data\addr.txt'
    $fromFile = $null
    if (Test-Path $addrFile) {
        $raw = (Get-Content $addrFile -Raw -EA SilentlyContinue)
        if ($raw) { $fromFile = 'http://' + $raw.Trim() }
    }

    $candidates = @()
    switch ($Prefer) {
        'v1' { $candidates += 'http://127.0.0.1:8787' }
        'v2' { $candidates += 'http://127.0.0.1:8788' }
    }
    if ($fromFile) { $candidates += $fromFile }
    foreach ($p in 8787, 8788) { $candidates += "http://127.0.0.1:$p" }
    foreach ($p in 8790..8799) { $candidates += "http://127.0.0.1:$p" }

    foreach ($c in $candidates) {
        if ($ordered.Contains($c)) { continue }
        $port = 0
        if ($c -match ':(\d+)$') { $port = [int]$Matches[1] }
        if ($ExcludePorts -contains $port) { continue }
        $ordered.Add($c) | Out-Null
    }

    foreach ($c in $ordered) {
        if (Test-ArbiterUrl -Url $c -TimeoutSec $TimeoutSec) { return $c }
    }
    throw "找不到可用的 arbiter 地址（已试：$($ordered -join ', ')）"
}

function Get-ArbiterPort {
    param([string]$Url)
    if ($Url -match ':(\d+)$') { return [int]$Matches[1] }
    return 0
}
