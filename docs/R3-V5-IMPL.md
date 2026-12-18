# R3-V5 实施与隔离验收（C20–C25；2026-12-18）

> 授权：用户对上轮 R3-V5 计划回复“开工”（范围 `docs/R3-V5-SCOPE.md`；C1 `20261218_Arbiter_R3V4_FixReview_v1.md`，SHA256 `B91770D3…BA621E0`；审 `4fcadb6`/基线 `67aa8a1`）。仅隔离修正/验收；**不部署、不推广、不 R4**；live 保持 `e1e02cd`；C1 此件不授予实施权限，用户“开工”为本轮授权。
> 方案：`docs/R3-V5-SPEC.md`、`plan.json`；恢复说明：`docs/R3-V5-RECOVERY.md`。

## 1. 实现摘要

### C20 · 双失败“解锁前冻结” + 维护内失败审计（高优先，C1 §2.1）

- `WithMaintenance` 锁序 `writeGate → auditGate`，拿锁后**复检冻结**，置 `maintenanceActive` 放行内部 `RestoreFrom/MigrateTo`；
- `handleRestore` 在维护锁内、**替换前** `BeginMaintenanceFreeze` 建立内存+文件冻结（持久哨兵）；`RestoreWith/MigrateTo`（内部）→ 迁移失败回滚仍在锁内；成功恢复/回滚后 `EndMaintenanceFreeze` 在锁内解除冻结再释放锁；双失败保持冻结；
- 排队写（审批/取租/第二次维护/第二次恢复）与直接 `AppendEvent` 在 `writeGate/auditGate` 上等待（检查在拿锁之后）：双失败醒来自动被拒，不存在“解锁后才冻结”窗口；成功回滚醒来各生效一次；
- 失败审计：维护锁内 `AppendEventUnderMaintenance`（跳过 auditGate、取 auditMu，不自锁/不阻塞停写）+ 独立故障记录 `<db>.restore-failure.json`（审计失败也留证据）；不再回退到 `FreezeWrites` 之前写审计；
- 搜索/同步点钩子 `SetRestorePreFreezeSyncHookForTest` 用于隔离测试（维护锁持有、冻结未置位时排队）。
- 证据：`TestR3V5_C20_DoubleFailureSyncPointQueuedWritesRejected`（审批/取租/直接审计/第二次维护/第二次恢复全部阻塞→双失败后全部拒绝；无 queued event/审批/租约落入故障库；失败审计存在；链 OK）；`TestR3V5_C20_RollbackSuccessQueuedWritesApplyOnce`（回滚成功：排队审批/审计各生效一次；链 OK）。

### C21 · 默认加密 pre-restore 隔离恢复（高优先，C1 §2.2）

- 直接替库指引已撤回（`21d9cdf`）；新增 `docs/R3-V5-RECOVERY.md`：**不得直接替库/删哨兵/解冻**；pre-restore 可能是 ABK1 加密（默认 `backupEncrypted=true`），按格式识别；**新增最小离线入口 `arbiter recover`**（`cmd/arbiter/recover_cmd.go` → `backup.RecoverIsolated`）：独立 `-out` 新候选库 + `-data-dir` 独立目录，复制 pre-restore（机器密钥加密时要求 `<data-dir>\backup-key.bin` 已复制；口令用 `-passphrase`/env），经受支持 `backup.Manager.RestoreWith` → `MigrateTo` → **真实 `StoredSchemaVersion`** → Load/审计链/`-expect-task` → 状态写+审计写探针 → 关闭重开核验；`-out` 必须不存在且不得等于 `-from`；不改原现场；失败/不明/缺任务 → 保持冻结、停止切换；切换/解除另批；不写隔离实例 `POST /api/restore`（`serve` 的 `DataDir` 需 `ARBITER_DATA_DIR`，新库默认 readonly 会 403）；
- 界面/启动错误/文档：`21d9cdf` 修正 docs/启动/恢复响应/health；本轮在桌面恢复确认文案（中/英）追加“pre-restore 可能为加密封装，不能直接当作主库文件替换；恢复前请保留现场”；
- 证据：`TestR3V5_C21_IsolatedPreRestoreRecovery`（子测 `default_encrypted`、`plaintext`）：异内容主库+恢复源、迁移失败回滚产生 pre-restore；`backup.ReadHeader` 识别；调用**与 CLI 相同** `backup.RecoverIsolated`（独立 `-out` 候选库+独立 `DataDir`+复制机器密钥）完成恢复、迁移、真实 `StoredSchemaVersion()==store.SchemaVersion`、`-expect-task` 独有记录、审计链、状态写/审计写探针、关闭重开；原库未改动、原进程未冻结；**边界**：同机临时目录隔离（非独立 Windows VM/第二台机器），未做真实生产/停机演练（见恢复文档 §4；C1 §4 序 3 尚未关闭）。

