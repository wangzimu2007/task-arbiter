# R3-V3 定向修复与补证范围（待用户裁定）

> 状态：**已按用户裁定实施（2026-12-18）**；实施/验收/勘误见 `docs/R3-V3-IMPL.md`。
> 本文件保留为范围草案（含当时建议；其中 C19 的 `409 lease_mismatch` 已按 R1 已关闭契约撤回，见 IMPL 勘误）。
> 原状态：**范围草案，未启动**；A-1 未改代码、未回滚、未部署、未推广。依据：C1 `20261218_Arbiter_R3V2_FixReview_v1`（有限接收，9 FAIL 尚未全部闭合，暂不放行推广；§3–5 建议 R3-V3）与用户 2026-12-18 转达“整理 R3-V3 定向修复与补证范围，等待用户裁定”。
> 当前生产：`live=e1e02cd`（含 `1e68e4e` 运行时），`main=9c69880`（仅部署文档；运行时与 live 一致）；R1 关闭、矩阵暂停、自动清理仅预览不变。
> 说明：下列 `R3-C10…C19` 是 A-1 为本轮范围拟的候选编号（不是 R2 新编号）；是否关闭以 C1 复核为准。

## 0. C1 结论接收与 A-1 勘误

- **接受** C1 复核结论：原 9 项中 **4 项按原场景接收**（A3/B1/B2/B3）、**4 项原反例改善但相关缺口**（C2/B5/B4/A4）、**C3 原观察部分仍在**；A1 首版排除 NSIS 策略可接受但证据不构成发行放行；A2 便携首启仍有缺口；**不签收“9 FAIL 全部闭合”，不放行推广/R4**。
- **A-1 记录勘误（接受 C1 §4）**：
  1. `docs/R3-V2-FIXES.md`/交付中“9 FAIL 全部修复”仅指“均实施并有 A-1 自测”，**不等于 C1 复核闭合**；后续表述改为“9 项均实施修复；C1 复核 4 接收/4 部分/1 部分仍存，未全部闭合”。
  2. `r3v2-release-checklist.json` 对应 `4118e9a`、strict=false、38 项未提交变更——只能支持当时排除观察，**不是**干净版本/成品放行证明；需干净提交+实际 zip 清单重跑（C18）。
  3. `internal/api/server_test.go` 的 `get` 改桌面请求后，通用测试变成“受信桌面”基线，普通消费者行为被弱化；需拆 `get`（普通）/`getDesktop`（受信），保留普通消费者基线（C19）。
  4. T439–454 15 分钟取租的释放用了外层 30 分钟租约 ID；`release` 对不匹配组合返回 200 `released:null`；免槽断言仍有效，但“释放成功/剩余租约”缺证；需改测试并决定不匹配 release 的契约（C19）。
  5. E2E `health.commit=unknown`（裸构建）；后续 E2E 需用带 ldflags 的构建或校验二进制哈希（C19）。
  6. 桌面未替换：不能把服务端新字段/重批/新采集算法写成桌面已生效；旧桌面/旧 MCP 进程保持原状。
- **生产只读核对（A-1，2026-12-18 02:57）**：`health ok=true commit=e1e02cd pid=43992 uptime=1470s`；`canRun=true, leases=0, pending=0, tasks=757, signinDone=0`；02:33 部署后无 403/409/500/panic 日志；桌面进程 2464、旧 `arbiter-mcp` 53288 运行。C1 认为暂无必须整体回退的事故证据；A-1 同意**暂保留**，回滚材料 `deploy-artifacts/deploy-20261218-023254` 仍在。

## 1. 消费者影响只读审计（生产 DB；提权只读）

