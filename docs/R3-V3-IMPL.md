# R3-V3 实施与验收记录（2026-12-18）

> 依据：用户 2026-12-18 裁定“**全量按推荐（P0→P1→P2）、按推荐默认、保持 live=e1e02cd + 回滚待命**”；C1 R3-V2 复核（`20261218_Arbiter_R3V2_FixReview_v1`）§3–5；范围草案 `docs/R3-V3-SCOPE.md`。
> 本文件记录 **R3-V3 实际实施**（候选 R3-C10…C19）；是否最终闭合以 C1 复核为准。**R3-V3 未部署生产**；live 仍 `e1e02cd`（回滚材料 `deploy-artifacts/deploy-20261218-023254` 保留）；未推广/R4；矩阵暂停、自动清理仅预览、R1 关闭不变。

## 0. 提交与状态

| 批次 | 提交 | 内容 |
|---|---|---|
| 范围/回执 | `e7b0a02` | 接收 R3-V2 复核、勘误、R3-V3 范围（等待用户裁定时） |
| P0 | `d41e1d1` | C10 恢复写屏障/回滚原子性 + C11 批准失效/重批一致性 |
| P1 | `f1150c6` | C12 foreground 0/1、C13 network 零/effective、C14 硬约束先于让路、C15 跨入口签到统一 |
| P2 | `628be5b` | C16 剩余披露/MCP 可见性、C17 首启/导入、C19 测试与 release 语义 |
| 勘误 | `67aa8a1` | 保留 R1 release 幂等契约（冲突对 200 `released:null`、不释放）；C19 测试改为断言“不误释放+正确释放” |

- **全量测试（干净 HEAD `67aa8a1`）**：`go test -mod=readonly -p 1 -count=1 -timeout=900s ./cmd/... ./internal/...` → **exit 0**（38 包 ok）；`go vet ./cmd/arbiter ./cmd/desktop ./cmd/arbiter-mcp ./internal/...` → exit 0；证据 `E:\task-arbiter-r3-v1\evidence\raw\r3v3-full-tests.log`、`r3v3-vet.log`。
- **CI**：run `50139070759`（`67aa8a1`）**success**（quality/security/secret-scan 全绿；03:45 完成）；代码/测试全部在干净提交。
- **未部署**：live `e1e02cd`（R3-V2）；R3-V3 不自动部署，等 C1 复核 + 用户确认。
- 旧 `arbiter-mcp` 进程（53288）未重启；新 MCP 语义已改并单测（见 C16）。

## 1. 已实施候选（对照范围 C10–C19）

### P0

**C10 · C2 恢复原子性/回滚窗口（R2-08）**
- `internal/store/store.go`：新增维护期写屏障 `writeGate`；`Save`/`Update`/`UpdateIf`/`UpdateAlways`/`UpdateWithAudit` 全部取读锁（`Update*` 内部改走 `saveState`，避免嵌套锁）；`internal/store/maintenance.go: WithMaintenance` 取写锁。
- `internal/api/admin/backup.go`：`handleRestore` 把「预检→预备份→替换→迁移→失败回滚」整个放进 `s.Lock()` + `Store.WithMaintenance` 连续互斥区；迁移失败回滚仍在同一维护窗内；回滚失败保留 `preRestoreBackup`/`rollbackError`/人工入口；成功后释放。
- 覆盖：`approve.go` 直接 `Store.Update`（不取服务锁）也会在写屏障等待；`acquire` 的 `UpdateWithAudit` 同样等待；回滚完成前不会确认随后被覆盖的写。
- 测试：`TestR3V3_C10_MaintenanceBarrierBlocksApprovalAndAcquire`（维护窗内 approve/acquire 均不完成；释放后均提交且持久）；`TestR3V3_C10_MigrationFailureRollbackPreservesQueuedApproval`（**主/备内容不同**：备份 1 任务、主库 2 任务；注入 v2 迁移失败→回滚；期间排队 approve 在回滚后成功并持久化，不丢）；既有 `TestR3Fix_C2_RestoreVersionAndRollback`、backup/store 全量回归通过。

