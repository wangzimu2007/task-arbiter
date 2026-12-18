# R3-V7 实施与隔离验收（C32–C37；2026-12-18）

> 授权：用户 2026-12-18 22:3x 回复“**开工**”（R3-V7；C1 `20261218_Arbiter_R3V6_FixReview_v1.md` SHA256 `19051A5B…371C35`，审 `ff62f6d`/`head 7fdf915`；范围 `docs/R3-V7-SCOPE.md`/`docs/R3-V7-SPEC.md`）。仅隔离修正/验收；**不部署、不切库/解除冻结、不推广、不 R4**；live `e1e02cd`；F1 独立立项不混入。
> 资源：`canRun=false`；用户桌面批准 `task-1432d6ae`，`lease-8c1a5bfd`（到期 00:35）；结束 release。

## 1. 实现

### C32（P1）合法归还租约 + 健康原库不误冻

- `internal/store/verify.go` 新增共享只读 `VerifyBusinessRelations(st)`：任务/租约/债务 ID 唯一非空；普通租约 `TaskID∈Tasks`；**无同 ID 任务时归还租约**仅当 `Debt{ID=Lease.TaskID}` 存在、`Debt.State==core.DebtRepaying`、`Debt.RestoreLeaseID==Lease.ID` 三者一致才合法；其他缺失/错回指拒绝；资源容量非负。不按前缀放行、不忽略缺失、不清租约/删债务/跳过核验。
- `VerifyRestoredState` 改用共享检查；`handleRestore` 各分支（恢复自身失败核原状态、迁移/回滚核验）复用：健康原库含合法归还租约 + 缺件 → 核验通过、`EndMaintenanceFreeze`、正常 404 `not_found`；坏新内容回滚到含合法归还租约的 pre → 核验通过/解冻；真孤儿/错误回指拒绝/留冻。
- 证据（`internal/api/r3_v7_test.go`，均真实 `/api/debts` + `/api/debts/repay-start` 生成）：
  - `TestR3V7_C32_LegalRepaymentLeaseNewContentAccepted`（合法新内容 200/未冻结；排队审批/审计各一次；返回后归还租约仍在；链 OK/health 200）；
  - `TestR3V7_C32_MissingFileHealthyOriginalWithRepaymentLease`（缺件 404 `not_found`；不误冻；排队审批/审计各一次）；
  - `TestR3V7_C32_BadNewContentRollsBackToLegalPre`（坏新内容→回滚合法 pre→`restore_verification_failed`/`verifyPhase=new_content`/`rolledBack=true`/`writesFrozen=false`；排队写一次）；
  - `TestR3V7_C32_BusinessRelationsTable`（普通任务、合法归还、state 错、RestoreLeaseID 错、孤儿、`debt-` 前缀样字符串、混合：正反例）；
  - `TestR3V7_C32_OrphanBackupRejected`（坏备份债务 `state=open` → 孤儿 → 新内容拒/回滚合法 pre；不误冻；目标保持 pending）；
  - 普通任务对照沿用 `TestR3V5_C20_RollbackSuccessQueuedWritesApplyOnce`/C26 系列。

### C33（P2）在线/离线一致

- `internal/backup/recover.go` `verifyCandidateState` 在 Load/审计/标题检查后调用 `store.VerifyBusinessRelations(st)`（与在线完全同一检查；`-expect-task`/标题保留）。
- 证据：`TestR3V7_C33_RecoverSharedBusinessRelations`（含合法归还租约的备份 → `RecoverIsolated` 成功、候选内归还租约仍在；把债务 `state` 改 `open` 的孤儿备份 → 拒绝、候选不返回、源摘要不变）。

### C34（P2）诊断合并 + 补证精度

- `handleRestore` 的 `endFreezeErr` 分支最后一份 `restore-failure.json` 合并：`phase:"unfreeze_failed"`、`endFreezeError`、`firstFailure:{phase,error,rolledBack,migrationError?,rollbackError?}`（若此前核验失败），不再覆盖丢失最初核验失败；响应带 `verifyPhase`（若此前失败）；测试 `TestR3V7_C34_MergedFaultAndUniqueProbe`（坏新内容→回滚通过→解除失败：响应 500 `restore_failed`、`verifyPhase=new_content`、`writesFrozen=true`；故障记录 `detail.phase=unfreeze_failed` + `detail.firstFailure.phase=new_content` + `endFreezeError`）。
- `recover` 探针：`NewProbeID`（crypto/rand 8 字节）写入事件 `{"probe":true,"probeId":"..."}`；`RecoverResult.ProbeID`；重开后按**本次 probeId** 在事件中确认（`RecentEvents(200)` + `Detail` 含 probeId），排除继承旧探针；测试同备份两次 recover 的 probeId 非空且互异、候选1不含候选2 probeId。
- `TestR3V6_C27_RecoverWorkDirIdentityAndIntegrity` 增加：保存 work1 候选 + `engine/backups/<name>` 摘要；后续重复/异源/失败/自定义 Out 后仍与最初一致；失败路径源/坏源摘要断言保留。

### C35（P2）目录保护边界/身份不明即停

