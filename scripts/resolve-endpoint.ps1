<#
  resolve-endpoint.ps1 —— 向后兼容 shim（实现已收进 scripts\ArbiterTools.psm1）

  为什么还留着这个文件：
    calibrate-durations / overnight-digest / refresh-parallel / sample-parallel
    仍用 `. (Join-Path $PSScriptRoot 'resolve-endpoint.ps1')` 引入。
    调用点今晚不动，所以这里只做 Import-Module 转调，dot-source 用法与函数名不变。

  对外承诺（与旧版一致，别删别改名）：
    Test-ArbiterUrl / Resolve-ArbiterUrl / Get-ArbiterPort

  新代码请直接：
    Import-Module (Join-Path $PSScriptRoot 'ArbiterTools.psd1')
#>
Import-Module (Join-Path $PSScriptRoot 'ArbiterTools.psd1') -ErrorAction Stop
