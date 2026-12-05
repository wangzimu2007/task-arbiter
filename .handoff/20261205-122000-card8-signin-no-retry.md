# 卡 8｜签到被拒且无重试（诊断 + 修复）

> 2026-12-05 12:20；task-arbiter v2
> 来源：`D:\AI\language-rewrite\.handoff\dispatch-20261205\modules\CARD-8-signin-denied-no-retry.md`

## 根因

签到豁免只覆盖了 **create/批准**：`isSigninTask` 在 `decideApproval` 里返回 `approved_signin`，但 `handleAcquire` 后续的：

- `MaxConcurrentTasks` 并发上限；
- `requiresForeground` 前台闸；
- `core.Allocate`（network/cpu 槽位 + 让路）；
- `core.Admit`（探针/账本）

都没有 `signin` 分支。因此 network 槽位被占、或持有者请求让路时，签到任务被 `blocked_by_non_yieldable` / `yield_requested` 拒绝，`wrap-task` 走 deny 分支，命令从未执行。

## 已改

`internal/api/tasks/mutate.go`：

- `signin := isSigninTask(t)` 提前；
- 并发上限：`!signin` 才检查；
- 前台闸：`!signin && requiresForeground(t)` 才检查；
- `core.Allocate` / `core.Admit`：签到跳过；
- 普通任务仍走原有完整闸门。

`internal/api/signin_exempt_test.go`：

- network 槽位被占满时，普通任务仍 409；
- 标题含“签到”的 content 任务仍 200 拿到租约；
- 签到后普通任务仍不能抢槽位。

## 400 复核

用当前 live payload（`Signin-Evening`, `kind=signin`, `resources=cpu+network`, duration 5, P0）复现：

- 当前返回 **200**，任务 approved，`approved_signin`；
- 旧 8 次 400 无法从现有日志回溯 body（wrap-task 只记 `HTTP 400`），且当前不可复现；
- deferred 里 `Signin-Evening-20261204-191246` 是 `kind=signin` + `arbiter-noop.ps1` 的测试记录，不是真实签到脚本。

## 部署完成（2026-12-05 12:15，用户批准）

- `deploy.ps1 -Force`：服务 rebuilt+restarted oldPid=42000 → newPid=29588；桌面 hash `953aada9...`。
- `health.commit=0ae2756`（buildinfo 注入生效），`version=0.0.1-dev`。
- 服务前快照：`arbiter-20261205-121414.db`；部署前 pending=8，部署后 pending=8，未丢。
- live 验证：
  - `CStation-Post` 先占 network：`lease-84dc5953`；
  - 签到 `社区签到-0705` create approved，acquire 成功：`lease-1de984a6`，resources `{network:1}`；
  - 两条均 release，测试 task 删除；`leases=0`。
- 未执行任何真实签到脚本；未补签。

## 未做 / 边界

- 未手动补跑 12-04/12-05 的签到；
- 未改 `daily-checkin` 脚本、未动 schema；
- 未加 wrap-task 自动重试循环（豁免后签到的资源拒绝路径已消除；400 当前不可复现）。

## 测试

- `go build ./cmd/... ./internal/...` 通过；
- `go test -p 1 ./cmd/... ./internal/...` 通过；
- 新增用例 `TestSigninBypassesNetworkSlots` PASS。

## 5 行回执

````
【回执】卡8｜签到被拒且无重试
1 结论：根因=acquire 的并发/前台/Allocate/Admit 四层没有 signin 豁免，只有 create/批准层有；已改 internal/api/tasks/mutate.go
2 依据：12-04 network 0/1、12-05 yield_requested 的 deferred attempts=0；新增测试证明 network 满时普通任务 409、签到仍 200
3 处置：签到跳过并发上限/前台闸/Allocate/Admit；普通任务闸门不变；未补签、未改 daily-checkin/schema
4 未做项：未部署 live（需维护窗口）；Signin-Evening 旧 400 当前不可复现（同 payload 现 200）；未加 wrap-task 重试循环
5 风险提示：签到会按“永不拦截”跳过资源槽位，可能造成 network/CPU 账面超占；只影响 signin，普通任务仍 409
````
