# WIP：三层准入矩阵（不并入 main）

> 分支 `wip/approval-matrix-20261204`；基于 `57557a1`。
> 状态：实现+全量测试通过；**未合并、未部署**。

## 内容

- `core.Block/Window` 增加 `automation`（inherit/open/light/ask/closed）；
- `Timetable.AdmissionAt` + 重叠块 automation 保守裁决；
- `resolveMatrix(presence, automation, impact, fresh)` 三层纯函数；
- `taskImpact`：foreground/heavy/light；
- calendar/reserved 写入支持可选 automation，旧请求保持原值；
- matrix 默认关闭：`ARBITER_APPROVAL_MATRIX=1` 才启用；默认仍走 A 线旧行为；
- 测试 `TestResolveMatrix`、`TestApprovalScope...`、全量 build/test/BOM/硬编码通过。

## 未做/风险

- 未做 automation 数据观察（flag 默认关）；
- 未接入 UI，未做指标；
- 未合并 main、未部署；
- 观察完成后再决定是否合并，并先开启 shadow/较小范围。

## 合并前置

1. 线上影子 decision 数据（presence/impact/automation）积累；
2. 在测试环境设 `ARBITER_APPROVAL_MATRIX=1` 跑真实任务；
3. 对比 create/acquire 决策差异，确认无回归；
4. 再切默认值并合并。