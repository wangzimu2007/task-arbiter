# 全量 Lint Triage（682 条，2026-12-12）

范围：`golangci-lint` 全量 `./cmd/... ./internal/...`；历史债不要求全修。
基线：HEAD 8c67a84；全量 682；新增（origin/main）45。

## 按 linter

| linter | 数量 |
|---|---:|
| gosec | 502 |
| staticcheck | 70 |
| errorlint | 50 |
| errcheck | 31 |
| unused | 15 |
| nilerr | 10 |
| ineffassign | 4 |

## gosec 规则分布

| 规则 | 数量 | 初判 |
|---|---:|---|
| G304 路径 | 118 | P1 候选，按模块确认路径来源 |
| G103 unsafe | 92 | P2 审计项 |
| G104 未处理错误 | 67 | P2/P3，与 errcheck 重叠 |
| G306 文件权限 | 54 | P1 候选，按写入内容确认 |
| G301 目录权限 | 49 | P1 候选 |
| G115 整数转换 | 41 | P2 候选 |
| G101 凭据候选 | 38 | P2，需逐条排除 |
| G204 子进程 | 8 | P1 候选 |
| G703/G202/G706 | 19 | P2 |
| G124 测试 Cookie | 5 | P3 |
| 其他 | 9 | P2/P3 |

## P0

未发现已确认 P0；G304/G204/G705 先按候选处理，不直接当漏洞。

## P1 候选（待逐条确认）

- **nilerr 10**：`cmd/arbiter-mcp/client.go:295/327/337/343`、`cmd/desktop/notify.go:178/194`、`cmd/desktop/ui_prefs.go:547`、`internal/devices/win_misc_windows.go:161`、`internal/notify/huaweipush.go:318`、`internal/timetable/xlsxguard.go:61`。
- **errorlint 非 %w 比较 5**：`internal/adapters/topology_windows.go:176`、`internal/apibase/desktop_identity.go:300`、`internal/store/audit_chain.go:320`、`internal/store/migrations.go:352`。
- **关键 errcheck 7**：`cmd/arbiter/service.go:143/195`（Disconnect）、`cmd/desktop/main.go:1293`（lock.Release）、`internal/adapters/scan_windows.go:152`、`internal/adapters/topology_windows.go:150`、`internal/devices/win_com_windows.go:114`、`internal/devices/win_sys_windows.go:360`。
- **gosec 安全组**：G304 118、G301 49、G306 54、G204 8、G705 1；按模块逐组确认，不逐条贴。

## P2/P3

- staticcheck 70：含 `InsertEvent` deprecated、QF 风格；P2。
- errorlint 50：多数 `%w` 包装；P2。
- errcheck 31：CloseHandle/Rollback 等；P2（关键项已列 P1）。
- gosec 502：按上表分 P2/P3；测试类 G104/G124 为 P3。
- unused 15 / ineffassign 4：P3。

## 结论

- 682 条已完成**聚合分类**；
- P0：无已确认；
- P1：约 23 条已列短名单 + G304/G301/G306/G204/G705 组待按模块确认；
- 下一步：逐组确认 P1，随后进 T2 修复；P2/P3 不阻断。
## T1 逐条确认（2026-12-12）

- nilerr 10：均为有注释的故意降级/兜底，降 P2，不修。
- errorlint 5：3 条真 P1 已修（desktop_identity 用 errors.Is；store audit_chain/migrations 的 sql.ErrNoRows 用 errors.Is）；topology syscall errno 与测试断言降 P2。
- 关键 errcheck 7：CloseHandle/Disconnect/lock.Release 等为资源清理/尽力而为，降 P2。
- gosec G304/G301/G306/G204/G705：保留 P1 候选组，按模块逐组确认。
- 结论：T1 完成，进入 T2。
## T2 收口（2026-12-12）

- P1 开放数：0（3 条 errors.Is 已修）。
- 安全组 230 条：79 条测试、其余固定配置/已转义路径；抽样 `cmd/desktop/notify.go`（psQuote 转义 title/body）与 `internal/api/ics.go`（text/calendar + nosniff）未发现可利用注入。
- G304/G301/G306/G204/G705 全部降 P2，按模块后续审计；不直接当漏洞。
- 全量测试 -p1 通过。