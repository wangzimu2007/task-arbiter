# task-arbiter 安全 / 观察 / B 线统一落实计划

> 2026-12-04 13:55；当前 main `4863609`，A 矩阵 shadow 观察起点 12:42。
> 目的：安全 P0 不阻塞影子观察，但阻塞“矩阵默认启用”和 B 线高风险功能。

## 一、总策略

**观察与安全并行，安全内部顺序，启用前串行门禁。**

- **O 线（观察）**：只读、不改行为，持续 7–14 天，可与 S 线并行。
- **S 线（安全）**：顺序做，共享审批/任务/前台代码，避免并行改同一文件。
- **A 线（矩阵启用）**：观察达标 + S1–S4 通过才允许 canary；之前保持 shadow。
- **B 线（功能）**：B4 holder proof 与 S4 合并；B2/B3/B1/B5 在 S1–S4 后按依赖推进。
- **I 线（runtime 集成，P0 发布阻塞）**：runtime 唯一执行网关 + 一个 batch 一个 lease + 工作台 `resource_governor` 停止重复 acquire；优先于 A/B，可与 O 并行。
- **U 线（短时用户授权，P0 UX）**：桌面签发 grant，绑定 batch/资源/TTL/次数；模型只能消费，不能自批；I1 后优先，不替代 S1。

## 二、DAG

```text
O 观察（7-14天，只读，并行）
        │
S1 自批/takeover（完成）
        │
I1/I2 runtime batch lease + governor 去重（P0，优先）
        │
U1–U5 短时用户授权 grant（I1 后，P0 UX；与 S 并行）
        │
S2 provider 身份 ── S3 策略写权限 ── S4 holder proof
        │                               │
        ├──────── L 逻辑体检（S1 后）───┤
        └──────── G1 安全 + G1.6 集成 ──┘
                                   │
                     A 矩阵 canary（O 达标 + G1/G1.5/G1.6）
                                   │
                     B3 两阶段 handoff / B1 agent / B5 UI
                     B2 锁屏/UAC（S1 后可与 S3 并行）
```

## 三、任务清单

### O：观察（并行，read-only）
- O1 持续收集 decision/matrix/task_created 数据；
- O2 补 acquire shadow 落盘/指标（低风险，单独小分支）；
- O3 到 12-11 做差异评审；不足则延到 12-18。

### L：P1 逻辑体检（与 O 并行，S1 后启动）

> 之前这些点散在 A1–A4/O2/S1，没有单列；L 线负责“逻辑一致性”而不是新功能。

- **L1 调用方清单**：审计所有 `ModeAt` / `PolicyAt` / `AdmissionAt` / `decideApproval` 调用点，确保 create/reset/acquire/state/forecast/rules/UI 使用同一语义；列出仍读旧 `mode/foreground` 的路径。
- **L2 影子数据完整性**：create + acquire 都记录 decision；matrix vs legacy diff 可按 decisionId 关联；补观测指标（would-deny、would-allow、差异率）。
- **L3 ApprovalScope 完整性**：批准除 scheduleRevision 外，还要绑 registry 资源/`inputDigest`/任务 scope；登记表或任务范围变化后旧批准失效。
- **L4 展示一致性**：calendar 的 `allowAutomation` 改为真实值；state/UI/forecast 展示 presence/automation/impact；修 legacy `preapproved && !foreground` 的 heavy 放行缺口；impact 补 RAM/CPU 阈值。
- **L5 安全回归测试**：自批/takeover/targetPid=0/provider spoof/release 越权/双驱动用例，作为 G1 的测试证据；不替代 S 线修复。
- **L6 矩阵迁移预检（G1.5 新增）**：
  - 对 registry 全量模拟 legacy vs matrix，列出所有 `legacy allow → matrix ask` 的任务；
  - 每条必须处置：挪出保留段 / 用户批准例外 / 明确拒绝；不允许沉默跳过；
  - `Strata-Weekly`（**周日** 08:40，原声明 model+GPU）资源声明已于 2026-12-04 修正为 **cpu+network / kind=verify，不再占 GPU**；矩阵迁移预检仍需按新画像复核；`NextRun=2026-12-06 08:40` 未变；
  - 检查 fail-closed 写入的 deferred 是否有消费端/告警；**没有就补消费者或改成显式失败告警，禁止“写了没人读”**；这是 G1.5 的硬阻塞；
  - `Strata每周自检` 的 `LastResult=1` 已排查：8080 未运行的旧误报，非真故障；判据修正卡在 `D:\qwen-image-2.1\.handoff\20261204-162721-strata-weekly-judgment-fix.md`；12-06 08:40 前该值仍会显示 1，不代表未修；
  - 矩阵环境变量已核实：Machine/User/Process 均未设置，代码默认 shadow。

