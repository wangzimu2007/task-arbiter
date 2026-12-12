# 审批矩阵 v3（shadow 观察）

- 日期：2026-12-12
- 状态：**shadow，不 enforce**；`ARBITER_APPROVAL_MATRIX` 默认空 = shadow。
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

- matrix allow 但 status=pending：矩阵比旧规则更严；
- matrix defer 但 status=approved：矩阵比旧规则更松/旧规则放行；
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