- `meta`: schemaVersion=2、`resources.initialized=1`、defaultPolicy=free；`resources` 原值 gpu1/cpu2/network1/foreground1；`rules` 0 条；签到窗口 3 条。
- **标题签到**：`title含“签到”且 kind≠signin` 的任务仅 **1 条**（`task-e8ebcf2f`，`status=done`，kind=content）——无活跃影响；rules=0。B4 当前未影响活跃任务/规则；跨入口不一致仍是潜在风险（C15）。
- **C3 外部最小披露**（已上线）：
  - 受信桌面（进程身份通过）完整；当前桌面进程已启动、无身份失败/403。
  - 旧 `arbiter-mcp.exe`（22:16 启动、未重启）：`arbiter_cpu_topology` 读外部 state 得到 `cpuTopology={redacted:true}`；`arbiter_gpu_cards` 得到 `gpuCards=[]`（易误读为无卡）；`arbiter_state` 任务/租约标题为 `[redacted]`；工具说明未更新（C16）。
  - `scripts/overnight-digest.ps1`：直接读外部 `/api/state` 并打印 `tasks[].title`/`leases[].title` → 现会输出 `[redacted]`（下次运行受影响；C16 消费者适配/说明）。
  - `scripts/ab_compare.py`：对拍时忽略 `gpuCards` 卡字段；`calibrate-durations.ps1` 只用日志/CSV，不受 state 脱敏直接影响；`ArbiterTools.psm1` 仅探活；其余脚本/诊断/通知/支持包在 C16 清单中逐项核对。
  - `batchId` 保留为协议键（C1 认可）；需公告“只写不含个人信息的业务 ID”。
- **结论**：无“生产正在丢数据/误放行”证据；保留 live 合理；需在 C16 处理 MCP/本地脚本/通知/诊断包的消费者语义与产品边界。

## 2. R3-V3 候选（按 C1 §3–5 优先级）

### P0（最先做；C1 标为高优先）

**R3-C10 · C2 恢复原子性/回滚窗口（R2-08）**
- 问题：`handleRestore` 在替换+迁移后释放服务锁，迁移失败再取锁回滚；两锁之间排队的写（含 `approve.go` 直接 `Store.Update`，绕过服务锁）可能已成功提交，随后被按表恢复覆盖。回滚再次 `RestoreWith` 也可能因快照/空间失败。
- 方向：引入**覆盖全部写入口**的恢复期写屏障（store 层或统一写闸；包含 `Store.Update`/`UpdateWithAudit`/`Save` 与直接调用者），让“预检→预备份→替换→迁移→（失败）回滚”处于同一连续互斥区；优先**先把备份在临时副本上迁移成功再替换**，使“替换已提交但迁移失败”不再成为常规路径；保留并明确回滚失败时的 `preRestoreBackup`/`rollbackError`/人工恢复入口；并发期间被延迟的写要么在其后按新状态执行、要么明确拒绝，不能成功后又消失。
- 验收（C1 §3.1）：主库与备份**内容不同**；覆盖旧版迁移失败、预备份失败、替换中断、并发 approve/acquire；成功写入可追踪且不丢失；失败能定位可读预备份；回滚失败有明确结果；不靠同一组任务造快照。
- 风险：定级最高；需故障注入钩子仅测试用，**不得在生产制造故障**。

**R3-C11 · B5 批准校验/失效/重批一致性（R2-18）**
- 问题：`ApprovedAt != nil` 前置判断、后置 `approvalFresh`、当前策略/矩阵、依赖与重试冷却提前返回，多处不同时点/不同范围；过期取租若先被依赖/冷却挡住，旧批准可保留，回拨到正年龄窗口且依赖完成后复活；失效后状态仍 `approved`，桌面 pending 列表/批准入口看不到；审计 `from` 固定写 pending。
- 方向：单一 `approvalState`（同一 `now`、同一 scope）在 acquire 入口先算、先失效、所有闸门共用；在所有可能提前返回（依赖/冷却/并发/前台）之前完成失效判定；失效后把任务转为**可重批的 pending**（推荐：`status=pending` + `approvalInvalidatedAt`；invalidated pending 的 acquire 仍返回 `409 pending_reserved`，保持 R1-04；普通未批准 pending 仍 `not approved`）；或保留 approved + 新 `reapproveRequired` 视图+桌面改造（成本更高）；审批审计记录真实前态/前状态；普通重复批准仍 409。
- 验收（C1 §3.2）：过期后遇依赖阻塞→回拨；范围变化；需要显式批准的动作；旧批准不得承担授权；用户可从原任务找到重批入口、按原 ID 重选期限、刷新一致、审计真实；普通重复批准拒绝不变；真实桌面（或构建的桌面）核验重批入口；不观察时钟变化时也不得声称全面识别。
- 产品默认待确认：**失效转 pending**（推荐，旧桌面 pending 列表即可见）vs 保持 approved 另做 UI。

