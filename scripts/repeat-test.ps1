#Requires -Version 5.1
<#
.SYNOPSIS
    重复运行一个 Go 包测试，用于抓 flake。
.PARAMETER Package
    go test 包路径，例如 ./internal/schoolcal。
.PARAMETER Count
    重复次数，默认 5。
.PARAMETER Timeout
    go test 超时，默认 10m。
.NOTES
    退出码：0 全部通过；1 有失败；2 参数错误。
#>
[CmdletBinding()]
param(
    [Parameter(Mandatory = $true)][string]$Package,
    [int]$Count = 5,
    [string]$Timeout = '10m'
)
$ErrorActionPreference = 'Stop'
if ($Count -lt 1 -or $Count -gt 100) {
    Write-Error 'Count 必须在 1..100'
    exit 2
}
$failures = 0
for ($i = 1; $i -le $Count; $i++) {
    Write-Host ("[{0}/{1}] go test {2}" -f $i, $Count, $Package)
    & go test -count=1 -timeout $Timeout $Package
    if ($LASTEXITCODE -ne 0) {
        $failures++
        Write-Host ("  第 {0} 轮失败" -f $i)
    }
}
if ($failures -gt 0) {
    Write-Host ("结果：{0}/{1} 轮失败" -f $failures, $Count)
    exit 1
}
Write-Host ("结果：{0}/{1} 轮全部通过" -f $Count, $Count)
exit 0