**L 门禁**：L1–L4/L6 的缺口有明确结论；L5 回归通过。L 未过，不允许 matrix canary。

### I：runtime 集成（P0，优先于 A/B）

> 目标：runtime 唯一执行网关，`.jobs` 唯一队列；一个 batch 一次 lease；工作台停止自己 acquire。
> 接口方案：`.handoff/20261204-191500-runtime-batch-lease-interface.md`

- **I1（arbiter 契约，已完成 `b6cb949`）**：task/lease 增加 `batchId`、`onBehalfOf`、`maxConcurrent`；batchId 幂等；一 batch 一 lease。
- **I2（runtime 客户端）**：`batch_acquire/renew/hold/release/reconcile`；arbiter 不可达默认 fail-closed；不按每图 acquire。
- **I3（工作台迁移）**：runtime job 禁止 `resource_governor.acquire`；只保留只读 probe；禁止 workbench lease 与 runtime lease 同时存在。
- **I4（验收）**：同 batchId 最多一个 active lease；arbiter down 队列停住；reserved/签到/前台 409 直接生效；重启能 reconcile 孤儿 lease。
- **G1.6**：I1–I4 通过，才允许宣称“arbiter 与守护队列兼容”。

### U：短时用户授权（P0 UX，I1 后优先；不替代 S1）

> 目的：避免“每条对话任务点一次批准”，但模型仍不能自批。
> 只在桌面端由用户手势签发 grant；模型只能消费 grant，不能创建 grant。

- **U1 数据模型/存储**：`grantId`、`scope=batch|gpu`、`batchId`、`resources/vramGB`、`expiresAt`、`maxUses`、`issuedBy=desktop`；内存存储，重启即失效。
- **U2 端点**：`POST /api/approval/grants`、`GET /api/approval/grants`、`POST /api/approval/grants/{id}/revoke`；全部桌面 capability。
- **U3 消费**：`POST /api/tasks` / `/api/acquire` 接受 `grantId`；校验 scope/batchId/资源/次数/过期；匹配则 task 自动 approved，审计 `runtime_batch_grant_used`。
- **U4 安全边界**：grant 不允许 `foreground`/takeover；模型不能签发/延长 grant；过期/撤销立即失效。
- **U5 测试**：桌面签发→batch acquire 免逐条点；非桌面签发 403；跨 batch/超资源/过期/重放拒绝；grant 使用次数正确。
- **G1.7**：U1–U5 通过，才允许把“对话内 GPU 批任务免逐条点”作为正式 UX。

### S：安全 P0（顺序；S1 已完成 04ae7dc）
- **S1（最高）**：MCP 移除 `arbiter_approve`；`/api/approve` 仅桌面/用户手势；`manual/preapproved` 只从桌面/registry 派生；takeover 必须 `targetPid>0` + 真实前台匹配，去掉 targetPid=0 bypass。
- **S2**：`/api/foreground/report` 加 provider token/nonce + pinned desktop + session 校验；或独立会话 agent。
- **S3**：`/api/reserved`、`/api/calendar` 的 automation 修改要求桌面/用户确认；AI 只读。
- **S4**：release/renew/delete 的 holder proof（lease secret + pid/creationTime/session）；先 audit→warn→enforce。
- 每项独立测试、flag/rollback；S1–S4 完成才算 G1。

