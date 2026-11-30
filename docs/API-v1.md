# task-arbiter API v1 契约

> 冻结于 2026-11-30。**v2 实现必须逐字节兼容本文档**，因为现有 `wrap-task.ps1` 和 13 条 Windows 计划任务都按这套调用。
> 破坏性变更只能新增 `/api/v2/*`，不得改动 v1 语义。

## 0. 通用约定

| 项 | 值 |
|---|---|
| Base URL | `http://127.0.0.1:8787` |
| 绑定 | 仅回环，不对外 |
| 鉴权 | 无（本地单用户） |
| 请求体 | `application/json; charset=utf-8` |
| 响应体 | 同上；`indent=2` |
| 时间格式 | 本地 naive ISO8601，**不带时区偏移**（如 `2026-11-30T15:30:00`） |
| 时间戳来源 | 服务器本地时间，统一 `now()` |

### 错误响应

```json
{"error": "<code>", "detail": "给人看的中文说明"}
```

| HTTP | code | 含义 | 客户端应 |
|---|---|---|---|
| 400 | `invalid_json` | 请求体不是合法 JSON | 修请求 |
| 400 | `days/start/end required` | 课表/窗口缺字段 | 修请求 |
| 404 | `task not found` / `debt not found` / `lease not found` | 对象不存在 | 停止 |
| 409 | `not approved` | 任务还在 pending | **不跑**，等批准 |
| 409 | `reserved_now` | 已进入保留时段 | **不跑** |
| 409 | `signin_window` | 签到窗口占用前台（带 `retryAfterSec`） | 等到窗口结束再试 |
| 409 | `yield_requested` | 已请求对方让路（带 `retryAfterSec`、`holders`） | 重试 |
| 409 | `blocked_by_non_yieldable` | 占用方不可让路（带 `holders`） | **不跑** |
| 409 | `resource_busy` | 槽位/显存/内存/算力不足（带 `detail`） | 重试或等待 |
| 409 | `lease_expired` | 续租时租约已过期 | 重新 acquire |
| 409 | `not_repayable` | 归还令牌时资源不够 | 稍后再试 |
| 409 | `no window` | 标记签到完成时没有可用窗口 | 忽略 |

### 客户端必须遵守的三条

1. **`fail-open` 只用于「连不上」**，不能用于「明确拒绝」——`not approved` / `reserved_now` / `blocked_by_non_yieldable` 是确定性拒绝，等多久都不会变。
2. **释放前必须 release**，用 `try/finally`；否则槽位要等 `TTL + expiredGraceMin` 才回收。
3. **长任务用 `renew` 心跳**，不要靠拉长 TTL。

---

## 1. 状态机

### 任务（task）

```
pending ──approve──▶ approved ──acquire──▶ running ──release──▶ done
                        │                     │
                        │                     └──TTL 到期──▶ expired ──release──▶ done
                        └──24h 未动──▶ 被清理
```

### 租约（lease）

```
active ──超过 expiresAt──▶ expired（仍占槽）──超过宽限 60min 且进程已死──▶ 释放
                              │
                              └──持有进程仍存活──▶ overrun=true，继续占槽，最长 180min
```

### 恢复令牌（debt）

```
open ──repay-start──▶ repaying ──done(ok)──▶ 删除
  ▲                       │
  └──done(ok:false) / 租约过期──┘
```

---

## 2. 状态读取

### `GET /api/state`

返回全量快照（UI 每 10 秒拉一次）。

```json
{
  "now": "2026-11-30T15:30:00",
  "mode": "available | reserved | approval",
  "currentAway":   {"title":"数学分析（Ⅰ）","start":"...","end":"..."} ,
  "currentReserved":{"title":"白天与晚上保留（09:00-24:00）","start":"...","end":"..."},
  "currentSignin": {"title":"早签到窗口","start":"...","end":"..."},
  "currentWeek": 15,
  "termStart": "2026-08-24",
  "signinWindows": [...],
  "signinDone": [...],
  "registry": [...],
  "calendar": [...],
  "reserved": [...],
  "tasks": [... ],
  "leases": [...],
  "expiredLeases": [...],
  "pending": [...],
  "protected": [...],
  "debts": [...],
  "ledger": {...},
  "usage": {"foreground":0,"gpu":0,"cpu":0,"network":0},
  "resources": {...},
  "settings": {...},
  "awayWindows": [...],
  "policy": {...}
}
```

