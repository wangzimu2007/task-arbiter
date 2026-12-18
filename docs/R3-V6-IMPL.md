# R3-V6 实施与隔离验收（C26–C31；2026-12-18）

> 授权：用户回复“**开工**”（C1 R3-V5 复审 `20261218_Arbiter_R3V5_FixReview_v1.md`，SHA256 `88EBE717…70A8F`，审 `c44681e`；范围 `docs/R3-V6-SCOPE.md` / `docs/R3-V6-SPEC.md`）。仅隔离修正/验收；**不部署、不切库/解除冻结、不推广、不 R4**；live `e1e02cd`。
> 资源：`canRun=false`；用户桌面批准 `task-717a87f1` 后 acquire `lease-89da74ba`（结束 release）；不无租约执行。

## 1. 实现

### C26（P1）解冻前核验（C20/C22 共用）

- `store.DB.VerifyRestoredState()`（`internal/store/verify.go`）：只读、**不取 writeGate/auditGate**（避免重入）；`VerifyExpected(SchemaVersion)`（含 `PRAGMA integrity_check`/缺表/settings JSON）、真实 `StoredSchemaVersion`、`Load` 业务状态可解码（坏任务/租约/设置 JSON 失败）、`VerifyAuditChain`、必要不变量（任务/租约 ID 唯一且非空、租约 `taskId` 引用存在、资源容量非负）。
- `handleRestore`（`internal/api/admin/backup.go`）：在维护锁内、迁移成功或回滚成功后、`EndMaintenanceFreeze` 之前调用核验：
  - 恢复自身失败：先核验原状态；失败→留冻并 `restore_verification_failed`（阶段 `restore_failed_state`）；通过→解冻；
  - 迁移成功但新内容核验失败：**受控回滚到 `pre`**，再核回滚目标；回滚目标通过→解冻但返回 500 `restore_verification_failed`（`verifyPhase:"new_content"`、`rolledBack:true`、`writesFrozen:false`）；回滚失败/回滚目标坏→留冻（`rolledBack` 按实、`writesFrozen:true`、`verifyPhase:"rollback_target"` 或 `new_content_rollback_failed`）；
  - 迁移失败后已回滚：核验回滚目标；坏→留冻（`verifyPhase:"rollback_target"`）；通过→解冻，原 `restore_migration_failed` 响应；
  - 失败审计 `backup_restore_verification_failed`（维护内 `AppendEventUnderMaintenance`）+ 独立故障记录 `restore_verification_failed`（`faultRecord`）；响应带 `verifyPhase` + `detail`（错误文本）/`rolledBack/writesFrozen/restartProtected/faultRecord/writeFreezePersistError`（无单独 `verifyError` 字段）；`health` 503 显示冻结；`writeFreezeReason` 在回滚目标失败时写“回滚目标核验失败（保持冻结）”。
- 证据：`TestR3V6_C26_BadJSONNewContentRollsBackVerified`、`TestR3V6_C26_BadAuditChainNewContentRollsBackVerified`（新内容坏 JSON/坏审计链→回滚核验→解冻，排队 approve/AppendEvent 各生效一次，失败审计存在，链 OK）；`TestR3V6_C26_BadRollbackTargetStaysFrozen`（新内容+pre 均坏→留冻，排队 approve 503 write_frozen、AppendEvent ErrWritesFrozen、无事件落入、health 503）；正常对照复用 `TestR3V5_C20_RollbackSuccessQueuedWritesApplyOnce`（验证通过→各一次）及 C22 解冻测试。

### C27（P1/P2）`arbiter recover` 独占工作目录/身份隔离/完整性