**C11 · B5 批准一致性/失效/重批（R2-18）**
- `internal/api/tasks/helpers.go: invalidateStaleApproval`：只在 `status=approved 且 ApprovedAt!=nil 且不新鲜` 时失效——同一 `now`/scope，`approvalFresh` 判定；写 `ApprovalInvalidatedAt`、清空 `ApprovedAt/TTL/scope`，**转为 pending**；done/failed/running/preempted 不因历史 ApprovedAt 被改写。
- `mutate.go acquire`：失效在 `FindTask` 后**最先**执行（早于显式批准检查、状态检查、依赖/冷却/并发/前台/矩阵）；旧批准不再被 `taskExplicit` 当显式授权；依赖/重试冷却提前返回前已失效并持久化。
- 状态分支：失效 pending 保留 `409 reserved_now/pending_reserved`；但独立放行理由（可用时段/manual/预批准等）仍可放行（`R1-04 now_free` 保持 200），不伪造 ApprovedAt；普通 pending 未批准仍 `not approved`。
- `approve.go`：普通 pending 可批；旧版 `approved+失效标记` 兼容重批；审计 `from` 记录真实前态、重批带 `reapproval:true` 与 `approvalInvalidatedAt`；普通重复批准仍 409 `bad_state`。
- 测试：`TestR3V3_C11_InvalidationBeforeEarlyReturns`（重试冷却/依赖阻塞先被挡→时钟回拨 2m 后仍 409，不复活）；`TestR3V3_C11_InvalidatedPendingReapprovalAudit`（失效→pending+marker→state.pending 可见→同 ID 重批→审计 from=pending+reapproval→可领取→重复批准 409→普通首批无 reapproval）；`TestR3V3_C11_ExplicitApprovalNotAuthorizedByExpired`（过期后显式动作 403 `explicit_approval_required`，重批后 200）；`TestR1_04_ApprovalLifetime` 全过。

### P1

**C12 · 单桌面前台排他（R2-02/03；C1 §3.4）**
- `/api/resources`：`foreground>1` 直接 400；`core.EffectiveCapacity` 对 foreground 硬上限 1；`CapacityOf`/`Allocate`/`OverCapacity`/`ShortageBlockers`/state `ResourceSlotsView`/acquire capacity 全部取生效值；`StateResourceView` 也 clamp；`/api/resources` 返回 `effective`。
- 测试：`TestR3V3_C12_SingleDesktopForeground`（API reject 2；legacy 2 → effective 1；两个 manual 前台任务仅一个获租；state slots cap1/used1）。

**C13 · 零容量/有效容量语义（R2-02/03；C1 §3.4）**
- `network`：只有**未配置** key 才兼容旧行为按 1；显式 `network=0` 为真禁用（权重/速率模式均先拒绝 `409 resource_busy, disabled:true`，不发让路）；任务不申请 network 不受影响；signin 永久豁免保留。`/api/resources` GET/POST 返回 `effective`（foreground 上限、按卡自动发现卡键、未配置 network 兼容 1、显式零 0）；`resources_updated` 审计改用 `WithStatePersistAfterAudit` 与状态同事务（失败→整事务回滚/500），detail 带 `before/after/effective`；整表替换语义保留并写入 `docs/API-v1.md`。
- 测试：`TestR3V3_C13_NetworkZeroDisablesAndEffective`（显式 0→effective 0/disabled；恢复 1→可领取；未配置→effective 1/可领取；审计 effective 带 network=0）；`TestR3Fix_A2A3` 等通过。

**C14 · 混合需求硬约束先于让路（R2-42；C1 §3.4）**
- acquire 在任何网络让路前先算整单整数槽位硬约束（`cpuLight` 免槽除外）：`OverCapacity(earlyNeed, earlyCap)` 非空 → 直接 `409 overCapacity`（统一 `overCapacityBody`，无 holders/无任何 `yieldRequested`）；Allocate 兜底复用同 helper。
- 测试：`TestR3V3_C14_MixedOverCapacityNoYield`（网络持有者 P1、可让路；请求者 P0 CPU3+network1 → 409 overCapacity；无 holders；holder 租约无 yieldRequested；纯槽位三例仍通过）。

**C15 · 标题签到跨入口统一（R2-14；C1 §3.3）**
- `core.IsSigninTask(t, titleCompat)` 唯一分类；`core.IsYieldableWith`/`CanPreemptWith(...,titleCompat)`；`priority.Context.SigninTitleCompat`（`apibase.PriorityContext`、forecast ctx 注入 settings）；`ruleengine.queueTaskAction`、`forecast`、`priority.Score`/`CanPreempt`、`requestNetworkYield`、acquire 全部同一口径；`priority.IsSigninTask` 兼容默认 false；`api/tasks.isSigninTask` 委托 core。
- 关闭兼容：标题含“签到”不影响计分/保留时段/预测/规则入队/让路/取租；开启兼容：个人用例恢复并写 warnings/审计；显式 `kind=signin` 重型豁免保留；**`preempt.KillForbiddenReason` 对标题“签到”的保守禁止保留不动**（不削弱强杀保护）。
- 测试：`TestR3V3_C15_SigninTitleCompatYieldAndScoring`（core/priority/API 让路：默认标题持有者可让路→yield_requested；兼容开启不可让路→blocked_by_non_yieldable）；`TestQueueTaskSigninTitleCompat`（规则入队默认 pending/兼容 approved）；`TestForecastSigninWindow`（显式 signin 立即；标题-only 与普通任务一样等窗口）；priority/core 单测更新。

