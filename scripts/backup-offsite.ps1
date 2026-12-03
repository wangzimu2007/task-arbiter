<#
  backup-offsite.ps1 —— 3-2-1 备份的「第二副本」落盘工具（T72）

  用途：
    把本地 backups 目录里最新（或指定）的一份快照复制到第二个位置，复制后校验
    SHA256、按份数滚动清理目标目录里的旧副本。目标位置可以是网盘同步目录、移动
    硬盘、另一台机器的共享目录（UNC）—— 路径一律由参数/环境变量推导，脚本不写
    死任何本机路径。

  为什么需要：
    本地 <数据目录>\backups 只是「同一块盘上的一份拷贝」：盘坏、误删、勒索软件
    加密都会一并毁掉。3-2-1 要求至少两份介质 + 一份异地/离线，本脚本负责「第二份
    介质」这一跳。

  谁调：
    人手动跑（换网盘/移动硬盘时）；也可挂谷时计划任务每天跑一次。恢复演练见
    scripts\test-restore-drill.ps1；策略与记录见 docs\BACKUP.md。

  参数：
    -Destination <目录>  必填。第二副本目录（网盘同步目录 / 移动硬盘 / UNC 均可）。
    -Source <目录>       本地 backups 目录。默认 ARBITER_DATA_DIR\backups，
                         再默认 <仓库根>\data\backups。
    -File <文件名>       只复制指定备份（默认：源目录里最新的 arbiter-*.db）。
    -Keep <N>            目标目录保留最近 N 份（默认 30；0 = 不清理）。
    -DryRun              只打印计划，不复制、不删除。

  退出码：
    0 = 成功（复制完成且目标文件 SHA256 与源一致）
    1 = 失败（源目录/文件不存在、目标不可写、复制失败、哈希不一致、清理失败）

  已知坑：
    - 目标目录不能等于源目录（同一份文件不算第二副本），脚本会直接拒绝；
    - 只复制 arbiter-*.db（自动/手动快照）；pre-restore-*.db 不在异地保留范围；
    - 先写 *.partial，校验通过后才改名；断电/中断不会留下「看起来是备份、实际
      半截」的文件；
    - 网盘目录可能延迟同步：脚本校验的是本地落盘哈希，云端同步状态需网盘客户端
      自己保证（本脚本不猜网盘 API）。
#>
[CmdletBinding()]
param(
    [Parameter(Mandatory = $true)][string]$Destination,
    [string]$Source,
    [string]$File,
    [int]$Keep = 30,
    [switch]$DryRun
)

$ErrorActionPreference = 'Stop'

function Write-Step([string]$msg) { Write-Host ('[offsite] ' + $msg) }
function Fail([string]$msg) {
    Write-Host ('[FAIL] ' + $msg) -ForegroundColor Red
    exit 1
}

# 备份文件名规则（与 internal/backup 的 autoNameRe 一致）：只认本功能生成的快照，
# 目标目录里用户自己的文件绝不删。
$nameRe = '^arbiter-\d{8}-\d{6}(?:-\d+)?\.db$'

# ---------- 源目录 ----------
$repoRoot = Split-Path -Parent $PSScriptRoot
if (-not $Source -or $Source.Trim() -eq '') {
    if ($env:ARBITER_DATA_DIR -and $env:ARBITER_DATA_DIR.Trim() -ne '') {
        $Source = Join-Path $env:ARBITER_DATA_DIR 'backups'
    }
    else {
        $Source = Join-Path $repoRoot 'data\backups'
    }
}
$Source = [IO.Path]::GetFullPath($Source)
if (-not (Test-Path -LiteralPath $Source -PathType Container)) {
    Fail ("源备份目录不存在：{0}（用 -Source 指定本地 backups 目录）" -f $Source)
}

