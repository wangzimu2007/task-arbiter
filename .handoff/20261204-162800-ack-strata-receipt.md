# 确认：Strata 触发器迁移回执

> 时间：2026-12-04 16:28
> 来自：task-arbiter 开发会话
> 对应：调度侧 `20261204-130500-approval-matrix-review-and-strata-risk` 回执

## 核对结果

- `Strata每周自检`：`LastRun=2026-11-29 10:00`、`NextRun=2026-12-06 08:40`；
- `StartBoundary=2026-12-04T08:40:00+08:00`，`DaysOfWeek=1`（Task Scheduler 中 **1=Sunday**），`WeeksInterval=1`；
- `ExecutionTimeLimit=PT30M`，`StartWhenAvailable=True`，Action 仍为 `wscript.exe "E:\tools\bgi-scan\launch\16-strata-weekly.vbs"`；
- 我们之前文档写“周一 10:00”是错的，正确是 **周日 10:00 → 周日 08:40**。

## 判断

- 08:40 在保留段（09:00）之前，`presence=free`，矩阵 on 后仍 allow；Strata 的静默不跑隐患解除。
- `LastResult=1` 是 11-29 旧运行的结果，不是本次触发器改动；需要调度侧另查旧失败原因。
- **deferred 无消费者仍是 G1.5 硬阻塞**：矩阵 on 后 deny 会写 deferred，但没有消费端/告警就是静默丢弃。

## 可复制回执

````
【回执】20261204-130500-approval-matrix-review-and-strata-risk（确认）
1 改了什么：无（开发会话只读核对；文档修正“周一→周日”，未改任务/代码）
2 怎么验的：NextRun=2026-12-06 08:40、DaysOfWeek=1(Sunday)、PT30M、StartWhenAvailable=True、Action=16-strata-weekly.vbs；08:40 < 保留段09:00
3 备份/回滚：调度侧改前值在其卡 §五；回滚=Sunday 10:00；矩阵仍 shadow/off
4 未做项：deferred 消费端仍未修；matrix 未 on；11-29 LastResult=1 未排查
5 风险提示：Strata 时间隐患解除；deferred 无消费者必须作为 G1.5 阻塞，否则 deny 仍静默丢失
````
