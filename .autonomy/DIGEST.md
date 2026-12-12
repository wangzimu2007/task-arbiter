# Autonomy Digest
- 本批债务 413→405（累计 483→405）；gosec 368→360；only-new 0（对 HEAD 与 origin/main）
- T13：metrics/supportbundle/store G304 路径候选逐条审计 8 处，全部受控路径行内具体理由 nolint、不改逻辑：metrics/metrics.go:212/242/330（Sampler.Path=metrics.Path(数据目录)，固定 <数据目录>/logs/metrics.csv）、metrics/schema.go:189（包内 helper，同受控路径）、supportbundle/bundle.go:143（本机 CLI -out 或默认时间戳文件名）、:233（dataDir + 常量日志文件名）、store/import.go:64（本机 CLI import -from / serve -import）、store/lock.go:198（LockPath(dbPath) 固定 .lock 后缀）
- 剩余非测试生产 G304（稳定集，合计 5）：cmd/arbiter 1（audit_cmd.go:191）、apibase 2（desktop_acl_windows.go:201、duration.go:61）、api durationstats 1（durationstats.go:84）、logrotate 1（logrotate.go:108）；api/shadow.go:75 在 G302/G304 间 uniq-by-line 抖动（同一行，非新增），以总量为准
- 注：全量口径为 `golangci-lint run --config .golangci.yml ./cmd/... ./internal/...`（`./...` 会因 data 目录 ACL 触发 typechecking error）；golangci-lint 二进制本机缺失时用 `GOPROXY=https://goproxy.cn,direct go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0` 重装（v2.16.0）
- 测试：cmd/... ./internal/... 38 包全过（受影响 metrics/supportbundle/store 另以 -count=1 实跑）；最近提交 ad72d30
