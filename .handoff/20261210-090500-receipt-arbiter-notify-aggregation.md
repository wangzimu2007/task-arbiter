````
【回执】arbiter：失败通知按任务聚合
1 改了什么：relay 新增失败通知聚合：taskId 优先、标题兜底；30 分钟窗口内首条发送、后续 folded；到期补发一次摘要；保留 sent/skipped/failed 语义
2 怎么验的：go test -p 1 ./cmd/... ./internal/... 全绿；新增 relay_aggregate_test + notify_relay_test 集成用例；同 taskId 第二条返回 skipped/aggregated，不同 taskId 不误折叠
3 备份/回滚：提交 bae6540；回滚 git revert bae6540；当前线上仍是 3292e0e，未部署
4 未做项：未部署：access.canRun=false（保留时段）；notify.py 仍未发 taskId，靠标题兜底；未做真实渠道 E2E
5 风险提示：聚合状态仅内存，重启丢 pending；标题兜底可能把同名不同任务合并；摘要只在窗口到期发一次
````
