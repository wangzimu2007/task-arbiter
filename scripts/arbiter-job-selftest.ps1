#requires -Version 5.1
<#
.SYNOPSIS
    Job Object helper 自测：父进程退出后，job 内子进程必须被整树回收。
#>

$ErrorActionPreference = 'Stop'
$helper = Join-Path $PSScriptRoot 'lib\arbiter-job.ps1'
if (-not (Test-Path -LiteralPath $helper)) { Write-Error '缺少 lib\arbiter-job.ps1'; exit 1 }
. $helper

$dir = Join-Path $env:TEMP ('arbiter-job-selftest-' + [Guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Force -Path $dir | Out-Null
$pidFile = Join-Path $dir 'child.pid'
$parentFile = Join-Path $dir 'parent.ps1'
$childFile = Join-Path $dir 'child.ps1'
$job = [IntPtr]::Zero
$childPid = 0
$proc = $null

try {
    [IO.File]::WriteAllText($childFile, "Start-Sleep -Seconds 60`r`n", (New-Object Text.UTF8Encoding($true)))
    $parentLines = @(
        'Start-Sleep -Seconds 1',
        '$p = Start-Process powershell -ArgumentList @(''-NoProfile'',''-ExecutionPolicy'',''Bypass'',''-File'',$env:ARBITER_JOB_CHILD) -PassThru',
        '[IO.File]::WriteAllText($env:ARBITER_JOB_PIDFILE, [string]$p.Id, (New-Object Text.UTF8Encoding($false)))'
    )
    [IO.File]::WriteAllText($parentFile, ($parentLines -join "`r`n"), (New-Object Text.UTF8Encoding($true)))
    $env:ARBITER_JOB_CHILD = $childFile
    $env:ARBITER_JOB_PIDFILE = $pidFile

    $psi = New-Object System.Diagnostics.ProcessStartInfo
    $psi.FileName = 'powershell.exe'
    $psi.Arguments = '-NoProfile -ExecutionPolicy Bypass -File "' + $parentFile + '"'
    $psi.UseShellExecute = $false
    $psi.CreateNoWindow = $true
    $proc = [System.Diagnostics.Process]::Start($psi)

    $job = New-ArbiterJob
    if (-not (Add-ArbiterJobProcess -Job $job -Process $proc)) { throw 'AssignProcessToJobObject 失败' }
    $proc.WaitForExit()

    if (-not (Test-Path -LiteralPath $pidFile)) { throw '父进程没有写出子进程 PID' }
    $childPid = [int]([IO.File]::ReadAllText($pidFile).Trim())
    if ($childPid -le 0) { throw '子进程 PID 无效' }
    if ($null -eq (Get-Process -Id $childPid -ErrorAction SilentlyContinue)) { throw '父进程退出时子进程已经不存在（测试无效）' }

    Close-ArbiterJob -Job $job
    $job = [IntPtr]::Zero
    Start-Sleep -Seconds 2
    if ($null -ne (Get-Process -Id $childPid -ErrorAction SilentlyContinue)) { throw ("Job 关闭后子进程 {0} 仍存在" -f $childPid) }
    Write-Host 'PASS：父进程退出 + job 关闭后，子进程树已回收'
    exit 0
}
catch {
    Write-Error ("Job Object selftest 失败：{0}" -f $_.Exception.Message)
    exit 1
}
finally {
    if ($job -ne [IntPtr]::Zero) { Close-ArbiterJob -Job $job }
    if ($null -ne $proc -and -not $proc.HasExited) {
        & taskkill.exe /T /F /PID $proc.Id 2>&1 | Out-Null
    }
    if ($childPid -gt 0) { Get-Process -Id $childPid -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue }
    Remove-Item -LiteralPath $dir -Recurse -Force -ErrorAction SilentlyContinue
}