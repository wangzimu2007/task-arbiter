<#
  ci-gate.ps1 —— 本地一键质量门（与 GitHub Actions 对齐，失败即非 0 退出）。
  用途：合并/提交前本地复跑 CI 的关键检查，避免“本地绿、CI 红”。
  谁调：开发者 / worker（可选）/ Lead 合并前。
  参数：无（-SkipRace 可跳过 race，-FuzzSeconds 可调 fuzz 时长）。
  依赖：Go 1.27+；race 需要 cgo/gcc（Windows 用 mingw）；gosec/govulncheck 可选（未安装则告警跳过）。
  输出：检查过程打印到控制台；完整日志写 %TEMP%\arbiter-ci-gate-<时间>.log。
  退出码：0 全绿；1 有检查失败；2 前置条件不足（无 Go 等）。
  已知坑：race 检测在 Windows 需要 gcc；未装 mingw 时提示安装命令而不是静默跳过。
#>
param(
  [switch]$SkipRace,
  [int]$FuzzSeconds = 5
)
$ErrorActionPreference = 'Continue'
$root = Split-Path -Parent $PSScriptRoot
$stamp = Get-Date -Format 'yyyyMMdd-HHmmss'
$log = Join-Path $env:TEMP ("arbiter-ci-gate-$stamp.log")
$failures = New-Object System.Collections.Generic.List[string]

function Log([string]$msg) {
  $line = "[{0}] {1}" -f (Get-Date -Format 'HH:mm:ss'), $msg
  Write-Host $line
  Add-Content -Path $log -Value $line -Encoding UTF8
}
function Check([string]$name, [scriptblock]$body) {
  Log "==> $name"
  try {
    & $body
    if ($LASTEXITCODE -ne 0 -and $null -ne $LASTEXITCODE) { throw "exit=$LASTEXITCODE" }
    Log "    OK：$name"
  } catch {
    Log ("    FAIL：{0} -> {1}" -f $name, $_.Exception.Message)
    $failures.Add($name) | Out-Null
  }
}

Push-Location $root
try {
  if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
    Log '找不到 go，退出（exit 2）'; exit 2
  }
  Log ("go: " + (& go version))

  Check 'gofmt' { $bad = & gofmt -l internal cmd; if ($bad) { Write-Host $bad; throw ("gofmt 需要格式化: " + ($bad -join ', ')) } }
  Check 'go build' { & go build -p 2 ./... }
  Check 'go vet' { & go vet ./cmd/... ./internal/... }
  if (-not $SkipRace) {
    $gcc = Get-Command gcc -ErrorAction SilentlyContinue
    if (-not $gcc) {
      Log '    WARN：未找到 gcc，race 检测需要 cgo；可安装 mingw（choco install mingw -y）或加 -SkipRace'
    } else {
      Check 'go test -race' { & go test -race -p 1 -count=1 ./cmd/... ./internal/... }
    }
  } else {
    Check 'go test' { & go test -p 1 -count=1 ./cmd/... ./internal/... }
  }
  Check 'coverage gate (>=50%)' {
    & go test -p 1 -count=1 "-covermode=atomic" "-coverprofile=coverage.out" ./... | Out-Null
    $line = (& go tool cover "-func=coverage.out" | Select-String 'total:').Line
    if (-not $line) { throw 'coverage total 未找到' }
    if ($line -notmatch '([0-9]+(?:\.[0-9]+)?)%') { throw "无法从 total 行解析百分比: $line" }
    $pct = [double]$Matches[1]
    Log ("    coverage = {0}%" -f $pct)
    if ($pct -lt 50) { throw ("覆盖率 {0}% < 50%" -f $pct) }
  }
  Check 'fuzz smoke' {
    & go test -run='^$' -fuzz=FuzzAdmit -fuzztime="${FuzzSeconds}s" ./internal/core/
    if ($LASTEXITCODE -ne 0) { throw 'FuzzAdmit 失败' }
    & go test -run='^$' -fuzz=FuzzParseClock -fuzztime="${FuzzSeconds}s" ./internal/core/
    if ($LASTEXITCODE -ne 0) { throw 'FuzzParseClock 失败' }
    & go test -run='^$' -fuzz=FuzzStateFromLegacy -fuzztime="${FuzzSeconds}s" ./internal/store/
    if ($LASTEXITCODE -ne 0) { throw 'FuzzStateFromLegacy 失败' }
  }
  Check 'gosec' {
    if (-not (Get-Command gosec -ErrorAction SilentlyContinue)) { throw '未安装（go install github.com/securego/gosec/v2/cmd/gosec@latest）' }
    & gosec -quiet -severity high -confidence high ./...
  }
  Check 'govulncheck' {
    if (-not (Get-Command govulncheck -ErrorAction SilentlyContinue)) { throw '未安装（go install golang.org/x/vuln/cmd/govulncheck@latest）' }
    & govulncheck ./...
  }
  Check 'secret scan' {
    $files = & git ls-files
    $patterns = @(
      'ghp_[A-Za-z0-9]{36}',
      'github_pat_[A-Za-z0-9_]{30,}',
      '-----BEGIN [A-Z ]*PRIVATE KEY-----',
      'AKIA[0-9A-Z]{16}',
      'xox[baprs]-[A-Za-z0-9-]{10,}'
    )
    $hits = @()
    foreach ($f in $files) {
      if (-not (Test-Path $f)) { continue }
      if ($f -like '*.png' -or $f -like '*.jpg' -or $f -like '*.zip' -or $f -like '*.exe' -or $f -like '*.db') { continue }
      $text = Get-Content -Path $f -Raw -ErrorAction SilentlyContinue
      if (-not $text) { continue }
      foreach ($p in $patterns) {
        if ($text -match $p) { $hits += ("{0}: {1}" -f $f, $p) }
      }
    }
    if ($hits.Count -gt 0) { $hits | ForEach-Object { Write-Host "    HIT: $_" }; throw ("疑似密钥命中 {0} 处" -f $hits.Count) }
  }
  Check 'check-bom' { & powershell -NoProfile -ExecutionPolicy Bypass -File (Join-Path $PSScriptRoot 'check-bom.ps1') | Out-Null }
  Check 'check-hardcodes' { & powershell -NoProfile -ExecutionPolicy Bypass -File (Join-Path $PSScriptRoot 'check-hardcodes.ps1') | Out-Null }
} finally {
  Pop-Location
}

Log ("日志: " + $log)
if ($failures.Count -gt 0) {
  Log ("结果：FAIL（{0} 项）: {1}" -f $failures.Count, ($failures -join '; '))
  exit 1
}
Log '结果：全部通过'
exit 0
