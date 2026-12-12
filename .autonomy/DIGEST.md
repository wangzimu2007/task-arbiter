# Autonomy Digest
- 本批债务 400→398（累计 483→398）；staticcheck 28→26；other 四类不变（gosec 355 / nilerr 10 / errcheck 5 / unused 2）；only-new 0（对 HEAD 与 origin/main）
- 第八批 staticcheck 生产项：非测试仅 8 条（QF1003 x2 + ST1005 x6）。修 internal/apibase/notify_channels.go:642/648（同一 d.Status 的 if/else-if 等值链改 tagged switch，语义等价、零行为变化，专属测试 notify_health_test.go 覆盖）；ST1005 x6 保留不改（internal/notify/providers_extra.go 首词为产品专有名词 Server酱/Gotify/Bark/Telegram，小写化反而错，且为用户可见配置校验文案）
- staticcheck 剩余 20 条全在 *_test.go（SA1019 弃用 InsertEvent x9、QF1001 x5、QF1012 x2、QF1008 x1、SA4000 x1）；非测试已无 QF/SA 可安全改写项
- G304 主题已收口（上批）：非测试生产 G304 = 0，剩余全在测试文件；受控路径审计累计 14 行；internal/api/shadow.go:75 G302 权限债保留可见
- 注意：gosec 对同一行多适用规则（如 os.OpenFile 的 G302/G304）偶发择一报告抖动，按 linter 总数看不变即可，勿当新增
- 注：全量口径为 `golangci-lint run --config .golangci.yml ./cmd/... ./internal/...`（`./...` 会因 data 目录 ACL 触发 typechecking error）；golangci-lint v2.16.0
- 测试：cmd/... ./internal/... 38 包全过；最近提交 c4a22b9
