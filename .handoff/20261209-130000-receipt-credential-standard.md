````
【回执】凭据标准对齐｜arbiter 域代做
1 改了什么：新增 TestStateRedactsWxPusherChannelConfig（apptoken/uids 不进 /api/state）；secretConfigKeys 增 apptoken/uids；6 文档改 secret.ps1/configured+hint 口径
2 怎么验的：go test ./cmd/... ./internal/... 全绿（已知 flake 复跑）；NOTIFICATIONS/GIT/API/SECURITY-RUNBOOK/DESKTOP/SECURITY 六处已改；credential-handling C6 已写只回末4位
3 备份/回滚：提交 4bb8174；仅文档与脱敏测试，无业务行为改动
4 未做项：credential-handling.md 在 D:\AI\language-rewrite（非本仓库），未纳入 E 提交；未再扫非项目文档
5 风险提示：secret.ps1 首次采集仍需人工从第三方复制到剪贴板，但脚本取走即清空、不输出；正常 UI/API 只回末4位
````
