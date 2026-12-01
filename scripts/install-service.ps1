<#
  install-service.ps1 —— 安装/卸载 arbiter v2 的 Windows 服务（自动处理 UAC）

  为什么单独一个脚本：
    `arbiter service install` 本身要管理员权限；这个脚本负责"提权 → 执行 → 回报结果"，
    把 UAC 交互收敛到一处，避免每处都复制一遍 Start-Process -Verb RunAs。

  用法：
      .\scripts\install-service.ps1                       # 装，默认 -addr auto -db data\arbiter.db
      .\scripts\install-service.ps1 -Addr 127.0.0.1:8787   # 指定端口（切换时用）
      .\scripts\install-service.ps1 -Start                 # 装完立刻启动
      .\scripts\install-service.ps1 -Status                # 查状态
      .\scripts\install-service.ps1 -Uninstall             # 卸载

  退出码：0 成功；1 失败/用户取消 UAC
#>
param(
    [string]$Addr = 'auto',
    [string]$DB = 'data\arbiter.db',
    [switch]$Start,
    [switch]$Status,
    [switch]$Uninstall
)

$ErrorActionPreference = 'Continue'
$root = Split-Path -Parent $PSScriptRoot
$exe = Join-Path $root 'bin\arbiter.exe'
if (-not (Test-Path $exe)) { Write-Host "找不到 $exe（先 go build）" -ForegroundColor Red; exit 1 }

function Run-Elevated([string[]]$Arguments) {
    try {
        $p = Start-Process -FilePath $exe -ArgumentList $Arguments -Verb RunAs -PassThru -Wait -ErrorAction Stop
        return $p.ExitCode
    } catch {
        Write-Host "提权失败或用户取消：$($_.Exception.Message)" -ForegroundColor Red
        return -1
    }
}

if ($Status) {
    & $exe service status
    exit $LASTEXITCODE
}

if ($Uninstall) {
    Write-Host '卸载服务（会弹 UAC）…'
    $code = Run-Elevated @('service', 'uninstall')
    if ($code -eq 0) { Write-Host '已卸载' -ForegroundColor Green } else { Write-Host "卸载失败 exit=$code" -ForegroundColor Red }
    exit $code
}

$args = @('service', 'install', '-addr', $Addr, '-db', $DB, '-workdir', $root)
if ($Start) { $args += '-start' }

Write-Host ("安装服务：addr={0} db={1} workdir={2}（会弹 UAC）…" -f $Addr, $DB, $root)
$code = Run-Elevated $args
if ($code -ne 0) { Write-Host "安装失败 exit=$code" -ForegroundColor Red; exit $code }

Start-Sleep -Seconds 2
& $exe service status
exit 0
