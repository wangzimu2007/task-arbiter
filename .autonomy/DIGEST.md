# Autonomy Digest
- 本批债务 424→420（累计 483→420）；gosec 379→375；only-new 0
- T13：cmd/arbiter-mcp G304 路径来源逐条审计 4 处（discover.go:150 publishedAddrPaths() 固定候选、:168 addrFileDirs() 固定候选；main.go:73 -token-file 显式参数、:93 PROGRAMDATA+常量 lan-token.txt；行内具体理由，不改逻辑）
- 剩余非测试生产 G304 候选：cmd/desktop 8、cmd/arbiter 1、metrics 4、supportbundle 2、store 2、logrotate 1、api durationstats 1、apibase/desktop_acl_windows.go:201、apibase duration.go:61（抖动行）
- 注：全量口径为 `golangci-lint run --config .golangci.yml ./cmd/... ./internal/...`（`./...` 会因 data 目录 ACL 触发 typechecking error）；以总量为准，忽略 uniq-by-line 抖动
- 最近提交 c12eba8
