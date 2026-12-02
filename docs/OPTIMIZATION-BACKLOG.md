# 优化盘点（2026-12-03 通宵，参考成熟软件）

> 目标：在不破坏现有调度语义的前提下，把「通知可追溯、故障可诊断、租约可自愈」补齐。
> 本轮按 `D:\AI\overnight-dev\plan.json` 执行；未完成项写清原因，不偷偷扩 scope。

## 1. 本轮做（进入 plan）

| 优化 | 参考产品/机制 | 本轮任务 | 验收 |
|---|---|---|---|
| 通知事件去重 + 幂等 | Sentry event fingerprint / Stripe idempotency key | T1 | 同 title+body 60s 只发一次，记录 deduped |
| 通知来源归属 | Kubernetes audit annotations / GitHub Actions actor | T1 | source + callerPid/process 可查 |
| 通知历史与过滤 | Sentry Issues / Grafana Alert history | T2 | UI 可查 sent/skipped/failed/deduped |
| 来源静音 | Alertmanager silences / Grafana mute timings | T2 | notifyMutedSources，manual/test 不受影响 |
| 通知关联 task/rule | Sentry tags / GitHub deployments | T2 | 记录 taskId/ruleId，可查询 |
| 渠道健康 + 重试退避/死信 | Alertmanager retry / Kafka DLQ | T5 | 上限+退避+dead_letter，不无限重试 |
| ADB 模拟器前台增强 | Android `dumpsys window` + Sentry device context | T3 | 多设备/game/Windows 前台交叉 |
| ADB 前台参与准入（可选） | Kubernetes taints/tolerations（显式开关） | T3 | 默认关；满足条件才拒绝 foreground |
| 页面自检 | Sentry breadcrumbs / Grafana frontend metrics | T4 | JS/CSP 错误环形缓冲 + 诊断面板 |
| Support bundle | Grafana support bundle / Elastic diagnostic | T6 | 脱敏 zip，可排障 |
| 过期租约/孤儿任务清理 | K8s lease + Temporal heartbeat | T6 | 自动标记/清理，不误删活跃租约 |

## 2. 明确暂停（需要用户/时间）

| 项 | 原因 |
|---|---|
| T55 v1 退役 | 修改计划任务需用户明确授权 |
| T65 代码签名 | 需采购证书/用户决策 |
| T66 专用服务账号 | 需停机重装 + 用户决策 |
| OpenTelemetry trace / Prometheus 告警规则 | 本轮优先通知/租约；可后续加 |
| SQLite 定期 VACUUM/checkpoint 调度 | 需评估写锁竞争；先保留手工 `arbiter verify` |
| 依赖漏洞扫描（govulncheck/Dependabot） | 需要网络/CI 窗口；CI 已跑 go vet/test，后续单独接 |
| 通知正文完整持久化 | 隐私风险；本轮只存标题+hash/长度，preview 默认关 |

## 3. 架构约束

- 通知日志是新增 JSONL，不改 DB schema；删除文件即回滚历史功能。
- settings 新字段全部可选、零值兼容；改完最多等一个设备快照 TTL 生效。
- ADB 准入默认关闭；只有 `adbForegroundAdmission=true` 且 `adb.ok && windowsForeground` 才参与。
- 部署前自动备份 DB；服务/桌面保留旧版回滚路径。

## 本轮结果（2026-12-03 通宵）

已完成：通知审计/归属/去重、通知历史 UI/来源静音/关联、ADB 多设备/游戏映射/Windows 前台交叉/设置页、
页面自检、渠道健康/重试 dead-letter、support bundle、孤儿任务清理。
验证：Go/JS/harness/A-B/BOM/硬编码全绿；生产部署 service pid 38248，桌面 sha 0809F8A4。
仍暂停：T55/T65/T66（用户决策）；OpenTelemetry/WAL 维护/依赖漏洞扫描/签名等见上表。

复盘要点：
- 最慢的一步是“计划状态与实际执行不同步”（T4/T5 漏 finish 导致 claim 失败）——planctl 每个任务结束立即
  finish，不要等工作全部做完再补。
- 真正拦住问题的门禁：全量 `go test` 发现 desktop 限流用例与 P0 去重语义冲突；harness 发现通知记录表头
  契约变化。说明“旧测试即契约”，行为变更要同步更新测试而不是绕过。
- 下次改 UI 表头/字段时，先跑 harness 对应场景再改，能省一轮。
