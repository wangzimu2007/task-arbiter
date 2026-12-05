# 卡 9｜超占可见 + deferred 消费 + 测试探针清理

> 2026-12-05 13:05；task-arbiter v2
> 来源：`D:\AI\language-rewrite\.handoff\dispatch-20261205\modules\CARD-9-overcommit-observability-retry.md`

## A. 超占可观测

- `GET /api/state` 并列新增 `slots: { "<资源>": {capacity, used, free} }`，覆盖 cpu/network/foreground/gpu 等 `resources` 键；`resources` 原样保留。
- 实现：`internal/apibase/gpucards.go::ResourceSlotsView`，复用 state 已算出的 resource view，避免重复探测。
- 签到豁免时若 `used+need > capacity`：
  - 服务日志 `[WARN] signin bypass: <title> over commit <res> (used N / cap M)`；
  - 审计事件 `signin_overcommit`（taskId/title/resource/need/used/capacity）。
- 定点测试 `TestSigninBypassesNetworkSlots`：network 被占后签到 acquire 成功，`slots.network={cap:1,used:2,free:0}`，审计有 `signin_overcommit`；普通任务仍 409。

## B. deferred 消费 / attempts

- `wrap-task.ps1`：
  - acquire 重试循环每轮 `$attempts++`；
  - `Write-Deferred` 接收 attempts，写回真实次数（不再固定 0）；
  - 真实执行成功且非 yielded 时 `Clear-Deferred $Task`，清掉同任务旧 deferred；
  - DryRun/失败不清，避免误消费。
- 重试上限沿用 `AcquireTimeoutMin` 的 acquire deadline，没有无限重放。
- **边界说明**：没有新增独立后台 daemon；消费路径是“下一次同任务重跑（计划任务）成功 → 清理旧 deferred”。当前签到 gate 拒绝已被卡 8 豁免消除，未来 deferred 主要来自非闸门失败。

## C. 清理 pending 测试探针

已按名单删除 8 条，删除前后核对 status=待批准，未碰真实任务：

`foreground-probe-does-not-run` / `fg-probe` / `fg-optional-probe` / `fg-required-probe` /
`probe-no-foreground` / `probe-with-foreground` / `verify-fg-attribution` / `verify-fg-2`

结果：`pending 8 → 0`，`leases=0`。

## D. skill 文档

本卡 D 条未改全局 skill；建议在 `task-arbiter` skill 记一条：建任务传 `preapproved/manual` 不生效，批准源是 registry 的 `preapproved`。已写入本卡，待 skill 维护者合并。

## 验证

- `go build ./cmd/... ./internal/...` 通过。
- `TestSigninBypassesNetworkSlots` PASS（含 slots/audit 断言）。
- `TestStateSnapshotConcurrentLoadWritesP95` 单独复跑 PASS（A 初版重复调用 `StateResourceView` 曾导致 T80 超时，已复用同一份 resource view 修复）。
- 全量测试仍有两个 TempDir cleanup 竞争（`TestAppCreateTaskBindings` / `TestS1NonDesktopManualIgnored`），隔离复跑均 PASS；不是本次逻辑失败。
- wrap-task BOM/Parser 通过；bgi-scan 仅提交 `wrap-task.ps1`。

## 提交

- arbier：`9880a51`（state.slots + signin overcommit WARN + 测试）
- bgi-scan：`30eb043`（wrap-task attempts/清理）
- wrap-task 备份：`arbiter-client/wrap-task.ps1.bak-20261205-125320`

## 部署（2026-12-05 13:00，用户批准）

- `deploy.ps1 -Force`：服务 rebuilt+restarted，pid 41088，桌面 hash `953aada9...`。
- `health.commit=944aa98`；live `/api/state.slots` 已出现。
- live 验证：CStation-Post 占 network 后签到 acquire 成功；`slots.network={capacity:1,used:2,free:0}`；审计 id 373 `signin_overcommit`；释放后 used=0，`leases=0`、`pending=0`。
- 未执行真实签到命令；未补签。

## 5 行回执

````
【回执】卡9｜超占可见 + deferred 消费
1 改了什么：state 并列新增 slots；签到超占写 WARN+signin_overcommit 审计；wrap-task attempts 真递增+成功清理 deferred；删除 8 条 pending 探针
2 怎么验的：TestSigninBypassesNetworkSlots 断言 slots.network=2/1/free0 且有审计；wrap-task BOM/Parser 通过；pending 8→0；go build 通过
3 备份/回滚：arbiter 9880a51、bgi-scan 30eb043；wrap-task 备份 .bak-20261205-125320；无 schema 变更
4 未做项：arbiter 未部署，slots 未 live；没有独立 deferred daemon（下一次同任务重跑成功才清理）；D 的 skill 文档未合并
5 风险提示：slots 是只增字段，老客户端忽略；签到仍会超占（这是有意豁免），超占可见但不阻断；重试受 acquire deadline 限制，不会无限重放
````
