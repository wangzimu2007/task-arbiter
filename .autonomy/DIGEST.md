# Autonomy Digest
- 本批债务 420→413（累计 483→413）；gosec 375→368；only-new 0（对 HEAD 与 origin/main）
- T13：cmd/desktop G304 路径候选逐条审计 7 处，全部行内具体理由 nolint、不改逻辑：capability.go:69/163（desktopCapabilityPaths 固定候选，PROGRAMDATA/LOCALAPPDATA + 常量）、discover.go:122（discoverAddrDirs：exe 同目录/cwd + 常量 data/addr.txt）、main.go:597/602（本机服务导出临时文件 + Wails 原生另存为对话框）、ui_prefs.go:362（系统文件对话框用户选择）、:484（backgroundImageDir 固定目录 + safeBackgroundBasename 净化纯文件名）
- 剩余非测试生产 G304：cmd/desktop 0、cmd/arbiter 1、apibase 2、api durationstats 1、logrotate 1、metrics 4、supportbundle 2、store 2（合计 13）
- 注：全量口径为 `golangci-lint run --config .golangci.yml ./cmd/... ./internal/...`（`./...` 会因 data 目录 ACL 触发 typechecking error）；以总量为准，忽略 uniq-by-line 抖动（本批 internal/api/shadow.go:75 G304→G302，非新增）
- 测试：cmd/... ./internal/... 38 包全过；最近提交 ac064e9
