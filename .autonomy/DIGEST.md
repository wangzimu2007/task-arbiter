# Autonomy Digest
- 本批债务 350→324（累计 483→324）；gosec 307→281；其余四类不变（nilerr 10 / errcheck 5 / staticcheck 26 / unused 2）；only-new 0（对 HEAD 与 origin/main）
- 第十批 生产 G115 整数转换：5 文件 26 处逐条读上下文，零逻辑改动、无 nolint；真实截断风险补范围守卫（procctl Terminate/processStartedAt/ProcessImagePath 的 pid、adapters PIDAlive 与 fillProcDetails、win_sys 注册表媒体成本 uint64→uint32）；32 位 API 返回值显式取低 32 位（GetDriveTypeW/GetAdaptersAddresses/会话 ID/GetTickCount64 回绕/NTSTATUS；win_com 新增 hresultCode 取 HRESULT 低 32 位）；procctl 定长尺寸改常量 MAX_PATH/32767；LUID HighPart int32 按位模式。剩余非测试 G115 7 条：topology 2 / backup-crypto 2 / win_misc 1 / secretfile 1 / lockproc 1（下一批）
- 第九批 G103 Windows unsafe 审计：5 文件 48 处逐条读上下文（Windows API 固定签名 / 栈上出参 / 内核固定布局且长度已校验 / 已保活指针）后加行内具体理由 nolint、零逻辑改动；生产 G103 48→0，剩余 11 条全在 *_test.go（win_misc_windows_test 7、desktop_identity_security_windows_test 2、token_acl_windows_test 1、keyfile_windows_test 1）。数量：devices/win_sys 22、devices/win_misc 9、devices/win_com 5、procctl 9、secretfile 3
- staticcheck 剩余 20 条全在 *_test.go；非测试 8 条中 QF1003 x2 已修（internal/apibase/notify_channels.go:642/648 tagged switch，语义等价），ST1005 x6 保留（internal/notify/providers_extra.go 首词为产品专名 Server酱/Gotify/Bark/Telegram 且为用户可见文案）
- G304 主题已收口：非测试生产 G304 = 0，剩余全在测试文件；受控路径审计累计 14 行；internal/api/shadow.go:75 G302 权限债保留可见
- 注意：gosec 对同一行多适用规则（如 os.OpenFile 的 G302/G304）偶发择一报告抖动，按 linter 总数看不变即可，勿当新增
- 注：全量口径为 `golangci-lint run --config .golangci.yml ./cmd/... ./internal/...`（`./...` 会因 data 目录 ACL 触发 typechecking error）；golangci-lint v2.16.0
- 测试：cmd/... ./internal/... 38 包全过；最近提交 6b2bb8c（checkpoint 前）
