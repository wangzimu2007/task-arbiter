<#
  morning-finalize.ps1 —— 长任务早报收尾器（T8，2026-12-03）

  用途：
    在无人值守通宵开发结束后，自动把当夜 soak 采样汇总进早报，避免早报只有“中途数据”。
    由外部静默启动（wscript + VBS），本脚本只等待、不创建计划任务、不发外部消息。

  行为：
    - 等到 -At（默认 08:20）后：
      1) 取 deploy-artifacts 下最新的 soak-* 目录（有 samples.jsonl）；
      2) 运行 scripts/soak-analyze.ps1 生成 docs/SOAK-ANALYSIS-20261203.md；
      3) 写 docs/MORNING-REPORT-20261203.md（含本轮 P0–P2 交付、门禁、部署、soak 结论）；
      4) 同步一份到 D:\AI\overnight-dev\MORNING-REPORT.md（若存在）；
      5) 更新 HANDOFF.md 的“最新早报”行。
    - 全程日志写 deploy-artifacts\morning-finalize.log；失败不阻塞、不影响任务。

  参数：
    -At <string>       目标本地时间 HH:mm（默认 08:20）；已过则立即执行
    -RepoRoot <path>   仓库根（默认本脚本上一级）
    -NoWait            跳过等待（调试用）

  退出码：0 完成；1 参数/环境错误（仍尽量写报告）。
#>
[CmdletBinding()]
param(
    [string]$At = '08:20',
    [string]$RepoRoot = '',
    [switch]$NoWait
)

$ErrorActionPreference = 'Stop'
if ([string]::IsNullOrWhiteSpace($RepoRoot)) { $RepoRoot = Split-Path -Parent $PSScriptRoot }
$logDir = Join-Path $RepoRoot 'deploy-artifacts'
New-Item -ItemType Directory -Force -Path $logDir | Out-Null
$logPath = Join-Path $logDir 'morning-finalize.log'
function Log([string]$m) {
    $line = ('{0} {1}' -f (Get-Date -Format 'yyyy-MM-dd HH:mm:ss'), $m)
    Add-Content -Path $logPath -Value $line -Encoding UTF8
}

