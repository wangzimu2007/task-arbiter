````
【目标工作区】E:\task-arbiter-v2
【回执】arbiter｜死持有者租约提前回收 + 阻塞文案修正
1 改了什么：新增 core.ReapDeadHolders：未到期但 HolderPID 已死的租约在 acquire 前/60s tick 提前回收（ProcessReport.root 仍活则保留）；死 holder 的 release 放宽到未到期；blocked_by_non_yieldable 改为按真实 blocker 卡名/资源/任务/租约/到期时间生成，去掉 cardDecision.Key 猜卡与“可用 1/1”矛盾文案。
2 怎么验的：全量 go test -p 1 ./cmd/... ./internal/... 退出 0；only-new=0；live 部署 c9ffba1；事故租约 lease-6c3b1494 于 03:14:25 被 lease_reaped_dead_holder 回收，task-bf4315a5 转 failed，leases=0；新增核心/接口/文案回归测试通过。（证据：E:\task-arbiter-v2\internal\core\lease.go; internal\api\tasks\holder_guard.go; internal\api\tasks\mutate.go; internal\api\tasks\reap.go; cmd\arbiter\main.go）
3 备份/回滚：git revert c9ffba1；回滚后 live 退回前序版本；本次只改 E:\task-arbiter-v2，未改 B 脚本/计划任务。
4 未做项：未清理历史 37 个 approved 任务；未改 bgi-scan/wuwa 脚本与计划任务；未加桌面豁免后门；未强制删除任何 live 租约（靠新 reap 自动回收）。
5 风险提示：提前回收依赖 HolderPID 判活 + ProcessReport.root 辅助；极端 PID 复用可能保留死租约（不会误放活）；audit 写在 acquire 事务内，DB 写失败时旁路记录可能缺失。
````
