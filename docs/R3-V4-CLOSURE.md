# R3-V4 收口记录（2026-12-18；C11/C15/C16=491df76，C10/C16 白名单=4fcadb6）

> **用户 2026-12-18 授权原话**：“开工 R3-V4，按 C1 R3-V3 复审 §3 收口 C11/C15/C10/C16；只做隔离验收，不部署生产、不推广、不 R4；交付后交 C1 复核，authorization 写清用户原话；抄 A-2 知。顺便提醒 A-1 两处（跟它说话时可以带上）：C1 要收口的是 C11（升级遗留旧组合 + grant 重授权清标）、C15（个人兼容自动让路传 SignifTitleCompat / IsYieldableWith）、C16（/api/yield、/api/renew 白名单+MCP 混用）、C10（恢复双失败停写方案/审计旁路）——工作树里已有 C11/C15/C16 的 WIP，C10 还没在 WIP，别漏；交付前 commit+CI（C1 复核基线是 67aa8a1），live 保持 e1e02cd。”
> **C1 R3-V4 复审（2026-12-18 19:07，`20261218_Arbiter_R3V4_FixReview_v1.md`）：部分接收；C10 退回定向修正及隔离补证、C11 补交叉场景、C15 接收、C16 限定接收；`deployment_authorized:false`/`promotion_authorized:false`；此件不授予实施权限；保持隔离、不部署/不推广/不启动 R4；后续待用户决定。**
> **已暂停采用直接替库的人工恢复说明**：默认配置下 pre-restore 文件可能是加密封装（ABK1），不能按文件名直接替换主库、删除哨兵/日志或解除冻结；保留现场与冻结，等待经 C1 复核的恢复方案。
> 本轮仅隔离验收（临时 DB/httptest/注入钩子，无生产故障注入）；**不部署、不推广、不 R4**；live 保持 `e1e02cd`；交 C1 复核；抄 A-2 知悉。

> 对象：C1 `20261218_Arbiter_R3V3_FixReview_v1`（2026-12-18 10:28；`limited_acceptance`，`deployment_authorized:false`，`promotion_authorized:false`；审 `67aa8a1`）后的直接收口。
> 完整回执/剩余范围：`D:\AI\GPT-EXCHANGE\INBOX\DSH_TO_GPT\20261218_Arbiter_A1_R3V3_ReviewReceipt_v1.md`；交接：`.handoff/20261218-1235-R3-V3复核接收与R3-V4收口.md`。
> **未部署**：live 仍 `e1e02cd`（R3-V2）；R3-V4 候选 `491df76` 仅 main；回滚材料 `deploy-artifacts/deploy-20261218-023254` 未动；未推广/R4；R1 关闭、矩阵暂停、自动清理仅预览不变。

## 1. 12:05 检查点

- 读 AUTONOMY/state/plan/09:00 wrapup/交换区：C1 R3-V3 复审 10:28 已到；无用户新部署指令；wrapup `1c57787`。
- 生产：`health ok commit=e1e02cd pid=43992 uptime~34327s`；`canRun=false`（保留段）、leases=0、pending=0、tasks=779、signinDone=1、currentSignin 空；无异常。C1 明确“当前不部署、用户另行决定”；AUTONOMY 自动部署门禁不满足（C1 不授权 + 用户未批准；不把“未合入/复审中候选”自动上线）→ **跳过部署**，未备份/未重启；只做收口/测试/回执。

## 2. 本轮修复（`491df76`，基于 C1 所审 `67aa8a1` 的增量）