### P2

**C16 · C3 剩余披露 + MCP/消费者语义（R2-31；C1 §3.5）**
- 新增 `internal/apibase/redact.go`：`RedactTitlesDeep` 遮蔽 `title`/`label`/`*Title`（含 `byTitle`/`taskTitle`/`occupantTitle`）；`RedactingResponseWriter` 对非受信桌面的 acquire 响应统一脱敏（holders/blockers/foreground/byTitle/lease title 等），受信桌面保留原文；`handleState` 外部同样走该工具。
- `blockedDetail` 不再拼接任务标题（只按任务 ID/租约/解锁时间）；外部 409 不能从 detail 重新得到原文。
- `/api/state` 外部：`gpuCards` 改为 `{redacted:true}`（不再空数组；空数组=无卡），`cpuTopology/devices` 保持 `{redacted:true}`；`*Title` 递归脱敏（含 `leases[].yieldRequested.byTitle`）。
- `cmd/arbiter-mcp`：`stateField` 返回 `visibility` = `not_disclosed`（redacted 对象，明确“不代表无硬件”）/ `none`（`gpuCards` 空数组）/ `visible` / `unavailable`（字段缺失）；更新 `arbiter_cpu_topology`/`arbiter_gpu_cards` 工具说明；单测 `TestStateSubsetRedactedVsNoHardware`。
- 消费者：`scripts/overnight-digest.ps1` 对 `[redacted]` 标题回退显示任务/租约 ID + “标题未披露”；`scripts/ab_compare.py` 本就忽略 gpuCards；`arbiter-mcp` 旧进程 53288 未重启（外部消费者仍按旧语义/旧代码，需重启/部署后生效）。
- 测试：`TestR3V3_C16_External409AndStateNoRawTitles`（普通不可让路、yield_requested、state byTitle、网络冲突：外部无标记；桌面 holders 保留原文）；`TestR3Fix_C3_ExternalMinimalDisclosure` 更新 gpuCards 断言；`cmd/arbiter-mcp` 全过。
- **未闭合/待产品裁定**：通知（微信/webhook 等外部通道）与诊断包（supportbundle）是否脱敏未改动——按用户默认“先审计后定”；已知 notify 会携带任务标题到配置通道（用户自己的通道/可能外部 webhook）、supportbundle 为本地诊断；本轮未改，保留为 C1 未结项。

**C17 · A2 首版首启/导入语义（R2-02；C1 §4）**
- `internal/store/import.go`：旧档缺 `resources`（或 null）保留 nil（未配置）；显式 `{}` 保持非 nil 空（显式无槽位）；`ImportLegacyInto` 对 nil 调 `ClearResourcesInitialized()`；`EnsureDefaultResources` 首启播种默认容量（只播一次）；显式空/零不回填。
- `cmd/desktop/localmode.go`：显式可写本地首启（`-allow-local-write`）在 `store.Open` 后调用 `EnsureDefaultResources`（与 serve 同一默认容量）；默认只读回退仍不建库/不播种。
- `scripts/package.ps1` README 与 `docs/RELEASE.md` 统一为**首版 = 服务 + 桌面客户端**：先按 DEPLOY-RUNBOOK/deploy.ps1 启服务；无服务且无库桌面退出；便携本地模式 `-allow-local-write` 首启建库+默认容量；不再声称双击自动建库。
- 测试：`TestImportLegacyResourcesMissingVsExplicitEmpty`、`TestOpenLocalStoreWritableFirstRunSeedsDefaults`；store/desktop 全量通过。

