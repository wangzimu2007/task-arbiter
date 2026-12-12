# Autonomy Digest
- 本批债务 405→400（累计 483→400）；gosec 360→355；only-new 0（对 HEAD 与 origin/main）
- T13 G304 主题收口：非测试生产 G304 = 0（全量输出过滤 _test.go 后无 G304；剩余 G304 全在测试文件）。本批 5 处受控路径逐条确认来源后行内 nolint（仅注释、零逻辑改动）：cmd/arbiter/audit_cmd.go:191（audit anchor -out，本机 CLI 必填）、internal/apibase/desktop_acl_windows.go:201（pin.Path，提权部署写入的 pin 文件；该函数本身即校验此路径）、internal/apibase/duration.go:61（Server.DurationLog/ARBITER_LOG_DIR/logs + 常量 durations.csv）、internal/api/durationstats.go:84（调用方只传 Server.DurationLogPath()）、internal/logrotate/logrotate.go:108（New 生产调用方只传 logDir()/desktopLog + 常量 service.log/desktop.log）
- 同主题唯一残留抖动行 internal/api/shadow.go:75：改 `#nosec G703,G304` 后 G304 归零；同行的 G302（0644 权限）保留可见、不计入本批
- 上批已审计 metrics/supportbundle/store 8 处（metrics.go:212/242/330、schema.go:189、bundle.go:143/233、import.go:64、lock.go:198）；累计 G304 受控路径审计 14 行；测试文件内 G304 不属生产路径，仍留债
- 注：全量口径为 `golangci-lint run --config .golangci.yml ./cmd/... ./internal/...`（`./...` 会因 data 目录 ACL 触发 typechecking error）；golangci-lint 二进制本机缺失时用 `GOPROXY=https://goproxy.cn,direct go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0` 重装（v2.16.0）
- 测试：cmd/... ./internal/... 38 包全过；最近提交 465513a
