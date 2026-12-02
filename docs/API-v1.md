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
| 409 | `yield_requested` | 已请求对方让路（带 `retryAfterSec`、`graceSec`、`holders`；T21 带宽限期） | 重试 |
| 409 | `blocked_by_non_yieldable` | 占用方不可让路（带 `holders`；含签到/游戏/手动/P-1/让路超时转人工） | **不跑** |
| 409 | `no_yield_request` | 主动让路（`POST /api/yield`）时没有待处理请求（T21） | 忽略 |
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
                        ▲                     │
                        │                     └──TTL 到期──▶ expired ──release──▶ done
                        │
                        │  preempted ──冷却到期(auto) / 人工 resume──▶ approved（重新排队）
                        │      ▲
                        └──────┴── 让路：release result=yielded 或 POST /api/yield（T21）

preempted ──累计让路超限 / 让路宽限超时──▶ needsManual=true（停在 preempted，等人工）
```

T21 说明：`preempted` = 「让路中断」。**阶段 1 不杀进程**，只有持有者到安全点主动释放
才进入；任务释放租约、留中断快照，按冷却（默认 120s，指数退避，上限 15min）自动重排队，
累计让路 3 次转人工。超时（宽限期 180s 未让路）的持有者被标 `needsManual=true`，
同样等人工处理。

### 租约（lease）

```
active ──超过 expiresAt──▶ expired（仍占槽）──超过宽限 60min 且进程已死──▶ 释放
                              │
                              └──持有进程仍存活──▶ overrun=true，继续占槽，最长 180min