- `internal/backup/recover.go` 重写；`cmd/arbiter/recover_cmd.go` 参数改为 `-from/-work-dir/-out/-key-file/-passphrase/-expect-task/-expect-title`。
- 工作目录：`-work-dir` **独占新建**（`os.Mkdir`；已存在/位于恢复源目录/恢复源位于其中→拒）；`input/`（源副本）、`engine/`（Manager DataDir：`backups/`、`backup-key.bin`）、候选（默认 `<work>/candidate.db`）分区；`-out` 必须在 workdir 内、不在 input/engine、不得等于/位于恢复源目录、不得已存在；`-key-file` 只读复制到 engine（不得位于 workdir）；源/输入副本/engine 暂存/候选均 O_EXCL 新建，不覆写；拒绝同名异源截断、重复 WorkDir、out 与暂存重合、越界/路径别名/竞态；失败保留 workdir 现场。
- 完整性（P2）：`VerifyExpected(SchemaVersion)`（含 integrity/缺表/settings JSON）、真实 `StoredSchemaVersion`、Load、审计链、`-expect-task` + `-expect-title` 关键内容、状态写+审计写探针、关闭重开再核（完整性/版本/Load/审计/探针事件持久）、原件/key 前后 SHA256；`RecoverResult` 输出 `integrityOk/auditOk/titleChecks/stateWriteOk/auditProbeOk/reopenOk/fromSha256/keyFileSha256`。
- 证据：`TestR3V6_C27_RecoverWorkDirIdentityAndIntegrity`（合法、重复 WorkDir、Out 越界、Out 在 engine/backups/input、WorkDir 在源目录、同名异源两份原件不变且不截断、标题不符失败且 workdir 保留、坏源失败、自定义 Out）；`TestR3V5_C21_IsolatedPreRestoreRecovery` 更新为同核心新 API（默认加密+明文，`-key-file`、`-expect-title`、真实 schema/完整性/审计/探针/重开/原件不动）。

### C28（P2）`mode=memory` 明确判定

- `isMemoryPath`：仅 `:memory:`、`file::memory:`、或 `file:` URI query 显式 `mode=memory` 视为内存；普通磁盘路径（目录名含 `mode=memory` 也一样）按持久库；`freezeFilePath` 依此写哨兵/Open 预检。
- 证据：`TestR3V6_C28_ModeMemoryDetection`（`<tmp>/mode=memory/arbiter.db` 冻结写哨兵、RestartProtected=true、重开 ErrWritesFrozen；`:memory:` 不落哨兵、RestartProtected=false、内存冻结/清冻结正常）。

### C29（P2）提示语 + 直连写入口

- `server.go` health 冻结说明改为“已接入的写入口（审批/取租/恢复/lease_keep 等）返回 503 write_frozen，未逐一覆盖以实际响应为准（不承诺统一状态码）”。
- `calendar/schoolcal.go` PUT、`status_override.go` create/delete 的 `ErrWritesFrozen` → 503 `write_frozen` + `writesFrozen/restartProtected`（不再通用 500）。
- 证据：`TestR3V6_C29_DirectWriterFreezeMapping`（status-overrides create/delete、calendar PUT 均 503；health 不以“写入口返回 503”概括）。

### C30（P2）UI 恢复提示

- `cmd/desktop/frontend/dist/index.html` 中英 `backup.restoreConfirmBody`：删除“恢复失败会整体回滚”绝对承诺；改为“可能自动回滚；迁移/回滚/核验失败可能停写（write_frozen）并保留冻结（需核验，不会自动解除）；pre-restore 可能加密不能直接当主库”。真实桌面点击/弹窗仍未验（保留）。

### C31（P2/演练，未做）

- 独立 Windows 环境恢复演练（默认加密+明文源；双失败/故障进程退出/原库重开拒绝/独立离线候选重开；退出状态/阶段/前后摘要；不取现场材料、不切生产）**未做**；本轮为同机临时目录 + 离线 CLI 核心测试；C1 §4 序 3 与 R3-V6 C31 仍开放；**不声称“普通用户可独立停机恢复”**。

## 2. 验证

- 定向：`TestR3V6_` **6 PASS**（`r3v6-isolated.log`）；`TestR3V5_` 回归 **9 PASS**（`r3v6-r3v5-regression.log`）。
- 全量（干净树）：`go test -mod=readonly -p 1 -count=1 -timeout=900s ./cmd/... ./internal/...` **exit 0（38 包）**；`go vet ./cmd/arbiter ./cmd/desktop ./cmd/arbiter-mcp ./internal/...` **0**；`r3v6-full-tests.log`、`r3v6-vet.log`。
- 独立 verifier：待（fresh、只读；见交付回执/state）。
- CI：待（commit 后）。

## 3. 未做/边界（不冒称）

- C31 独立 Windows 环境/第二台机器演练未做；口令加密源自动化未补；C26 测试为注入/构造坏库（坏 JSON/坏链/坏回滚目标），非生产故障；C26 只适用单进程/单写者/现有调用路径；C27 同机临时目录；未在真实桌面点 C24 UI；不改生产/ACL/安全边界；不部署/不切库/不解除冻结/不推广/R4；不重新打包（C18）；C17/C12/C13/C16 旧消费端/A5/B7/C1 异机/B6/NSIS 实机仍待。

