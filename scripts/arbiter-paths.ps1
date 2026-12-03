<#
  arbiter-paths.ps1 —— 向后兼容 shim（实现已收进 scripts\ArbiterTools.psm1）

  为什么还留着这个文件：
    8 个脚本（migrate / calibrate-durations / cutover-to-v2 / rollback-to-v1 /
    overnight-digest / refresh-parallel / rehearse-wrap / sample-parallel）仍用
    `. (Join-Path $PSScriptRoot 'arbiter-paths.ps1')` 引入。
    其中 cutover-to-v2 / rollback-to-v1 是生产回滚的安全网，调用点一个都不许动；
    所以这里只做 Import-Module 转调，dot-source 用法与函数名完全不变。

  对外承诺（与旧版一致，别删别改名）：
    Get-RepoRoot / Get-DataDir / Get-LogDir / Get-V1Dir /
    Get-V1StatePath / Get-V1WrapDir / Get-V1WrapTask / Get-V1StartScript

  新代码请直接：
    Import-Module (Join-Path $PSScriptRoot 'ArbiterTools.psd1')
#>
Import-Module (Join-Path $PSScriptRoot 'ArbiterTools.psd1') -ErrorAction Stop
