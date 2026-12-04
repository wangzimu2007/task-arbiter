# runtime batch lease 接口方案（只设计，不改生产）

> 2026-12-04 19:15；task-arbiter v2 维护者
> 目标：运行时 `.jobs` 的**一个 batch** 向 arbiter 申请**一个 lease**；runtime 是唯一执行网关，arbiter 只做门卫。
> 状态：方案草案；未改服务、未改 runtime、未启停任何守护/任务。

## 1. 复用现有 arbiter 契约，不新开调度器

推荐复用 `POST /api/tasks` + `POST /api/acquire` + `/api/renew` + `/api/release`，只增加 batch 元数据字段：

- 一个 runtime batch = 一个 arbiter task = 一个 lease；
- batch 内的每张图/每个 stage 不再各自 acquire；
- arbiter 只负责准入/租约/保留段/优先级，不执行 job、不管 ComfyUI 队列。

不新增 `/api/batch/*` 主端点，避免 runtime 和 arbiter 两套任务生命周期。

## 2. batch 申请流程

```text
runtime 收到 batch（.jobs 持久化）
  → 预检 /api/state（mode / signin / leases，可选但推荐）
  → POST /api/tasks        一次，batchId 幂等
  → POST /api/acquire      一次，拿 taskId + leaseId
  → 每 TTL/2 POST /api/renew
  → 队列暂时空闲时 hold（本地暂停派发，继续 renew）
  → finally POST /api/release
```

### 2.1 create 请求（新增字段）

```json
{
  "title": "runtime-batch:<batchId>",
  "kind": "runtime-batch",
  "batchId": "rtb-20261204-...",
  "resources": ["gpu", "cpu"],
  "vramGB": 20,
  "ramGB": 16,
  "durationMin": 45,
  "priority": "P2",
  "onBehalfOf": "workbench:user/session",
  "maxConcurrent": 1,
  "estimatedItems": 8
}
```

关键语义：

- `batchId`：runtime 的稳定幂等键；重复提交返回同一 task，不得重复占资源。
- `resources`/`vramGB`/`ramGB`：batch 的**峰值并发包络**，不是所有 item 相加；\n- 若包络超过单机容量，runtime 拆成更小的 batch（每个子 batch 一个 lease），不按每张图拆 lease；
- `maxConcurrent`：runtime 自己执行的并发上限；arbiter 只预留包络，不判断单图；
- `estimatedItems`：审计/估算用，不参与准入；
- `onBehalfOf`：审计字段，不是授权凭据；不拿它替代用户批准；
- **不要传 `manual`/`preapproved`**：S1 后非桌面自报已被忽略；runtime 不是用户手势。

### 2.2 acquire 请求

```json
{"id":"task-xxx","ttlMin":20,"batchId":"rtb-...","onBehalfOf":"workbench:user/session"}
```

返回至少：

```json
{"ok":true,"taskId":"task-xxx","leaseId":"lease-xxx","batchId":"rtb-...",
 "expiresAt":"...","renewAfterSec":600,"decision":{"effect":"allow","code":"...","reason":"..."}}
```

### 2.3 renew / hold / release

```json
POST /api/renew   {"id":"task-xxx","ttlMin":20}
POST /api/release {"taskId":"task-xxx","leaseId":"lease-xxx","batchId":"rtb-...","result":"ok|failed|cancelled"}
```

`hold` 先不新增 arbiter 端点：它是 runtime 本地状态“暂停派发但继续 renew”。超过 `holdMaxMin` 仍无工作则 release；不能无限挂租约。

## 3. 字段定义

| 字段 | 归属 | 说明 |
|---|---|---|
| `taskId` | arbiter 生成 | batch 的准入任务；全 batch 唯一 |
| `batchId` | runtime 生成 | 幂等键；与 taskId 一一对应 |
| `leaseId` | arbiter 生成 | 一个 batch 一个 lease |
| `resources` | lease/task | 峰值并发包络：`gpu/cpu/network`；batch 一般不声明 `foreground` |
| `vramGB`/`ramGB` | lease/task | 包络峰值，不是每图总和 |
| `durationMin` | task/lease | 整个 batch 的墙钟估算；不是“每张图 × N” |
| `priority` | task | P0–P3；runtime 只传，不自行改变调度 |
| `onBehalfOf` | metadata/audit | 用户/工作台/会话；授权仍走 arbiter 策略 |
| `maxConcurrent` | runtime | runtime 执行并发；必须 ≤ 资源包络 |
| `renewAfterSec` | arbiter 响应 | 建议 `leaseTTL/2`，runtime 定时 renew |
| `holdMaxMin` | runtime 配置 | hold 上限；超过必须 release |
| `decision` | arbiter 响应 | allow/defer/deny + reason；runtime 不猜 |

## 4. 失败语义（建议）

### 4.1 arbiter 不可达

**默认 fail-closed**：

- batch 留在 `.jobs` 的 queued，不启动；
- runtime 指数退避重试 acquire；
- 状态写 `blocked_by_arbiter_unavailable`，提示“调度器不可用，任务未启动”；
- 不做 fail-open；如确需 fail-open，必须显式配置 + 审计，且只允许非 GPU/非前台的小任务。