| C1 项 | 修复 | 测试 |
|---|---|---|
| C11 升级遗留 `approved+失效标记+ApprovedAt=nil` | `invalidateStaleApproval` 归一化→pending；`pendingTasks` 归一化前也纳入（旧桌面 pending 可见）；`approve.go` 仅允许“ApprovedAt 空的旧组合”重批，审计真实前态（from=approved/pending）+reapproval；回拨不复活 | `TestR3V4_C11_LegacyComboAndReauth/legacy_combo_*` |
| C11 grant/前台授权重建批准 | acquire 消费 grant 重建 `ApprovedAt` 时清 `ApprovalInvalidatedAt`；`foreground_grant` 同清；重批条件加 `ApprovedAt==nil`，重建后再次批准 409 `bad_state` | `.../grant_clears_invalidation_marker_duplicate_rejected`、`.../foreground_grant_clears_invalidation_marker` |
| C15 规则自动挑选让路 | `pickLowestYieldable` 读 `SigninTitleCompat`， `IsYieldableWith` + `priority.Context.SigninTitleCompat`；开/关、仅标题、显式 kind、普通标题；显式 `Action.TaskID` 保留另一分支 | `TestPickLowestYieldableSigninCompat`（ruleengine） |
| C14 速率模式单请求超总预算 | `rateMode`、非轻量、`networkKBps > rateBudget` → 先 409 `resource_busy`+`overBudget:true`，不发让路；轻量 burst 保留；释放后能满足对照 | `TestR3V4_C14_RateOverBudgetNoYield` |
| C16 `/api/yield`、`/api/renew` 外部字段 | 两个 handler 对非受信桌面走 `RedactingResponseWriter`；`RedactTitlesDeep` 升级两遍：收集标题值 → 遮蔽 title/label/*Title → 对其它字符串（preemptReason/preemptedBy/reason/detail）做原标题包含替换，防拼接泄漏；受信桌面保留原文 | `TestR3V4_C16_YieldRenewExternalRedaction` |
| C16 MCP 混用旧服务 | 新客户端读旧服务（`cpuTopology.redacted=true` 且 `gpuCards=[]`）→ `visibility=unknown`（不误报无卡）；新服务 redacted 对象→not_disclosed；真实空数组→none；缺字段→unavailable | `TestStateSubsetRedactedVsNoHardware`（含 oldService） |

- 全量：clean HEAD `491df76`：`go test ./cmd/... ./internal/...` **exit 0（38 包）**、`go vet` **0**；证据 `E:\task-arbiter-r3-v1\evidence\raw\r3v4-full-tests.log`、`r3v4-vet.log`。
- 新 CI：**`50222947591`（`491df76`）success**（quality/security/secret-scan 全绿）；文档提交 `d3596d1` 后另有 docs-only CI（不影响代码结论）；记录见 state/digest。

## 3. 剩余（R3-V4 / 首版 / 产品裁定；不冒称闭合）

- **C10 双故障/停写（高优先）**：回滚再次 RestoreWith 失败（空间不足等）后“立即停写保全副本”的方案与隔离演练；`AppendEvent` 旁路审计与事件表替换；跨进程/读/审计原子性证据。本轮未改（需设计；不在生产注入故障）。
- **C11 边界**：两次请求间未观察的时钟变化不可检测（C1 接受为边界）；真实旧桌面 UI 重批入口未手验（API/state 已保证 pending 可见）。
- **C12/C13**：显式 `kind=signin` 轻量边界/第三方首版是否开放该例外（产品裁定）；按卡/速率/零容量/前台 effective 已实现；第三方承诺按 C1 保留条件说明。
- **C16**：旧客户端（不认 `{redacted:true}` 对象）与新服务混用；旧 `arbiter-mcp` 常驻进程 53288 未重启/实际 MCP 组合；通知/诊断包字段审计与“先审计后定”；其它接口按调用者白名单再核。
- **C17**：Save+清 initialized 两步（第二步失败提示/中断对照）→ 单事务或明确部分完成提示；首版服务来源/版本对应/无开发环境首次启动/升级回退/卸载保留数据。
- **C18**：首版完整发行证据与签名（或用户明确接受未签名渠道风险）；`release-checklist` 的 67aa8a1 候选包不含 R3-V4 代码，R3-V4 需重新打包/清单；NSIS 首版排除可收。
- **既有未结项**：A5 成套升级、B7 五分钟审批跨刷新/详情、C1 真换机/活跃租约重核、B6 完整 forecast、NSIS 实机、R4/推广。

## 4. 部署/用户裁定

- C1 `deployment_authorized:false`、`promotion_authorized:false`；A-1 不部署 R3-V3/R3-V4；live 保持 `e1e02cd` + 回滚材料。
- 用户裁定：①（A-1 建议）先隔离验收/继续 R3-V4（C10 双故障/停写 + 首版配套）后再定上线；② 保持 live 等 C1 复核收口；③ 明确要求现在上线（需接受 C1 所列未闭合项；按门禁备份/部署/验证/失败回滚；C1 当前不授权）。
- 未获明确指令前不自动部署；若用户明确“部署”，按 `deploy.ps1 -SkipDesktop -Force` 门禁执行并写部署/回滚记录（上线目标需先解决/声明 C10 双故障停写与首版配套边界）。

## 5. C10 与 C16 白名单收口（`4fcadb6`，2026-12-18）

### C10 · 恢复双失败停写 + 审计旁路

- **写冻结 `ErrWritesFrozen`（`internal/store/freeze.go`）**：`FreezeWrites(reason)` 置内存冻结并写 `<db>.write-frozen` 哨兵；`Save/Update*/UpdateWithAudit/AppendEvent/InsertEvent/RestoreFrom/MigrateTo/EnsureDefaultResources/ClearResourcesInitialized/WithMaintenance` 全部拒绝（`ErrWritesFrozen`）；读（Load/快照）仍可用。`Open` 检测到哨兵即拒绝启动（不迁移/不写）；**直接替库的人工恢复说明已暂停（C1 R3-V4 复审）**：默认 pre-restore 可能是加密封装，不能按文件名直接替换主库、删除哨兵或解除冻结；保留现场/冻结，等待经复核的恢复方案。受控测试/隔离可用 `ClearWriteFreeze()`（不是人工恢复指引）。
- **恢复双失败**：`handleRestore` 在迁移失败且 `!rolledBack` 时先写 `backup_restore_migration_failed` 审计（含 `preRestoreBackup`/`rollbackError`/`writesFrozen:true`），再 `FreezeWrites`；响应 500 `restore_migration_failed` + `rolledBack:false` + `writesFrozen:true` + 人工恢复说明已暂停提示；后续 `/api/restore` 503 `write_frozen`；其他写入口经 `apibase.mutateAudit`/`approve.go` 映射 503 `write_frozen`；`/api/health` 503 `ok:false,writesFrozen:true`；`/api/ready` 503 原因 `write_frozen`；`/api/state` 仍 200 可读（`writesFrozen:true`，原因仅受信桌面可见）；`AppendEvent` 直接调用返回 `ErrWritesFrozen`。
- **审计旁路闸 `auditGate`**：`AppendEvent` 取 `auditGate.RLock`（并在取得锁后复检冻结）；`WithMaintenance` 锁序 `writeGate → auditGate`（写锁），恢复窗口内直接 `AppendEvent` 等待维护结束；维护成功 → 事件落到恢复/回滚之后不被覆盖；维护以双失败冻结结束 → 等待者醒来被 `checkWrite` 拒绝（不写双失败现场）。`UpdateWithAudit` 的状态+审计同事务受 `writeGate` 保护，不取 `auditGate`；`WithMaintenance` 回调内不得调用 `AppendEvent`（文档注明）。
- **隔离验收**（`internal/api/r3_v4_c10_test.go`；`r3v4-c10-isolated.log` 3 PASS）：
  - `TestR3V4_C10_DoubleFailureFreezesWritesAndManualRecovery`：注入 v2 迁移失败 + 回滚 `RestoreFrom(pre-restore)` 失败 → 500/`rolledBack:false`/`writesFrozen:true`/`rollbackError`/`preRestoreBackup`；health 503、ready 503 `write_frozen`、state 200 可读；审批/取租/创建/恢复全部 503 `write_frozen`；直接 `AppendEvent/Update` 返回 `ErrWritesFrozen`；失败审计已落盘（冻结前）；哨兵存在时 `Open` 拒绝；受控测试内清哨兵+恢复 pre-restore 后 health 200、审批恢复 200、目标状态正确（**仅测试/隔离；不代表真实人工恢复流程；默认加密副本不可直接替库**）。
  - `TestR3V4_C10_AuditBypassWaitsForMaintenance`：维护期内直接 `AppendEvent` 被挡住（不同步完成），维护回滚成功后事件落盘且不被覆盖；两任务都在；`VerifyAuditChain` OK。
  - `TestR3V4_C10_FreezeSentinelRoundTrip`：冻结/哨兵/重启拒绝/清哨兵恢复。
- **边界（如实）**：仍只覆盖单写者、同一进程；未证明跨进程/所有读/审计与事件表替换的完全原子性；回滚再次失败时 `pre-restore` 备份自身若也损坏/丢失，仍只能人工从其他副本恢复；**不**在生产注入故障。C1 §3 C10 的“隔离双失败、旁路事件、人工恢复证据”以本轮临时 DB/httptest 提供；双故障现场测试以受控 `ClearWriteFreeze`+pre 恢复模拟；**直接替库的人工恢复说明已暂停**，真实停服/格式识别/独立恢复未演练；恢复方案待 C1 复核。

### C16 · `/api/yield`、`/api/renew` 外部字段白名单 + MCP 混用

- 新增 `internal/apibase/external_fields.go`：外部（非受信桌面）按调用者白名单：
  - `GET /api/yield`：`yield/timedOut/retryAfterSec/deadline` + `request` 仅 `by/at/deadline`（**无 `byTitle`**）；
  - `POST /api/yield`：`ok/preempted/requeueAt` + `task` 仅 `id/status/kind/priority/requeueAt/preemptedAt/preemptCount/manual/resources` + `interrupt` 仅 `at/leaseId/requeueAt/resources/statusBefore/taskId`（无 title/reason/preemptReason/preemptedBy/byTitle）；
  - `POST /api/renew`：`ok/batchId/hold` + `lease` 仅 `id/taskId/batchId/startedAt/expiresAt/expired/renews`（无 title/yieldRequested/processReport）。
  - 受信桌面保留完整响应；`RedactingResponseWriter` 仍兜底（两层）。
- MCP：新客户端配旧服务（`cpuTopology.redacted=true` 且 `gpuCards=[]`）→ `visibility=unknown`（不误报无卡）；旧客户端/旧常驻进程仍待配套验证（如实保留）。
- 测试：`TestR3V4_C16_YieldRenewExternalRedaction` 增加顶层/嵌套白名单断言、外部无 title/byTitle/reason/preempt 字段、桌面保留原文（含 `preemptReason`）；`TestStateSubsetRedactedVsNoHardware` oldService→unknown。

### 全量与 CI

- 干净 HEAD `4fcadb6`：`go test -mod=readonly -p 1 -count=1 -timeout=900s ./cmd/... ./internal/...` **exit 0（38 包）**；`go vet` **0**；证据 `r3v4-c10-full-tests.log`、`r3v4-c10-vet.log`、`r3v4-c10-isolated.log`。
- CI：`491df76`=`50222947591` success；**`4fcadb6`=`50226108902` success**（quality/security/secret-scan 全绿）；文档提交仅 docs。
- **未部署/未推广/R4**：live `e1e02cd` 保持；`canRun=false`（保留段）、leases=0、pending=0。

## 6. 最终收口状态（C11/C15/C16/C10）

- **C11**（491df76）：旧组合 `approved+失效标记+ApprovedAt=nil` 归一化/pending 可见/仅旧组合重批/真实审计前态/回拨不复活；grant+前台授权重建 `ApprovedAt` 清失效标记；重建后再批 409。
- **C15**（491df76）：`pickLowestYieldable` 传 `SigninTitleCompat` + `IsYieldableWith`；开/关、仅标题、显式 kind、普通标题、指定对象对照；强杀保护未动。
- **C16**（491df76 + 4fcadb6）：外部脱敏 + 字段白名单 + MCP 混用 unknown；旧客户端/旧 MCP 实际组合、通知/诊断包仍待。
- **C10**（4fcadb6）：双失败停写+哨兵+审计旁路闸；**C1 R3-V4 复审退回定向修正**（失败到冻结窗口、默认加密副本、哨兵持久化失败、直连 Store 错误映射）；直接替库的人工恢复说明已暂停；跨进程/全读/审计完全原子性未证明（不冒称）。
- **仍待**：C17 两步/中断；C18 首版完整发行证据与签名（R3-V4 未重新打包；67aa8a1 候选包不含 R3-V4）；C12/C13 显式签到轻量边界/第三方首版；C16 旧客户端/旧 MCP 实际、通知/诊断包（先审计后定）；C11 未观察时钟（边界）；A5/B7/C1 异机/B6/NSIS 实机；R4/推广；**部署**（C1 当前不授权；用户另定；live 保持 e1e02cd）。
- **回执**：`D:\AI\GPT-EXCHANGE\INBOX\DSH_TO_GPT\20261218_Arbiter_A1_R3V4_Delivery_v1.md`（含用户授权原话、抄 A-2、C1 复核请求）。