**`ledger` 是准入的唯一依据**（不要用 `freeNowGB`）：

```json
{
  "vram": {
    "totalGB": 23.89, "usedGB": 3.1, "reservedGB": 19.5,
    "freeNowGB": 20.79, "freeRealGB": 1.29,
    "utilPct": 3, "ok": true, "degraded": false, "error": null
  },
  "ram": {"totalGB":63.38,"usedGB":26.4,"reservedGB":0,"freeNowGB":36.98,"freeRealGB":36.98,
          "loadPct":42,"ok":true,"degraded":false,"error":null},
  "openDebts": 1
}
```

- `freeRealGB = 总量 − 已用 − 借出未还`（已扣除恢复令牌）
- **不包含** headroom；准入时由服务端加 `headroomGB`（2GB）
- `degraded=true` 时所有数值为 `null`，**客户端必须当作不可用（fail-closed）**

### `GET /api/free-slots`

```json
{"mode":"reserved","awayWindows":[...]}
```

---

## 3. 任务

### `POST /api/tasks`

```json
{
  "title": "PromptWorkbench 出图",
  "resources": ["gpu"],
  "durationMin": 30,
  "manual": true,
  "kind": "image",
  "priority": "P2",
  "preapproved": true,
  "vramGB": 10,
  "ramGB": null
}
```

| 字段 | 必需 | 说明 |
|---|---|---|
| `title` | 是 | 标题含「签到」会被识别成签到类 |
| `resources` | 是 | `foreground` / `gpu` / `cpu` / `network` 的子集 |
| `durationMin` | 否 | 默认 30 |
| `manual` | 否 | 手动任务：永远 approved，不受保留时段限制 |
| `kind` | 否 | `image`/`video`/`game`/`signin`/`file`/`verify`…决定默认资源预算 |
| `priority` | 否 | `P0`–`P3`，默认 `P2`；影响让路判定 |
| `preapproved` | 否 | 预批准（**只对后台任务有效**，前台任务在保留时段仍需批准） |
| `vramGB` / `ramGB` | 否 | 显式覆盖 `kind` 的默认预算 |

返回：`{"ok":true,"task":{...}}`，`task.status` 为 `approved` 或 `pending`，`task.reason` 说明原因。

### `POST /api/tasks/delete`　`{"id":"task-xxx"}`

删除任务并释放其租约。

### `POST /api/approve`　`{"id":"task-xxx"}`

把 pending 改成 approved，同时记录 `approvedAt`。

**保留时段语义**：`approvedAt` 在 60 分钟内的任务，即使在保留时段也允许 acquire（前台任务同样放行），并写一条 `warnings`。超过 60 分钟需要重新批准。

---

## 4. 租约

### `POST /api/acquire`

```json
{"id":"task-xxx","ttlMin":20,"pid":12345}
```

- `pid`：持有进程 PID，用于「进程还活着就不抢槽」
- 成功：`{"ok":true,"lease":{...},"tookDebts":[...]}`
- 失败：409，见错误码

**判定顺序**：任务存在 → 状态 approved → 签到窗口（前台）→ 时段复检（`reserved_now`）→ 槽位 → 显存/内存/算力 → 让路请求。

时段复检的放行条件（满足其一）：

1. `manual=true`（用户手动发起）
2. 签到类任务
3. `approvedAt` 在 60 分钟内（用户刚批准过）
4. `preapproved=true` **且**任务是后台任务（`resources` 不含 `foreground`）

否则返回 409 `reserved_now`。

### `POST /api/release`

```json
{"taskId":"task-xxx","leaseId":"lease-xxx","result":"ok|signed|failed"}
```

- `result=signed` 且任务是签到类 → 自动标记该签到窗口已完成
- 幂等：重复调用不报错

### `POST /api/renew`

```json
{"id":"task-xxx","ttlMin":20}
```

