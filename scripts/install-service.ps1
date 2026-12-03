<#
  install-service.ps1 —— 安装/卸载 arbiter v2 的 Windows 服务（自动处理 UAC）

  为什么单独一个脚本：
    `arbiter service install` 本身要管理员权限；这个脚本负责"提权 → 执行 → 回报结果"，
    把 UAC 交互收敛到一处，避免每处都复制一遍 Start-Process -Verb RunAs。

  用法：
      .\scripts\install-service.ps1                       # 装，默认 -addr auto -db data\arbiter.db
      .\scripts\install-service.ps1 -Addr 127.0.0.1:8787   # 指定端口（切换时用）
      .\scripts\install-service.ps1 -Start                 # 装完立刻启动
      .\scripts\install-service.ps1 -Status                # 查状态（只读，不需要管理员）
      .\scripts\install-service.ps1 -Uninstall             # 卸载

  退出码：0 成功/已查询（含「未安装」这种信息性结果）；1 失败/用户取消 UAC/查询真实出错
  说明：-Status 不走 UAC，用 sc.exe query/qc 只读查询；非管理员也能看到「在不在、跑没跑」，
        详细配置（启动类型/命令行）在权限受限时提示「需管理员查看」。
#>
#Requires -Version 5.1
param(
    [string]$Addr = 'auto',
    [string]$DB = 'data\arbiter.db',
    [switch]$Start,
    [switch]$Status,
    [switch]$Uninstall
)

$ErrorActionPreference = 'Continue'
$root = Split-Path -Parent $PSScriptRoot
$serviceName = 'TaskArbiterV2'

# -Status 是只读查询：不需要 bin\arbiter.exe（安装/卸载才需要），也不需要管理员。
# 用 sc.exe query（SERVICE_QUERY_STATUS）+ sc.exe qc（SERVICE_QUERY_CONFIG）——这两组权限
# Windows 默认授予普通用户；只有 SCM 真打不开/查询出错时才返回非 0。
# 旧实现转发 `arbiter service status`，而它默认要 SERVICE_ALL_ACCESS，非管理员会报
# "Access is denied"（T85 修复：cmd/arbiter/service.go 改成只读权限查询）。
if ($Status) {
    $query = & sc.exe query $serviceName 2>&1
    $code = $LASTEXITCODE
    $query | ForEach-Object { $_ }
    if ($code -ne 0) {
        # 1060 = ERROR_SERVICE_DOES_NOT_EXIST：只是「未安装」信息，不算失败
        # （保持原 -Status 在未安装时 exit 0 的语义）。
        if (($query | Out-String) -match '1060') { Write-Host "服务 $serviceName 未安装"; exit 0 }
        Write-Host "查询失败 exit=$code（可用 sc.exe query $serviceName 复核）" -ForegroundColor Red
        exit 1
    }
    $config = & sc.exe qc $serviceName 2>&1
    if ($LASTEXITCODE -eq 0) { $config | ForEach-Object { $_ } }
    else { Write-Host "详细配置需管理员查看（sc.exe qc $serviceName）" -ForegroundColor Yellow }
    exit 0
}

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

if ($Uninstall) {
    Write-Host '卸载服务（会弹 UAC）…'
    $code = Run-Elevated @('service', 'uninstall')
    if ($code -eq 0) { Write-Host '已卸载' -ForegroundColor Green } else { Write-Host "卸载失败 exit=$code" -ForegroundColor Red }
    exit $code
}

$argList = @('service', 'install', '-addr', $Addr, '-db', $DB, '-workdir', $root)
if ($Start) { $argList += '-start' }

Write-Host ("安装服务：addr={0} db={1} workdir={2}（会弹 UAC）…" -f $Addr, $DB, $root)
$code = Run-Elevated $argList
if ($code -ne 0) { Write-Host "安装失败 exit=$code" -ForegroundColor Red; exit $code }

Start-Sleep -Seconds 2
& $exe service status
exit 0
