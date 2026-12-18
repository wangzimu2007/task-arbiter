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

- 直接替库指引已撤回（`21d9cdf`）；新增 `docs/R3-V5-RECOVERY.md`：**不得直接替库/删哨兵/解冻**；pre-restore 可能是 ABK1 加密（默认 `backupEncrypted=true`），按格式识别；在**独立恢复目录**（新空库 + 复制 pre-restore；机器密钥加密时复制 `backup-key.bin`；口令备份带口令；不复制哨兵）经**受支持路径**（隔离实例 `POST /api/restore` / `backup.Manager.RestoreWith`）生成候选库；核验独有记录/schema/审计/读写/重启；不可还原/格式不明 → 保持冻结、停止切换；切换/解除冻结另批；不新增运维平台/离线 CLI（现有工具可完成；不可用则停止上报）；
- 界面/启动错误/文档：`21d9cdf` 修正 docs/启动/恢复响应/health；本轮在桌面恢复确认文案（中/英）追加“pre-restore 可能为加密封装，不能直接当作主库文件替换；恢复前请保留现场”；
- 证据：`TestR3V5_C21_IsolatedPreRestoreRecovery`（子测 `default_encrypted`、`plaintext`）：异内容主库+恢复源、迁移失败回滚产生 pre-restore；`backup.ReadHeader` 识别（默认加密无错/明文 `ErrNotEncrypted`）；独立恢复目录新空库+复制 pre-restore（加密复制机器密钥）经 `RestoreWith` 恢复；恢复前独有记录/schema/审计链/可写/关闭重开可读；原库未改动、原进程未冻结；**边界**：同机临时目录隔离（非独立 Windows VM/第二台机器），未做真实生产/停机演练（见恢复文档 §4）。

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
