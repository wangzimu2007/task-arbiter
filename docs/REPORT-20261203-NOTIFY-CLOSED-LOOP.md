# 通知闭环 A/B/C + 任务失败反馈（2026-12-03）

## 用户目标确认

- 任务失败时手机收到通知，且知道是哪个任务 → **已支持**：外部渠道发送 `task_failed` /
  `task_reported_failed`，标题/正文带任务 ID，通知记录结构化带 `taskId`；
- 自动化发起方能拿到失败记录 → **已支持**：`GET /api/tasks/{id}/notify-feedback` + MCP
  `arbiter_task_feedback`；
- 外部通知渠道自身故障能被告警 → **已支持**：A，应用内告警（不走坏渠道）。

## 交付

### A. 渠道连续失败告警
- 每渠道连续真实失败 3 次 → 应用内 `notify_channel_failing`；恢复 → `notify_channel_recovered`；
- 30 分钟冷却、skipped 不计数、绝不通过失败渠道外发（防循环）；health 继续展示连续失败。
- 代码：`internal/notify/health.go`、`internal/apibase/notify_channels.go`。

### B. 任务/规则结构化关联 + 失败通知
- `NotifyEvent` 加 `TaskID/RuleID`；任务类事件自动带结构化 ID；规则来源任务从 `origin`
  解析 ruleId；
- 普通任务 `release result=failed`（未配置重试）：**保持 v1 status=done**，新增
  `lastResult`、`reportedFailure`，并发送 `task_reported_failed`（带 taskId/result）→ 手机会收到；
- 重试耗尽仍 `task_failed` + taskId/ruleId；通知记录可按 taskId 查。
- 代码：`internal/apibase/notify_events.go`、`internal/api/tasks/mutate.go`、`internal/core/types.go`。

### C. 发起方反馈接口
- `GET /api/tasks/{id}/notify-feedback?limit=1..100`（仅本机 loopback；只读；GET 在只读档放行）：
  返回任务 status/failureReason/reportedFailure/lastResult/origin/ruleId +
  按 taskId 过滤的通知记录（时间/来源/状态/渠道/标题/错误码，不含正文/密钥）+ summary；
- 未知任务 404、非法 limit 400、POST 405；
- MCP 工具 `arbiter_task_feedback`（工具总数 26）；
- 桌面通知历史新增“任务”输入框，按 taskId 过滤。
- 代码：`internal/api/tasks/feedback.go`、`cmd/arbiter-mcp/tools.go`、前端 index.html。

### D. 验证矩阵
- `docs/NOTIFY-CHANNEL-MATRIX.md`：每渠道手动测试记录表（不自动外发）。

## 验证

- 全量 `go build` / `go vet` / `go test -p1 ./cmd/... ./internal/...`：**通过**；
- JS 22/22、harness 33/33；A-B 对拍 49 步 **0 diff**；BOM/硬编码检查 OK；
- 新增测试：渠道 3 次失败/冷却/恢复；普通 failed release 的 done+reportedFailure+通知；
  最终失败/规则来源 taskId/ruleId；反馈接口 200/404/400/405；MCP 工具清单/路由。

## 部署与发布

- HEAD `2b42025`；服务已部署（health pid **33640**），桌面新版本运行（pid 35896）；
- 生产冒烟：`/api/tasks/task-8bc891fc/notify-feedback` 200（task 事实返回），未知任务 404；
- 发布包：`dist/arbiter-0.0.1-dev-2b42025-win64.zip`，
  SHA256 `2cdba9f86966c9230812face85c6131ea315aceeb5c135d00c353fa7059d99a7` + NSIS + SBOM。

## 24h soak（按时间验证）

- 部署后干净窗口：**2026-12-03 12:18:14 起 24h**；
- 目录：`deploy-artifacts/soak-24h-20261203-121814`；monitor pid 9924、watchdog pid 33120；
- 到点后运行 `scripts/soak-analyze.ps1` 汇总；本轮不把它算作已完成的 24h 证据。

## 已知边界

- A 的告警只进应用内通知中心（可选 toast），**不通过外部渠道发**（渠道本身坏了，外发会循环）；
  手机要收到任务失败，依赖已配置且健康的外部渠道；
- 普通 `release=failed` 的状态仍是 done（v1 契约），失败事实在 `reportedFailure/lastResult` 与通知里；
- 通知正文默认不落明文，只存标题/hash；历史 01:22 事故正文仍无法追回；
- T65 未签名（用户暂无采购计划）；T66 保持 LocalSystem（用户确认单用户）。