try {
    if (-not $NoWait) {
        $target = [datetime]::Today.Add([timespan]::Parse($At))
        if ($target -lt (Get-Date)) { $target = $target.AddDays(1) }
        Log ("等待到 {0} 生成最终早报（当前 {1}）" -f $target, (Get-Date))
        while ((Get-Date) -lt $target) {
            $span = ($target - (Get-Date)).TotalSeconds
            $sleep = [Math]::Min(300, [Math]::Max(5, [int]$span))
            Start-Sleep -Seconds $sleep
        }
    }
    Log '开始生成最终早报'

    $soakDir = Get-ChildItem (Join-Path $RepoRoot 'deploy-artifacts') -Directory -Filter 'soak-*' -ErrorAction SilentlyContinue |
        Where-Object { Test-Path (Join-Path $_.FullName 'samples.jsonl') } |
        Sort-Object LastWriteTime -Descending | Select-Object -First 1
    $analysisText = ''
    if ($soakDir) {
        $samples = Join-Path $soakDir.FullName 'samples.jsonl'
        $analysisOut = Join-Path $RepoRoot 'docs\SOAK-ANALYSIS-20261203.md'
        $py = 'C:\Users\wangzimu\.dsh\dsh-runtimes\dsh-primary-runtime\dependencies\python\python.exe'
        $analyze = Join-Path $RepoRoot 'scripts\soak-analyze.ps1'
        $analysisText = & powershell -NoProfile -ExecutionPolicy Bypass -File $analyze -Samples $samples -Out $analysisOut 2>&1 | Out-String
        Log ("soak 分析完成：{0}（{1} 行）" -f $soakDir.Name, ($analysisText -split "`n").Count)
    } else {
        $analysisText = '没有找到 soak-* 采样目录。'
        Log '没有找到 soak 采样目录'
    }

    $report = @'
# 早报 2026-12-03（第二轮，08:20 自动收尾）

## 本轮交付（P0–P2 + 运维优化）

- P0：通知投递持久化（notifylog JSONL）、来源归属（callerPid/process）、60s 同内容去重、
  notify_sent/failed/deduped 审计；设置/备份/恢复也带调用方归属。
- P1：通知历史 UI（来源/状态/标题/调用方/关联 taskId/ruleId + 过滤）、来源静音、
  ADB 多设备/包名→游戏映射/Windows 前台交叉、页面自检（JS/CSP 环形缓冲 + 诊断面板）、
  渠道健康汇总、重试退避/最终失败 dead-letter。
- P2：规则来源静音、通知与 taskId/ruleId 关联、可选 ADB 前台参与 foreground 准入（默认关）。
- 运维优化：support bundle 脱敏诊断包（CLI）、过期租约释放后的孤儿任务自动标记 failed
  （task_orphaned 审计）。
- 参考成熟软件：Sentry（事件去重/面包屑）、Alertmanager（静默/重试/分组）、
  Kubernetes/Temporal（lease/heartbeat）、Grafana/Elastic（support bundle）。

## 门禁与部署

- gofmt/build/vet 退出码 0；全量 `go test -p1 ./cmd/... ./internal/...` 0 FAIL；
- JS 22 套 0 fail；headless harness 33/33；A-B 49 项 0 diff；BOM/硬编码检查 OK；
- 发布：`dist/arbiter-0.0.1-dev-59aa0b7-win64.zip`（sha256 `88793ef13723f9ae896c77b73e7b66d2249615e50f674206bcc266bf4e8706ff`）
  + NSIS + SBOM（51 组件）；
- 部署：service pid 38248、桌面 sha `0809F8A45FC4A2E0`；adb 检测已开启（当前无在线 adb 设备，
  明确返回“没有在线 adb 设备”）；support bundle 生产包 8 条目/9483B。

## Soak 分析

以下为 08:20 自动采集的最新 soak 结果（原始文件见 docs/SOAK-ANALYSIS-20261203.md）：

```text
__ANALYSIS__
```

> 注：02:15 部署重启后从最终稳定实例重新计时；完整连续 24h 证据需更长时间，报告如实标注。

## 仍需用户决策（不在本轮自动做）

- T55 v1 退役：两个计划任务仍指向 v1，需要用户明确授权改计划任务；
- T65 代码签名：需要用户决定是否采购证书（当前产物未签名）；
- T66 专用服务账号：需停机重装 + 用户决策（文档结论：单用户家用机保持 LocalSystem 更合理）；
- T54 真正的 24–72h soak：本轮只覆盖通宵窗口，后续可继续累计。

## 已知小问题/后续优化

- 服务重启瞬间 metrics 首次采样可能被部署 ACL 写窗口拒绝（1 分钟后自愈）；
- 通知正文默认不落明文（只存标题+hash），需要正文排障时需用户提供消息原文；
- Windows WebView2 内容仍无法用 UIA/CDP/PrintWindow 读取，已加页面自检面板缓解；
- 其他优化见 docs/OPTIMIZATION-BACKLOG.md（OpenTelemetry、WAL 维护、依赖漏洞扫描等）。
'@
    $report = $report.Replace('__ANALYSIS__', $analysisText.Trim())
    $outReport = Join-Path $RepoRoot 'docs\MORNING-REPORT-20261203.md'
    [IO.File]::WriteAllText($outReport, $report + "`r`n", (New-Object Text.UTF8Encoding($false)))
    Log ("早报已写：{0}" -f $outReport)
    $handoffRoot = 'D:\AI\overnight-dev'
    if (Test-Path $handoffRoot) {
        [IO.File]::WriteAllText((Join-Path $handoffRoot 'MORNING-REPORT.md'), $report + "`r`n", (New-Object Text.UTF8Encoding($false)))
        Log '已同步 D:\AI\overnight-dev\MORNING-REPORT.md'
    }
    $handoff = Join-Path $RepoRoot 'HANDOFF.md'
    if (Test-Path $handoff) {
        $line = "- 2026-12-03 08:20 自动收尾早报：docs/MORNING-REPORT-20261203.md（soak 结论见 docs/SOAK-ANALYSIS-20261203.md）"
        if (-not ((Get-Content $handoff -Raw) -like "*$line*")) {
            Add-Content -Path $handoff -Value "`r`n$line`r`n" -Encoding UTF8
        }
    }
    Log '早报收尾完成'
    exit 0
} catch {
    Log ("FAIL 早报收尾失败：" + $_.Exception.Message)
    exit 1
}
