# 卡｜arbiter：失败通知缺少按任务聚合

> 派发方：基础设施/合规（A2+A3）　接收方：arbiter 域（E:\task-arbiter-v2）
> 日期：2026-12-10　性质：通知体验，不改任务失败语义

## 现象

2026-12-10 凌晨共 8 条失败通知：

- `Wuwa-Lily-Reforge-Manual` 连续 5 次（不同 taskId，间隔 4–8 分钟）；
- `Weekly-Artifact-Scan` 1 次；
- `Weekly-Scheme-Refresh` 1 次；
- `HSR-Daily-Grind` 1 次。

relay 现有 5 分钟同 event 去重无法覆盖这些间隔，且没有“同任务连续失败只推一次”的聚合。

## 请 arbiter 域处理

1. 评估在 relay/notification 层加按 taskId+时间窗聚合；
2. 同一任务连续失败只推第一条 + 最终摘要，避免 5 次补跑 = 5 条；
3. 保留 `sent/skipped/failed` 语义，不改任务状态与失败判定；
4. 给出测试和回滚方案。

## 边界

只改 `internal/notify*`/relay 通知策略；不改任务、租约、准入和渠道凭据。