- `recover.go`：源在 `...\backups\`（含其任意更深子目录；`backupDataRoot` 沿祖先找最近 backups 组件）时，**保护数据根**（`filepath.Dir(fromDir)`）——work-dir 落在数据根内（含其他子目录）拒绝（`within` + `sameOrWithinExisting`，识别别名）；work-dir 父链含 reparse（symlink/junction）或身份检查失败 → **fail-stop、不创建、不写入**；新增 `path_windows.go`（`os.Lstat` + `GetFileAttributes` 查 `FILE_ATTRIBUTE_REPARSE_POINT`，沿已存在祖先链；检查错误/身份不明返回错误）与 `path_other.go` 回退；测试钩子 `checkPathIdentity`。
- 证据：`TestR3V7_C35_DataRootProtection`（`<data>/backups/<src>` + work `<data>/other-work` → 拒且不建；数据根外 → 成功）；`TestR3V7_C35_ReparseFailStop`（注入 reparse=true → 拒且不建）；`TestR3V7_C35_PathIdentityNormal`。文档 `docs/R3-V5-RECOVERY.md` 更新“独立私有写区/数据根保护/身份不明即停/失败材料受控保存；不要求本机 symlink 权限”；不声称覆盖所有别名/并发路径。

### C36（P3）状态可读性措辞

- `server.go`：`stateReadable` = `Healthy`（连接可应答，仅 SELECT 1）；冻结 health 新增 `stateDecodable`（只读 `Load` 成功才算业务状态可读）；`freezeHealthDetail(st, stateDecodable)` 明确“连接可应答/业务状态可读/不可读”；保持“已接入写入口 503，未逐一覆盖以实际为准，不承诺统一状态码”。
- 证据：`TestR3V7_C36_HealthReadabilityWording`（冻结健康 DB：readable=true/decodable=true/detail 含“连接可应答”“业务状态可读”；坏 settings：readable=true/decodable=false/detail 含“业务状态不可读”；非空断言）。

### C37 保留/边界

- C28 URI 未外推；C30 真实桌面弹窗/点击未验；C31 独立 Windows 环境停机演练未做（默认加密+明文、双失败/完全退出/原库重开拒绝/候选离线重开/前后摘要；口令迁移成功/拒绝样本未补）；C24/C17/C18/C12/C13/C16 旧消费端/A5/B7/C1 异机/B6/NSIS 实机保留；不称“普通用户可独立停机恢复”。
- 不按前缀/忽略缺失/清租约/删债务/跳过核验；不改变过期回收/执行器策略；C35 不覆盖所有并发/别名路径，身份不明即停；C32 单进程/单写者/现有调用路径；不部署/不切库/不解除冻结/不推广/R4；live `e1e02cd`；不混 F1。

## 2. 验证

- 定向（`-v`）：`r3v7-isolated.log`：**12 PASS/0 FAIL/0 SKIP**（C32×5、C33、C34、C35（API DataRoot 含 backups/sub 嵌套 + backup ReparseFailStop 含身份 error/PathIdentityNormal）、C36×2（readability/readable=false））。
- 回归：`r3v7-regression.log`（`TestR3V5_|TestR3V6_`，`-v`，逐例输出）；全量 `r3v7-full-tests.log` **38 包 exit 0**（3 no-test）；`r3v7-vet.log` 空（退出码 0 记录于 state/回执；C1 对空日志的提醒接受，回执另记退出码/完整逐例日志）。
- 独立 verifier：`verifier-r3v7`（fresh、只读；见回执/state）；CI：待 push 后。
- 资源：task-1432d6ae（用户桌面批准）/lease-8c1a5bfd；结束 release；live `e1e02cd` 未动；未部署/未改生产；未改设置。

## 3. 独立 verifier 与修正

- `verifier-r3v7`（fresh、只读）首轮 `554541a`：**REJECT**，仅 C35 两处：① 源在 `backups` 更深子目录时数据根保护未启用（实测绕过）；② `ReparseFailStop` 优先撞“work-dir 位于源目录”而未到 reparse 钩子。C32/C33/C34/C36 主体通过。
- 修正 `61326cc`：`backupDataRoot` 沿祖先找最近 `backups`，覆盖其任意更深子目录；`TestR3V7_C35_DataRootProtection` 加 `backups/sub` 源 + 数据根 work-dir；`TestR3V7_C35_ReparseFailStop` 用独立源/工作父目录并断言 hook 被调用、错误文案、不建目录、身份 error 路径；C36 `freezeHealthDetail(st, readable, stateDecodable)` 支持 readable=false + `TestR3V7_C36_HealthReadableFalseWording`；清理文档草稿句/§6 措辞。
- 复检 `61326cc`：**ACCEPT（无需再修）**；独立 `TestR3V7_` **12 PASS**、`TestR3V5_|TestR3V6_` 19 PASS、全量 38 包、vet/build 0；8.3 短名 + `backups/sub` 四组 overlay 反例全拒且不建；数据根外可进入后续流程。残余非阻塞 P3：源经 junction/自定义别名传入时 basename 不含 backups 的已声明边界；C34 未构造“源库预置旧 probe”继承反例（代码按本次 probeId 核对）；C1 复核未出。
