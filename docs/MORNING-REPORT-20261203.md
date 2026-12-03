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
# Soak 采样分析

- 样本：73 条（坏行 0）
- 覆盖：2026-12-03T02:15:21.1699790+08:00 → 2026-12-03T08:15:34.5697973+08:00（360.2 分钟）
- 间隔：中位 300s / 最大 300.7s；断档（> 600s）0 次
- health 失败 0 次 / ready 失败 0 次
- 服务 pid：1 个（重启 0 次）
  - pid 38248：73 条，2026-12-03T02:15:21.1699790+08:00 → 2026-12-03T08:15:34.5697973+08:00
- workingSetMB：min 38.5 / avg 56.1 / max 60.1（73 点）
- handles：min 455 / avg 597.9 / max 615（73 点）
- goroutines：min 13 / avg 14 / max 23（73 点）
- tasks：min 93 / avg 96.2 / max 100（73 点）
- dbBytes：min 466944 / avg 468627.3 / max 471040（73 点）

结论：**PASS**
已写入：E:\task-arbiter-v2\docs\SOAK-ANALYSIS-20261203.md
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

---

## 09:00 后的状态修正（以本节为准）

- **T55 v1 退役：已完成**（用户授权“可以更换”）：Arbiter-Health 已切到 v2 watchdog；
  Arbiter-Deferred-Resume 已停用；v1 目录归档到 `D:\AI\task-arbiter-v1-archive-20261203`；
  任务 XML 备份在 `deploy-artifacts\scheduled-task-backup-20261203\`。上面“T55 待授权”的段落已过期。
- **T65 代码签名：用户明确暂无采购计划，先待办**；产物保持未签名，未做自签伪造。
- **UI 顶部泄漏 JS 已修复**：一次 UI 补丁曾破坏 index.html 头部；已补回 head、删除泄漏行、
  桌面端重装（sha `50EA1589E1CD9C77`），发布包重打为 `arbiter-0.0.1-dev-cedbe5b-win64.zip`
  （sha256 `8927cfe7…`），harness 增加“页面顶部不得出现 JS 源码”断言。
- Soak 最终结果：73 个样本、覆盖 02:15–08:15（360 分钟）、无断档/无重启/health 全 ok，**PASS**；
  但这只是 6 小时连续窗口，不是计划里写的 24–72 小时。
- 仍部分实现/未做（不算本轮 P0–P2 的阻塞项，但如实列出）：
  - 渠道健康目前是展示 + dead-letter 标记，**没有自动“连续失败告警”通知**；
  - 通知 `taskId/ruleId` 关联目前只在手动 `/api/notify/send` 路径完整，自动规则事件只标 `source=rule`；
  - ADB 检测已启用但 MuMu 当前未开 ADB，**没有真实设备包名/游戏映射的线上验证**；
  - T54 的 24–72h 长跑、外部通知渠道全量真机验证未完成。