yield 请求（宽限期 180s）──▶ 持有者到安全点释放 ──▶ 任务进 preempted
                         └─宽限期过仍未让路 ──▶ yieldRequested.timedOut=true + 任务 needsManual（不杀进程）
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
  "tasksByPriority": ["task-xxx", "task-yyy"],
  "preempted": [...],
  "leases": [...],
  "expiredLeases": [...],
  "pending": [...],
  "protected": [...],
  "debts": [...],
  "ledger": {...},
  "usage": {"foreground":0,"gpu":0,"cpu":0,"network":0},
  "cpuSlots": {"capacity":2,"used":0,"free":2},
  "resources": {...},
  "settings": {...},
  "awayWindows": [...],
  "policy": {...}
}
```

**敏感字段脱敏（T36 起）**：`settings` 是**脱敏副本** —— 微信推送地址
`notifyWechatURL` **不会**出现在任何 API 响应里（`/api/state`、`POST /api/settings`
返回、导出 zip 都算），只返回两个派生字段：

| 字段 | 含义 |
|---|---|
| `notifyWechatConfigured` | 服务端是否已配置推送 URL（未配置时省略） |
| `notifyWechatHint` | 核对提示：主机 + key 末 4 位，如 `sctapi.ftqq.com…CRET`（未配置时省略；不足还原密钥） |

因此客户端**不能**依赖读回值做 diff 或回填（写语义见 §6 设置）。规则与实现集中在
`internal/core/redact.go`，任何返回 settings 的端点都走同一个 `core.RedactSettings`。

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

**T45：CPU 槽位 vs 利用率（只增字段，老客户端忽略即可）**

`usage.cpu` / `cpuSlots` 是**租约槽位（名额）**，不是 CPU 占用率；CPU 占用率看 `ledger.cpu.utilTotalPct`。
2026-12-02 实测误报：机器 24 逻辑核、总 CPU 12.6%、单核 core12 88%，arbiter 账面
`resources.cpu.capacity=2`、`usage.cpu=1`，旧文案把它写成「CPU 已满 1/2」，被读成「CPU 1/1 满 /
一个核心占满」，于是误判不能调度前台任务——实际 CPU 槽位还剩 1 个、总体利用率 13% 远低于门限 95%。

```json
{
  "cpuSlots": {"capacity": 2, "used": 1, "free": 1},
  "ledger": {
    "cpu": {
      "ok": true,
      "utilPct": 13,
      "utilTotalPct": 13,
      "utilMaxCorePct": 88,
      "slotsFree": 1,
      "gatePct": 95,
      "verdict": "ok",
      "schedulable": true
    }
  }
}
```

| 字段 | 含义 |
|---|---|
| `usage.cpu` / `cpuSlots.used` | 当前租约占用的 CPU 槽位数（名额） |
| `cpuSlots.capacity` / `cpuSlots.free` | CPU 槽位总量 / 剩余（`free = capacity − used`，clamp ≥ 0；与 `ledger.cpu.slotsFree` 同源） |
| `ledger.cpu.utilPct` | 兼容字段，**等于** `utilTotalPct`（保留给老客户端） |
| `ledger.cpu.utilTotalPct` | 总体 CPU 利用率（0–100）：探针取 3 个约 100ms 样本、相邻 delta 求平均；不是单核数据 |
| `ledger.cpu.utilMaxCorePct` | 单核峰值（0–100）；无单核数据（非 Windows / `NtQuerySystemInformation` 失败）时为 `null`。**只做解释，不参与准入** |
| `ledger.cpu.slotsFree` | CPU 槽位剩余，与 `cpuSlots.free` 同源 |
| `ledger.cpu.gatePct` | 当前 CPU 门限，与 `policy.cpuGatePct` 同源（默认 95） |
| `ledger.cpu.verdict` | 唯一判定口径：`slots_exhausted` / `util_gate` / `ok` |
| `ledger.cpu.schedulable` | `verdict == "ok"`（只由槽位与总体利用率决定） |

**判定顺序（唯一口径）**：`slotsFree <= 0` → `slots_exhausted`；否则 `utilTotalPct >= gatePct` →
`util_gate`；否则 `ok`。槽位不足与利用率门限是两件事，不能互相替代；单核峰值不参与判定。

**拒绝文案（`acquire` 的 `detail`，T45 起统一）**：

- 槽位不足：`CPU 槽位不足：可用 0/2`（其它资源同理：`GPU 槽位不足：可用 0/1`、`network 槽位不足：可用 0/1`）
- 利用率门限：`CPU 利用率 99% ≥ 门限 95%，拒绝准入`
- 禁止再把「使用中的槽位数」写成「CPU 已满 / 占满 / 1/1 满」。服务端没有单独的 acquire/deny
  日志行（拒绝原因只经 HTTP `detail` 返回、再由桌面端展示），所以没有第二套日志措辞需要对齐。

**T21 抢占阶段 1 的新增读字段**（只增不改，老客户端忽略即可）：

- `preempted`：让路中断（`status=preempted`）的任务数组，每项与 `tasks` 里的对象一致，
  额外带 `preemptedAt` / `preemptReason` / `preemptedBy` / `preemptCount` /
  `needsManual` / `manualReason` / `interrupt` 中断快照；
- `interrupt` 快照至少含 `taskId` / `leaseId` / `statusBefore` / `resources` /
  `yieldRequested` / `at` / `requeueAt`，恢复后追加 `recoveredAt` 与
  `requeueReason`（`auto` / `manual`）；
- `policy` 块追加 `yieldGraceSec`（默认 180）、`preemptRequeueSec`（基础冷却 120）、
  `maxPreempts`（连续让路上限 3）。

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
| `dependsOn` / `maxAttempts` / `retryDelaySec` | 否 | T24 任务队列 DAG：依赖/重试策略，见 §11 |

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

#### 让路判定（T21 接入 T20 优先级）

槽位/资源不够时，服务端比较 **requester 与 holder 的生效档位**
（`internal/priority.Effective`：人工钉住优先，否则由机器分映射）+ 机器分，
规则实现在 `internal/priority.CanPreempt` / `core.CanPreemptWith`：

1. **P-1 持有者永远不让**（人工钦定的最高档，只能人显式钉住；手动请求也不让）；
2. 签到类 / 前台游戏 / 手动任务不让（既有边界）；
3. 请求方是手动任务 → 可要求任何可让路任务让（v1 语义）；
4. 否则档位更高者胜；同档比机器分；再同则**先到先得**（请求方创建更早才要求）；
5. 已经 `needsManual=true`、或让路宽限期已过（`yieldRequested.timedOut`）的持有者
   不再发让路请求 → 直接 `blocked_by_non_yieldable`（阶段 1 不杀进程，等人工处理）。

命中让路时租约上写 `yieldRequested`（带宽限期截止时间），acquire 返回：

```json
{"error":"yield_requested","detail":"已在请求让路（宽限期内到安全点释放后重试）",
 "retryAfterSec":60,"graceSec":180,
 "holders":[{"taskId":"task-h","title":"低优先持有者","yieldable":true,
             "needsManual":false,"priorityTier":"P3"}],
 "blockers":[...]}
