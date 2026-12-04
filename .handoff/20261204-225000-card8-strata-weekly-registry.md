# CARD-8：Strata-Weekly registry 资源声明修正

> 2026-12-04 22:50；task-arbiter v2
> 来源卡：`D:\qwen-image-2.1\.handoff\dispatch-20261204\modules\CARD-8-arbiter-strata-weekly-resource.md`

## registry 改动前 / 后

| 字段 | 改前 | 改后 |
|---|---|---|
| `resources` | `["cpu","gpu"]` | `["cpu","network"]` |
| `kind` | `model` | `verify` |
| `durationMin` | 10 | 10 |
| `priority` | P3 | P3 |
| `preapproved` | true | true |
| `enabled` | true | true |

说明：live `RegistryEntry` schema 没有 `vramGB`/`ramGB` 字段（只有 resources/duration/priority/preapproved/kind/enabled），所以 `vramGB=0` **不能写入 registry**；本次以“resources 不含 gpu”表达不申请 GPU/VRAM，`/api/state` 中也没有 `vramGB` 键。

## 验收

- `GET /api/state.registry[Strata-Weekly]`：`resources=cpu,network`、`kind=verify`、`vramGB=<absent>`、`containsGpu=false`；
- `wrap-task.ps1 -Task Strata-Weekly -Command cmd.exe -Args ... -DryRun`：
  - `申请成功 ... 状态=approved 原因=预批准（后台任务）`
  - `拿到租约`
  - `DryRun：跳过目标脚本`
  - `已释放租约，result=ok`
  - 未出现 GPU 门禁/3 分钟 fail-open 等待；
- 计划任务 `Strata每周自检`：`State=Ready`、`NextRunTime=2026/12/06 08:40:00` 未变；`LastTaskResult=1` 仍是 11/29 的旧误报值；
- 服务 pid：29152，未重启；
- `leases=0`、`pending=0`。

## 备份 / 回滚

- 改前：`deploy-artifacts\strata-weekly-registry-before-20261204-224717.json`
- 改后：`deploy-artifacts\strata-weekly-registry-after-20261204-224717.json`
- 回滚：用原值 POST `/api/registry`（resources=cpu+gpu、kind=model），无需重启。

## 未做 / 边界

- 未改 `Strata每周自检`、`16-strata-weekly.vbs`、`wrap-task.ps1`、`Strata周检.ps1`；
- 未改 registry schema，无法写 `vramGB=0`；若必须让 state 出现该字段，需要改代码并重启服务，超出本卡边界；
- DryRun 本身创建并释放了一条 task/lease（`task-ab880117`，已 done），属测试副作用。

## 5 行回执

````
【回执】CARD-8-Strata-Weekly-registry
1 改了什么：live registry 的 Strata-Weekly：resources cpu+gpu→cpu+network，kind model→verify；duration/priority/preapproved/enabled 保持
2 怎么验的：GET /api/state 确认 containsGpu=false；wrap-task -DryRun 立即 approved/拿租约/释放，无 GPU 门禁等待；计划任务仍 Ready、NextRun=12/6 08:40；服务 pid 29152 未重启
3 备份/回滚：deploy-artifacts\strata-weekly-registry-before/after-20261204-224717.json；恢复原 resources/kind 即可，无需重启
4 未做项：schema 无 vramGB/ramGB，无法写 vramGB=0；未改计划任务/VBS/wrap-task/Strata周检；未重启服务
5 风险提示：DryRun 产生一条已释放的测试 task/lease；LastTaskResult=1 是 11/29 旧误报，需下次 12/6 运行后才刷新；若必须 state 出现 vramGB=0，需要另开 schema+部署维护窗口
````