**C18 · A1 发行证据绑定（R2-01；C1 §4）**
- 在**干净工作树** `E:\task-arbiter-r3-v1\pkg-67aa8a1`（detached `67aa8a1`，无 `data/`）构建：`package.ps1 -SkipHardcodeCheck`（跳过原因：本机既有 19 处写死路径基线 + `data` ACL；非本轮引入）；产物 `arbiter-0.0.1-dev-67aa8a1-win64.zip`（9,847,775 B，SHA256 `dde4fd92174d3ad04596aabb91aa4563d33f46b1b7c8a321deda7e775b274944`）。
- 实际 ZIP 清单：仅 `arbiter.exe`、`README.txt`；**无 NSIS/installer/uninstall/.nsi、无 .db/data/**；README 检查：service_first=true、allow_local_write=true、no_double_click_claim=true、nsis_excluded=true；`gen-sbom.ps1` 生成 `dist\sbom.json`（CycloneDX 1.5，51 components）。
- **release-checklist（干净工作树 `67aa8a1`，`-AllowUnsigned`，实际 zip + SBOM；03:46）**：verdict **PASS-WITH-WARN**，**pass=7 / warn=1 / fail=0**，commit=`67aa8a1`；worktree/ci/version/changelog/artifacts（SHA256 一致）/sbom（CycloneDX 1.5，51 组件，unknown 0）/nsis-excluded 全部 **PASS**；唯一 WARN = 产物未签名（T65 已知缺口，`-AllowUnsigned` 降级；非本轮引入）。证据：`E:\task-arbiter-r3-v1\evidence\raw\r3v3-release-checklist.json`、`E:\task-arbiter-r3-v1\release\67aa8a1\r3v3-release-checklist.json`。
- 证据：`E:\task-arbiter-r3-v1\release\67aa8a1\`（zip/sha256/README/sbom/checklist）、`r3v3-zip-inventory.json`、`r3v3-package-clean.log`、`r3v3-sbom.log`、`r3v3-release-checklist.json`。
- **未做**：NSIS 实机安装→哨兵→卸载（首版排除 NSIS；仅重启安装器路线时补）；不宣称 R2-01 全部通过。

**C19 · 测试/证据卫生（C1 §4）**
- `get` 拆分：`get` = 普通本机消费者（无桌面头，基线）；`getDesktop` = 受信桌面；既有业务用例改用 `getDesktop`，访问控制/外部披露用例用 `get`；`getWithHeaders` 保留。
- T439–454 修复：15min 取租释放改用自己的 lease，断言 `200 released=id15` 且无残留；16min 仍正常。
- release 冲突对：**保留 R1 幂等契约**（`TestR1_02_ReleaseRound/conflicting_pair`：200 `released:null` 且不释放任何租约）；`TestR3V3_C19_ReleaseMismatch` 断言不误释放 + 正确释放 + 不存在租约幂等；**未引入 409 lease_mismatch**（范围草案中的建议因 R1 已关闭契约撤回，记录为勘误）。
- E2E 证据后续用带 ldflags 构建/校验哈希（见 §2）；release-checklist 在干净工作树+实际 zip 重跑。

## 2. 验收证据

- 全量测试/vet：见 §0；`E:\task-arbiter-r3-v1\evidence\raw\r3v3-full-tests.log`、`r3v3-vet.log`。
- 定向：`go test -run 'TestR3V3_' ./internal/api`（C10–C16/C19 全过）；`internal/core`/`priority`/`ruleengine`/`schedule`/`store`/`cmd/desktop`/`cmd/arbiter-mcp` 全过。
- C18：`r3v3-zip-inventory.json`、`r3v3-package-clean.log`、`r3v3-sbom.log`、`r3v3-release-checklist.json`（PASS-WITH-WARN，7/1/0，commit 67aa8a1，CI 50139070759 success）；产物 `E:\task-arbiter-r3-v1\release\67aa8a1\`。
- 生产：未部署 R3-V3；live `e1e02cd` 保持；回滚材料 `deploy-artifacts/deploy-20261218-023254`。

## 3. 未做 / 沿用未结项（不因本轮关闭）

- A5 成套升级；B7 五分钟审批跨刷新/详情；C1 真换机/活跃租约重核；B6 完整 forecast；NSIS 实机；C3 通知/诊断包边界（按用户默认先审计后定，未改）；显式 `kind=signin` 轻量边界；旧 `arbiter-mcp` 实际运行/重启；R4/推广；R3-V3 部署。
- 生产故障注入未做（仅测试/隔离）；C18 已完成干净版本/CI/实际 zip/SBOM/清单绑定（PASS-WITH-WARN，唯一 WARN 为未签名 T65 已知缺口）；R3-V3 需 C1 复核后才能讨论上线。

## 4. 用户默认决策落地

- B5 失效转 pending（旧桌面 pending 列表可见、可重批；acquire 保留 pending_reserved；free 独立放行）——已实现。
- network 显式 0 真禁用 + effective 读回；foreground 0/1；按卡 effective 读回；整表替换+审计同事务——已实现。
- A2 首版“服务+桌面”说明、import 缺 resources 才播种、显式空保持零、`-allow-local-write` 本地首启播种——已实现。
- batchId 保留+文档“只用不含个人信息的业务 ID”（docs/API-v1.md）；通知/诊断包先审计后定（未改，保留）；显式 kind=signin 重型豁免保留。
- live 保持 e1e02cd + 回滚待命——遵守。