```

- `retryAfterSec` = 剩余宽限期（**重试不会刷新截止时间**，防无限宽限）；
- 宽限期已过仍未让路 → `blocked_by_non_yieldable`（detail 说明「让路超时/需人工处理」，
  持有者任务被标 `needsManual=true`，写 `task_yield_timeout` 审计事件）。

请求方拿的若是处于 `preempted` 冷却期的任务，返回（`error` 保持 v1 的 `not approved`，
客户端按字符串判断，不会 fail-open）：

```json
{"error":"not approved","status":"preempted",
 "detail":"任务处于让路中断（preempted），冷却到期后会自动重新排队",
 "retryAfterSec":120,"manualRequired":false,
 "preemptedAt":"...","preemptReason":"..."}
```

`manualRequired=true` 时需人工 `POST /api/tasks/resume`（自动重排队已停止）。

### `POST /api/release`

```json
{"taskId":"task-xxx","leaseId":"lease-xxx","result":"ok|signed|failed"}
```

- `result=signed` 且任务是签到类 → 自动标记该签到窗口已完成
- 幂等：重复调用不报错

**T21 让路语义**：`result=yielded`（或等价的 `preempted`）表示「收到让路请求、已到安全点
让出资源」——这是 v1 `wrap-task.ps1` 收到让路后的标准动作（退出码 4）。此时：

- **不**把任务标成 `done`，而是标成 `preempted`（暂停/中断快照）：释放租约、记录
  `interrupt` 快照（见 §2），按冷却自动重排队，或人工 `POST /api/tasks/resume`；
- 不记录实测耗时（被中断的一轮不是完整运行，拿去校准 `durationMin` 会失真）；
- 响应在原有 `{"ok":true,"released":...,"result":...}` 之外追加
  `preempted:true`、`task`、`interrupt`、`requeueAt`（只增不改）。

阶段 1 **不杀进程**：服务器只会「请求让路」，是否让、什么时候让由持有者决定；
宽限期（默认 180s）过了仍未让路，持有者被标 `needsManual=true`（不杀、不抢占），
等人工处理（阶段 2 T22 才做进程树上报与强制终止）。

### `POST /api/renew`

```json
{"id":"task-xxx","ttlMin":20}
```

- `ttlMin` 1–240
- 成功：`{"ok":true,"lease":{"expiresAt":"...","renews":2}}`
- 已过期：409 `lease_expired`（**不要再重试续租，直接继续跑并在 finally 里 release**）

### `GET /api/yield?taskId=task-xxx`

```json
{"yield": true, "request": {"by":"task-yyy","byTitle":"工作台出图","at":"..."},
 "deadline": "2026-12-01T10:01:30", "retryAfterSec": 60, "timedOut": false}