# ---------- 目标目录 ----------
$Destination = [IO.Path]::GetFullPath($Destination)
if ($Destination.TrimEnd('\', '/') -eq $Source.TrimEnd('\', '/')) {
    Fail '目标目录不能等于源目录：第二副本必须落在另一块介质/另一个位置'
}
if (-not (Test-Path -LiteralPath $Destination)) {
    if ($DryRun) {
        Write-Step ("DryRun：将创建目标目录 {0}" -f $Destination)
    }
    else {
        try {
            New-Item -ItemType Directory -Force -Path $Destination | Out-Null
        }
        catch {
            Fail ("创建目标目录失败：{0}：{1}" -f $Destination, $_.Exception.Message)
        }
    }
}
elseif (-not (Test-Path -LiteralPath $Destination -PathType Container)) {
    Fail ("目标路径存在但不是目录：{0}" -f $Destination)
}

# ---------- 选文件 ----------
$picked = $null
if ($File -and $File.Trim() -ne '') {
    $leaf = Split-Path -Leaf $File
    if ($leaf -ne $File) {
        Fail ("-File 只接受文件名（不能带目录）：{0}" -f $File)
    }
    if ($leaf -notmatch $nameRe) {
        Fail ("-File 不是本功能生成的备份名（{0}）：{1}" -f $nameRe, $leaf)
    }
    $candidate = Join-Path $Source $leaf
    if (-not (Test-Path -LiteralPath $candidate -PathType Leaf)) {
        Fail ("指定的备份不存在：{0}" -f $candidate)
    }
    $picked = Get-Item -LiteralPath $candidate
}
else {
    $picked = Get-ChildItem -LiteralPath $Source -File -ErrorAction Stop |
        Where-Object { $_.Name -match $nameRe } |
        Sort-Object -Property Name -Descending |
        Select-Object -First 1
    if (-not $picked) {
        Fail ("源目录没有可复制的快照（{0}）：{1}" -f $nameRe, $Source)
    }
}

$srcSize = $picked.Length
$srcHash = (Get-FileHash -LiteralPath $picked.FullName -Algorithm SHA256).Hash
$target = Join-Path $Destination $picked.Name

Write-Step ("源：{0}（{1} 字节，sha256={2}）" -f $picked.FullName, $srcSize, $srcHash)
Write-Step ("目标：{0}" -f $target)

if ($DryRun) {
    Write-Step 'DryRun：不复制、不删除。正式执行时步骤：复制到 *.partial → 校验 SHA256 → 改名 → 按 -Keep 清理旧副本'
    $existing = @(Get-ChildItem -LiteralPath $Destination -File -ErrorAction SilentlyContinue |
        Where-Object { $_.Name -match $nameRe } | Sort-Object -Property Name -Descending)
    Write-Step ("目标目录现有 {0} 份快照；保留 {1} 份后预计清理 {2} 份" -f `
            $existing.Count, $Keep, [Math]::Max(0, $existing.Count - [Math]::Max($Keep, 1)))
    exit 0
}

# ---------- 复制 + 校验 ----------
$partial = $target + '.partial'
try {
    Copy-Item -LiteralPath $picked.FullName -Destination $partial -Force -ErrorAction Stop
    $dstHash = (Get-FileHash -LiteralPath $partial -Algorithm SHA256).Hash
    if ($dstHash -ne $srcHash) {
        Remove-Item -LiteralPath $partial -Force -ErrorAction SilentlyContinue
        Fail ("SHA256 校验失败：源 {0} / 目标 {1}（未落地为正式备份）" -f $srcHash, $dstHash)
    }

    if (Test-Path -LiteralPath $target) {
        $existingHash = (Get-FileHash -LiteralPath $target -Algorithm SHA256).Hash
        if ($existingHash -eq $srcHash) {
            Remove-Item -LiteralPath $partial -Force -ErrorAction SilentlyContinue
            Write-Step '目标已有同内容副本：跳过覆盖（仍然校验通过）'
        }
        else {
            Move-Item -LiteralPath $partial -Destination $target -Force -ErrorAction Stop
            Write-Step '已替换目标里同名但内容不同的旧副本'
        }
    }
    else {
        Move-Item -LiteralPath $partial -Destination $target -Force -ErrorAction Stop
    }
}
catch {
    Remove-Item -LiteralPath $partial -Force -ErrorAction SilentlyContinue
    Fail ("复制失败：{0}" -f $_.Exception.Message)
}

# 落盘后再独立验一次正式文件（不是 .partial 的哈希），防 rename 后损坏。
$finalHash = (Get-FileHash -LiteralPath $target -Algorithm SHA256).Hash
if ($finalHash -ne $srcHash) {
    Fail ("最终文件 SHA256 不一致：{0} != {1}" -f $finalHash, $srcHash)
}

# ---------- 滚动保留 ----------
$removed = 0
if ($Keep -gt 0) {
    try {
        $old = @(Get-ChildItem -LiteralPath $Destination -File -ErrorAction Stop |
            Where-Object { $_.Name -match $nameRe } |
            Sort-Object -Property Name -Descending |
            Select-Object -Skip $Keep)
        foreach ($item in $old) {
            Remove-Item -LiteralPath $item.FullName -Force -ErrorAction Stop
            $removed++
            Write-Step ("清理旧副本：{0}" -f $item.Name)
        }
    }
    catch {
        Fail ("清理旧副本失败（新副本已校验通过）：{0}" -f $_.Exception.Message)
    }
}

$kept = @(Get-ChildItem -LiteralPath $Destination -File -ErrorAction SilentlyContinue |
    Where-Object { $_.Name -match $nameRe }).Count
Write-Host ('[OK] 第二副本已就绪：{0}' -f $target) -ForegroundColor Green
Write-Host ('[OK] 大小 {0} 字节，SHA256 {1}，目标目录保留 {2} 份（本次清理 {3} 份）' -f `
        $srcSize, $finalHash, $kept, $removed) -ForegroundColor Green
exit 0
