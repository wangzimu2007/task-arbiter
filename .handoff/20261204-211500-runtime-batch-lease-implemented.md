# CARD-3 实现回执：runtime batch lease

> 2026-12-04 21:15；task-arbiter v2
> 代码提交：`b6cb949`
> 来源卡：`D:\qwen-image-2.1\.handoff\dispatch-20261204\modules\CARD-3-arbiter-batch-lease.md`

## 已完成

- `core.Task`/`core.Lease` 增加并回显：`batchId`、`onBehalfOf`、`maxConcurrent`、`estimatedItems`；
- `/api/tasks` 接受/保存上述字段；`batchId` 非空时 create 幂等，重复返回同一 task，不重复建任务；
- `/api/acquire` 支持 `batchId`：
  - task 的 batchId 不匹配 → `409 batch_mismatch`；
  - 已有活跃 lease → 返回同一 task/lease（`idempotent=true`），资源不重复占；
  - task 处于 running 但无活跃 lease → `runtime_batch_lease_lost`；
- batch 任务在 pending 时 acquire → `blocked_by_arbiter_approval` + `desktopCapabilityRequired=true`；
- `/api/renew`、`/api/release` 可选 `batchId` 校验；renew 支持 `hold:true`（仅审计 `held`，不新增 hold 端点）；
- 审计事件：`runtime_batch_lease_acquired`、`_renewed`、`_held`、`_released`、`_lost`（lost 在 running 无 lease 时）；
- 老调用方不传 batchId 的行为不变。

## 测试证据

```text
go test ./internal/api -run 'TestRuntimeBatchLeaseIdempotency|TestRuntimeBatchDifferentIDs' -count=1 -v
=== RUN   TestRuntimeBatchLeaseIdempotency
--- PASS: TestRuntimeBatchLeaseIdempotency (0.07s)
=== RUN   TestRuntimeBatchDifferentIDs
--- PASS: TestRuntimeBatchDifferentIDs (0.02s)
ok  	github.com/wangzimu2007/task-arbiter/internal/api	0.267s
```

覆盖：

- 同 batch 重复 create → 同一 task，task 数量 1；
- 同 batch 重复 acquire → 同一 lease，活跃 lease 数量 1；
- 不同 batch → 不同 task；
- reserved 未批准 → `blocked_by_arbiter_approval` + `desktopCapabilityRequired`；
- 桌面批准后 acquire 成功；
- 错误 batchId 的 acquire/renew/release → `batch_mismatch`；
- renew/hold/release 审计可查。

全量门禁：`go build ./cmd/... ./internal/...`、`go test -p 1 ./cmd/... ./internal/...`、BOM、硬编码全部通过。**未重启服务、未部署、未动运行中任务。**

## 未做 / 说明

- 未实现 runtime 侧 `batch_acquire/renew/release`（不在本卡边界）；
- 未改工作台 `resource_governor`；
- 未实现 `hold` 端点（按卡：hold 是 runtime 本地状态；当前 renew `hold:true` 只做审计/续租）；
- 未实现 DB 唯一索引；幂等通过单写者状态锁内的 batchId 扫描，当前规模足够；
- 重复 acquire 会为同一 lease **重新签发 reportToken**（旧 token 失效）；runtime 需用最新响应 token；
- 未部署，生产服务仍运行旧版本。

## 5 行回执

````
【回执】CARD-3-arbiter-batch-lease
1 改了什么：task/lease 增 batchId/onBehalfOf/maxConcurrent/estimatedItems；create/acquire batchId 幂等；renew/release 校验；batch 批准状态与审计；commit b6cb949
2 怎么验的：go test ./internal/api -run 'TestRuntimeBatchLeaseIdempotency|TestRuntimeBatchDifferentIDs' -count=1 -v → 两用例 PASS，同 batch 重复 acquire 返回同一 lease，active lease=1；全量 build/test/BOM/硬编码通过
3 备份/回滚：代码可 git revert b6cb949；新字段全 omitempty，旧客户端不传 batchId 行为不变；未改生产数据/服务
4 未做项：runtime/工作台调用点、hold 端点、DB 唯一索引、部署；按卡边界不做
5 风险提示：重复 acquire 会重新签发 reportToken（旧 token 失效）；幂等靠状态锁内扫描 batchId；未部署，需 runtime 侧接入后才算端到端完成
````
