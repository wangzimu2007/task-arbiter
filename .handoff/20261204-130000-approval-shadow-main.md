# A 线：合并 + shadow 观察（main）

> 2026-12-04；`wip/approval-matrix-20261204` 已合并 main。
> 模式：`ARBITER_APPROVAL_MATRIX` 空=shadow（默认），off=legacy，1/on=matrix 强制。
> shadow 只计算矩阵，旧路径继续裁决；行为不改变。

## 当前

- main 合并提交；全量 build/test/BOM/硬编码通过。
- shadow 决策字段：`decision.matrix{allow,effect,code}`；`task_created` 审计含 matrixEffect/matrixCode。
- 观察窗口：从部署后开始，建议 7 天（保守 14 天）。
- 回滚：`ARBITER_APPROVAL_MATRIX=off` 即回到纯旧规则；再部署旧版本。

## 观察门槛

- 覆盖完整周（含周末）；
- ≥200 create/acquire，≥20 前台/≥20 heavy-light 边界；
- 所有 matrix vs legacy 差异可解释；0 条“matrix allow 但 legacy deny”的前台/GPU 危险差异；
- 无 approved→acquire 409、无双跑/漏跑；
- 最后修改后稳定 ≥3 天。

## 下步

- 观察期发现问题直接在 main 修，但默认仍 shadow/off，不切强制；
- 达标后再开 `ARBITER_APPROVAL_MATRIX=1` 小范围 canary，再考虑默认。