<#
  schema-migration-drill.ps1 —— 数据库结构迁移/回滚演练（T69）

  用途：
    在**只临时目录**里对「当前 schemaVersion 的前一个版本」库做完整演练：
      1) 用 arbiter migrate -to <前一个版本> 构造 v(N-1) 旧库样本，verify -expect-schema 校验；
      2) 用 arbiter import 写入数据（实际进到 vN），确认数据可读；
      3) 降级 vN → v(N-1)（走 Down 步骤，带变更前备份），按 v(N-1) verify，数据仍在；
      4) 重新升级 v(N-1) → vN（带备份），verify 通过，数据仍在；
      5) 再迁移一次确认幂等（noop）。
    全程不碰生产库/生产数据；产物都在 -WorkDir（默认 %TEMP%\arbiter-mig-drill-<随机>）。

  用法：
      .\scripts\schema-migration-drill.ps1                 # 默认临时目录，跑完删除
      .\scripts\schema-migration-drill.ps1 -Keep           # 保留演练目录
      .\scripts\schema-migration-drill.ps1 -SkipBuild      # 用仓库 bin\arbiter.exe（须已构建）

  参数：
      -WorkDir <path>  演练目录（默认系统临时目录下随机名；禁止放在仓库内）
      -Keep            成功后保留演练目录（失败时一律保留，便于排查）
      -SkipBuild       跳过 go build，直接用 bin\arbiter.exe

  依赖：go 工具链（构建 arbiter）；release-lib.ps1。
  退出码：0 全部通过；1 演练失败；2 环境/参数错误。
  已知坑：
      - 迁移命令的 log 输出走 stderr，脚本只解析 stdout 的 JSON（stderr 已静默）；
      - verify 默认期望当前版本，校验旧版本库必须显式 -expect-schema。
#>
[CmdletBinding()]
param(
    [string]$WorkDir = '',
    [switch]$Keep,
    [switch]$SkipBuild
)

$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'release-lib.ps1')
Initialize-Utf8Console

$root = Get-RepoRoot
$script:DrillExe = ''
$script:CreatedWorkDir = $false

function Fail([string]$Message) {
    Write-Host ("FAIL {0}" -f $Message) -ForegroundColor Red
    throw $Message
}

# Invoke-Drill 执行 arbiter 命令，成功返回 stdout 行；失败抛出带输出的错误。
# 走 Invoke-Native：PS5.1 在 Stop 下会把 arbiter 的 stderr 日志（库结构迁移…）当终止错误。
function Invoke-Drill {
    param(
        [Parameter(Mandatory = $true)][string[]]$Arguments,
        [switch]$AllowFail
    )
    $r = Invoke-Native -FilePath $script:DrillExe -Arguments $Arguments
    if ($r.Code -ne 0 -and -not $AllowFail) {
        Fail ("arbiter {0} 失败（exit {1}）：`n{2}" -f ($Arguments -join ' '), $r.Code, $r.Text)
    }
    return [pscustomobject]@{ Code = $r.Code; Text = $r.Text; Lines = $r.Lines }
}

# Invoke-DrillJson 执行带 -json 的命令并解析 stdout（stderr 的日志不混入）。
function Invoke-DrillJson {
    param([Parameter(Mandatory = $true)][string[]]$Arguments)
    $r = Invoke-Drill -Arguments $Arguments
    try {
        return ($r.Text | ConvertFrom-Json)
    } catch {
        Fail ("arbiter {0} 的输出不是合法 JSON：`n{1}" -f ($Arguments -join ' '), $r.Text)
    }
}

function Assert-True([bool]$Condition, [string]$Message) {
    if (-not $Condition) { Fail $Message }
}