## 4. 首轮独立 verifier 与 P2 修正（2026-12-18 20:4x）

- 首轮 verifier（fresh、只读，`619e873`）：**ACCEPT_WITH_CONCERNS**；独立复跑 `TestR3V6_` 6 PASS、`TestR3V5_` 9 PASS、全量 38 ok/0 FAIL、vet 0、build 0、CLI 冒烟成功 + 多项负例 exit 1；C26/C27 核心数据安全语义、C28/C29/C30 在范围内成立，C31 如实未做；无数据安全级 P1 残留。发现：
  - **P2-1（回归）**：旧版（pre-T51）备份 events 无哈希列/无闸门时，`MigrateTo` 不执行 `migrateAuditChain`（只有 Open 做），新核验 `VerifyAuditChain` 报“历史事件尚未补链”→误回滚/500（`recover` 同因）。**已修**：新增 `store.DB.MigrateAuditChainForRestore()`（与 Open 同一实现，幂等）；`handleRestore` 在 `MigrateTo` 成功后、核验前调用；`recover` 候选 `MigrateTo` 后同样调用。`TestR3V6_C26_OldBackupAuditChainMigrated`（`v1-fixture.sql` 旧库恢复→200、未冻结、Load/task-1/审计链 OK）。已有链/闸门的篡改仍会被 `VerifyAuditChain` 拒。
  - **P2-2（路径别名）**：`within` 仅词法比较，8.3 短名可绕过“work-dir 不得位于源目录”；**已修**：新增 `sameOrWithinExisting`（沿 work-dir/key-file 的已存在祖先链 `os.Stat` + `os.SameFile` 比较真实目录身份，识别短名/大小写/尾点/symlink/junction），work-dir 与 key-file 检查均叠加；`TestR3V6_C27_WorkDirAliasToSourceRejected`（symlink 到源目录时拒绝；本机 Windows 未开 symlink 权限，测试 SKIP，由 verifier 8.3 短名 CLI 反例复验；实现不依赖 symlink 权限）。
  - P3 记录：响应无 `verifyError` 字段（只有 `verifyPhase`+`detail`，文档已更正）；失败审计/故障 detail 加 `writesFrozen`（动作时）+ `expectedFinalWritesFrozen`/`restoreError`；`recover` 失败路径未复核原件摘要（成功路径核）；单测未覆盖 `-out` 已存在/key-file 失败/symlink（verifier 已做 CLI 冒烟；后续补）。
- 修正后重跑：`TestR3V6_` **7 PASS/1 SKIP**（总 8 用例：6 原用例 + 旧备份 PASS；symlink 别名 SKIP）；全量 **38 包 exit 0**；vet 0；待 verifier 复检 P2-1/P2-2。

## 5. Verifier 复检（`2ae0ebd`，2026-12-18 20:42）

- 复检结论：**ACCEPT**（无必须修项）。独立复跑：`TestR3V6_` **7 PASS/1 SKIP**（总 8 用例）、`TestR3V5_` 9 PASS、全量 **38 ok/0 FAIL**、vet 0、build 0；8.3 短名反例复验：`-work-dir ...\R3V6-R~1\ALIAS-~1\newwork-short2` → exit 1 且源目录内未建目录；key-file 经短名别名指向 workdir 内输入副本 → exit 1；正常外部 key-file → exit 0、源 key 哈希不变；旧式样库（events 无哈希列/无闸门/schema 1）`recover` exit 0 且补链；带闸门/既有链的篡改（改 hash、清 hash、改内容、删闸门+非空错 hash 等）均 exit 1；仅“闸门+backfilled 事件+全部 hash 一起抹掉”与真 pre-T51 旧库不可区分，会被当旧库补链（`Open` 首次初始化语义固有边界，非本次引入；有库写权限者可整链重算）。
- 复检 P3 记录：`SPEC` 的 `verifyErr` 残留与 `IMPL` PASS 计数已修（本提交）；symlink/junction 指向恢复源**子目录**（不经过源目录本身）的边角未覆盖；`endFreezeErr` 分支仍不返回 `verifyPhase` 且第二次故障记录覆盖同一 `restore-failure.json`；`recover` 失败路径未复核原件摘要；单测未覆盖 `-out` 已存在/key-file 失败/symlink；C28 `file:` URI 变体未单测；这些为非阻断 P3/后续加固项。
- **仍开放**：C31 独立 Windows 环境/第二台机器演练；口令加密源自动化；C24 真实桌面点击；C26 单进程/单写者/现有调用路径；不声称“普通用户可独立停机恢复”。未部署/未切库/未解除冻结/未推广/R4；live `e1e02cd`。