这与工作台 `resource_governor` 旧的“fail-open”默认相反；迁移时不要沿用它。

### 4.2 arbiter 返回 409

| reason | runtime 行为 |
|---|---|
| `reserved_now` / `not approved` | 不启动；留在队列，等窗口或用户在桌面端批准 |
| `signin_window` | 不启动；按 `retryAfterSec` 等待 |
| `blocked_by_non_yieldable` | 不启动；不重试硬闯 |
| `resource_busy` | 留在队列；退避重试 |
| `target_identity_*` / `foreground_*` | runtime batch 不应申请前台；直接拒绝并提示走人工接管 |
| `desktop_capability_required` | 说明调用方无权批准/操作；不重试 |

### 4.3 保留段 / 签到 / 前台保护

- batch 的 `resources` 默认不含 `foreground`；媒体批处理不应抢键鼠；
- 保留段内 heavy batch 会 pending/需要批准，runtime **不得**用 `manual` 绕过；
- 签到窗口：非签到 batch 不占前台，但 arbiter 的规则仍按资源/前台执行；
- 前台被用户占用：runtime batch 继续排队，不 takeover；
- 只有人工前台任务才走 takeover，与 runtime batch 分开。

### 4.4 运行中 lease 失效

- renew 失败/过期：runtime 立即停止派发新 item；
- 已在跑的 item 让其收尾/失败，不新开；
- release best-effort；batch 状态标 `lease_lost`；
- 不因为 arbiter 短暂不可达就继续无限跑。

## 5. 迁移期（resource_governor）

当前事实：

- 工作台 `resource_governor/arbiter_http.py` 会自己 create+acquire，payload 仍带 `manual=true`；
- S1 之后非桌面 `manual` 被忽略，这条路径会变 pending，不能再作为“用户手动”绕过。

迁移顺序：

1. **契约冻结**：runtime 实现 batch 客户端；工作台只提交 `/runtime/jobs`，不自己 acquire。
2. **影子 preflight**：runtime 计算 batch 包络并记录“将申请什么”，不实际占资源；用于对比重复/超量。
3. **切换执行**：workbench→runtime 的 batch 由 runtime 申请一个 lease；工作台 `resource_governor.acquire` 对 runtime job 禁用。
4. **去重检查**：同一 `batchId`/`onBehalfOf` 最多一个 active lease；发现两个立即停发并审计。
5. **清理**：移除工作台对 runtime job 的 `resource_governor` 调用；保留只读 probe/展示，VRAM 管理归 runtime。
6. **故障演练**：arbiter down、reserved_now、lease lost、hold 超时、batch cancel。

**迁移硬门禁**：任何 runtime job 都不允许再走工作台 governor 的 acquire；同一 batch 不能同时有 workbench lease 和 runtime lease。

## 6. runtime 侧需要实现的调用点（不在此改代码）

| 调用点 | 时机 | 要求 |
|---|---|---|
| `batch_acquire` | batch 从 queued 转 running 前 | 一次 create+acquire；batchId 幂等；失败留在队列 |
| `batch_renew` | 每 `renewAfterSec` | 只续 batch lease；不与单 item 绑定 |
| `batch_hold` | 队列暂时无 item/等待用户 | 停止派发，继续 renew；超过 holdMax 释放 |
| `batch_release` | 完成/失败/取消/lease lost | finally 调用；result 映射 ok/failed/cancelled |
| `batch_reconcile` | 启动/恢复/重连 | 查 task/lease 是否仍有效；孤儿 lease 先 release；不重复 acquire |
| `batch_preflight` | 提交前 | 读 `/api/state`/mode；只展示，不代替 acquire |

`hold` 是 runtime 本地状态，不需要 arbiter 新端点；如果未来要“服务端保留但暂停计费”，再单独设计。

## 7. 需要 arbiter 侧后续加的兼容字段（设计，不在本卡实现）

- `taskReq`：`batchId`、`onBehalfOf`、`maxConcurrent`、`estimatedItems`；
- `Lease`/`Task`：上述字段的只读回显 + `batchId` 幂等索引；
- `/api/acquire`/`/api/release`/`/api/renew`：可选 `batchId` 校验；
- 审计事件：`runtime_batch_lease_acquired/renewed/held/released/lost`。

## 8. 5 行回执

````
【回执】runtime-batch-lease-interface
1 改了什么：无生产代码；新增接口方案 E:\task-arbiter-v2\.handoff\20261204-191500-runtime-batch-lease-interface.md（复用 task/acquire，batchId 幂等，一 batch 一 lease）
2 怎么验的：只读核对 arbiter docs/API-v1、lease/task 字段、workbench resource_governor/arbiter_http.py 与 .jobs；未启停服务/守护，未改 runtime
3 备份/回滚：不适用（未改代码/服务）；方案文件可单独删除
4 未做项：未实现 batchId/onBehalfOf/maxConcurrent 字段；未改 runtime 调用点；未跑集成
5 风险提示：S1 后非桌面 manual 被忽略，workbench governor 当前 manual=true 会 pending；arbiter 不可达建议 fail-closed；迁移期必须禁止 governor 重复 acquire
````
