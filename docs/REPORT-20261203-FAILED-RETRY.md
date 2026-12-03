# 失败任务重试闭环（2026-12-03）

## 交付

### 后端
- `POST /api/tasks/{id}/reset` 现在接受：
  - `status=failed`（原行为）；
  - `status=done && reportedFailure!=""`（普通 `release result=failed` 按 v1 记 done 的任务）。
- 普通 `done`（无报告失败）仍 400；不越权重跑已完成任务。
- 重置清空：`attempts/nextRetryAt/failureReason/needsManual/manualReason/leaseId/reportedFailure/lastResult`；
  保留 `dependsOn/maxAttempts/retryDelaySec`；重新过批准规则；`fromStatus` 动态（failed/done）；
- 自动重试本身沿用 T24：仅当任务 `maxAttempts>1` 时启用；失败按 `retryDelaySec` 重新排队，
  耗尽后进入 failed。

### 桌面 UI
- 任务页新增 **失败任务** 折叠表：筛选 `failed` 或 `done+reportedFailure`；
  显示状态、失败原因、尝试次数；每行 **重试** 按钮（二次确认 → `App.ResetTask` → 刷新）。
- 新建任务表单新增 **失败自动重试次数**（1–5，默认 1）和 **重试间隔（秒）**（30–600，默认 60）；
  仅 attempts>1 时写入请求体，默认请求不变。
- 失败详情摘要展示 attempts/maxAttempts/failureReason/reportedFailure；中英文案齐全。

## 验证

- 全量 `go build`/`vet`/`go test -p1 ./cmd/... ./internal/...`：通过；
- JS 23/23（新增 `retry.test.js`）、harness 33/33、A-B 49 步 0 diff；BOM/硬编码 OK；
- 新增 Go 测试：failed 重置、done+reportedFailure 重置、普通 done 400、字段清理、fromStatus/审计；
- 生产冒烟（只做只读/拒绝路径，**不触发外部通知**）：
  - `POST /api/tasks/__nope__/reset` → 404；
  - 普通 done 任务 reset → 400；
  - `GET /api/tasks/task-8bc891fc/notify-feedback` → 200。

## 部署/发布

- HEAD `0eddb98`；服务 health pid **37932**；桌面 sha **B9A0B40A015BCFDC**；
- 发布包 `dist/arbiter-0.0.1-dev-0eddb98-win64.zip`，
  SHA256 `789d55cfd3ef41854be02ea33c2a1c27a981b65a6025c6d02d0166603ba46e90` + NSIS + SBOM。

## 24h soak

- 部署后干净窗口：**2026-12-03 13:43:20 起 24h**；
- 目录 `deploy-artifacts/soak-24h-20261203-134320`；monitor/watchdog 运行中；
- 到点后运行 `scripts/soak-analyze.ps1` 汇总。

## 已知边界

- 不做“自动修复根因”；只做受控自动重试（显式 maxAttempts）与人工确认重试；
- 普通 done 任务不会被误重跑；`reportedFailure` 被重置清空后再次失败会重新产生；
- 重试不会级联重置依赖任务（与原 T63 一致）。
