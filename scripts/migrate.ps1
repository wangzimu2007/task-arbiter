<#
  migrate.ps1 —— v1 的 state.json → v2 SQLite 迁移（带备份/验收/回滚）

  安全设计：
    - 默认只预览，不动任何文件；-Apply 才真正导入
    - 导入前把现有 v2 库备份成 <db>.bak-<时间戳>
    - 导入后跑 arbiter verify，并与 state.json 的条目数逐项对比，不一致就报错
    - -Rollback 用最近的备份还原

  用法：
      .\scripts\migrate.ps1 -From <v1 数据目录>\data\state.json               # 预览
      .\scripts\migrate.ps1 -From ... -Apply                                  # 执行
      .\scripts\migrate.ps1 -Rollback                                         # 回滚

  退出码：0 成功；1 失败（含验收不一致）
#>
param(
    [string]$From = '',   # 空=自动探测 v1 的 state.json
    [string]$DB = 'data\arbiter.db',
    [string]$Arbiter = 'bin\arbiter.exe',
    [switch]$Apply,
    [switch]$Rollback
)

$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'arbiter-paths.ps1')
if (-not $From) { $From = Get-V1StatePath }
$root = Split-Path -Parent $PSScriptRoot
$dbPath = if ([IO.Path]::IsPathRooted($DB)) { $DB } else { Join-Path $root $DB }
$exe = if ([IO.Path]::IsPathRooted($Arbiter)) { $Arbiter } else { Join-Path $root $Arbiter }

function Fail($msg) { Write-Host "FAIL $msg" -ForegroundColor Red; exit 1 }

if (-not (Test-Path $exe)) { Fail "找不到 arbiter：$exe（先 go build -o bin\arbiter.exe ./cmd/arbiter）" }

if ($Rollback) {
    $bak = Get-ChildItem (Split-Path $dbPath) -Filter ((Split-Path $dbPath -Leaf) + '.bak-*') -ErrorAction SilentlyContinue |
           Sort-Object LastWriteTime -Descending | Select-Object -First 1
    if (-not $bak) { Fail "没有可回滚的备份（$dbPath.bak-*）" }
    Copy-Item $bak.FullName $dbPath -Force
    Write-Host ("已回滚：" + $bak.Name + " → " + $dbPath) -ForegroundColor Green
    & $exe verify -db $dbPath
    exit $LASTEXITCODE
}

if (-not (Test-Path $From)) { Fail "找不到 v1 state：$From" }
$src = Get-Content $From -Raw -Encoding UTF8 | ConvertFrom-Json
$want = @{
    blocks   = @($src.calendar).Count + @($src.reserved | Where-Object { $_.enabled }).Count
    tasks    = @($src.tasks).Count
    leases   = @($src.leases).Count
    debts    = @($src.debts).Count
    registry = @($src.registry).Count
    protected= @($src.protected).Count
}

Write-Host '=== v1 源 ===' -ForegroundColor Cyan
$src.PSObject.Properties | ForEach-Object { "  {0,-14} {1}" -f $_.Name, $_.Value.Count } 2>$null
"  calendar={0} reserved={1}(启用 {2}) tasks={3} leases={4} debts={5} registry={6} protected={7}" -f `
    @($src.calendar).Count, @($src.reserved).Count, @($src.reserved | Where-Object { $_.enabled }).Count,
    @($src.tasks).Count, @($src.leases).Count, @($src.debts).Count, @($src.registry).Count, @($src.protected).Count | Write-Host
"  预期时间块 = calendar + 启用的 reserved = {0}" -f $want.blocks | Write-Host

if (Test-Path $dbPath) {
    Write-Host '=== 现有 v2 库 ===' -ForegroundColor Cyan
    & $exe verify -db $dbPath
} else {
    Write-Host "现有 v2 库不存在（将新建）：$dbPath" -ForegroundColor Yellow
}

if (-not $Apply) {
    Write-Host ''
    Write-Host '预览结束，未修改任何文件。确认后加 -Apply 执行。' -ForegroundColor Yellow
    exit 0
}

# 备份
if (Test-Path $dbPath) {
    $stamp = Get-Date -Format 'yyyyMMdd-HHmmss'
    $bakPath = "$dbPath.bak-$stamp"
    Copy-Item $dbPath $bakPath -Force
    # WAL 文件也备份，避免备份与日志不一致
    foreach ($suffix in @('-wal', '-shm')) {
        if (Test-Path "$dbPath$suffix") { Copy-Item "$dbPath$suffix" "$bakPath$suffix" -Force }
    }
    Write-Host ("已备份：" + $bakPath) -ForegroundColor Green
}

# 导入
Write-Host '=== 导入 ===' -ForegroundColor Cyan
& $exe import -from $From -db $dbPath
if ($LASTEXITCODE -ne 0) { Fail '导入失败' }

# 验收
Write-Host '=== 验收 ===' -ForegroundColor Cyan
$out = & $exe verify -db $dbPath
$out | Write-Host
if ($LASTEXITCODE -ne 0) { Fail '验收读取失败' }
$line = $out -join ' '
function Num($key) { if ($line -match "$key=(\d+)") { [int]$Matches[1] } else { -1 } }
$got = @{
    blocks=Num 'blocks'; tasks=Num 'tasks'; leases=Num 'leases'
    debts=Num 'debts'; registry=Num 'registry'; protected=Num 'protected'
}
$bad = @()
foreach ($k in $want.Keys) {
    if ($got[$k] -ne $want[$k]) { $bad += "$k 期望 $($want[$k]) 实际 $($got[$k])" }
}
if ($bad.Count -gt 0) {
    Write-Host ('验收不一致：' + ($bad -join '；')) -ForegroundColor Red
    if (Test-Path $bakPath) {
        Copy-Item $bakPath $dbPath -Force
        Write-Host '已自动回滚到备份' -ForegroundColor Yellow
    }
    exit 1
}
Write-Host '验收通过：各实体数量与 v1 一致' -ForegroundColor Green
exit 0