### A：收尾（观察达标后）
- A1 修 legacy `preapproved && !foreground` 的 heavy 缺口；
- A2 `impact` 补 RAM/CPU 阈值、registry shape enforce；
- A3 calendar `allowAutomation` 改成真实 automation；
- A4 state/UI/forecast 统一读 decision；
- A5 观察达标后 matrix canary → 默认。

> L 线只负责“发现/验证/回归证据”，A1–A4 负责修；不重复做同一件事。L 的结论直接映射到 A1–A4 的验收项。

### B：功能（S 后按依赖）
- B4 holder proof = S4（不重复做）；
- B2 锁屏/UAC：S1 后可并行；
- B3 两阶段 handoff + 用户审批：S1/S4 后；
- B1 独立会话 agent：S2 后；
- B5 UI/双驱动检测/fence：B3/B1 后；
- B6 真实游戏验收：最后，需要用户在场。

## 三·五、已接受的安全例外（发布前复核）

- **ArbiterDeploy 最高权限计划任务**：2026-12-04 用户明确选择“固定部署计划任务”以免 UAC；动作指向用户可写的 `scripts\deploy-elevated.ps1`，保留即常驻提权入口。
- 删除命令：`schtasks /delete /tn ArbiterDeploy /f`；删除后部署回退 UAC。
- **发布前必须复核**：保留还是删除；不允许默认忘记。详见 `.handoff/20261204-223500-deploy-task-security-note.md`。

## 四、门禁与回滚

- **G1**：S1–S4 全部通过 + build/test；未过 G1 不得开 `ARBITER_APPROVAL_MATRIX=1`。
- **G1.5**：L1–L4 有结论 + L5 回归通过；未过 G1.5 不得 matrix canary。
- **G1.6**：I1–I4 通过；未过不得宣称 runtime/守护兼容，也不得开始 A/B 高风险迁移。
- **G1.7**：U1–U5 通过；未过不得把“对话内免逐条批准”作为正式 UX（不影响 S1 基本批准闸）。
- **G2**：观察 ≥7 天且达标；未过 G2 不切矩阵默认。
- 任何安全修复先在分支，默认 shadow/off；回滚 `ARBITER_APPROVAL_MATRIX=off` + 旧二进制。
- 观察期代码修复不改变矩阵默认；数据以 decisionId/矩阵字段标记版本。

## 五、预计节奏

- 12/05–12/06：I1/I2 runtime batch lease + O 继续（最高优先）；
- 12/07–12/08：U1–U5 短时用户授权；S2/S3/S4 同时推进（不同文件）；
- 12/09–12/10：L1–L6 + I3/I4 回归；
- 12/11：G1/G1.5/G1.6/G1.7 + O 首次评审；达标则 matrix canary；
- 12/12–12/18：B2/B3/B1/B5 分批；真实游戏验收需用户在场。

## 六、自动检查点协议

- 计划：`schedule-04e0088c-15ad-42be-b23b-5c2a8e142398`，每日 **00:05 / 12:05 / 18:05** 自动触发；首次 2026-12-04 18:05；共 120 次。
- 每次检查点顺序：
  1. 读本卡、`HANDOFF.md`、最新回执；
  2. 查 `/api/state`、health、leases；
  3. 只做依赖已满足的下一个 I/U/S/L/O/A/B 步骤；I 线优先于 U，U 不替代 S；A/B 最后；
  4. 先修上次失败/未提交项，跑 build/test/BOM/硬编码；
  5. 门禁通过自动推进；未通过记录 blocked，不重复空转；
  6. 只有里程碑、阻塞或需用户决策才汇报；否则继续。
- 硬门禁：**matrix=1 必须 G1+G1.5+G1.6+G2**；B3/B1/B5 必须在 S1–S4 之后；I 线优先于 A/B；U 在 I1 后、G1.7 前不宣称免逐条批准。
- 完成条件：I1–I4、U1–U5、S1–S4、L1–L6、A 观察+canary、B 线、真实游戏验收、发布工程全部完成 → 暂停检查点并交付发布版。
