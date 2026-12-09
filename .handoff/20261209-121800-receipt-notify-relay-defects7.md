# 回执｜notify relay 四项修复（arbiter 域代做）

> 2026-12-09 12:18　发往：arbiter 域　执行：合规层/lead（代做）

1. **修法 a：去重先记账**
   - relay 的去重只在 `report.Sent > 0` 后 `MarkSent`；
   - 发送失败不写去重表，同 event 可重试；
   - 额外修复 manager 层：relay 每次请求使用唯一 `DedupeKey`，避免 manager 在发送前把失败重试吞掉；
   - 回归：`TestRelayDedupeWindow`、`TestNotifyRelayFailedSendDoesNotDedupe` 通过。

2. **修法 b：策略跳过语义**
   - 策略跳过（severity_filtered / quiet_hours / notify_disabled）改为 HTTP **200**：
     `{"ok":false,"status":"skipped","reason":"..."}`；
   - 真实投递失败仍为 502；
   - 回归：`TestNotifyRelayPolicySkipIs200Skipped` 通过；live info 探测返回 200 skipped。

3. **ACL 前/后**
   - 前：`SYSTEM(F) / Administrators(F) / BUILTIN\Users(RX)`；
   - 后：`SYSTEM(F) / Administrators(F) / wangzimu(RX)`；
   - 目录及递归子项 `BUILTIN\Users` 命中 **0**；
   - 桌面 cap 当前用户可读；持久化到 `internal/secretfile`，部署重启不会回退。

4. **exe 重建时间戳**
   - `E:\task-arbiter-v2\bin\arbiter.exe`：`2026-12-09 12:16:28`；
   - 部署 service：`3292e0e`，重启后 pid `5192`，health ok。

5. **三条调用方验证**
   - `notify.py --test` → exit 0，`Arbiter relay → 成功 成功`；
   - `run-report.ps1 -DryRun` → exit 0；
   - `notify-run.ps1 -Game 测试 -Task 渠道验证 -Status failed -Severity info` → exit 0，日志 `Arbiter relay → 成功`。

6. **relay 侧方糖是否摘除**
   - **已摘除**：`serverchan-legacy` 渠道已从 `data/notify-channels.json` 删除；
   - service 重启后 `notifyChannels` 只剩 `ch-2b81d369`（WxPusher）；
   - `serverchan` provider 代码保留，供其他域以后自建渠道。

7. **SendKey 吊销结果**
   - **未完成**：需要登录 `https://sct.ftqq.com/` 微信扫码后台操作；
   - 按卡边界未猜密码/未代登录；旧 SendKey 在后台仍可能有效；
   - 待用户扫码登录后重置/删除以 `48U1` 结尾的旧 key；完成前不要把旧 key 当已失效。
