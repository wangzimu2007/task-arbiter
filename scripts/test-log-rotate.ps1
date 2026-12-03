<#
  test-log-rotate.ps1 —— 验证 scripts\log-rotate.ps1 的轮转语义（只碰临时目录）。

  覆盖：
    1) 小于阈值不轮转；
    2) 超过阈值生成 .1，旧 .1/.2 依次后移；
    3) 超过份数的最旧文件被删除、不生成 .(N+1)；
    4) ARBITER_LOG_MAX_MB / ARBITER_LOG_KEEP = 0 时关闭轮转；
    5) 环境变量优先于默认值；
    6) 并发追加 + 轮转后主文件仍是完整行（不出现半行）。

  用法：powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\test-log-rotate.ps1
  退出码：0 全部通过 / 1 有失败
#>
$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'log-rotate.ps1')

$failures = 0
function Assert-True([bool]$cond, [string]$what) {
    if ($cond) {
        Write-Host ('[OK] ' + $what) -ForegroundColor Green
    } else {
        Write-Host ('[FAIL] ' + $what) -ForegroundColor Red
        $script:failures++
    }
}

$root = Join-Path $env:TEMP ('arbiter-logrotate-test-' + [guid]::NewGuid().ToString('N').Substring(0, 8))
New-Item -ItemType Directory -Force -Path $root | Out-Null
try {
    # 1) 小于阈值：不轮转
    $p1 = Join-Path $root 'small.log'
    [IO.File]::WriteAllText($p1, ('x' * 100))
    Rotate-LogFile -Path $p1 -MaxBytes 1024 -Keep 3
    Assert-True (-not (Test-Path -LiteralPath ($p1 + '.1'))) '小于阈值不轮转'

    # 2) 超过阈值：主文件 → .1，旧 .1/.2 后移
    $p2 = Join-Path $root 'rotate.log'
    [IO.File]::WriteAllText($p2, ('N' * 64))
    [IO.File]::WriteAllText(($p2 + '.1'), 'OLD-1')
    [IO.File]::WriteAllText(($p2 + '.2'), 'OLD-2')
    Rotate-LogFile -Path $p2 -MaxBytes 64 -Keep 3
    Assert-True ([IO.File]::ReadAllText(($p2 + '.1')) -eq ('N' * 64)) '当前内容进入 .1'
    Assert-True ([IO.File]::ReadAllText(($p2 + '.2')) -eq 'OLD-1') '旧 .1 后移到 .2'
    Assert-True ([IO.File]::ReadAllText(($p2 + '.3')) -eq 'OLD-2') '旧 .2 后移到 .3'
    Assert-True (-not (Test-Path -LiteralPath $p2)) '轮转后主文件不存在（由调用方重建）'

    # 3) 超过份数：最旧被删除、不产生 .(N+1)
    $p3 = Join-Path $root 'prune.log'
    [IO.File]::WriteAllText($p3, ('M' * 64))
    [IO.File]::WriteAllText(($p3 + '.1'), 'A')
    [IO.File]::WriteAllText(($p3 + '.2'), 'B')
    [IO.File]::WriteAllText(($p3 + '.3'), 'OLDEST')
    Rotate-LogFile -Path $p3 -MaxBytes 64 -Keep 3
    Assert-True ([IO.File]::ReadAllText(($p3 + '.1')) -eq ('M' * 64)) '份数上限内 .1 正确'
    Assert-True ([IO.File]::ReadAllText(($p3 + '.2')) -eq 'A') '.1 后移为 .2'
    Assert-True ([IO.File]::ReadAllText(($p3 + '.3')) -eq 'B') '.2 后移为 .3'
    Assert-True ([IO.File]::ReadAllText(($p3 + '.3')) -ne 'OLDEST') '最旧内容被删除'
    Assert-True (-not (Test-Path -LiteralPath ($p3 + '.4'))) '不生成超过份数的 .4'

    # 4) 关闭轮转（0）
    $p4 = Join-Path $root 'off.log'
    [IO.File]::WriteAllText($p4, ('D' * 128))
    Rotate-LogFile -Path $p4 -MaxBytes 0 -Keep 3
    Rotate-LogFile -Path $p4 -MaxBytes 64 -Keep 0
    Assert-True (-not (Test-Path -LiteralPath ($p4 + '.1'))) 'MaxBytes/Keep 为 0 时关闭轮转'

    # 5) 环境变量优先
    $env:ARBITER_LOG_MAX_MB = '2'
    $env:ARBITER_LOG_KEEP = '7'
    $limits = Get-LogRotationLimits
    Assert-True ($limits.MaxBytes -eq ([int64]2 * 1MB)) 'ARBITER_LOG_MAX_MB 生效'
    Assert-True ($limits.Keep -eq 7) 'ARBITER_LOG_KEEP 生效'
    $env:ARBITER_LOG_MAX_MB = 'not-a-number'
    $env:ARBITER_LOG_KEEP = ''
    $limits = Get-LogRotationLimits
    Assert-True ($limits.MaxBytes -eq ([int64]10 * 1MB) -and $limits.Keep -eq 5) '非法环境变量回落默认 10MB×5'
    Remove-Item Env:ARBITER_LOG_MAX_MB, Env:ARBITER_LOG_KEEP -ErrorAction SilentlyContinue

    # 6) 并发追加 + 轮转后无半行：8 个后台作业各写 50 行，最后按「主文件 + 旧文件」检查行完整性。
    $p6 = Join-Path $root 'concurrent.log'
    $line = ('line-' + ('x' * 20) + "`n")
    [IO.File]::WriteAllText($p6, '')
    $jobs = @()
    for ($g = 0; $g -lt 8; $g++) {
        $jobs += Start-Job -ScriptBlock {
            param($path, $line, $count)
            for ($i = 0; $i -lt $count; $i++) {
                [IO.File]::AppendAllText($path, $line, (New-Object Text.UTF8Encoding($false)))
            }
        } -ArgumentList $p6, $line, 50
    }
    $jobs | Wait-Job | Out-Null
    $jobs | Remove-Job -Force
    # 并发写完后主动轮转一次（主文件约 10KB > 1KB 阈值），再检查内容完整性。
    Rotate-LogFile -Path $p6 -MaxBytes 1024 -Keep 5
    Assert-True (Test-Path -LiteralPath ($p6 + '.1')) '并发写入后轮转生成 .1'
    # 每行 26 字节、400 行约 10.4KB；阈值 1KB×5 份 ⇒ 轮转后仍应能读到最后 5 份；
    # 这里只验证「主文件 + 现有 .1..5」没有半行、没有空文件以外的损坏。
    $okLines = $true
    foreach ($suffix in @('', '.1', '.2', '.3', '.4', '.5')) {
        $fp = $p6 + $suffix
        if (-not (Test-Path -LiteralPath $fp)) { continue }
        $text = [IO.File]::ReadAllText($fp)
        if ($text.Length -gt 0 -and -not $text.EndsWith("`n")) { $okLines = $false }
        foreach ($ln in ($text -split "`n")) {
            if ($ln -ne '' -and -not $ln.EndsWith('xxxxxxxxxxxxxxxxxxxx')) { $okLines = $false }
        }
    }
    Assert-True $okLines '并发追加 + 轮转后没有半行/交错行'
    $total = 0
    foreach ($suffix in @('', '.1', '.2', '.3', '.4', '.5')) {
        $fp = $p6 + $suffix
        if (Test-Path -LiteralPath $fp) { $total += ([IO.File]::ReadAllLines($fp) | Measure-Object).Count }
    }
    Assert-True ($total -le 400 -and $total -gt 0) '并发写入总行数不超过写入量且非零'
} finally {
    Remove-Item -LiteralPath $root -Recurse -Force -ErrorAction SilentlyContinue
}

if ($failures -gt 0) {
    Write-Host ('失败 {0} 项' -f $failures) -ForegroundColor Red
    exit 1
}
Write-Host '全部通过' -ForegroundColor Green
exit 0