```

有安全点的任务应主动 release；单张出图这类没有安全点的，等它跑完即可。

T21 追加：`deadline`（宽限期截止，可能缺省）/ `retryAfterSec`（剩余秒数）/ `timedOut`
（宽限期已过）。客户端应赶在 `deadline` 前到安全点释放（`result=yielded`）。

### `POST /api/yield`　`{"taskId":"task-xxx"}`

持有者**主动上报「已到安全点」**：释放租约并进入 `preempted`（与 `release result=yielded`
同一状态机）。只增端点，v1 客户端不会调用。

- 成功：`{"ok":true,"preempted":true,"task":{...},"interrupt":{...},"requeueAt":"..."}`
- 没有租约 → 404 `lease_not_found`；没有待处理让路请求 → 409 `no_yield_request`

### 让路清理（T21）

每次 acquire 顺手 sweep、服务/桌面定时器 sweep 时，会先检查让路请求的请求方：
请求方已删除、已完成或不再是 `approved` 时，**静默清掉**租约上的
`yieldRequested`（不写 `task_yield_timeout`，不把持有者标 `needsManual`）。
因此 acquire 收到 409 后放弃的客户端不会误伤持有者。

### T24 任务队列 DAG 闸门

acquire 在「状态 approved」之后、签到/保留时段判定之前，还会依次检查：
失败重试冷却（409 `retry_pending`）→ 依赖是否全部完成（409 `dependency_blocked`）
→ 全局并发上限（409 `concurrency_limit`，按租约数）。语义与响应字段见 §11。
未使用 DAG 字段的任务（不传 `dependsOn`、`maxAttempts<=1`）行为与加此功能前完全一致。

### `POST /api/tasks/resume`　`{"id":"task-xxx"}`

人工恢复（T21）：

- `preempted` 任务：立即回到 `approved`（可再次 acquire），清掉 `needsManual`
  与让路计数；快照里记 `recoveredAt` + `requeueReason="manual"`；
- 非 `preempted` 但 `needsManual=true` 的任务（例如运行中被遗留请求标错）：
  只清 `needsManual`/`manualReason`，**不改任务状态**，事件 detail 带
  `mode="clear_manual"`。

- 成功：`{"ok":true,"task":{...},"interrupt":{...}}`
- `id` 为空 → 400 `invalid_param`
- 任务不存在 → 404 `task_not_found`；既非 `preempted` 也非 `needsManual` → 400 `invalid_param`
- 属于桌面/人工操作：**不在只读档的调度脚本白名单里**（桌面端自动豁免）。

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

字段语义（与当前实现一致）：

- **不传 / 传 `null` = 保持原值**（`null` 不会报 400）；**未知字段静默忽略**（不报 400）。
- `notifyWechatURL`：**非空新值 = 更换**；只传空串 = **保持原值**（旧桌面端整份回传的兼容）。
- **清除**必须显式传 `{"notifyWechatClear":true}`（可同时带空串，清除优先级最高）。
  只传空串、没有 clear 标志 → 保持原值，不报错。
- **混版本部署顺序**：桌面端必须先（或随服务）升级。
  - 旧桌面端 + 新服务：微信推送在桌面升级前不工作（旧桌面从 `/api/state` 读不到 URL，
    返回 `skipped`），但**打开设置点保存不会清掉已配置的 URL**；
  - 新桌面端 + 旧服务：旧服务不认 `notifyWechatClear`，清除会无效（提示成功但值仍在），
    请先升级服务再清除。

**读回是脱敏的**（见 §2）：`POST /api/settings` 的返回里也没有 `notifyWechatURL`，
只有 `notifyWechatConfigured` / `notifyWechatHint`。所以：

- 不要「读回整份 settings → 原样回传」来保存（URL 已经不在读回值里，回传等于不传）；
- 要改 URL 就显式传 `{"notifyWechatURL":"https://..."}`；要清就传
  `{"notifyWechatClear":true}`（**不要**只传空串）；
- 桌面端底部保存整份回传时，前端对 URL 输入框**只在该字段实际被编辑后**才提交。
- 桌面端实现（T36）：输入框回显**留空**，用 `notifyWechatConfigured`/`notifyWechatHint`
  在 placeholder 与状态行提示「已配置（…abcd），输入新值以更换」；空输入保存 =
  不传（服务端保持原值）；清除地址必须点「清除推送地址…」二次确认，提交
  `{"notifyWechatClear":true}`。保存成功只提示「已保存（密钥不回显）」。

`settings_updated` 审计对敏感字段只记 `{"field","secret":true,"changed":true}`，
**不写 from/to**（见 `docs/AUDIT-LOG.md`）。

### 局域网接入与令牌（T36 起）

| 端点 | 方法 | 说明 |
|---|---|---|
| `/api/lan-info` | GET | **仅本机**。返回 `{lanAccess, lanPort, configured, urls}`；**不含令牌明文** |
| `/api/lan-token/reveal` | POST | **仅本机**；body `{"confirm":true}`；返回 `{"ok":true,"token":"<64 hex>"}` |
| `/api/lan-token/rotate` | POST | **仅本机**；返回 `{"ok":true,"rotatedAt":"YYYY-MM-DDThh:mm:ss"}`；**不返回令牌值** |

- 默认不回读令牌：只读 AI / MCP / 局域网调用方都拿不到令牌明文；要值必须显式 reveal。
  这是防「顺手把令牌带进日志/模型上下文」的止血。
- `configured` 只表示令牌是否已生成（惰性生成：只读 `/api/lan-info` 不会落盘令牌）。
- reveal 是 POST：默认只读档下**非桌面端**会被 AI 访问模式拦成
  `403 {"error":"read_only",...}`（桌面壳带 `X-Arbiter-Client: desktop` 豁免；
  脚本要调需显式切到 `aiAccessMode=readwrite`）。
- reveal 属**软边界**：本机任意程序都能加 `confirm:true` 调用（伪造桌面头也拦不住），
  它只防无意识的顺手读取；真正防泄露靠默认不回读 + 后续 capability / DPAPI 加固（T38）。
- 令牌只落盘（`<数据目录>\lan-token.txt` + `%PROGRAMDATA%\arbiter\lan-token.txt` 副本），
  不进日志、不进任何错误信息。
- 桌面端行为（T36）：令牌默认显示「已配置（末尾 …xxxx）」掩码；点「显示令牌」才
  调 `App.RevealLANToken()`（桌面绑定 → 本接口）取明文，30 秒后自动隐藏；「复制」
  与 ICS 订阅地址生成都先按需 reveal。轮换按钮成功后自动重新 reveal 刷新缓存，
  不再从轮换响应里取令牌。

### 微信推送代发（T36 补）

| 端点 | 方法 | 说明 |
|---|---|---|
| `/api/notify/wechat` | POST | **仅本机** + `X-Arbiter-Client: desktop`；body `{"title":"...","desp":"..."}` |

- 为什么存在：T36 把 `notifyWechatURL` 从所有 API 响应脱敏后，桌面端读不到真实 URL；
  改由**服务端读库里的真实 URL 发送**，桌面端 `App.WechatPush` 只转发（前端调用方式不变）。
- 响应语义：`200 {"ok":true}`（已发送）/ `200 {"ok":false,"skipped":true,"reason":"..."}`
  （未配置或免打扰）/ `403 {"error":"desktop_required"}`（非桌面身份）/
  `429 {"ok":false,"error":"..."}`（超过每分钟 6 条限流）/
  `502 {"ok":false,"error":"..."}`（发送失败，错误文本不含 URL/密钥）。
- **不提供任何回读 URL 的接口**；URL 只在服务端内存/DB，服务端日志与响应均不含它。
- 门禁是软边界（当前 = 桌面身份头；T22 capability 加固合并后升级为真 capability）。
  限流：单实例滑动窗口每分钟 ≤6 条，防本机脚本狂刷用户微信。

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

## 10. 规则引擎（T24）

> 条件-动作规则：探针 / 时间 / 事件触发 → 建任务入队 / 发通知 / 暂停规则 / 恢复规则 /
> 请求让路。**没有**执行 shell 或任意命令行的动作 —— 动作 kind 是枚举，
> 未知取值在写入口直接 400，模型里也不存在这种能力。
>
> 引擎是纯函数（`internal/ruleengine`）：不读时钟、不写库，时间/探针由调用方注入；
> 推进点 = 60s 全局 ticker（`cmd/arbiter` 的 `startExpiryLoop`，探针/时间规则）/ 每次成功
> `acquire` / `release`（含让路，携带事件）/ `POST /api/rules/run`（手动/脚本立即评估）。

### 规则模型（落库，重启保留）

```json
{
  "id": "rule-ab12cd34", "name": "显存不足时建清理任务", "enabled": true,
  "trigger":   {"kind": "probe", "probe": "vramFreeGB", "op": "lt", "value": 5},
  "condition": {"kind": "mode", "metric": "available"},
  "action":    {"kind": "queue_task", "taskTitle": "清理显存", "resources": {"cpu": 1},
                "durationMin": 10, "priority": "P2"},
  "cooldownSeconds": 300, "priority": 0,
  "createdAt": "...", "updatedAt": "...", "lastFiredAt": "...", "fireCount": 3
}
```

| 字段 | 说明 |
|---|---|
| `trigger.kind` | `probe` / `time` / `event`（必填，只能这三种） |
| `trigger`（probe） | `probe` = `vramFreeGB`/`vramUsedGB`/`vramUtilPct`/`ramFreeGB`/`ramLoadPct`/`cpuPct`/`foregroundBusy`/`leaseCount`；`op` = `lt/lte/gt/gte/eq`；`value` 阈值。探针不可用时 **fail-closed**（不触发） |
| `trigger`（time） | `at`（每天 `HH:MM`）/ `cron`（cron-lite：`分 时 * * 星期`，分时支持 `*`、`*/N`、`a,b`、`a-b`，星期 1=周一…7=周日）/ `everyMin`（每 N 分钟）**三选一**；`days` 限定星期 |
| `trigger`（event） | `event` = `acquire` / `release` / `task_done` / `task_failed` / `preempt` / `task_retry` |
| `condition` / `conditions` | 可选，0..8 条 AND：`probe`（同探针指标比较）、`time`（`from`/`to` 窗口 + `days`）、`mode`（`available`/`reserved`）、`taskCount`（`metric`=任务状态或 `all`）、`leaseCount` |
| `action.kind` | `queue_task` / `notify` / `pause_rules` / `resume_rules` / `yield` |
| `cooldownSeconds` | 两条触发的最小间隔；不传默认 300。显式 0 = **分钟级去抖**：同一分钟最多触发一次（所有触发类型都适用，不是「每次推进都触发」；推进点一分钟内可能被调用多次） |
| `priority` | -100..100，越大越先评估（同轮多规则命中时决定动作顺序） |

动作参数：

| action | 参数 | 语义 |
|---|---|---|
| `queue_task` | `taskTitle` / `taskKind` / `resources` / `durationMin` / `priority` | 创建任务进既有队列；批准规则与 `POST /api/tasks` **完全一致**（空闲时段 approved、保留时段 pending），规则不拥有绕过批准的权限。`Task.origin="rule:<id>"`；同源已有排队/运行任务时不重复创建 |
| `notify` | `message`（≤500 字符） | 写 `events` 表 `kind=rule_notify`（T35 通知中心的数据源之一） |
| `pause_rules` / `resume_rules` | `ruleIds`（空或 `["*"]` = 全部） | 停用/启用规则；可暂停自己 |
| `yield` | `taskId`（空 = 自动挑运行中「可让路且优先级最低」的任务） | 复用 T21 让路语义：只请求、不杀进程。请求方是 `rule:<id>`：**规则存在且启用时请求才有效**；规则停用/删除后，下一次 sweep（acquire 顺带/ticker）按孤儿清掉该请求，不产生超时、不把持有者标 `needsManual` |

### 端点

| 端点 | 请求 | 说明 |
|---|---|---|
| `GET /api/rules` | — | `{rules,count,now,meta}`；`meta` 是允许的 kind/op/事件与上限（界面渲染表单用） |
| `POST /api/rules` | 规则 JSON；无 `id` = 新建（自动 `rule-` + 8 位），有 `id` = 更新 | 成功 `{ok,created,rule}`；校验失败 400 `invalid_param`；更新不存在 404 `rule_not_found`；超过 200 条 400 `too_many_rules` |
| `POST /api/rules/delete` | `{id}` | 成功 `{ok,deleted}`；不存在 404 |
| `POST /api/rules/toggle` | `{id,enabled?}` | 启停；`enabled` 不传 = 翻转。成功 `{ok,changed,rule}`，已处于目标状态时 `changed:false`（幂等） |
| `POST /api/rules/run` | — | 立即推进一轮（探针/时间规则），返回 `{ok,changed,fired,rules}` |

**权限**：规则写接口（POST / delete / toggle / run）**不在** readonly 档的调度脚本白名单里——
本机 AI 代理在只读档下 403 `read_only`，桌面端（`X-Arbiter-Client: desktop`）照常可用。
GET 始终可读。

## 11. 任务队列 DAG（T24）

### 任务字段（`POST /api/tasks` 可选传，`omitempty` 不传行为不变）

| 字段 | 说明 |
|---|---|
| `dependsOn` | 前驱任务 id 数组（≤32）：**全部 `done`** 才允许 acquire；前驱 `failed` → 本任务级联 `failed`；未知依赖/重复/成环在写入口 400 |
| `maxAttempts` | 含首次的尝试次数 0..20：0/1 = 不重试（v1 语义），>1 = 失败自动重排，用尽转 `failed` |
| `retryDelaySec` | 失败后重排延迟秒数 0..86400（0 = 默认 60） |

任务新增只读/运行时字段：`attempts`、`nextRetryAt`、`failureReason`、`origin`；
新状态 `failed`（只在声明了重试策略并耗尽、或依赖失败级联时出现）。

### `POST /api/tasks/deps`　`{"id":"task-xxx","dependsOn":["task-a","task-b"]}`

修改已有任务的依赖（建任务时新节点不可能成环，防环校验在这里）：
只能改 `pending`/`approved` 的任务（其它状态 409 `bad_state`）；
未知依赖/自依赖/重复/成环 → 400 `invalid_param`（成环 `detail` 说明路径）。

### acquire 的 DAG 闸门（顺序：状态 → 重试冷却 → 依赖 → 并发 → 签到/保留 → 资源）

| 错误码 | 状态码 | 含义 |
|---|---|---|
| `retry_pending` | 409 | 失败重试冷却未到；带 `retryAfterSec` / `nextRetryAt` / `attempts` / `maxAttempts` |
| `dependency_blocked` | 409 | 前驱未完成；带 `waitingOn` / `failed` / `missing` |
| `concurrency_limit` | 409 | 同时运行任务数 ≥ `settings.maxConcurrentTasks`（按租约数）；带 `limit` / `running` / `retryAfterSec` |

### 失败 / 重试 / 放弃（`POST /api/release`）

- `result` 为 `failed` / `fail` / `error` 且任务 `maxAttempts>1`：
  - 还有次数 → `attempts+1`、状态回 `approved`、`nextRetryAt=now+retryDelaySec`；
    响应追加 `retryScheduled:true` / `attempts` / `nextRetryAt`；
  - 用尽 → 状态 `failed`，响应追加 `retryScheduled:false` / `exhausted:true` /
    `failureReason` / `failedDependents`（被级联放弃的后继）；
- **没声明重试策略的任务保持 v1 语义**：release 一律 `done`，响应字节不变；
- 审计事件：`task_retry_scheduled` / `task_failed` / `task_dep_failed`（actor=`arbiter`）。

### `GET /api/dag`

返回 `{now,concurrencyLimited,nodes,edges,order,running,maxConcurrent,cycles,failed}`：

- `nodes[]`：`id,title,status,kind,dependsOn,waitingOn,failedDeps,ready,state,attempts,maxAttempts,nextRetryAt`；
  `ready` **只在「依赖全部满足 + 状态 approved」时为 true**（pending 等批准、running、done、preempted 都不算）；
  `state` = `ready`/`waiting`/`pending`/`running`/`done`/`preempted`/`failed`/`retry_wait`/`expired`；
- `edges[]`：`{from:前驱,to:后继}`；
- `order`：稳定拓扑序（前驱在前）；`cycles`：脏数据环（正常为空）；
- `running` 按租约数计；`maxConcurrent` 取 `settings.maxConcurrentTasks`（0=不限）。

设置：`POST /api/settings {"maxConcurrentTasks":1}`（0..64，0=不限，默认 0 = 与加字段前一致）。

### `/api/state` 新增（只增字段）

- `rules`：规则数组（含 `lastFiredAt` / `fireCount` 运行时事实）；
- `dag`：`{order,running,maxConcurrent,cycles,failed}` 摘要（完整节点图在 `GET /api/dag`）。

---

## 12. 只读日历订阅与排期建议（T25）

> 两个**新增**端点，v1 没有；只增不改，不改变任何既有路径/字段/字节。
> 安全边界、事件映射与验证细节见 `docs/MOBILE-PWA-ICS.md` §2/§3。

### `GET /api/ics`（只读日历订阅，RFC 5545）

- 鉴权：`X-Arbiter-Token` 请求头 **或** `?token=<局域网令牌>` 查询参数
  （日历客户端不能自定义请求头）。非本机必带；严格模式本机也带；本机默认放行。
  失败统一 `403 {"error":"unauthorized"}`（不区分没带/带错、不带枚举提示）；
  同来源 1 分钟失败 >10 次 → `429 {"error":"too_many_requests"}` + `Retry-After: 60`。
  该端点不受 AI 访问模式限制（只读 + 令牌门禁）。
- 参数：`from` / `to`（RFC3339 或 `YYYY-MM-DD`，默认现在 → +14 天）、`days`（1..366）、
  `include=calendar,reserved,tasks`（默认全要）。非法参数 400 `invalid_param`；
  区间跨度 >366 天 400。
- 响应：`Content-Type: text/calendar; charset=utf-8`，
  `Content-Disposition: attachment; filename="task-arbiter.ics"`，
  `Cache-Control: no-store`、`X-Robots-Tag: noindex`；`HEAD` 只回头。
- 内容：日程表 free 块（`课表`）、保留段 busy 块（`保留段`）、运行中租约（`运行中`）、
  排期建议（`STATUS:TENTATIVE`，只读建议）。时间一律 UTC；跨天块 DTEND 落在次日；
  标题按 RFC 5545 转义、75 octets 折行（不切 UTF-8 字符）；同一输入输出稳定。
- 只读：handler 不写库、不改任务；订阅端反复拉取幂等。

### `GET /api/schedule/suggestions`（基于实测耗时的排期建议，只读）

- 参数：`days`（1..60，默认 7）、`hourFrom`/`hourTo`（`HH:MM`，默认 08:00–23:00，
  允许 `24:00`）、`maxWindows`（1..5，默认 2）。
- 响应：`{ok,generatedAt,horizonStart,horizonEnd,dayStart,dayEnd,source,total,
  insufficient,unscheduled,items[]}`；`items[]` 每条：
  `{taskId,title,kind(registry|queue),samples,estimateMin,medianMin,maxMin,
  confidence(high|medium|low|insufficient),insufficient,reasonCode?,windows[]}`。
- 语义：`estimateMin = max(1, ceil(历史最长 × 1.2))`（与 `/api/duration-stats` 一致）；
  置信度只看样本数（>=5 high / 3–4 medium / 1–2 low / 0 insufficient）；
  无样本时 `insufficient=true` + `reasonCode=no_samples`，**不给时间窗**；
  有样本但没空闲窗时 `reasonCode=no_free_window`。窗口互不重叠，是建议不是排期承诺。
- 来源：`logs/durations.csv`（`ARBITER_LOG_DIR` 可改）；CSV 不存在 = 正常（按样本不足）；
  CSV 读取的**权限/IO 错误** → 500 `io_error`（不能把读不到历史伪装成样本不足）。
- 只读：不创建任务、不改课表/租约、不写库。

---

## 13. 兼容性承诺

- v1 路径与字段**只增不改**
- 新增字段客户端应忽略
- **安全例外（T36）**：`settings.notifyWechatURL` 不再回传（改回脱敏派生字段）、
  `POST /api/settings` 的空串单独出现不再等于「清除」（需 `notifyWechatClear:true`）、
  `/api/lan-info` 默认不再返回令牌明文 —— 这是有意的安全收紧，不属于「字段只增不改」
  的兼容承诺范围；旧客户端若依赖这些值，改用 reveal 端点或让服务端自己使用。
- 数值型资源字段保持 GB（浮点，两位小数）
- 时间格式保持 naive 本地时间；**不要**给客户端发带时区的时间戳
- 迁移期（v1 Python → v2 Go）两版可并行，端口不同即可；`state.json` 提供导入命令
