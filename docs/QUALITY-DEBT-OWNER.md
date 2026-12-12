# Quality Debt Owner Map（2026-12-13）

> 权威进度：`.autonomy/STATE.json` 与 `.autonomy/DIGEST.md`。本文是**债务结构快照**，不是实时计数。
> 当前全量 lint：**295**（删除死代码后；删除前 296）。

## 1. 总量结构

| 范围 | 数量 | 说明 |
|---|---:|---|
| 生产（非 `_test.go`） | 16 | 全部为已确认保留项，无未 triage 的 P0/P1 |
| 测试（`_test.go`） | 279 | 已归档为 accepted-risk，不再逐条 triage |
| **合计** | **295** | gosec 253 / staticcheck 26 / nilerr 10 / errcheck 5 / unused 1 |

生产侧 `gosec`、G103/G304/G115/G104 已全部收口到 **0**；本轮之前累计从 483 降到 296，删除生产死函数后再减 1。

## 2. 生产剩余 16 条（确认保留）

### nilerr 10（故意降级/兜底，均已注释）

| 位置 | 保留理由 |
|---|---|
| `cmd/arbiter-mcp/client.go:295` | 解析失败不把整份 state 外泄，返回固定错误 JSON、nil error |
| `cmd/arbiter-mcp/client.go:327/337/343` | `stateSettings` 解析/序列化失败回传原文，不假装成功 |
| `cmd/desktop/notify.go:178/194` | toast 为 best-effort，失败只写 desktop.log 返回 nil |
| `cmd/desktop/ui_prefs.go:547` | IPC 约定：错误放 payload 的 `Error` 字段，Go error 恒 nil |
| `internal/devices/win_misc_windows.go:161` | CPU 采样二次读取失败：返回已采到的部分结果，不整体报错 |
| `internal/notify/huaweipush.go:318` | 2xx 但非 JSON：无业务码可判，按成功避免误报 |
| `internal/timetable/xlsxguard.go:61` | 非 zip：交给 excelize 走“文件损坏/改名 CSV”原错误路径 |

### staticcheck 6（ST1005，产品专名，保留）

`internal/notify/providers_extra.go` 的错误文案首词为 Server酱 / Gotify / Bark / Telegram；
这是用户可见的配置校验文案，小写化反而错。**不改、不 nolint**（ST1005 是风格提示，不是正确性缺陷）。

### unused 0

生产死函数 `internal/notify/sealed.go` 的 `channelHasPlaintextSecrets` 已删除；
与 `countPlaintextSecretFields` 功能重叠且全仓无调用。

## 3. 测试债 279 条（accepted-risk，归档）

| 规则 | 数量 | 结论 |
|---|---:|---|
| G304 | 74 | `t.TempDir()` 夹具读写路径，非生产输入 |
| G306 | 53 | 测试临时文件权限，非权限断言缺陷 |
| G104 | 48 | `t.Cleanup` 里 `db.Close()/raw.Close()` 清理型，不影响断言 |
| G101 | 23 | 脱敏测试假值 / 跨机恢复口令常量，用于验证“密钥不落盘” |
| G301 | 21 | 测试目录权限 |
| G103 | 11 | Windows unsafe 参数夹具 |
| G703 | 7 | 测试临时路径 |
| G204 | 6 | 测试 helper 固定二进制 |
| G115 | 6 | Windows 测试夹具整数转换 |
| G112 | 2 | 测试回环 server 超时 |
| G107 | 1 | 测试 URL 变量 |
| G123 | 1 | pin 客户端每请求新建 Transport，无 session 复用 |
| SA1019 | 10 | 故意覆盖 `InsertEvent` 兼容旧调用方；`runtime.GOROOT` 仅定位工具链 |
| QF1001/QF1008/QF1012 | 9 | 纯风格 |
| SA4000 | 1 | `NewRequestID()==NewRequestID()` 两次独立随机，staticcheck 误报 |
| errcheck | 5 | 测试清理 `Release/Rollback` 未检查 |
| unused | 1 | `state_snapshot_t80_test.go` 的 `once sync.Once` 死字段 |

**结论**：测试 279 条未发现真实测试缺陷；不批量 nolint、不排除 `*_test.go`、不调 baseline 降数字。

## 4. 规则

- P2/P3 只能下降或持平；新代码由 only-new 门禁阻挡；
- 不为清零批量 nolint；生产项必须逐条读上下文并写行内理由；
- 测试债只在实际触碰该测试且发现真实缺陷时顺手修，不做纯数字清理；
- 生产新增 gosec/staticcheck 必须在本批解决或带理由进入本表。

## 5. 证据与入口

- 实时状态：`.autonomy/STATE.json`、`.autonomy/DIGEST.md`
- 全量台账：`docs/LINT-TRIAGE-FULL-20261212.md`
- 指标：`docs/QUALITY-METRICS-20261212.md`
- 门禁：`docs/GO-LINT.md`
- 最近收口提交：`6053f4a`（生产 gosec A3）、`3d5015d`（checkpoint）
