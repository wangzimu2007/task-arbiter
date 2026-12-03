<#
  log-rotate.ps1 —— PowerShell 侧的「大小 × 份数」日志轮转（T61，标准库实现）。

  谁调：scripts\deploy-elevated.ps1（部署日志）；测试：scripts\test-log-rotate.ps1。
  命名与 Go 侧 internal/logrotate 完全一致：app.log → app.log.1（最新）… app.log.N（最旧），
  超过 N 份的最旧文件在下次轮转时删除。

  配置（环境变量，两处共用）：
    ARBITER_LOG_MAX_MB  单文件上限（MB，默认 10；0 = 关闭轮转）
    ARBITER_LOG_KEEP    保留份数（默认 5；0 = 关闭轮转）

  行为：
    - 只有「文件已存在且大小 ≥ 阈值」才轮转；轮转后主文件被移走，由调用方重新创建；
    - 轮转失败（文件被占用/权限不足）只写 WARNING 并返回，调用方继续追加（本轮日志不丢）；轮转成功后主文件由调用方按需重建；
    - 不删除/不修改 .N 以外的任何文件。

  退出码：本文件只定义函数，被 dot-source；不单独执行。
#>

# Get-LogRotationLimits 返回本次进程使用的轮转参数（@{ MaxBytes; Keep }）。
# 非法/负数环境变量回落到默认值；显式 0 是合法值（关闭轮转）。
function Get-LogRotationLimits {
    $maxMb = 10
    $keep = 5
    if ($env:ARBITER_LOG_MAX_MB -and $env:ARBITER_LOG_MAX_MB -match '^\d+$') { $maxMb = [int]$env:ARBITER_LOG_MAX_MB }
    if ($env:ARBITER_LOG_KEEP -and $env:ARBITER_LOG_KEEP -match '^\d+$') { $keep = [int]$env:ARBITER_LOG_KEEP }
    return @{ MaxBytes = ([int64]$maxMb * 1MB); Keep = $keep }
}

# Rotate-LogFile 按「大小 × 份数」轮转一个日志文件；不满足条件时是空操作。
function Rotate-LogFile {
    param([string]$Path, [int64]$MaxBytes, [int]$Keep)
    if ($MaxBytes -le 0 -or $Keep -le 0) { return }
    if (-not (Test-Path -LiteralPath $Path -PathType Leaf)) { return }
    if ((Get-Item -LiteralPath $Path).Length -lt $MaxBytes) { return }
    try {
        $oldest = '{0}.{1}' -f $Path, $Keep
        if (Test-Path -LiteralPath $oldest) { Remove-Item -LiteralPath $oldest -Force -ErrorAction Stop }
        for ($i = $Keep - 1; $i -ge 1; $i--) {
            $src = '{0}.{1}' -f $Path, $i
            if (Test-Path -LiteralPath $src) {
                Move-Item -LiteralPath $src -Destination ('{0}.{1}' -f $Path, ($i + 1)) -Force -ErrorAction Stop
            }
        }
        Move-Item -LiteralPath $Path -Destination ('{0}.1' -f $Path) -Force -ErrorAction Stop
    } catch {
        # 轮转失败不抛错：调用方会继续追加写，下一次再试。
        Write-Host ('[WARN] 日志轮转失败（继续追加）：{0}' -f $_.Exception.Message)
    }
}
