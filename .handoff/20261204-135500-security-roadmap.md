# task-arbiter 安全 / 观察 / B 线统一落实计划

> 2026-12-04 13:55；当前 main `4863609`，A 矩阵 shadow 观察起点 12:42。
> 目的：安全 P0 不阻塞影子观察，但阻塞“矩阵默认启用”和 B 线高风险功能。

## 一、总策略

**观察与安全并行，安全内部顺序，启用前串行门禁。**

- **O 线（观察）**：只读、不改行为，持续 7–14 天，可与 S 线并行。
- **S 线（安全）**：顺序做，共享审批/任务/前台代码，避免并行改同一文件。
- **A 线（矩阵启用）**：观察达标 + S1–S4 通过才允许 canary；之前保持 shadow。
- **B 线（功能）**：B4 holder proof 与 S4 合并；B2/B3/B1/B5 在 S1–S4 后按依赖推进。

## 二、DAG

```text
O 观察（7-14天，只读，并行）
        │
S1 自批/takeover 入口收口 ── S2 provider 身份 ── S3 策略写权限 ── S4 holder proof
        │                                               │
        └────────────── G1 安全门禁 ───────────────────┘
                                   │
                     A 矩阵 canary（需 O 达标 + G1）
                                   │
                     B3 两阶段 handoff / B1 agent / B5 UI
                     B2 锁屏/UAC（S1 后可与 S3 并行）
```

## 三、任务清单

### O：观察（并行，read-only）
- O1 持续收集 decision/matrix/task_created 数据；
- O2 补 acquire shadow 落盘/指标（低风险，单独小分支）；
- O3 到 12-11 做差异评审；不足则延到 12-18。

### S：安全 P0（顺序）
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

### B：功能（S 后按依赖）
- B4 holder proof = S4（不重复做）；
- B2 锁屏/UAC：S1 后可并行；
- B3 两阶段 handoff + 用户审批：S1/S4 后；
- B1 独立会话 agent：S2 后；
- B5 UI/双驱动检测/fence：B3/B1 后；
- B6 真实游戏验收：最后，需要用户在场。

## 四、门禁与回滚

- **G1**：S1–S4 全部通过 + build/test；未过 G1 不得开 `ARBITER_APPROVAL_MATRIX=1`。
- **G2**：观察 ≥7 天且达标；未过 G2 不切矩阵默认。
- 任何安全修复先在分支，默认 shadow/off；回滚 `ARBITER_APPROVAL_MATRIX=off` + 旧二进制。
- 观察期代码修复不改变矩阵默认；数据以 decisionId/矩阵字段标记版本。

## 五、预计节奏

- 12/05–12/08：S1/S2 + O 继续；
- 12/09–12/10：S3/S4 + 回归；
- 12/11：G1 + O 首次评审；达标则 matrix canary；
- 12/12–12/18：B2/B3/B1/B5 分批；真实游戏验收需用户在场。
