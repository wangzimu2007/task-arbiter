# 通知渠道手动验证矩阵

用途：记录**手动**“测试发送”的结果，作为渠道可用性的真机证据。
安全约束：**不自动向外部渠道发测试消息**；每条都由用户在桌面端“通知渠道 → 测试”显式触发。
定期复测建议：渠道配置变更后、连续失败告警恢复后、每季度一次。

## 记录表

| 渠道类型 | 配置项 | 最近验证时间 | 结果 | 失败原因/备注 |
|---|---|---|---|---|
| serverchan（Server酱/微信） | sendKey | 待手动验证 | ⬜ | |
| pushplus（PushPlus） | token | 待手动验证 | ⬜ | |
| wxpusher（WxPusher） | appToken/topicId | 待手动验证 | ⬜ | |
| wecom（企业微信群机器人） | webhook URL | 待手动验证 | ⬜ | |
| smtp（邮件） | host/port/user/pass/to | 待手动验证 | ⬜ | |
| ntfy | server/topic/token | 待手动验证 | ⬜ | |
| gotify | server/token | 待手动验证 | ⬜ | |
| bark（iOS） | server/key | 待手动验证 | ⬜ | |
| telegram | botToken/chatId | 待手动验证 | ⬜ | |
| webhook（自定义） | URL/headers | 待手动验证 | ⬜ | |

> 实际可选类型以桌面端渠道编辑框为准；没配置的渠道不用填。

## 验证步骤

1. 打开桌面端 → 通知渠道；
2. 对目标渠道点“测试”（会真实发送一条测试消息）；
3. 手机/邮箱确认收到；
4. 把日期、结果（✅/❌）、失败原文填进上表；
5. 若失败：检查 `/api/notify/deliveries` 的 status/errorCode，修好后再测一次。

## 与自动告警的关系

- 连续失败告警（A）依据**真实业务通知投递结果**统计，不依赖本矩阵；
- 同一渠道连续失败 3 次会发应用内 `notify_channel_failing`，恢复后发 `notify_channel_recovered`；
- 本矩阵只用于人工确认“配置本身是否有效”，不替代自动告警。
