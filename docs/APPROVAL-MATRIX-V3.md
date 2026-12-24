# 审批矩阵 v3（shadow 观察）

> **已退役（2026-12-24，用户确认不再保留）**：矩阵 v3 的规则、`ARBITER_APPROVAL_MATRIX` 开关、影子计算/审计写入（`matrixEffect`/`matrixCode`/`approval_matrix_acquire_shadow`）已从产品移除；正式审批继续按原规则执行。历史审计事件/观察数据不删除。**本文仅作历史设计与观察记录，不再描述当前行为。** 退役记录：`.handoff/20261224-1245-退役审批矩阵v3.md`。

- 日期：2026-12-12
- 状态：**shadow，不 enforce**；`ARBITER_APPROVAL_MATRIX` 默认空 = shadow。
- **2026-12-17 用户决策（暂停 / 转 R2 候选）**：审批矩阵 v3 调整为**待验证技术候选**；**维持现有 shadow，正式审批机制继续使用**；**暂停矩阵规则开发、观察字段扩充、专项回放开发及 enforce 上线**；保留现有代码、观察数据与复核结论（不删除、不切换）；纳入 **R2 Arbiter 通用化审查**，重新评估实际必要性/收益/复杂度/维护成本与更简单替代方案（可保留/简化/替换/退役）；已发现的来源归因、前台授权等问题保留记录，若独立影响正式机制另行评估、不与矩阵上线绑定。决策记录：`.handoff/20261217-2115-矩阵暂停决策.md`；Codex 复核：`20261217_Arbiter_ShadowMatrix_Review_v1.md`（keep_shadow / enforce_ready=false）。
- 代码：`internal/api/tasks/helpers.go`，决策写入 `task_created` 审计。

## v3 输入

| 字段 | 取值 |
|---|---|
| presence | free / busy |
| automation | inherit / open / light / ask / closed |
| impact | foreground / gpu-exclusive / gpu-shared / network-stream / network-bulk / io / light |
| source | desktop/manual / trusted-preapproved / scheduler / api/self-report |
| priority | P-1 / 其他 |
| fresh | 60 分钟/TTL 内批准 |

## v3 规则

1. `desktop/manual`、`P-1`、`trusted-preapproved` → allow（人工逃生口）；
2. `automation=closed` → ask；
3. `automation=open` → allow；
4. free + inherit → allow；
5. fresh → allow；
6. `automation=background`：
   - foreground → ask；
   - gpu-exclusive / network-stream / network-bulk → ask；
   - gpu-shared / io / light → allow；
7. busy + inherit/light：light → allow；
8. 其余 → ask。

注意：v3 仍不消费 `preapproved` 的客户端自报；source 的 trusted-preapproved 是服务端派生标记，后续需要收紧来源校验。

## 观察字段

`task_created` 审计 detail 现在包含：

- `policyRevision=approval-v3`
- `presence/automation/impact`
- `priority/sourceClass`
- `matrixEffect`（allow/defer）、`matrixCode`
- `decisionCode/decisionSource`

观察方法：按 `policyRevision=approval-v3` 统计 `task_created`，对比 `matrixEffect` 与最终 `status`：

- **方向校正（2026-12-17，Codex 复核指出原文写反）**：按 v3 would-be effect 相对旧规则——
  - matrix allow 但 status=pending：**矩阵更松**（旧规则拦、矩阵会放行）；
  - matrix defer 但 status=approved：**矩阵更严**（旧规则放行、矩阵会拦）。
- 按 impact/source 分组，重点看 P-1、trusted-preapproved、gpu-exclusive、network-stream/bulk。

## 观察窗口

建议 7–14 天；期间保持 shadow，不切 `on`。满足以下再评估 enforce：

- 至少覆盖一次工作日保留段、周末自由段、校历假期；
- 差异样本有逐条原因，P-1/预批准无误伤；
- 明确回滚开关（改回 `shadow`/`off` 并重启）。

## 缺口补全（2026-12-12）

- `core.Task.preapprovedSource`：服务端派生 `registry:*` / `desktop` / `grant`；v3 只把这些视为 trusted-preapproved，历史无来源任务按 self-report。
- acquire 侧新增 `approval_matrix_acquire_shadow` 审计：每次 acquire 记录 would-be effect/code/impact/source/priority，不改裁决。
- 观察时同时看 `task_created` 与 `approval_matrix_acquire_shadow`，按 `policyRevision=approval-v3`/`effect` 统计。