try {
    # ---------- 0. 目录与可执行文件 ----------
    if ($WorkDir) {
        $wd = [IO.Path]::GetFullPath($WorkDir)
        $rootNorm = $root.TrimEnd('\')
        if (($wd.TrimEnd('\') -eq $rootNorm) -or $wd.StartsWith($rootNorm + '\', [StringComparison]::OrdinalIgnoreCase)) {
            Fail ("-WorkDir 不允许放在仓库内（演练只允许临时目录）：{0}" -f $wd)
        }
    } else {
        $wd = Join-Path $env:TEMP ('arbiter-mig-drill-' + [guid]::NewGuid().ToString('N').Substring(0, 8))
    }
    if (-not (Test-Path -LiteralPath $wd)) {
        New-Item -ItemType Directory -Force -Path $wd | Out-Null
        $script:CreatedWorkDir = $true
    }
    Write-Host ("演练目录：{0}" -f $wd)

    $script:DrillExe = Join-Path $wd 'arbiter.exe'
    if ($SkipBuild) {
        $script:DrillExe = Join-Path (Join-Path $root 'bin') 'arbiter.exe'
        if (-not (Test-Path -LiteralPath $script:DrillExe)) {
            Fail ("-SkipBuild 需要已构建的 {0}" -f $script:DrillExe)
        }
    } else {
        $go = Get-Command go -ErrorAction SilentlyContinue
        if (-not $go) { Fail '找不到 go 命令（构建 arbiter 需要）' }
        Push-Location $root
        try {
            $r = Invoke-Native -FilePath $go.Source -Arguments @('build', '-o', $script:DrillExe, './cmd/arbiter') -MergeStderr
            $code = $r.Code
            $buildOut = $r.Text
        } finally {
            Pop-Location
        }
        if ($code -ne 0) { Fail ("go build 失败（exit {0}）：`n{1}" -f $code, $buildOut) }
    }
    Write-Host ("使用二进制：{0}" -f $script:DrillExe)

    # 迁移表里当前版本与前一个版本（从程序自身读，不写死数字）。
    Push-Location $root
    try {
        $migrateList = Invoke-DrillJson -Arguments @('migrate', '-list', '-json')
    } finally {
        Pop-Location
    }
    $currentVersion = [int]$migrateList.schemaVersion
    $baselineVersion = [int]$migrateList.baseline
    if ($currentVersion -le $baselineVersion) {
        Fail ("当前版本 v{0} 不大于基线 v{1}，没有可演练的升级" -f $currentVersion, $baselineVersion)
    }
    $prevVersion = $currentVersion - 1
    Write-Host ("演练版本：v{0} → v{1}（基线 v{2}）" -f $prevVersion, $currentVersion, $baselineVersion)

    $pass = New-Object System.Collections.ArrayList

    # ---------- 1. 构造 v(N-1) 旧库样本并校验 ----------
    $v1db = Join-Path $wd 'sample-v1.db'
    $sample = Invoke-DrillJson -Arguments @('migrate', '-db', $v1db, '-to', [string]$prevVersion, '-json')
    Assert-True ([int]$sample.to -eq $prevVersion) ("旧库样本版本应为 v{0}，实际 v{1}" -f $prevVersion, $sample.to)
    $v1verify = Invoke-DrillJson -Arguments @('verify', '-db', $v1db, '-expect-schema', [string]$prevVersion, '-json')
    Assert-True ([bool]$v1verify.ok) ("v{0} 旧库样本 verify 未通过：{1}" -f $prevVersion, ($v1verify.problems -join '；'))
    $null = $pass.Add(("构造 v{0} 旧库样本并通过 verify（-expect-schema {1}）" -f $prevVersion, $prevVersion))
    Write-Host ("PASS 构造 v{0} 旧库样本（{1}）" -f $prevVersion, $v1db) -ForegroundColor Green

    # ---------- 2. 导入一条数据（实际落库为当前版本） ----------
    $statePath = Join-Path $wd 'v1-state.json'
    $stateJson = @'
{
  "schemaVersion": 1,
  "settings": {"termStart": "2026-08-24", "defaultBufferBefore": 10, "defaultBufferAfter": 30},
  "resources": {"cpu": {"capacity": 2, "label": "CPU"}},
  "calendar": [],
  "reserved": [],
  "signinWindows": [],
  "registry": [],
  "protected": [],
  "tasks": [
    {"id": "task-drill", "title": "迁移演练任务", "kind": "file", "priority": "P2",
     "resources": {"cpu": 1}, "durationMin": 5, "status": "approved",
     "createdAt": "2026-12-02T10:00:00"}
  ],
  "leases": [],
  "debts": []
}
'@
    Write-TextFileUtf8 -Path $statePath -Content $stateJson
    $dataDb = Join-Path $wd 'sample-data.db'
    $null = Invoke-Drill -Arguments @('import', '-from', $statePath, '-db', $dataDb)
    $curVerify = Invoke-DrillJson -Arguments @('verify', '-db', $dataDb, '-json')
    Assert-True ([bool]$curVerify.ok) ("导入后 v{0} verify 未通过：{1}" -f $currentVersion, ($curVerify.problems -join '；'))
    Assert-True ([int]$curVerify.counts.tasks -eq 1) '导入后 tasks 应为 1'
    $null = $pass.Add(("导入数据到 v{0} 库并通过 verify（tasks=1）" -f $currentVersion))
    Write-Host ("PASS 导入数据（v{0}，tasks=1）" -f $currentVersion) -ForegroundColor Green

    # ---------- 3. 降级 vN → v(N-1) ----------
    $down = Invoke-DrillJson -Arguments @('migrate', '-db', $dataDb, '-to', [string]$prevVersion, '-json')
    Assert-True ([int]$down.from -eq $currentVersion) ("降级起点应为 v{0}，实际 v{1}" -f $currentVersion, $down.from)
    Assert-True ([int]$down.to -eq $prevVersion) ("降级终点应为 v{0}，实际 v{1}" -f $prevVersion, $down.to)
    Assert-True (@($down.steps).Count -ge 1) '降级应至少执行 1 步'
    Assert-True ([string]$down.steps[0].direction -eq 'down') '降级步骤方向应为 down'
    Assert-True ([string]$down.backup -ne '') '降级必须生成变更前备份'
    Assert-True (Test-Path -LiteralPath ([string]$down.backup)) ("备份文件不存在：{0}" -f $down.backup)
    $downVerify = Invoke-DrillJson -Arguments @('verify', '-db', $dataDb, '-expect-schema', [string]$prevVersion, '-json')
    Assert-True ([bool]$downVerify.ok) ("降级后按 v{0} 校验未通过：{1}" -f $prevVersion, ($downVerify.problems -join '；'))
    Assert-True ([int]$downVerify.counts.tasks -eq 1) '降级后任务数据应保留（tasks=1）'
    $null = $pass.Add(("降级 v{0} → v{1}（备份 {2}），数据保留" -f $currentVersion, $prevVersion, $down.backup))
    Write-Host ("PASS 降级 v{0} → v{1}（备份：{2}）" -f $currentVersion, $prevVersion, $down.backup) -ForegroundColor Green

    # ---------- 4. 重新升级 v(N-1) → vN ----------
    $up = Invoke-DrillJson -Arguments @('migrate', '-db', $dataDb, '-to', [string]$currentVersion, '-json')
    Assert-True ([int]$up.from -eq $prevVersion) ("升级起点应为 v{0}，实际 v{1}" -f $prevVersion, $up.from)
    Assert-True ([int]$up.to -eq $currentVersion) ("升级终点应为 v{0}，实际 v{1}" -f $currentVersion, $up.to)
    Assert-True (@($up.steps).Count -ge 1) '升级应至少执行 1 步'
    Assert-True ([string]$up.steps[0].direction -eq 'up') '升级步骤方向应为 up'
    Assert-True ([string]$up.backup -ne '') '升级有数据的旧库必须生成变更前备份'
    $upVerify = Invoke-DrillJson -Arguments @('verify', '-db', $dataDb, '-json')
    Assert-True ([bool]$upVerify.ok) ("升级后 verify 未通过：{0}" -f ($upVerify.problems -join '；'))
    Assert-True ([int]$upVerify.counts.tasks -eq 1) '升级后任务数据应保留（tasks=1）'
    $null = $pass.Add(("重新升级 v{0} → v{1}（备份 {2}），数据保留" -f $prevVersion, $currentVersion, $up.backup))
    Write-Host ("PASS 重新升级 v{0} → v{1}（备份：{2}）" -f $prevVersion, $currentVersion, $up.backup) -ForegroundColor Green

    # ---------- 5. 幂等：同版本再迁移应为 noop ----------
    $noop = Invoke-DrillJson -Arguments @('migrate', '-db', $dataDb, '-to', [string]$currentVersion, '-json')
    Assert-True ([bool]$noop.noop) '重复迁移应为 noop'
    Assert-True (@($noop.steps).Count -eq 0) 'noop 不应有迁移步骤'
    $null = $pass.Add('重复迁移幂等（noop）')
    Write-Host 'PASS 幂等（重复 migrate = noop）' -ForegroundColor Green

    Write-Host ''
    Write-Host ("演练通过：{0} 项" -f $pass.Count) -ForegroundColor Green
    $exitCode = 0
} catch {
    Write-Host ("演练失败：{0}" -f $_.Exception.Message) -ForegroundColor Red
    if ($wd -and (Test-Path -LiteralPath $wd)) {
        Write-Host ("演练目录已保留便于排查：{0}" -f $wd)
    }
    $exitCode = 1
} finally {
    if ($exitCode -eq 0 -and -not $Keep -and $script:CreatedWorkDir -and (Test-Path -LiteralPath $wd)) {
        Remove-Item -LiteralPath $wd -Recurse -Force -ErrorAction SilentlyContinue
        Write-Host ("已清理演练目录：{0}" -f $wd)
    } elseif ($Keep -and (Test-Path -LiteralPath $wd)) {
        Write-Host ("保留演练目录：{0}" -f $wd)
    }
}

exit $exitCode