### C22 · 持久冻结/重启/解除（高优先，C1 §2.3）

- `OpenWithOptions` 在 `sql.Open`/`schemaPragmas` **之前** `precheckFreezeMarker(path)`：哨兵存在即拒绝写启动（不先执行 WAL/迁移）；`initFreezeSentinel` 兜底；
- 替换前 `BeginMaintenanceFreeze` 确认持久哨兵可建立：写失败（`SetFreezeMarkerFailHookForTest`）→**不替换**、无 pre-restore/备份新增；内存冻结生效，响应 `writesFrozen:true/restartProtected:false` + “无法建立持久停写标志，未进行任何替换；当前进程已停写，重启保护未确认”；`health`/`state` 暴露 `restartProtected`、`writeFreezePersistError`；
- `ClearWriteFreeze`/`EndMaintenanceFreeze` **先删哨兵、删除成功后才清内存冻结**；删除失败保持冻结并报错；`EndMaintenanceFreeze` 仅在恢复/回滚成功核验后调用；解除失败响应 500 `restore_failed`、保持冻结、`restartProtected:true`、写独立故障记录；
- 证据：`MarkerPersistFailureNoReplace`（不替换/无新备份/health 503 restartProtected=false→清哨兵恢复）；`UnfreezeFailureKeepsFrozen`（解除失败保持冻结/哨兵在/health 503 restartProtected=true→清哨兵恢复）；`AuditFailureStillFreezesWithFaultRecord`（审计失败仍冻结、`failureAuditError`、`faultRecord`、故障文件存在）；`OpenRefusesBeforeTouchingDB`（哨兵存在 Open 拒绝且 DB 文件字节不变）。

### C23 · 直连 Store 错误映射（中优先，C1 §2.4）

- `/api/leases/keep`：`Store.Update` 返回 `ErrWritesFrozen` → 503 `write_frozen`（`writesFrozen`/`restartProtected`），不再通用 500；证据 `TestR3V5_C23_LeaseKeepFreezeMapping`（冻结 503、清冻结后 200）。
- 说明：不能把“四例 503”推广为所有写接口；本入口已补，其他直连 Store 写入口如需逐个核（本轮范围：lease_keep）。

### C24 · C11 旧失效前台任务交叉（中优先，C1 §3）

- `handleTaskForegroundGrant` 接受普通 pending 与 `approved+ApprovalInvalidatedAt+ApprovedAt=nil` 旧组合（仍要求桌面身份特别授权；普通客户端 403）；不把待批列表可见等同接管权；普通 `approve` 不授予 Manual/接管；
- 证据：`TestR3V5_C24_LegacyForegroundGrantWithoutAcquire`（旧组合不先 acquire→桌面直接前台授权 200，Manual/ApprovedAt/清标记，再普通 approve 409；普通客户端 403；普通批准旧组合→Manual=false、再前台授权 409）。

### C25 · C16 文档/调用者（限定接收）

- `docs/API-v1.md` 在 `GET /api/yield` 后注明：`request.byTitle`、`task/interrupt` 的 title/reason/preemptReason、租约 title/yieldRequested 等自由文本仅受信桌面；列出外部白名单字段；依赖 `byTitle` 的旧调用者改用受信桌面/按 ID 关联；非受信路径不保证标题/原因可见。
- 旧客户端/旧 `arbiter-mcp` 常驻进程实际组合、通知/诊断包仍另审（不据单测推断已兼容）。

## 2. 证据

- 定向：`go test -mod=readonly -count=1 -v -run 'TestR3V5_' ./internal/api` → **9 PASS**；`E:\task-arbiter-r3-v1\evidence\raw\r3v5-isolated.log`。
- 全量（干净工作树，提交前）：`go test -mod=readonly -p 1 -count=1 -timeout=900s ./cmd/... ./internal/...` → **exit 0（38 包）**；`go vet ./cmd/arbiter ./cmd/desktop ./cmd/arbiter-mcp ./internal/...` → **0**；`r3v5-full-tests.log`、`r3v5-vet.log`。
- 独立复核：见交付回执（fresh verifier；结果/commit 见回执与 state）。
- CI：commit 后触发；见回执/state。

## 3. 仍未做 / 边界（不冒称）

