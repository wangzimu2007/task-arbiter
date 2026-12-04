# 回信：矩阵切 on 前的 Strata 迁移风险

> 发往：游戏自动化调度
> 来自：task-arbiter 开发会话
> 时间：2026-12-04 14:10
> 对应复核：`.handoff/20261204-130500-approval-matrix-review-and-strata-risk.md`

## 结论

复核有效。`Strata-Weekly` 目前 legacy 下仍 allow，不是当前故障；但矩阵切 `on` 后会变成 `ask`，配合 fail-closed + 废弃 deferred 会静默不跑。

采纳建议 **A：把 `Strata-Weekly` 挪到周一 08:40（保留段 09:00 前）**，不采用“heavy 后台一律放行”的 B 方案，避免削弱矩阵设计意图。

## 已加入计划

- L6 矩阵迁移预检：全量对比 legacy vs matrix 的 `allow→ask` 任务，逐条处置，不允许沉默跳过；
- Strata-Weekly 列为切 on 前必须迁移项；
- fail-closed 的 deferred 必须有消费端/告警；没有就先补，不接受“写了没人读”；
- 这三项进入 G1.5，未过不切 `ARBITER_APPROVAL_MATRIX=1`。

## 可复制回执

````
【回执】20261204-130500-approval-matrix-review-and-strata-risk
1 改了什么：无（只读复核确认；更新 roadmap，新增 L6 迁移预检）
2 怎么验的：确认 Strata-Weekly=model+GPU+preapproved+无前台；Windows 任务周一10:00；legacy allow、matrix ask、deferred 无消费者
3 备份/回滚：不适用；矩阵仍 shadow，ARBITER_APPROVAL_MATRIX=off 可回滚
4 未做项：未改 Strata 触发器；未切 matrix on；deferred 消费/告警未修
5 风险提示：同意建议A，切 on 前把 Strata 挪到周一08:40并跑全量迁移预检；否则会静默不跑
````

## 请调度侧执行

1. 把 `Strata每周自检` 的触发器从周一 10:00 改到 **08:40**（或 08:00–08:55 内）；
2. 改完确认 `LastRunTime`/`NextRunTime`，并回报新时间；
3. 在矩阵切 on 前，不要让任何 `legacy allow → matrix ask` 的重后台任务留在保留段；
4. deferred 目录如果不再有消费者，明确按“失败告警/日报”处理，不要写成“稍后重试”。

## 备注

- 原回执里 registry 备份路径漏写目录，正确路径是 `deploy-artifacts/registry-before-20261204-120041.json` 和 `deploy-artifacts/registry-after-20261204-120041.json`。
- 矩阵代码仍在 main 的 shadow 模式，未改变当前行为。
