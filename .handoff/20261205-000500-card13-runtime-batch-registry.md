# CARD-13：Runtime-Batch registry 预批准

> 2026-12-05 00:05；task-arbiter v2
> 来源卡：`D:\qwen-image-2.1\.handoff\dispatch-20261204\modules\CARD-13-runtime-batch-registry-preapproval.md`

## registry 改前 / 改后

改前：`Runtime-Batch` 不存在。

改后：

```json
{
  "name": "Runtime-Batch",
  "title": "Runtime-Batch",
  "resources": ["cpu", "gpu"],
  "durationMin": 30,
  "priority": "P2",
  "preapproved": true,
  "kind": "runtime-batch",
  "enabled": true
}
```

## 验收证据

非桌面 `POST /api/tasks`，`title=Runtime-Batch`、`kind=runtime-batch`、`resources=[cpu,gpu]`、`batchId=card13-20261205-000303`，不传 manual/preapproved：

- `taskId=task-25647b14`
- `status=approved`
- `manual=false`
- `preapproved=true`
- `warnings=["preapproved 来自 registry: Runtime-Batch"]`
- `presence=free`、`mode=available`

`acquire`：

- `leaseId=lease-56f06eb7`
- 资源 `{cpu:1, gpu:1}`，落到 `gpu` 卡
- 随后 `release` 成功，当前 `leases=0`

## batchId 说明（维护窗口后已闭环）

首次加 registry 时生产服务仍是旧二进制，task/lease 无 `batchId`。用户后批准维护窗口，服务已重建并重启：

- live create：`task-e40f1c17`，`status=approved`，`manual=false`，`preapproved=true`；
- acquire：`lease-b412e4d2`，`lease.batchId=card13-live-20261205-001853`，与 task.batchId 一致；
- release 成功，随后 task 删除；当前 leases=0、pending=0。
- 日期 API 同时验证：`cal-c73d9b12` 创建/回显/删除成功。

## 是否重启

**是，用户批准维护窗口后已重启。**
`deploy.ps1 -Force`：服务重建+重启 oldPid=32128 → newPid=36352；桌面端同时替换为 `953aada9...`。

## 备份 / 回滚

- 改前全量：`deploy-artifacts\registry-before-card13-20261205-000258.json`
- 改后全量：`deploy-artifacts\registry-after-card13-20261205-000258.json`
- 单条回滚：`POST /api/registry/delete {"name":"Runtime-Batch"}`，无需重启。
- 测试 task `task-25647b14` 已 done，未删除；lease 已释放。

## 5 行回执

````
【回执】CARD-13-Runtime-Batch-registry
1 改了什么：registry 新增 Runtime-Batch（resources cpu+gpu、durationMin 30、priority P2、preapproved=true、kind=runtime-batch、enabled=true）；未改 manual 语义
2 怎么验的：非桌面 create → task-25647b14 status=approved、manual=false、preapproved=true、warning=preapproved 来自 registry；acquire 得 lease-56f06eb7 并已 release
3 备份/回滚：deploy-artifacts\registry-before/after-card13-20261205-000258.json；服务前备份 arbiter-20261205-001835.db（加密）；回滚 POST /api/registry/delete {"name":"Runtime-Batch"} + 旧服务二进制
4 未做项：未 cutover；未改 manual 语义；计划任务/VBS/wrap-task/Strata 未动
5 风险提示：服务已重建并重启，lease batchId 已验证；本次维护窗口同时部署了 CARD-9 日期 API 与 UI 月视图
````
