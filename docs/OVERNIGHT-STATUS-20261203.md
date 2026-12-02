# 过夜状态 2026-12-03 01:00（收尾）

## 已完成（可提前项全部完成）

T50/T52/T53/T56/T63/T67/T68/T69/T71/T72/T73/T74/T80/T81/T83/T85/T87/T89 均已核对/补齐并标 done。
- T69 发布：zip 1abd954 + sha256 506a8d33 + NSIS + SBOM 51 组件。
- T71 库外锚：`arbiter audit anchor`（生产首个锚 total=21）。
- T73 WebView 硬化：CSP/外链系统浏览器/禁拖放与捏合缩放；harness t73-security；桌面已部署（sha 63bdb38d）并验证页面正常轮询。
- T57 已具备真实任务上报证据。

## 剩余

| 项 | 状态 |
|---|---|
| T54 soak | 最终稳定实例 00:54 起重新跑 7h 监控（之前 22:11–00:50 因多次部署重启不连续） |
| T55 v1 退役 | blocked：两个计划任务仍指向 v1，需用户授权迁移 |
| T65 代码签名 | blocked：证书采购用户决策 |
| T66 专用服务账号 | blocked：需停服务/重装，等用户同意 |

## 发现

- 服务重启时首次 metrics 采样可能被部署 ACL 重写瞬时拒绝（1 分钟后恢复）；建议 Sampler 初始采样加一次短重试。
- 旧 schema 备份恢复后必须重启服务触发迁移（演练脚本已覆盖）。
- 自动备份 24h/加密/保留 7 正常；最新备 12/2 00:48，下一次满 24h 后生成。

## 01:00 追加验证

- **加密备份恢复演练通过**：最新自动备份 `arbiter-20261203-005029.db`（ABK1/DPAPI 机器密钥）
  → 临时实例恢复（自动复制 backup-key.bin）→ 重启迁移 → verify schema=2/tables=13/integrity=ok，
  tasks=92；证明 T50/T71 的「加密备份可恢复」链路真实可用。
- 自动备份已按 24h 策略成功生成新备份（state.backupAuto.lastRunCreated=true）。
- 库外锚已追加第二枚（链增长后 total 变化），锚文件 deploy-artifacts/audit-anchors/audit-anchor.jsonl。
- soak 从最终稳定实例 00:54 起连续采样中，watchdog 已启动。

## 01:10 CI 与 soak 证据

- CI：#84–#90、#92、#93 全部 success（最新 HEAD 1bbb416）；仅 #91（中间提交）在跑，不影响最新 HEAD。
- soak：最终实例 pid 34508，00:54 起连续 5 分钟采样；01:04/01:09 样本 health/ready 全 ok，
  内存 43.3→44.5MB、句柄 530→534、goroutine 13、无重启；watchdog pid 4028 守护中。