### P1（高优先）

**R3-C12 · A2/A3 单桌面前台排他（R2-02/03；C1 §3.4）**
- 问题：`/api/resources` 允许 `foreground` 0..1024；设为 2 时两个各占 1 的普通前台任务可能同时获租；单桌面应只有 0 或 1。
- 方向：`/api/resources` 拒绝 `foreground>1`（400，明确提示 0/1）；allocator/acquire 增加硬上限 1（即便旧配置/导入值 >1 也按 1 生效并在读回显示 effective）；`create/acquire` 对两项普通前台同时申请按 1 排他；测试两任务并发（一获租、二被拒）。
- 验收（C1 §3.4）：同桌面两项普通前台任务不能同时获租；读回值与实际一致；0/1 合法、>1 明确拒绝/生效值说明。

**R3-C13 · A2/A3 零容量/有效容量语义（R2-02/03；C1 §3.4）**
- 问题：`networkCap<=0` 在权重模式回退为 1；速率模式另看预算；按卡模式自动发现卡键容量置 1；`/api/resources` 保存值 ≠ 实际生效值；显式零无法普遍禁用；持久化零与实际禁用需区分。
- 方向（推荐）：显式 `network=0` 在权重/速率模式**真正禁用**（去掉非正→1 回退；速率模式 0 亦不启用）；按卡模式明确“自动发现的卡不受 `resources=0` 控制”并在 `GET /api/resources`/state 给出 `effective` 生效值；`foreground` 按 C12；`POST/PUT` 整表替换保持兼容但返回/文档给 `effective`、有效键、读回核对；审计写入失败向调用方报告（或与写同事务）；无法生效的配置明确拒绝并说明（如不支持零禁用的资源）。
- 验收（C1 §3.4）：未配置、显式零、按卡、速率预算三类读回值与实际效果可解释且一致；保留 CPU 显式零行为；不把“0=禁用”推广到未支持资源；测试读回/实际一致。

**R3-C14 · A4 混合需求无效让路（R2-42；C1 §3.4）**
- 问题：网络让路发生在总量/硬约束检查之前；非豁免 CPU3（总量 2）同时网络短缺+可让路持有者时会先写网络 `yieldRequested`，但整单不可满足。
- 方向：在发任何让路请求前，先计算整单硬约束（各资源 需求 > 总容量、不可让路持有者、非豁免冲突等）；不可满足 → 直接 `409`（`resource_busy`/`overCapacity`/`blocked_by_non_yieldable` 按既有语义）且**不写任何让路标记**；仅对可满足的整单发短缺让路；保持纯槽位三例与网络单独让路行为。
- 验收（C1 §3.4）：纯槽位三例继续成立；混合超额申请（CPU3+网络短缺+可让路者）不产生任何 `yieldRequested`/holders 误导；可满足的混合让路只向实际短缺者发；外部执行器不被假定额外行为。

**R3-C15 · B4 标题签到跨入口统一（R2-14；C1 §3.3）**
- 问题：`ruleengine/actions.go`、`priority/priority.go`、`core/policy.go`、`schedule/forecast.go` 以及 acquire/让路仍各自按标题判断；默认关闭兼容时，仅改标题仍影响规则入队、预测、计分、让路资格、不可让路；与直接创建/取租不一致。
- 方向：抽出共享签到分类（`kind=signin`；`settings.signinTitleCompat` 开启时才认标题；显式/可审计），让 ruleengine/priority/policy/forecast/preempt/acquire 全部使用同一分类与设置；默认关闭兼容时 title-only 变化在这些入口结果一致；开启兼容时保留个人用例并写 warnings/审计；显式 `kind=signin` 的重型资源豁免**保留**（现有个人行为；轻量边界另议）；不削弱 `preempt/process.go:626–643` 的保守终止保护。
- 验收（C1 §3.3）：关闭兼容：仅改普通任务标题 → 直接创建、规则入队、预测、计分、让路、取租结果均一致；开启兼容：个人用例保留且可追溯；显式 kind=signin 高资源任务行为不变；preempt 保护不变；生产审计（当前 1 条 done、0 rules）作为回归背景。