- `ttlMin` 1–240
- 成功：`{"ok":true,"lease":{"expiresAt":"...","renews":2}}`
- 已过期：409 `lease_expired`（**不要再重试续租，直接继续跑并在 finally 里 release**）

### `GET /api/yield?taskId=task-xxx`

```json
{"yield": true, "request": {"by":"task-yyy","byTitle":"工作台出图","at":"..."}}
```

有安全点的任务应主动 release；单张出图这类没有安全点的，等它跑完即可。

---

## 5. 签到

| 端点 | 请求 | 说明 |
|---|---|---|
| `POST /api/signin` | `{title,days,start,end,enabled}` | 新增/更新窗口 |
| `POST /api/signin/delete` | `{id}` | 删除 |
| `POST /api/signin/done` | `{windowId?,ok}` | 标记今天已完成（不带 windowId 时按当前/刚结束窗口推断） |
| `POST /api/signin/reset` | `{date?,windowId?}` | 撤销标记 |

签到类任务**永不拦截**；窗口内非签到任务的前台申请会被 `signin_window` 拒绝，并返回 `retryAfterSec`（窗口剩余秒数）。

---

## 6. 时间窗

### 课表（会变成 `mode=available`）

```json
POST /api/calendar
{"title":"数学分析（Ⅰ）","days":[1],"start":"08:00","end":"10:25",
 "weeks":"1-16","bufferBefore":10,"bufferAfter":30}
```

- `weeks` 支持 `1-16` / `1-16,18` / `单周` / `双周`；空 = 每周
- 周次依赖 `settings.termStart`（第 1 周周一）
- `POST /api/calendar/delete {"id"}`

### 保留段（会变成 `mode=reserved`）

```json
POST /api/reserved
{"title":"白天与晚上保留","days":[1,2,3,4,5,6,7],"start":"09:00","end":"24:00","enabled":true}
```

`end` 支持 `24:00`。`POST /api/reserved/delete {"id"}`

### 设置

```json
POST /api/settings
{"termStart":"2026-08-24","defaultBufferBefore":10,"defaultBufferAfter":30}
```

---

## 7. 任务登记表

```json
POST /api/registry
{"name":"Daily-All","title":"原神+绝区零日常","resources":["foreground","gpu","cpu"],
 "durationMin":65,"priority":"P1","preapproved":true,"kind":"game","enabled":true}
```

`POST /api/registry/delete {"name":"Daily-All"}`

---

## 8. 保护名单

| 端点 | 请求 |
|---|---|
| `POST /api/protected` | `{name,match,kind,reason,enabled}` |
| `POST /api/protected/delete` | `{id}` |
| `POST /api/protected/defaults` | 恢复内置三项（RustDesk / ToDesk / Tailscale） |

`match` 是**包含匹配、不区分大小写**，同时对进程名和服务名生效。

---

## 9. 恢复令牌（二期）

| 端点 | 请求 | 说明 |
|---|---|---|
| `POST /api/debts` | `{resource:{kind,amountGB,backend,model,port,label},snapshot,holder?,staleAfterMin?}` | 关闭资源时建令牌 |
| `POST /api/debts/take` | `{taskId,taskName}` | 把 arbiter 代持的令牌转给任务 |
| `POST /api/debts/repay-start` | `{id}` | 试还；成功则拿 5 分钟还原租约 |
| `POST /api/debts/done` | `{id,ok}` | 还原完成/失败 |
| `POST /api/debts/request-repay` | `{id}` | 只打标记 |
| `POST /api/debts/delete` | `{id}` | 人工清除 |

语义：`used → reserved`（关）→ `reserved → used`（还）。归还判定用「装得下 + 小余量」，**不是**准入的 2GB。

---

## 10. 兼容性承诺

- v1 路径与字段**只增不改**
- 新增字段客户端应忽略
- 数值型资源字段保持 GB（浮点，两位小数）
- 时间格式保持 naive 本地时间；**不要**给客户端发带时区的时间戳
- 迁移期（v1 Python → v2 Go）两版可并行，端口不同即可；`state.json` 提供导入命令
