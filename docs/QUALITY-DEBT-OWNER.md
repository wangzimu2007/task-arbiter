# Quality Debt Owner Map（2026-12-12）

剩余全量 lint 578 条。P0/P1 已清零；以下均为 P2/P3。

| 类别 | 数量 | 处置 | Owner |
|---|---:|---|---|
| gosec | 502 | 按模块逐组审计；G304/G301/G306/G204/G705 已定 P2；不逐条修 | 各模块 owner |
| staticcheck | 36 | QF 风格/Deprecated API；新代码不得新增 | 各模块 owner |
| errcheck | 27 | CloseHandle/Rollback/Disconnect 等清理型；关键项已修 | 各模块 owner |
| nilerr | 10 | 已确认是有注释的故意降级/兜底，不修 | — |
| unused | 3 | 剩余为安全/Windows SID 辅助，可能复用，暂不删 | — |

## 规则
- P2/P3 只允许下降或持平；
- 新代码由 only-new 门禁阻挡；
- 不为清零批量 nolint；
- 未修项必须在模块重构/下次迭代时处理。

## 证据
- 全量台账：docs/LINT-TRIAGE-FULL-20261212.md
- 指标：docs/QUALITY-METRICS-20261212.md
- 门禁：docs/GO-LINT.md
> 2026-12-13 起以 .autonomy/STATE.json / DIGEST.md 为权威进度；本文是 2026-12-12 快照。