### P2（中优先；C1 建议在第三方接入前完成）

**R3-C16 · C3 剩余披露 + MCP/消费者语义（R2-31；C1 §3.5）**
- 问题：普通 409 仍返回占用者/请求者原文标题；`holders`、部分 detail、网络分支、`byTitle`/`taskTitle`/`occupantTitle` 类字段未被递归遮蔽（只匹配 title/label）；`core/types.go`/`preempt` 写入 `byTitle`；MCP 旧工具把“遮蔽”误读为“无卡/无拓扑”；`overnight-digest` 等本地脚本失去标题。
- 方向：对外（非受信桌面）所有 409/state/lease 字段统一脱敏：所有 `*title*` 别名（`byTitle`/`taskTitle`/`occupantTitle`）递归脱敏或从外部响应移除；holders/网络冲突只给 taskId/leaseId/资源/时间解释；受信桌面保持完整；`batchId` 保留+文档“仅业务 ID”；MCP：`arbiter_cpu_topology`/`arbiter_gpu_cards`/`arbiter_state` 区分“未披露/redacted”与“无硬件”，更新工具说明/客户端解析，做实际调用测试（重启新 MCP 或隔离实例）；消费者清单（`overnight-digest.ps1`、`ab_compare.py`、`arbiter-mcp`、通知、supportbundle、诊断）逐一核对并更新；通知/支持包披露边界需产品裁定（推荐：外部 webhook/推送默认不带原始标题；本地诊断包按受信/脱敏说明）。
- 验收（C1 §3.5）：外部与桌面对照覆盖 state、前台拒绝、普通/网络冲突及让路中的租约；合成标题不得从别名/拼接详情重现；仍可按 ID/维度/时间解释拒绝；MCP 能区分未披露与无硬件；不把普通脚本身份拒绝当桌面回归。

**R3-C17 · A2 首版首启/导入语义（R2-02；C1 §4）**
- 问题：zip 含桌面+说明称“双击缺库自动建库”，但无服务时桌面 localmode 默认只读、缺库退出；显式可写也不调用服务端播种；旧档缺 resources 经 import 转空再 Save 会写 `resources.initialized`，之后跳过播种；但不能把既有显式空配置一律改成默认。
- 方向（推荐最小路径）：首版定位为“服务 + 桌面客户端”，包内说明/README/发布文档统一写清服务初始化路径（`arbiter service install`/`deploy.ps1` 或明确的初始化命令），不再承诺双击免服务建库；若产品坚持便携双击首启，则另立桌面 localmode 初始化（需重建/替换桌面，成本更高）；import：缺失 `resources` 字段 → 视为未配置、允许空库播种；显式空对象/显式零 → 保持零；测试两种旧档。
- 验收：首版说明与实际包内容/行为一致；普通用户能按说明完成服务初始化并看到默认容量；旧档缺失/显式零区分可验证；不把显式空配置改成默认。

**R3-C18 · A1 发行证据绑定（R2-01；C1 §4）**
- 问题：release-checklist 记录在 `4118e9a`、dirty 38、非最终包；检查只看 dist 顶层文件名，不证明实际 ZIP 内容/卸载安全。
- 方向：R3-V3 完成后在**干净提交**重跑 `package.ps1` + `release-checklist.ps1`（strict 视签名政策），扫描实际 ZIP 内容不含 NSIS/安装器；`nsis-excluded` 与产物哈希/commit/CI 绑定；保留“首版排除 NSIS”结论；NSIS 实机哨兵仅在重启安装器路线时补；不宣称 R2-01 全部通过。
- 验收：干净版本、实际产物、清单、哈希、CI 一致；发布记录不再引用 dirty 4118e9a 作为放行证明。

