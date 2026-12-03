# PSScriptAnalyzerSettings.psd1 —— task-arbiter-v2 仓库自带分析配置（2026-12-03）
#
# 与全机统一 PSScriptAnalyzer 配置同口径：
#   - 统一 Windows PowerShell 5.1，PSUseCompatibleSyntax 锁 5.1；
#   - 有非 ASCII 内容必须有 BOM；
#   - 4 个脚本已显式 #Requires -Version 5.1（install-service/rehearse-wrap/release-notes/soak）。
# 用法：
#   Invoke-ScriptAnalyzer -Path scripts -Recurse -Settings .\PSScriptAnalyzerSettings.psd1
#
@{
    Severity     = @('Error', 'Warning')

    IncludeRules = @(
        'PSUseCompatibleSyntax'
        'PSUseBOMForUnicodeEncodedFile'
        'PSUseDeclaredVarsMoreThanAssignments'
        'PSAvoidAssignmentToAutomaticVariable'
        'PSAvoidUsingInvokeExpression'
        'PSAvoidUsingPlainTextForPassword'
    )

    Rules = @{
        PSUseCompatibleSyntax = @{
            Enable         = $true
            TargetVersions = @('5.1')
        }
    }

    # 本机大量用 Write-Host 做控制台输出（计划任务里也靠它写日志），不强制改
    ExcludeRules = @(
        'PSAvoidUsingWriteHost'
        'PSUseSingularNouns'
        # 改名要牵动 32 个文件的调用点、VBS 字符串与计划任务参数，风险远大于收益
        'PSUseApprovedVerbs'
    )
}