## 6. C1 R3-V6 范围复核对照补证（2026-12-18 21:2x）

C1 `20261218_Arbiter_C1_R3V6_ScopeReview_v1.md`（20:25；范围-only；确认 V5 环境更正、C26–C31 候选范围；`implementation_authorized:false`，用户“开工”为授权）要求/澄清：
- **C26 三结果**：分别证明新内容通过、回滚后原内容通过、两者都不可确认；前两者锁内核验通过后才放排队写，第三种持续留冻；失败阶段与是否验证回滚分开报告。→ 已补 `TestR3V6_C26_NewContentVerifiedQueuedWritesApplyOnce`：合法新内容 restore + 同步点排队审批/审计 → 200、未冻结、排队审批/AppendEvent 各一次、链 OK、health 200；回滚后原内容通过见 `BadJSONNewContentRollsBackVerified`/`BadAuditChainNewContentRollsBackVerified`；两者都不可确认见 `BadRollbackTargetStaysFrozen`。响应 `verifyPhase`（`new_content`/`rollback_target`/`new_content_rollback_failed`/`restore_failed_state` 等）+ `rolledBack` 分开报告。
- **“err==nil 但报告未通过”拒绝**：`VerifyRestoredState` 与 `verifyCandidateState` 均检查 `rep.OK` 与 `audit.OK`（不只看 error）；`TestR3V6_C26_BadAuditChain...` 覆盖 `VerifyAuditChain` 的 `err=nil, OK=false`；新增 `TestR3V6_C26_VerifyExpectedNotOKRefused`：坏 settings JSON 下 `VerifyExpected` 返回 `err=nil` 且 `OK=false`（坏链/缺表同类），`VerifyRestoredState` 必须拒绝。
- **C27 默认/目录关系**：R3-V6 已取消旧 `-data-dir` 默认（旧默认 out 父目录与“禁 out 落 data-dir”冲突）；新接口 `-work-dir` **必填且独占新建**，`-out` 默认 `<work>/candidate.db` 且必须位于 work-dir 根（不得 input/engine/源目录）；帮助/示例/`docs/R3-V5-RECOVERY.md` 已同步；省略 `-out`、显式合法 Out、重复、重合拒绝均有自动化对照；work-dir 别名由 verifier 8.3 短名 CLI 复验（仓库内 symlink 别名单测本机 SKIP，未入库为自动化）。C1 要求“先澄清目录默认值/同步帮助及示例”已满足。
- 边界不变：C31 独立 Windows 环境/第二台机器演练未做；C24 真实桌面未点；口令源未自动化；不称普通用户可独立停机恢复。
- 本轮新增对照后：`TestR3V6_` **9 PASS/1 SKIP**（总 10 用例）；`TestR3V5_` 9 PASS；全量 **38 包 exit 0**；vet 0；资源 `task-ba922ed1`（用户桌面批准）/`lease-a9bbfb43`（结束 release）；仅隔离，不部署/不切库/不推广/R4；live `e1e02cd`。

### 6.1 测试强度加固（verifier P3 后，2026-12-18 21:4x）

- 新内容用例加区分性标记：备份快照后创建 `R3V6-C26-新内容-pre独有` 任务；restore 成功后断言它**不在**恢复状态中（若错误回滚/保留 pre 则失败），直接证明“留下的是新内容”。
- 新增 `TestR3V6_C26_VerifyExpectedSchemaMismatchRefused`：`OpenReadOnly` 打开 `schemaVersion=1` 的当前库；先证明 `Load`、`VerifyAuditChain` 本可通过；`VerifyExpected` 返回 `err=nil, OK=false`；`VerifyRestoredState` 必须仅因 `rep.OK` 守卫拒绝（隔离 C1“err 为空但报告未通过”守卫）。
- 本轮新增后：`TestR3V6_` **10 PASS/1 SKIP**（总 11 用例）；`TestR3V5_` 9 PASS；全量 38 包；vet 0。
