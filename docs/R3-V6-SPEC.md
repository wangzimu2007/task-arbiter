# R3-V6 SPEC（C1 R3-V5 复审 §2 P1/P2；2026-12-18）

> 授权：用户 2026-12-18 20:2x 回复“**开工**”（针对 C1 R3-V5 复审 + `docs/R3-V6-SCOPE.md`）；仅隔离修正/验收；**不部署、不切库/解除冻结、不推广、不 R4**；live 保持 `e1e02cd`；C1 复审 `20261218_Arbiter_R3V5_FixReview_v1.md`（SHA256 `88EBE717…70A8F`，审 `c44681e`）。
> 资源：`canRun=false` 保留段；已向用户说明并由用户在桌面端批准 `task-717a87f1`，acquire 租约 `lease-89da74ba`；结束 release。

## 目标（C26–C31）

| ID | 级别 | 目标 | 设计 | 验收 |
|---|---|---|---|---|
| C26 | P1 | 解冻前核验（C20/C22 共用） | 新增 `store.DB.VerifyRestoredState()`：只读（不取 writeGate/auditGate），`VerifyExpected(SchemaVersion)`（含 integrity/缺表/settings JSON）、真实 `StoredSchemaVersion`、`Load` 业务状态可解码、`VerifyAuditChain`、必要不变量（唯一任务/租约 ID、租约引用任务、资源容量非负）。`handleRestore`：恢复自身失败→核验原状态再解冻；迁移成功或回滚成功后、`EndMaintenanceFreeze` 前核验；**新内容坏→受控回滚到 pre 并核验回滚目标**；回滚失败/回滚目标坏/不确定→留冻并返回 `restore_verification_failed` + `verifyPhase`/`verifyErr`/`rolledBack`/`writesFrozen`/`restartProtected`/`faultRecord`；维护内失败审计 + 故障记录；仅核验成功才解冻 | `TestR3V6_C26_BadJSONNewContentRollsBackVerified`（坏 JSON 新内容→回滚核验→解冻，排队审批/审计各一次）；`_BadAuditChainNewContentRollsBackVerified`（坏审计链→同上）；`_BadRollbackTargetStaysFrozen`（坏回滚目标→留冻，排队写全拒、无事件落入、health 503）；正常对照复用 `TestR3V5_C20_RollbackSuccessQueuedWritesApplyOnce` |
| C27 | P1 | recover 工作目录/文件身份隔离 | 重写 `backup.RecoverIsolated`：`-work-dir` **独占新建**（`os.Mkdir`；已存在/位于源目录/源在其中→拒）；`input/`（源副本）、`engine/`（Manager DataDir：backups + key）、候选（默认 `workdir/candidate.db`）分区；`-out` 必须在 workdir 内且不在 input/engine；`-key-file` 只读复制到 engine；源/输入副本/engine 暂存/候选/O_EXCL 新建（不覆写）；拒绝同名异源截断、重复运行、out 与暂存重合、越界、路径别名；原件/key 前后 SHA256 核对；失败保留 workdir | `TestR3V6_C27_RecoverWorkDirIdentityAndIntegrity`：合法、重复 WorkDir、Out 越界、Out 在 engine/backups 或 input、WorkDir 在源目录、同名异源（两份原件均不变、不截断）、标题不符、坏源、自定义 Out |
| C27 | P2 | recover 完整性/关键内容 | 候选交付前 `VerifyExpected`（含 `PRAGMA integrity_check`）、真实 schema、Load、审计链、`-expect-task` + `-expect-title`、状态/审计写探针、关闭重开再核（探针事件持久）、原件/密钥摘要 | 同上 + C21 两子测；`RecoverResult` 输出 `integrityOk/auditOk/titleChecks/stateWriteOk/auditProbeOk/reopenOk` |
| C28 | P2 | C22 `mode=memory` 按明确打开写法判定 | `isMemoryPath`：仅 `:memory:`、`file::memory:`、`file:` URI query 显式 `mode=memory` 视为内存；普通磁盘路径（哪怕目录名含 `mode=memory`）按持久库 | `TestR3V6_C28_ModeMemoryDetection`：`<tmp>/mode=memory/arbiter.db` 冻结写哨兵、Open 拒绝；真 `:memory:` 不落哨兵、无重启保护但内存冻结 |
| C29 | P2 | C23 提示收窄 + 其他直连写入口 | health 冻结说明改为“已接入写入口返回 503，未逐一覆盖以实际响应为准”；`calendar/schoolcal.go` PUT、`status_override.go` create/delete 的 `ErrWritesFrozen` → 503 `write_frozen` + `writesFrozen/restartProtected` | `TestR3V6_C29_DirectWriterFreezeMapping`（status-overrides create/delete、calendar PUT 均 503；health 不承诺全部 503） |
| C30 | P2 | C24 UI 恢复提示去过度承诺 | 桌面 dist 中英 `backup.restoreConfirmBody` 改为“可能自动回滚；迁移/回滚/核验失败可能停写并保留冻结，需核验/不会自动解除；pre-restore 可能加密”；真实桌面点击仍未验 | 静态文案检查；不声称真机点击 |
| C31 | P2/演练 | 独立 Windows 环境恢复演练 | 未做（同机临时目录+离线 CLI 核心测试替代）；文档如实列为开放；不称“普通用户可独立停机恢复” | 边界如实记录；后续独立隔离机补测 |

## 非目标/边界

- 不部署/不切库/不解除原冻结/不推广/R4；不改生产；不注入生产故障；不重新打包（C18）；C17/C12/C13/C16 旧消费端/A5/B7/C1 异机/B6/NSIS 实机仍待。
- C26 仅单进程/单写者、现有调用路径；不推及任意交错/跨进程/所有读/审计完全原子；回滚目标核验为只读校验；坏 JSON/坏链/坏回滚为测试构造。
- C27 同机临时目录；口令加密源未自动化；不宣称独立 VM；切换/解除另批。
- 资源：`task-717a87f1` 经用户桌面批准后 acquire；结束 release；不再无租约执行。

## 验收命令

- `go test -mod=readonly -count=1 -run 'TestR3V6_' ./internal/api`（6 项）
- `go test -mod=readonly -count=1 -run 'TestR3V5_' ./internal/api`（回归 9 项）
- 全量 `go test -mod=readonly -p 1 -count=1 ./cmd/... ./internal/...`；`go vet ./cmd/arbiter ./cmd/desktop ./cmd/arbiter-mcp ./internal/...`；CI；fresh verifier 独立复核。