- C10 仍为单进程/单写者；未证明跨进程、所有读、审计与事件表替换完全原子性；不注入生产故障；C21 未在独立 Windows VM/第二台机器演练；C20 同步点为测试钩子，非生产观测。
- 直接替库人工恢复说明已暂停，不恢复；恢复切换/解除冻结需 C1 复核 + 用户批准。
- C17 导入两步/中断；C18 发行/签名/R3-V4/V5 重新打包（`release/67aa8a1` 不含 V4/V5）；C12/C13 显式签到轻量边界；C16 旧客户端/旧 MCP 实际/通知诊断；A5/B7/C1 异机/B6/NSIS 实机；部署/推广/R4 未授权。

## 4. Verifier 复核与修正（2026-12-18 20:xx）

独立 verifier 首轮：C20/C22/C23/C24/C25 通过；**C21 REJECT**（恢复文档按字面不可执行：`serve` 的 `DataDir` 不随 `-db`、新库默认 readonly 使 `/api/restore` 403；测试未走交付路径；`st.SchemaVersion != core.StateVersion` 恒真）。已修：
- **P1-1**：新增 `arbiter recover`（`cmd/arbiter/recover_cmd.go` + `internal/backup/recover.go` `RecoverIsolated`）作为最小离线入口；`docs/R3-V5-RECOVERY.md` 改写为 CLI 流程，明确 `ARBITER_DATA_DIR`/readonly 不用于 `/api/restore`；不改原库/哨兵；`-out` 必须不存在且不得等于 `-from`；`-expect-task` 校验独有记录；机器密钥需复制 `<data-dir>\backup-key.bin`；口令用 env 优先。
- **P1-2**：C21 测试改为调用 `backup.RecoverIsolated`（与 CLI 相同核心），断言真实 `StoredSchemaVersion()`（恢复后/重开）而非恒真 `Load` 常量；`-expect-task` 校验 `backupTaskID`/`targetID`；写/审计探针/重开由核心验证。
- **P3-1**：`RestoreFrom` 区分提交后 DETACH 失败（记录警告、不再返回“已回滚失败”）；**P3-2**：`/api/health` 冻结说明不再含 `os.PathError` 原始路径（仅布尔 `freezePersistenceError`；桌面 state 才给原文/原因）；**P3-3**：`EnsureDefaultResources`/`ClearResourcesInitialized` 取 `writeGate.RLock`（与维护期/冻结检查一致）；**P3-4**：`docs/BACKUP.md` 两处加“冻结/双失败现场按 R3-V5-RECOVERY，不手工替库/删哨兵/解冻”提示。
- **P2（仍未关闭）**：C1 §4 序 3 的独立 Windows VM/第二台机器停机恢复演练未做；本轮为同机临时目录 + 离线 CLI 核心测试；如实保留为边界，不冒称。
- C20/C22/C23/C24/C25 无改动（verifier 已通过）；C21 修正后重跑全量/vet/定向并由 verifier 复核。

## 5. 独立 verifier 复检（`1bf15fe`）与低风险收尾

- 首轮（`c04555f`）：C20/C22/C23/C24/C25 通过；C21 REJECT（P1-1 恢复文档不可执行、P1-2 版本断言恒真）；P3-1…P3-4 建议。
- 修正（`1bf15fe`）后复检：**ACCEPT_WITH_CONCERNS**；独立复跑：`TestR3V5_` 9 PASS+2 子测、全量 **38 ok/3 no test/0 FAIL**（90s）、vet 0、`go build ./cmd/arbiter` 0；`arbiter recover` CLI 冒烟成功 exit 0（JSON schemaVersion=2/auditOk/stateWriteOk/auditProbeOk/reopenOk/auditEvents=1），重复 `-out`/`-out==-from`/缺参均 exit 1 且错误明确；P1-1/P1-2、P3-1…P3-4 复核通过；C20/C22/C23/C24/C25 相对 `c04555f` 未改且有回归测试；未发现死锁/竞态/回归。
- 复检后低风险收尾（已做）：`RecoverIsolated` 拒绝 `-data-dir` 等于恢复源目录或含 `arbiter.db`/`arbiter.db.write-frozen`（防误指原现场）；去掉无用 cleanup/空 ReadHeader 代码；`docs/R3-V5-RECOVERY.md` 修正“只读实例”措辞（默认 readonly 仍放行部分调度写、`serve` 写全局 `service-addr.json`）、注明口令加密源未进自动化测试；`-out` 必须不存在、失败留独立目录供排障。
- **仍开放（如实）**：P2 独立 Windows VM/第二台机器停机恢复演练未做（同机临时目录+离线 CLI 核心测试替代；C1 §4 序 3 未关闭）；口令加密源自动化测试未补；C21 原库字节哈希只读校验未加强（代码静态只读）。
- 最终全量（本提交前）：`cmd+internal` **exit 0（38 包）**、`go vet` 0；CI 见交付回执/state。
