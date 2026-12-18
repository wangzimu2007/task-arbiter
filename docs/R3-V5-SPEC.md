# R3-V5 实施 SPEC（C1 R3-V4 复审 §2–4；2026-12-18）

> 授权：用户 2026-12-18 19:xx 对上轮 R3-V5 计划回复“开工”；范围 `docs/R3-V5-SCOPE.md`（C1 R3-V4 复审：C10 退回定向修正、C11 补交叉场景、C15 接收、C16 限定接收）；仅隔离修正/验收，**不部署、不推广、不 R4**；C1 复审此件不授予实施权限，用户“开工”作为本轮授权。C1 件 `20261218_Arbiter_R3V4_FixReview_v1.md`（SHA256 `B91770D3…BA621E0`，审 `4fcadb6`，基线 `67aa8a1`）。

## 目标（C20–C25）

| ID | 目标 | 设计要点 | 验收 |
|---|---|---|---|
| C20 | 双失败“解锁前冻结” | 维护锁内、替换前 `BeginMaintenanceFreeze` 建立持久冻结；排队写/直接 `AppendEvent` 在 `writeGate`/`auditGate` 阻塞后检查冻结；成功恢复/回滚后锁内 `EndMaintenanceFreeze` 再放行；双失败保持冻结；失败审计用 `AppendEventUnderMaintenance`（不等待 auditGate）+ `<db>.restore-failure.json`；维护者拿锁后复检冻结 | 同步点测试：双失败时排队审批/取租/直接审计/第二次维护/第二次恢复全部被拒且无写入；回滚成功对照各生效一次；链可校验；审计失败仍冻结且有故障记录 |
| C21 | 默认加密 pre-restore 恢复闭环 | 撤回直接替库指引（已 `21d9cdf`）；`docs/R3-V5-RECOVERY.md` 隔离恢复流程（独立新库+复制 pre-restore/密钥+受支持 `RestoreWith`/`POST /api/restore` 核验，不直接替库）；UI/启动错误/文档更正；格式识别（ABK1 vs 明文）；不可还原保持冻结 | `TestR3V5_C21_IsolatedPreRestoreRecovery`：默认加密+显式明文各一份；独立副本恢复后独有记录/schema/审计/写/重启；原件不动；格式识别 |
| C22 | 哨兵持久化失败/重启/解除 | `Open` 在 sql.Open/PRAGMA 前检查哨兵；替换前确认持久标志可建立（失败不替换，内存冻结、`restartProtected=false`、提示“重启保护未确认”）；`ClearWriteFreeze`/`EndMaintenanceFreeze` 先删哨兵、成功后才清内存冻结；删除失败保持冻结；解除仅在成功/回滚核验后；`restartProtected`/`writeFreezePersistError` 暴露 | `MarkerPersistFailureNoReplace`、`UnfreezeFailureKeepsFrozen`、`AuditFailureStillFreezesWithFaultRecord`、`OpenRefusesBeforeTouchingDB` |
| C23 | 直连 Store 写入口冻结映射 | `/api/leases/keep` 对 `ErrWritesFrozen` 返回 503 `write_frozen`（不再通用 500） | `TestR3V5_C23_LeaseKeepFreezeMapping` |
| C24 | C11 旧失效前台任务交叉 | `foreground_grant` 接受普通 pending 与 `approved+ApprovalInvalidatedAt+ApprovedAt=nil` 旧组合（仍要求桌面特别授权）；普通客户端 403；普通批准不授予 Manual/接管 | `TestR3V5_C24_LegacyForegroundGrantWithoutAcquire`（不先 acquire 直接授权 200；普通客户端 403；普通批准后 409） |
| C25 | C16 文档/调用者 | `docs/API-v1.md` 注明 `byTitle` 等仅受信桌面；外部白名单；旧客户端/旧 MCP 实际/通知诊断仍另审 | 文档审查；R3-V5 交付注明 |

## 非目标/边界

- 不部署/不推广/不 R4；不改生产数据/ACL/安全边界；不重新打包（C18）；C17/C18/C12/C13/A5/B7/C1 异机/B6/NSIS 实机仍待。
- C10 边界仍为单进程/单写者；不证明跨进程/全读/审计与事件表完全原子性；不注入生产故障；C21 为同机临时目录隔离副本测试，非独立 Windows VM/第二台机器；机器密钥/口令跨机条件见恢复文档。
- 任一错误写入、解除失败仍可写、无法确认副本/恢复结果 → 停止并保全现场。

## 验收命令

- `go test -mod=readonly -count=1 -run TestR3V5_ ./internal/api`（9 项）
- 全量 `go test -mod=readonly -p 1 -count=1 ./cmd/... ./internal/...`；`go vet ./cmd/arbiter ./cmd/desktop ./cmd/arbiter-mcp ./internal/...`；CI 全绿。
- 独立 verifier：fresh 上下文只读复核 diff + 独立跑全量/vet（合并门禁）。