**R3-C19 · 测试/证据卫生（C1 §4；横切）**
- 方向：`get` 拆成普通消费者（默认）与 `getDesktop`（受信桌面），保留普通基线；验证 T439–454 释放对象与剩余租约；处理 release 不匹配（建议：指定 `leaseId` 且与 taskId 不匹配 → `409 lease_mismatch`，不静默 200 `released:null`；纯重复/不存在语义另定并测试）；E2E 使用带 ldflags 的二进制并校验 `health.commit`/hash；`r3v2` 证据/版本说明纠错；release-checklist 干净重跑。
- 验收：普通/桌面请求类别明确；免槽/释放证据完整；不匹配 release 不再静默成功；E2E 可溯源到提交。

## 3. 明确不在 R3-V3（沿用未结项；不因本轮关闭）

- A5 成套升级/中断/回退（无隔离 VM，仍 BLOCKED）；B7 五分钟审批跨刷新/详情交互；C1 真换机与活跃租约重核；B6 完整预测；NSIS 实机安装→哨兵→卸载（A1 仅重启安装器路线时）；C3 通知/诊断包若产品裁定后移；显式 `kind=signin` 轻量边界；R4/推广；矩阵/自动清理/R1 边界。
- 生产故障注入一律不做；所有故障注入限隔离环境/测试钩子。

## 4. 建议批次与工作量（agent 墙钟，待用户裁定后细化）

| 批次 | 内容 | 预计 |
|---|---|---|
| B1（P0） | C10 恢复原子性/回滚 + C11 批准一致性/重批 + 故障注入/桌面核验 | 3–5h |
| B2（P1） | C12 单桌面 + C13 零容量/effective + C14 混合让路 + C15 跨入口签到统一 | 4–6h |
| B3（P2） | C16 剩余披露/MCP/消费者 + C17 首启/导入 + C18 发行证据 + C19 测试卫生 | 3–4h |
| 收尾 | 全量测试/vet/build、CI、隔离 E2E、证据/回执、交 C1 复核 | 2–3h |

- 顺序：先 P0（C2/B5），再单桌面，再 B4/混合/C3；若 P0 发现“成功写入丢失/批准目标或期限不一致/前台并发误放”，按 C1 §5 停止对应验收、不进入下一批。
- 部署：R3-V3 默认**不自动部署**；是否上线等 C1 复核 + 用户确认（或按用户新裁定）；生产保持 live `e1e02cd`，回滚材料保留。

## 5. 需要用户裁定

1. **是否启动 R3-V3 / 范围**：① 全量按推荐（P0→P1→P2；推荐）；② 仅 P0（C10+C11）；③ P0+P1 核心（C10–C15，不含 C16–C19 的发行/首启/证据）；④ 暂不启动（保留 live、观察/待命/如需回滚）。
2. **产品默认**（启动时）：① 按推荐默认（B5 失效转 pending；network 显式 0 真禁用+effective；A2 首版服务+桌面说明+import 修正；batchId 保留；通知/诊断包先审计后定；显式 kind=signin 重型保留）；② 逐项先确认；③ 其他（请指出）。
3. **当前 live**：① 保持 `e1e02cd` + 回滚材料待命（C1 认为暂无必须回退证据；推荐）；② 立即回滚 `07b9d63`；③ 其他。

## 6. 参考

- C1 评审：`D:\AI\GPT-EXCHANGE\OUTBOX\GPT_TO_DSH\20261218_Arbiter_R3V2_FixReview_v1.md`
- 生产只读审计：`E:\task-arbiter-r3-v1\evidence\raw\r3v2-review-consumer-audit.json`
- 部署记录：`.handoff\20261218-0240-R3-V2部署.md`；修复记录：`docs\R3-V2-FIXES.md`
- 回滚材料：`E:\task-arbiter-v2\deploy-artifacts\deploy-20261218-023254`
