<#
  ArbiterTools.psd1 —— arbiter 公共工具模块的清单文件

  用法：
      Import-Module (Join-Path $PSScriptRoot 'ArbiterTools.psd1')
      $repo = Get-RepoRoot

  兼容性：scripts/arbiter-paths.ps1、scripts/resolve-endpoint.ps1 是薄 shim，
  老调用方继续 dot-source 也能用（内部 Import-Module 本模块）。

  PowerShellVersion 锁 5.1：脚本运行时统一 Windows PowerShell 5.1，不整体切 PS7。
#>
@{
    RootModule        = 'ArbiterTools.psm1'
    ModuleVersion     = '1.0.0'
    GUID              = '7c4f2a91-3b8d-4e62-9a05-d1e6b47f8c23'
    Author            = 'arbiter'
    CompanyName       = 'task-arbiter'
    Copyright         = '(c) task-arbiter'
    Description       = 'arbiter 脚本公共工具：路径解析（v1/v2/data/log）与地址解析（端口探测）'
    PowerShellVersion = '5.1'

    # 显式导出面（不做通配，避免误导出内部函数）
    FunctionsToExport = @(
        'Get-RepoRoot',
        'Get-DataDir',
        'Get-LogDir',
        'Get-V1Dir',
        'Get-V1StatePath',
        'Get-V1WrapDir',
        'Get-V1WrapTask',
        'Get-V1StartScript',
        'Test-ArbiterUrl',
        'Resolve-ArbiterUrl',
        'Get-ArbiterPort'
    )
    CmdletsToExport   = @()
    VariablesToExport = @()
    AliasesToExport   = @()

    PrivateData = @{
        PSData = @{
            Tags       = @('arbiter', 'paths', 'endpoint')
            ProjectUri = ''
        }
    }
}
