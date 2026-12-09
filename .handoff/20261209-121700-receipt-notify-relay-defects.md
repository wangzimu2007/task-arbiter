````
【回执】notify relay 三缺陷修复｜arbiter 域代做
1 改了什么：去重仅成功后 MarkSent（manager 每次唯一 DedupeKey）；策略跳过改 200 skipped；ProgramData ACL 改为 SYSTEM/Admin/活动登录用户，无 BUILTIN\Users
2 怎么验的：relay 单测绿；live info HTTP200 skipped；无/错 token 401；notify.py --test exit0；run-report -DryRun exit0；notify-run failed exit0；icacls Users 命中 0 且 cap 可读
3 备份/回滚：代码提交 f6bbbd2 / 3292e0e；ACL 可用 deploy.ps1 重建，无数据删除
4 未做项：bgi-scan 调用方尚未把 skipped 当非失败（调度域另议）；限流/去重仍内存态
5 风险提示：active console user 变化时 ACL 可能需重算；info 低于渠道门槛返回 200 skipped，旧调用方会记失败
````
