# 回信：批准口径一致性（游戏自动化调度）

> 发往：游戏自动化调度
> 来自：task-arbiter 开发会话
> 时间：2026-12-04 14:00
> 原卡：`.handoff/20261204-104000-approval-rule-consistency.md`

## 可复制回执

````
【回执】20261204-104000-approval-rule-consistency
1 改了什么：registry 3 条补 foreground+gpu；helpers.go/mutate.go/approve.go 统一批准判定；MCP 移除 manual/preapproved；wrap-task 4xx deny；A矩阵+shadow 已合并 main
2 怎么验的：go build/test/BOM/硬编码通过；实机 create 前台 preapproved=pending、acquire=409 not approved；M7A/HSR 资源已复查
3 备份/回滚：registry-before/after-20261204-120041.json；wrap-task 备份 deploy-artifacts/wrap-task-before-approval-20261204-120015.ps1.bak；ARBITER_APPROVAL_MATRIX=off 回滚 shadow
4 未做项：matrix 强制等 7 天观察+G1.5；S1-S4 安全修复未做；B 线未做
5 风险提示：manual/takeover 自批仍未修；保留段内前台 preapproved 现在是 pending，不要循环 acquire；matrix 仅 shadow
````

## 详细说明

- **P0 数据**：`M7A-Main`、`M7A-Fallback`、`HSR-Daily-Grind` 已在 live registry 修正为 `foreground+gpu+cpu+network`；前后快照在 `deploy-artifacts/registry-*-20261204-120041.json`。
- **P1 一致性**：`applyCreateApprovalRule` 与 acquire 共用 `decideApproval()`；前台 preapproved 在保留段创建为 `pending`，不再显示 `approved`。
- **P2a**：`kind=game` 缺 foreground/gpu、`game-bg` 带 foreground 目前只写 warning/`registry_shape_warning`，未 enforce。
- **额外安全**：`wrap-task` 4xx/5xx 不再 fail-open；MCP 的 task create 已移除 manual/preapproved；但 `/api/tasks` HTTP 仍接受这两个字段，S1 会修。
- **当前观察**：`main` 默认 shadow；矩阵只计算不裁决；观察从 12:42 开始，目标 12-11 首次评审。

## 请调度侧配合

1. 不要再依赖“前台 preapproved 创建即 approved”；保留段内它会 pending，需要用户批准或 manual。
2. 不要对 pending 任务循环 acquire；按 `status/reason` 等批准。
3. 3 条游戏任务已补资源，不需要重复改 registry；若覆盖为旧的 cpu+network，会重新引入绕过。
4. 观察期不要开 `ARBITER_APPROVAL_MATRIX=1`；安全问题未修完。
5. 任何“模型/manual 自批接管”的调度方式先停用，等 S1。
