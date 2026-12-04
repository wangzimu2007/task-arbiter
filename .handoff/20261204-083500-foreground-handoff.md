# 前台接管/接力 P0-P1 交接卡

> 生成：2026-12-04 08:35
> 状态：代码完成、测试通过、已部署；08:42 实机 takeover/handoff/adopt 全通过

## 目标

解决“用户调试完游戏在前台，模型自动化被 foreground 误判挡住，需要关游戏/重启”的问题；同一游戏/窗口可无缝 handoff。

## 已完成

- 用户会话 provider：`adapters.ForegroundWindowNow` + 桌面 1s reporter + `/api/foreground/report`，服务 5s TTL 内存 snapshot；
- 准入拆分：游戏进程存在仅展示，真实前台才参与；`ForegroundKnown`/PID/标题/来源；
- fail-closed：provider 缺失且游戏进程在跑 → `foreground_probe_unavailable`；
- acquire 新增 `foregroundIntent=takeover`、`targetPid`、`handoffFromTaskId`；
- takeover 仅 manual 任务；handoff 原子替换旧 manual 租约；
- 错误码只增 `code`，`wrap-task` 已同步 deny 分类并支持 takeover/targetPid/handoff；
- `arbiter-adopt` 传 targetPid、修重复领养；
- release 非 holder 写审计 `lease_release_by_nonholder`；
- 测试：foreground report/takeover/handoff/unknown fail-closed 全绿。

## 关键命令

```powershell
cd E:\task-arbiter-v2
$env:PATH='E:\Go\bin;'+$env:PATH
go build ./cmd/... ./internal/...
go test -p 1 -count=1 ./cmd/... ./internal/...
```

## 部署

等待 `task-aa70dafc`（08:55 到期）结束；部署脚本会重启服务，不要在 game 任务运行中部署。桌面端必须重建才能运行 provider（源码已构建 sha 996C898C）。

## 坑/限制

- 服务 Session 0 看不到用户前台，provider 必须在桌面进程；
- `wrap-task` 在外部仓库 `E:\Tools\bgi-scan\arbiter-client`，已修改但不在本 repo git；
- takeover 没有单独桌面批准弹窗，靠 manual 任务授权；
- handoff 不杀旧进程；
- release 非 holder 只审计未强制。

## 下一步

1. 用户 game 任务结束后部署 service + desktop；
2. 真机验证：游戏前台无 lease → 普通 409、manual takeover 200；
3. 旧 manual 租约 → handoff → 只留新租约，不重启游戏；
4. 检查 `/api/state.ledger.foreground` 由 provider 提供 PID/标题。
