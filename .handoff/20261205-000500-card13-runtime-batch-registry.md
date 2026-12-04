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

## batchId 说明（重要）

当前生产服务仍是**未包含 batch lease 字段的旧二进制**：

- task/lease 响应里没有 `batchId`；
- 请求里的 `batchId` 被旧 schema 忽略；
- 本卡边界只加 registry，未部署/重启服务。

因此：

- registry 预批准已就绪；
- 非桌面 create → approved 已通过；
- **lease 携带 batchId 的验收尚未通过**，需要把包含 batch lease 代码的服务版本部署并重启后才能端到端验证；这一步不属于本卡。

## 是否重启

**否。** 本次只调 registry API，没有重启 TaskArbiterV2。
当前 health pid=14632；期间进程 pid 与更早记录不同，但不是本卡操作重启（无重启命令）。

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
3 备份/回滚：deploy-artifacts\registry-before/after-card13-20261205-000258.json；回滚 POST /api/registry/delete {"name":"Runtime-Batch"}
4 未做项：当前服务旧二进制不保存 batchId，lease 无 batchId；未部署/重启服务；未 cutover
5 风险提示：registry 预批准已生效，但 CARD-12 端到端要等含 batch lease 的服务版本部署重启后才能验收；本次未重启 arbiter
````
