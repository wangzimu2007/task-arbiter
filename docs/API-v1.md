# task-arbiter API v1 契约

> 冻结于 2026-11-30。**v2 实现必须兼容本文档描述的响应形状与语义**，因为现有 `wrap-task.ps1` 和 13 条 Windows 计划任务都按这套调用。
> 验收口径：关键端点由 `scripts/ab_compare.py` **逐字段比对**（不是只比长度，也不是逐字节）。v1(Python)/v2(Go) 的 JSON 对象键序、随机 id、时间戳本来就不可能逐字节相同；允许只增字段，删字段或改语义会红（T82 起另加 v2 单边字段断言）。
> 破坏性变更只能新增 `/api/v2/*`，不得改动 v1 语义。

## 0. 通用约定

| 项 | 值 |
|---|---|
| Base URL | `http://127.0.0.1:8787` |
| 绑定 | 仅回环，不对外 |
| 鉴权 | 无（本地单用户） |
| 请求体 | `application/json; charset=utf-8` |
| 请求体上限 | 统一 JSON 写接口 1MB（`Server.Decode`）；**超过即 400 `invalid_param`，不截断**（T79）。课表导入 `POST /api/timetable/import` 单独 8MB（5MB 文件 base64 后的余量），超限同样 400 |
| 连接超时 | 读请求头 5s / 读整个请求 15s / keep-alive 空闲 60s / 请求头总大小 64KB（T79） |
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
| 400 | `invalid_param` | 参数不合法（含请求体超过 1MB） | 修请求 |
| 400 | `days/start/end required` | 课表/窗口缺字段 | 修请求 |
| 404 | `task not found` / `debt not found` / `lease not found` | 对象不存在 | 停止 |
| 404 | `task_not_found` | 显式 `taskId` 不存在（即使同时给了 `leaseId` 也不反查他任务；R1-12） | 停止/刷新 |
| 404 | `lease_not_found` | 显式 `leaseId` 不存在（仅传 `leaseId` 时）或属于其他任务（R1-12） | 重新确认当前轮次 |
| 409 | `not approved` | 任务还在 pending | **不跑**，等批准 |
| 409 | `reserved_now` | 已进入保留时段 | **不跑** |
| 409 | `signin_window` | 签到窗口占用前台（带 `retryAfterSec`） | 等到窗口结束再试 |
| 409 | `yield_requested` | 已请求对方让路（带 `retryAfterSec`、`graceSec`、`holders`；T21 带宽限期） | 重试 |
| 409 | `blocked_by_non_yieldable` | 占用方不可让路（带 `holders`；含签到/游戏/手动/P-1/让路超时转人工） | **不跑** |
| 409 | `no_yield_request` | 主动让路（`POST /api/yield`）时没有待处理请求（T21） | 忽略 |
| 400 | `confirmation_required` | 强制终止缺显式确认（`confirm:true`，T22） | 用户二次确认后重试 |
| 409 | `not_p1` | 强制终止的发起方不是人工钉住的 P-1（T22） | **不杀** |
| 409 | `grace_not_expired` | 让路宽限期还没过，不能强制终止（T22） | 等持有者主动让路 |
| 409 | `kill_forbidden` | 持有者本身是签到/游戏/手动/P-1，绝不终止（T22） | **不杀** |
| 409 | `no_process_report` | 租约没有进程树上报，无法确认归属（T22） | 让 wrapper 先上报 |
| 409 | `process_not_owned` | 根进程启动时间与上报不符（疑似 PID 复用，T22） | **不杀** |
| 409 | `no_live_process` | 上报的进程树已全部退出，无需强杀（T22） | 等其自行释放 |
| 409 | `protected_process` | 进程树命中保护名单/系统关键进程（T22） | **不杀** |
| 409 | `force_kill_failed` | 强制终止部分/全部失败，任务转 needsManual（T22） | 人工处理或重试 |
| 409 | `no_active_lease` | 强制终止时任务没有活跃租约（T22） | 刷新状态 |
| 409 | `lease_superseded` | 显式 `leaseId` 对应的旧租约已不存在（可能已换轮/已完成）；拒绝回退当前租约（R1-12） | 重新确认当前轮次 |
| 409 | `process_identity_unknown` | 强杀计划里存在身份未知的存活进程（缺少创建时间/父子关系不可信）；整单拒绝并保留租约（R1-13/14） | 人工确认或重试上报 |
| 409 | `resource_busy` | 槽位/显存/内存/算力不足（带 `detail`） | 重试或等待 |
| 409 | `lease_expired` | 续租时租约已过期 | 重新 acquire |
| 409 | `not_repayable` | 归还令牌时资源不够 | 稍后再试 |
| 409 | `no window` | 标记签到完成时没有可用窗口 | 忽略 |

### 客户端必须遵守的三条

1. **`fail-open` 只用于「连不上」**，不能用于「明确拒绝」——`not approved` / `reserved_now` / `blocked_by_non_yieldable` 是确定性拒绝，等多久都不会变。
2. **释放前必须 release**，用 `try/finally`；否则槽位要等 `TTL + expiredGraceMin` 才回收；持有进程已死的租约在标记过期的下一轮 tick 立即释放，不再等满宽限。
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

T22（阶段 2，已实现）在阶段 1 之上增加强制终止路径：

```
running ──P-1 请求方显式确认 + 让路宽限期已过──▶ 强制终止持有者进程树 ──▶ preempted（自动重排队）
                                                  └─部分/全部失败──▶ 保持 running + needsManual（租约不释放，不假装成功）
```

边界：只有**人工钉住的 P-1 任务**能发起、调用方必须显式 `confirm=true`；持有者是
签到/游戏/手动/P-1 时绝不杀；必须先上报进程树且根进程启动时间对得上（防 PID 复用）；
命中保护名单/系统关键进程整单拒绝；签到窗口/游戏窗口的前台进程天然不可让路，因此
也走不到强制终止。

### 租约（lease）

```
active ──超过 expiresAt──▶ expired（仍占槽；下一 tick 明确已死则释放，活/未知等宽限）
                              │
                              └──持有进程或已上报工作根仍存活──▶ overrun=true，继续占槽，最长 180min

yield 请求（宽限期 180s）──▶ 持有者到安全点释放 ──▶ 任务进 preempted
                         └─宽限期过仍未让路 ──▶ yieldRequested.timedOut=true + 任务 needsManual（不杀进程）
```

**PID 三态与活根保护（R1-07/08，2026-12-15）**：`PIDAlive` 只有“明确死亡”（PID 越界 /
`OpenProcess` 报 `ERROR_INVALID_PARAMETER` / `WaitForSingleObject` 已 signaled）才返回 false；
`ACCESS_DENIED`、`WaitForSingleObject` 失败等**未知**一律按存活保守处理，因此不会触发提前回收或 dead-holder
release。提前回收（`ReapDeadHolders`）和过期回收（`MarkExpiredWithGrace`）共用同一规则：
`holder` 或 `ProcessReport.root` 任一仍活都保留；root 活到期后按 `overrun` 处理（180min 硬上限
不变），二者都明确死亡才释放。`lease_expired` 只进应用内；`lease_overrun` 可外发；均不改变上述状态。
通知正文不把查询未知断言为“仍在运行”，也不承诺宽限期后必释放（宽限后仍活/未知转 `overrun`，180min 上限才回收）。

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

**通知渠道脱敏（T42 起）**：`/api/state` 新增只读字段 `notifyChannels`（没有渠道时为
空数组），元素形状：

```json
{"id":"ch-a","type":"webhook","name":"我的 Webhook","enabled":true,
 "minSeverity":"warn","quietHours":{"from":"23:00","to":"07:00"},
 "configured":true,"hint":"hooks.example.com…abcd"}
```

渠道配置（token / SMTP 密码 / webhook URL）只存在于服务端
`<数据目录>\notify-channels.json`，**不会**出现在 `/api/state`、任何渠道 API 响应、
审计 detail 或发送记录里。`hint` 只是核对提示（主机名 + 密钥末 4 位），不足以还原密钥。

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
- `ledger.vram` / `ledger.ram` 都带 `error` 键（正常时 `null`）；v2 兼容层固定输出 `null`，
  degraded 的具体错误文本看探针日志（T82 说明，见 §9）。

**`debts[]` 元素（T82 补齐）**：每个元素 = 令牌原始对象
（`id/holder/holderName/chain/resource/snapshot/state/createdAt/staleAfterMin/repayRequested/tries`，
可能带 `restoreLeaseId`）+ 三个**读时计算**字段：

| 字段 | 含义 |
|---|---|
| `repayable` | 现在能不能还（`bool`） |
| `repayHint` | 为什么能/不能还（中文提示，与 `GET /api/debts` 的 `check[].hint` 同源） |
| `freeRealGB` | 按「装得下」口径算出的可用量（GB，两位小数；探针 degraded 时为 `null`） |

v2 曾经只输出 `core.Debt` 原始结构（缺这三个字段），消费方据此判断「现在能不能还」会静默失效。

**T45：CPU 槽位 vs 利用率（只增字段，老客户端忽略即可）**

**network 权重（CARD-A Phase1/2/3）**：network 不再按布尔独占，而按四档权重累计。容量仍为 1.0：

| class | 权重 | 默认判定 |
|---|---:|---|
| `stream` | 0.8 | `durationMin>60`、`kind=game` 或声明 `foreground` |
| `bulk` | 0.6 | 仅显式 `networkClass=bulk` |
| `normal` | 0.15 | `16..60` 分钟 |
| `light` | 0.01 | ≤15 分钟且不占前台 |

因此长任务 + 签到/巡检/发帖准备可以共存，两个重任务仍互斥。
`POST /api/tasks` 可显式传 `networkClass`（stream/bulk/normal/light）；也可传 `networkKBps` 做 Phase2 速率预留。
`settings.networkBudgetKBps` > 0 时启用**速率模式**：network 改由 KB/s 预算判定，不再被权重容量挡住；
默认速率 `stream=8000 KB/s`、`bulk=16000`、`normal=1000`、`light=10`，任务可显式 `networkKBps` 覆盖。
两个 stream 默认共 16000 KB/s，只要预算 ≥16000 就能并行；`light` 任务保留 burst 通道。
budget=0 或任务未声明 network 时，仍走权重模式。

**测速 v3（日校准 + 小时健康检查）**：

- **日校准**：每 24 小时在 `leases=0` 时做 **3 轮 × 4 路并行**，
  每轮预热 1 秒 + 固定稳态窗口 2 秒；取 **P30 聚合吞吐**；预算 = P30 ×0.8。
  指标：`networkMeasuredKBps`（聚合 P30）、`networkMeasuredSingleKBps`（单流中位数）、
  `networkSpeedTestLatencyMs`、`networkSpeedTestJitterMs`、`networkSpeedTestSource`。
  预算变化 <20% 时不改，防抖；失败不覆盖已有预算。
- **小时健康检查**：每 1 小时只测 2MB 可达性/延迟，写 `networkHealthAt/networkHealthLatencyMs/networkHealthError/networkHealthSource`，不改预算。
- **国内源恢复自动切换**：健康检查若命中 huaweicloud/ustc/tuna，而当前校准来源不是国内，立即补跑一次校准，把预算切回国内。
- 有租约时跳过；数据量约 `3轮×2秒×4流×实测速率 + 48MB/天`。

**优先级让路**：network 不足时，只有**严格更高 P 级**（P-1..P3 的 rank）能对低 P 级
network 租约发 `yield_requested`；低任务 wrapper 收到让路后退出，高任务重试。
同 P 级不互踢，仍返回普通 409。
`GET /api/slots/network` 返回 `capacity/used/free/rateUsedKBps/rateBudgetKBps/holders[]/retryAfterSec`；
holder 含 `taskId/title/leaseId/class/weight/networkKBps/expiresAt`。
`/api/state.leases` 的 `networkWeight/networkClass/networkKBps` 是实际值；旧租约缺省按 `stream` 兼容。

**CPU 短任务（CARD-A Phase3）**

普通任务声明了正数 `resources.cpu`，`durationMin` 在 1 至 15 分钟内（含两端）且未声明
`foreground` 时，只免 CPU 槽位。内存探针、扣除借出资源后的可用内存、总体 CPU 利用率
和任务所需的 GPU 等条件仍按原策略判断。任务仍计入 `settings.maxConcurrentTasks`。
声明 16 分钟及以上、时长未知或声明前台的任务不享受该豁免。签到走独立准入规则，
即使跳过准入检查，发出的租约也按声明计入 CPU 槽位。

`GET /api/state` 中的 `leases[].cpuSlotExempt` 是可选布尔值，在发放租约时确定。
`true` 表示该租约占用 0 个 CPU 槽位，`leases[].resources.cpu` 仍保留声明数量。
字段为 `false` 或缺失时按声明数量计入。旧租约不回算、不批量迁移，续期或修改 TTL
不会重新判定。排程预测沿用已有租约的标记，对待排任务按声明时长判定，历史估时只改变预测区间。

客户端应读取 `usage.cpu` 或 `cpuSlots.used`，直接累加 `resources.cpu` 会高估占用。
例如容量为 1，只有一份声明 `cpu=1` 且 `cpuSlotExempt=true` 的租约时，已用为 0，
`cpuSlots.free`、`ledger.cpu.slotsFree` 和 `GET /api/free-slots` 的 `slots.cpu.free` 均为 1。
`ledger.cpu.verdict` 描述整体槽位与利用率状态。即使槽位已满，符合豁免条件的任务仍可申请，
最终结果以 `acquire` 为准。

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

**T22 抢占阶段 2 的新增读字段**（只增不改）：

- `leases[].processReport`：持有者上报的进程树（`taskId` / `leaseId` / `root{pid,name,startedAt}` /
  `children[]` / `reportedAt` / `source`）；没有上报的租约不出现该字段；
- `tasks[].forceKill` 与 `preempted[].forceKill`：最近一次强制终止结果
  （`at` / `byTaskId` / `byTitle` / `actor` / `confirmed` / `success` / `partial` /
  `alreadyExited` / `killed[]` / `failed[]` / `rejected[]` / `reason`）；
- `interrupt` 快照追加 `forceKilled`（是否强杀产生）、`forceKill`（同上）、
  `processReport`（强杀时依赖的进程树）；恢复后仍有 `recoveredAt` / `requeueReason`；
- `policy` 块追加 `forceKillP1Only: true`、`forceKillConfirmRequired: true`、
  `forceKillRequiresProcessReport: true`（UI 据此显示强杀入口与风险文案）。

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
| `title` | 是 | 默认**不再**按标题授予签到特权（仅 `kind=signin`；个人兼容需 `settings.signinTitleCompat=true`，见 R3-V2 行为变更） |
| `resources` | 是 | `foreground` / `gpu` / `cpu` / `network` 的子集 |
| `durationMin` | 否 | 默认 30 |
| `manual` | 否 | 手动任务：永远 approved，不受保留时段限制 |
| `kind` | 否 | `image`/`video`/`game`/`signin`/`file`/`verify`…决定默认资源预算 |
| `priority` | 否 | `P0`–`P3`，默认 `P2`；影响让路判定 |
| `preapproved` | 否 | 预批准（**只对后台任务有效**，前台任务在保留时段仍需批准） |
| `vramGB` / `ramGB` | 否 | 显式覆盖 `kind` 的默认预算；取值 `0..128`（GB），0 表示显式不需要该类资源；负值 / 超过 128 → `400 invalid_param`（T77，防负值绕过准入闸门） |
| `dependsOn` / `maxAttempts` / `retryDelaySec` | 否 | T24 任务队列 DAG：依赖/重试策略，见 §11 |

返回：`{"ok":true,"task":{...}}`，`task.status` 为 `approved` 或 `pending`，`task.reason` 说明原因。

### `POST /api/tasks/delete`　`{"id":"task-xxx"}`

删除任务并释放其租约。**T1 enforce**：带 active lease 的任务，非 holder 删除返回 `403 not_lease_holder`；无 lease 的清理保持兼容；桌面身份豁免。

### `POST /api/tasks/cleanup`　批量清理未运行/已停任务

面向模型/自动化的便捷清理：只处理**无 active lease** 的 `approved / failed / expired / preempted` 任务。

```json
{"status":"approved","olderThanMin":10080,"limit":200,"dryRun":true}
{"status":"approved","olderThanMin":10080,"limit":200,"ids":["task-a","task-b"],"dryRun":false}
```

- **两阶段（自动调用方必须遵守，S1-A）**：先 dry-run 预览；执行请求**必须同时带与预览一致的 `status`、`olderThanMin`、`limit`**（如 `status:"approved"`、`olderThanMin:10080`、`limit:200`），并只把成功预览响应里的非空 `matched` 数组映射为 `ids`；不得只传 `ids`。预览响应异常、`matched` 缺键/`null`/空数组/含空白或非法 ID 时停止，不降级为宽筛选。人工宽清理（省略 `ids`）仍按原兼容语义。
- **省略 `dryRun` = 只读预览**（直接读库，不保存状态、不写审计）；必须显式 `"dryRun":false` 才删除；建议先预览，自动执行必须**把成功预览返回的非空 `matched` 数组映射为固定 `ids`** 再执行（S1）；执行请求的 `status`、`olderThanMin`、`limit` 必须与预览完全相同（见上）。
- **`ids` 严格语义**：省略/`null` = 不限定范围（人工宽清理）；一旦传 `ids`，必须非空且至少含一个非空白 ID；空数组/全空白 → `400 invalid_param`，不会再被当成“没传”而扩大成全量。执行时在同一写锁内重新核对 ID/状态/年龄/租约/保护条件（预览后才获批/重试/恢复/被依赖的任务会跳过并出现在 `skipped`）。
- **保护（S1）**：以下任务即使满足状态/年龄/无租约也跳过并记 `skipped.reason`：`approval_valid`（仍在 TTL/scope 内的批准）、`retry_pending`（`nextRetryAt` 在未来）、`retry_unconsumed`（启用重试且已失败过、仍 approved 无租约——即使已到点也保守保留；重置或耗尽转 failed 后才离开）、`recently_reset`（`resetAt` 7 天内）、`recently_requeued`（`requeuedAt` 7 天内）、`recently_recovered`（`interrupt.recoveredAt` 7 天内）、`needs_manual`、`dependency_referenced`（被未完成/未失败任务的 `dependsOn` 引用）、`unknown_activity`（`createdAt` 缺失/不可靠）、`active_lease`（有租约或 `leaseId` 残留）。7 天窗口为严格 `<`（恰满 7 天不再命中）；`running / done` 不允许，历史保留。`resetAt`/`requeuedAt` 为 omitempty 新字段，旧数据缺省按无记录处理。
- **审计原子性（S2）**：删除与 `task_cleanup` 审计在同一 SQLite 事务提交；保存失败或审计插入失败 → `500` 且整事务回滚（任务仍在、无删除审计）；只有提交成功后才撤销 execution token。dry-run 不写删除事件。
- 最多 200 条（`limit` 默认 50）；`failed / expired / preempted` 同规则保护。
- 空结果形状：`matched` / `deleted` / `skipped` 始终是数组（空时 `[]`，不是 `null`）。
- 自动清理策略（检查点）：**当前仍仅 dry-run 预览**；启用前置（S1-A/B、C1-A、C2-A 复核通过 + **删前备份** `POST /api/backup` 成功且核对 + 固定筛选/固定非空 IDs + 隔离验证）见 `.handoff/AUTONOMY.md` §3 与 Codex 增量复核结论；未满足前不自动删除。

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
- 成功（字段完整形状）：

```json
{"ok":true,
 "lease":{"id":"lease-xxx","taskId":"task-xxx","holderPid":12345,"expiresAt":"..."},
 "reportToken":"<per-lease report token>",
 "task":{"id":"task-xxx","status":"running",...}}
```

  **注意**：租约稳定标识是 `lease.id`；`lease.leaseId` 是旧误读，不存在。
  `reportToken` 用于 `/api/processes` 的 holder 身份证明。
- 失败：409，见错误码。前台冲突（`foreground_user_other` / `foreground_user_playing` /
  `foreground_probe_unavailable`）的 `foreground` 事实包含
  `pid/process/title/sessionId/isGame/idleSec/locked/away/detected`；
  `away=true` 表示命中当前可用/离开块，`idleSec>=300` 或 `locked=true` 表示用户空闲/锁屏。
- 用户空闲（`idleSec>=300`、`locked=true` 或 `away=true`）时，前台任务可直接 acquire；
  用户正在操作时仍要求显式 takeover。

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

> 持有进程已死时（含未到期，提前收尾），普通本机调用方也可 release（写 `lease_release_by_dead_holder` 审计），不再要求桌面 token/同 PID；活 holder 或 `ProcessReport.root` 仍活着时仍只允许同 PID/reportToken/桌面。

```json
{"taskId":"task-xxx","leaseId":"lease-xxx","result":"ok|signed|failed"}
```

- `result=signed` 且任务是签到类 → 自动标记该签到窗口已完成
- 幂等：重复调用不报错
- **T1 enforce**：能反查到 callerPID 且与 lease.holderPid 不同 → `403 not_lease_holder`；桌面身份豁免；反查不到 PID 时必须带 per-lease `reportToken`（`X-Arbiter-Report-Token` 头或 acquire 返回的 token）；有效则放行，否则 403。

**T21 让路语义**：`result=yielded`（或等价的 `preempted`）表示「收到让路请求、已到安全点
让出资源」——这是 v1 `wrap-task.ps1` 收到让路后的标准动作（退出码 4）。此时：

- **不**把任务标成 `done`，而是标成 `preempted`（暂停/中断快照）：释放租约、记录
  `interrupt` 快照（见 §2），按冷却自动重排队，或人工 `POST /api/tasks/resume`；
- 不记录实测耗时（被中断的一轮不是完整运行，拿去校准 `durationMin` 会失真）；
- 响应在原有 `{"ok":true,"released":...,"result":...}` 之外追加
  `preempted:true`、`task`、`interrupt`、`requeueAt`（只增不改）。

阶段 1 **不杀进程**：服务器只会「请求让路」，是否让、什么时候让由持有者决定；
宽限期（默认 180s）过了仍未让路，持有者被标 `needsManual=true`（不杀、不抢占）。
阶段 2（T22）在此之上提供 `POST /api/preempt/force-kill`：只有 P-1 请求方显式确认、
且持有者上报过进程树时，才会强制终止进程树（保护名单/签到/游戏/手动/P-1 绝不杀）。

### `POST /api/renew`

```json
{"id":"task-xxx","ttlMin":20}
```

- `ttlMin` 1–240
- 成功：`{"ok":true,"lease":{"expiresAt":"...","renews":2}}`
- 已过期：409 `lease_expired`（**不要再重试续租，直接继续跑并在 finally 里 release**）
- **T1 enforce**：非 holder renew → `403 not_lease_holder`；桌面身份豁免。\n- **桌面续租**：UI 显示完整 `expiresAt`+剩余时间，提供 `+1h/+4h/+12h`；普通任务 TTL 上限 240 分钟，P-1/model 上限 720 分钟。

### `GET /api/yield?taskId=task-xxx`

```json
{"yield": true, "request": {"by":"task-yyy","byTitle":"工作台出图","at":"..."},
 "deadline": "2026-12-01T10:01:30", "retryAfterSec": 60, "timedOut": false}
```

有安全点的任务应主动 release；单张出图这类没有安全点的，等它跑完即可。

T21 追加：`deadline`（宽限期截止，可能缺省）/ `retryAfterSec`（剩余秒数）/ `timedOut`
（宽限期已过）。客户端应赶在 `deadline` 前到安全点释放（`result=yielded`）。

> **调用者字段白名单（R3-V4/R3-V5 C16）**：上面的 `request.byTitle`、`task`/`interrupt` 的 title/reason/preemptReason、租约 title/yieldRequested 等自由文本**仅受信桌面**（`X-Arbiter-Client: desktop` + 桌面身份）返回。非受信桌面/外部调用者按白名单只回：`GET /api/yield` 的 `yield/timedOut/retryAfterSec/deadline` 与 `request{by,at,deadline}`；`POST /api/yield` 的 `ok/preempted/requeueAt` 与 `task`/`interrupt` 无自由文本字段；`POST /api/renew` 的 `ok/batchId/hold` 与 `lease{id,taskId,batchId,startedAt,expiresAt,expired,renews}`。依赖 `byTitle` 的旧调用者需改用受信桌面或按任务 ID 自行关联；非受信路径不保证标题/原因可见。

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

### `POST /api/tasks/{id}/reset`

失败任务重试/重置（T63；2026-12-03 扩展）：把失败任务放回队列重跑。

- 接受 `status=failed`，或 `status=done` 且带 `reportedFailure`（普通 `release result=failed`
  按 v1 语义记 done 的任务）；**普通 done 仍 400 `invalid_param`**，不越权改状态机；
- 按**建任务的批准规则**重新判定，与 `POST /api/tasks` 共用同一份实现
  （`manual` / 签到类 / `preapproved` / 非保留时段 → `approved`；保留时段 → `pending` 等批准）；
  不伪造 `approvedAt`，因此不能靠重置绕过保留时段的「60 分钟内批准过」判定；
- 清空失败痕迹：`attempts`、`nextRetryAt`、`failureReason`、`needsManual`、`manualReason`、
  `leaseId`、`reportedFailure`、`lastResult`；**保留** `dependsOn` / `maxAttempts` / `retryDelaySec`
  （重试策略属于任务定义）；
- **不级联重置**依赖它的任务：被级联标 `failed` 的后继各自是独立失败记录，需要逐个 reset；
- 成功：`{"ok":true,"task":{...},"fromStatus":"failed|done"}`（task 带读时计算的优先级字段，
  与创建任务一致）；
- 不存在 → 404 `task_not_found`；非 POST → 405 `method_not_allowed`；
- 审计：`task_reset`（actor 区分 `desktop` / `api`），detail 带重置前现场；
- 属于人工/桌面操作：**不在只读档的调度脚本白名单里**（桌面端自动豁免），
  只读档下本机代理调用会 403 `read_only`。

### `POST /api/processes`　`{"taskId","leaseId","rootPid","rootName","rootStartedAt","children":[...]}`

持有者上报**本次运行的进程树**（T22）。服务端填 `reportedAt`（不信客户端时间），
同一租约多次上报以最新一次为准（覆盖式）：

```json
{"taskId":"task-xxx","leaseId":"lease-yyy","rootPid":12345,"rootName":"powershell.exe",
 "rootStartedAt":"2026-12-02T03:00:00","source":"wrap-task",
 "children":[{"pid":12346,"name":"python.exe","startedAt":"2026-12-02T03:00:01"}]}
```

- `children` 里的重复 PID / 根 PID / 非法 PID 会被忽略；上限 256 个；
- 上报内容只用于强制终止前的归属校验（根进程启动时间必须对得上，防 PID 复用），
  不影响任何调度判定；
- 成功：`{"ok":true,"taskId":...,"leaseId":...,"rootPid":...,"processCount":N,"reportedAt":...,"source":"wrap-task"}`
- 参数错误 → 400 `invalid_param`；任务不存在 → 404 `task_not_found`；
  任务没有活跃租约 → 404 `lease_not_found`（没有租约的进程树无法绑定到一次运行）；
- 仓库内提供了一个上报脚本 `scripts/report-process-tree.ps1`（支持独立调用或 dot-source），
  v1 原版 `wrap-task.ps1` 不在本仓库、未改动，接入层需要显式调用它。
- **权限与身份（T22 加固后）**：`/api/processes` 只认 per-lease `reportToken` + `holderPID`
  归属校验，**不需要桌面标记**。readonly 档不在白名单（403 `read_only`），调用方需要显式切
  `readwrite`；带 `X-Arbiter-Client: desktop` 但进程身份不符会被 403
  `desktop_identity_mismatch`。上报脚本已改为 readwrite + `-ReportToken`、**不带 desktop 头**
  （普通进程冒充桌面端会被身份层拒绝）。
- **仅本机（T52 复审修复）**：PID / 进程树都是主机概念，局域网设备（含 `lan-write` 档）
  拿到令牌也没有合法用途 —— 非回环请求在进 handler 前直接 403 `unauthorized`
  （此前 `lan-write` 下会落到 400 `invalid_param`，与 `docs/LAN-ACCESS.md` §2.1 不符）。
  本机调度脚本走回环、且本来就不带桌面身份，不受影响。

### `POST /api/preempt/force-kill`　`{"taskId","leaseId","byTaskId","confirm":true,"reason"?}`

宽限期后**强制终止**持有者进程树（T22）。仅限人工钉住的 P-1 请求方，且必须显式确认：

```json
{"taskId":"task-holder","leaseId":"lease-yyy","byTaskId":"task-p1",
 "confirm":true,"reason":"P-1 紧急任务等不及"}
```

前置条件（任一不满足直接 4xx，**不杀任何进程**）：

1. 租约存在且任务在跑；
2. 租约上有让路请求，且 `yieldRequested.timedOut=true`（宽限期已过）；
3. 发起方（`byTaskId`，缺省取租约上的 `yieldRequested.by`）必须是 **P-1** 且仍在排队；
4. 持有者本身不是 签到 / 游戏 / 手动 / P-1（`kill_forbidden`）；
5. 租约上报过进程树，根进程启动时间与上报吻合；租约上有 `holderPid`（wrap-task 自身）时，
   根进程还必须是它本身或其后代（`no_process_report` / `process_not_owned`）；
6. 进程树里没有保护名单成员/系统关键进程（`protected_process`，整单拒绝，不杀一半）。

成功：进程树终止后租约释放、任务进入 `preempted`（带中断快照 + 强杀记录），
按冷却自动重排队；P-1 请求方可以立刻 acquire：

```json
{"ok":true,"preempted":true,"killed":[{"pid":12346,"name":"python.exe"},{"pid":12345,"name":"powershell.exe"}],
 "failed":[],"rejected":[],"task":{...},"interrupt":{...},"requeueAt":"2026-12-02T03:05:00","forceKill":{...}}
```

部分/全部终止失败（例如 Access denied）→ 409 `force_kill_failed`，任务保持 `running`
并标 `needsManual=true`、租约**不释放**，逐 PID 失败原因在 `failed[]`（**不假装成功**）；
修好后可用同样请求重试。已经成功强杀过的任务重复请求 → 200 `{"ok":true,"alreadyKilled":true}`
（幂等，不重复终止）。

写审计事件：成功 `task_force_killed`，失败 `task_force_kill_failed`；重复/被并发覆盖
`task_force_kill_duplicate` / `task_force_kill_superseded`。

**T22 加固（默认关闭 + 密码 + 桌面身份）**：强杀默认**关闭**，必须先由用户在桌面端用密码
打开，并用密码换短时令牌；`{"authToken":"<...>"}` 必填（也可放 `X-Arbiter-Preempt-Token` 头，
默认 5 分钟，改密码/关开关即撤销）。请求还要通过四层闸门（顺序固定）：

1. 本机 + 桌面标记 + 正确 capability + **可信桌面身份**（调用方进程镜像路径/哈希 = 部署 pin）
   → 否则 403 `desktop_capability_required` / `desktop_identity_mismatch` /
   `desktop_image_untrusted`；
2. 功能开关 `settings.forceKillEnabled=true` → 否则 403 `force_kill_disabled`；
3. 来源未被密码失败限流锁定 → 否则 429 `preempt_locked`（`retryAfterSec`）；
4. `authToken` 有效 → 否则 401 `bad_auth_token`。

> **当前实际不可达（fail-closed）**：`wrap-task.ps1` 还未接入 `/api/processes` 上报进程树
> （仓库里只有工具脚本 `scripts\report-process-tree.ps1`，包装器没有调用它），所以租约没有
> `processReport` → 强杀停在前置条件 5，返回 409 `no_process_report`。包装器接入前阶段 2
> 不会误杀任何进程。

---

## 4.5 T22 加固：强制终止开关 / 密码 / capability / 桌面身份

> 本节覆盖 T22 加固后（第一~五轮）的全部新增语义；旧版「只有 X-Arbiter-Client 头」的口径
> 全部作废。

### guard 端点（桌面 capability + 桌面身份，默认关闭）

| 端点 | 请求 | 成功响应 |
|---|---|---|
| `GET /api/preempt/guard` | — | `{"enabled":false,"configured":false,"lockedSeconds":0}` |
| `POST /api/preempt/guard/enable` | `{"password"}` | `{"ok":true,"enabled":true,"configured":true,"firstTime":bool,"settings":{...}}` |
| `POST /api/preempt/guard/disable` | `{"password"}` | `{"ok":true,"enabled":false,"configured":true,"settings":{...}}` |
| `POST /api/preempt/guard/password` | `{"oldPassword","newPassword"}` | `{"ok":true,"configured":true}` |
| `POST /api/preempt/auth` | `{"password"}` | `{"ok":true,"token":"<...>","expiresAt":"..."}` |

- 密码哈希存 `<服务数据目录>\force-kill-auth.json`（PBKDF2-HMAC-SHA256、20 万次迭代、
  16B 随机盐；文件 ACL 收紧），**不可找回**：服务模式（LocalSystem）需管理员删除；本地库
  模式归当前用户、通常可直接删除。
- `enable` 首次 = 设置密码并启用（响应 `firstTime=true`，写审计
  `force_kill_guard_first_enabled`）；已配置 = 校验密码后启用。
- 失败限流（复审 C）：**同一来源 IP 在 `/api/preempt/auth` 连续失败 8 次 → 锁定 90 秒**；
  guard 管理端点的密码校验**不计数、也不受锁定影响**（被刷锁时仍能改密/关闭）。
- 错误码：400 `weak_password` / 401 `bad_password`（auth 第 8 次起带 `retryAfterSec`）/
  403 `desktop_capability_required` / 404 无 / 409 `not_configured` / 429 `preempt_locked`。
- 审计：`force_kill_guard_enabled` / `force_kill_guard_first_enabled` /
  `force_kill_guard_disabled` / `force_kill_password_changed` / `preempt_auth_failed`
  （不含密码/令牌/哈希）。

### capability + 桌面身份（P1）

- **capability**：服务启动时生成 32B 随机 capability（64 hex），优先写
  `%PROGRAMDATA%\arbiter\desktop-cap.txt`（回落 `%LOCALAPPDATA%`），**服务重启即轮换**。
  **凡带 `X-Arbiter-Client: desktop` 的请求（读+写、全部路径）都必须带正确
  `X-Arbiter-Desktop-Cap`**，否则 403 `desktop_capability_required`。普通无标记读请求不受影响。
- **桌面身份**：cap 之外还要求调用方进程可信 —— 服务按「监听端口 + RemoteAddr」反查客户端
  PID（只接受回环），`QueryFullProcessImageNameW` 取镜像路径，必须等于 pin 的安装路径，且
  **该路径文件内容 SHA-256 = pin 哈希**。任一失败 → 403 `desktop_identity_mismatch`
  （响应不含路径/哈希/PID）。
- **pin**：`%PROGRAMDATA%\arbiter\desktop-exe.json`（回落 LOCALAPPDATA），内容
  `{"path","sha256","updatedAt"}`；服务启动加载、按 mtime 重载；**fail-closed**：pin 缺失/
  不合法 → 所有桌面标记请求 403（桌面端整体不可用；本地库模式进程内不受影响）。
- **ACL 是主边界，身份校验是第二道防线（第五轮复审）**：
  - 文件属性（size/mtime/fileID/ChangeTime）**都可被同用户伪造**（
    `SetFileInformationByHandle(FileBasicInfo)` 能写 ChangeTime），因此**不缓存哈希**：
    每次身份校验都重新打开 pin 目标、在**同一句柄**上读完内容算 SHA-256；读前后同句柄各
    Stat 一次，size/mtime 变化重试一次、仍不稳定 fail-closed。
  - **服务端自检**：每次校验检查 pin 目标是否可被非管理员身份写（owner 必须
    SYSTEM/Administrators/TrustedInstaller；DACL 无非受信写 ACE；reparse point 拒绝）。
    可写 → 403 `desktop_image_untrusted`（部署漏收紧即 fail-closed），启动日志醒目告警。
- **安装位置与祖先链（第七轮复审 P1-A/P1-B）**：pin 路径不只看叶子文件 —— **从盘根到叶子的
  每一级**都必须是 SYSTEM/Administrators/TrustedInstaller 所有、无 reparse point、无「非受信
  写 ACE」（目录级看 DELETE / WRITE_DAC / WRITE_OWNER / FILE_DELETE_CHILD；文件级看内容/
  属性/ACL/DELETE），叶子文件还必须 NumberOfLinks=1（硬链接拒绝）。任一不满足 → 403
  `desktop_image_untrusted`。原因：祖先目录可被同用户改写时，攻击者可以「改名已收紧的安装
  目录 → 原路径放 payload 启动 → 再改回来」，此时进程镜像路径仍是 pin 路径、叶子哈希也对。
  **因此桌面端必须安装在 Program Files**（`$PROGRAMFILES64\arbiter`）：LOCALAPPDATA 等
  用户可写位置一律不满足前提，会被 fail-closed。安装器需提权（UAC），升级必须走提权部署。
- **性能开销（第七轮 P3）**：每次桌面请求都要重新打开 pin 目标并算一遍 SHA-256（无缓存）。
  以 20MB 镜像估算约几十 ms/次（本机 NVMe 实测远低于 100ms）；桌面端 5s tick 轮询下
  平均 CPU 占用很低，若镜像异常大（>100MB）需在部署时评估。安全与可伪造属性的取舍：不缓存。- **部署 fail-safe**：`scripts\harden-install-acl.ps1` 收紧安装目录 ACL 并**显式校验**
  （owner/断继承/无非受信写 ACE/路径无 reparse point），失败非 0 退出；
  `deploy-elevated.ps1` / `setup-deploy-task.ps1` 按 **ACL → 校验 → 写 pin** 顺序执行，
  任一步失败不写 pin；`write-desktop-pin.ps1` 写 pin 前再独立校验安装目录/exe 不可被
  非管理员改写。收紧后仍允许桌面运行与用户读取；**以后桌面升级必须走提权部署**。
- **进程内模式**（本地库模式 `App.*` → `api.Server.HandleJSON`）：RemoteAddr 源端口约定为 0
  （真实 TCP 不可能出现），视为用户自己的桌面壳，不做 PID 反查。
- **测试/A-B 逃生开关**：`ARBITER_ALLOW_UNVERIFIED_DESKTOP=1`，且**只在
  `arbiter serve -probe fake` 时生效**（`service run` 永不生效），只跳过进程身份、cap 仍必须
  正确。**仅测试/A-B 环境设置**，生产服务绝不设置。A/B 脚本同时使用 `-probe fake` + 该变量。
- **测试隔离要求**：`go test ./...` 不得改写真实 `%PROGRAMDATA%`/`%LOCALAPPDATA%` 的
  `desktop-cap.txt` / `desktop-exe.json`；`cmd/desktop`、`internal/api`、`internal/apibase`
  的 TestMain 都把环境变量指到临时根，`cmd/desktop` 还在测试前后断言真实文件哈希/mtime 未变。

### 残余风险（如实记录）

- capability 是软秘密（同用户可读）；**ACL 是主边界，身份校验每次重新哈希**；
  「注入桌面进程 / 读取其内存 / 在校验瞬间替换内容」等更高权限或竞态类攻击不在本层防护范围；
- **LOCALAPPDATA 等用户可写安装位置不满足主边界前提**：服务端祖先链自检会判定
  `desktop_image_untrusted`（fail-closed，所有带 desktop 标记的请求含 GET 全部 403；
  **桌面端整体不可用，不是仅部分功能受影响**；本地库模式进程内除外）；
  生产必须 Program Files 安装 + LocalSystem 服务 + 提权部署；
- 桌面端数据/配置仍放 `%LOCALAPPDATA%\arbiter`（用户可写，属于数据不涉及身份）；
- pin 缺失 → 桌面端整体不可用（fail-closed），部署流程必须生成 pin；
- `wrap-task.ps1` 未接入进程树上报前，强杀实际不可达（409 `no_process_report`）。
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

### 一次性日程（`date`）

- 一次性 **free** 块（`POST /api/calendar` 带 `date`，或 `POST /api/status-overrides` 的 `status=free`）是普通日程：在 `state.timetable.blocks` 与 `state.calendar[]` 中都带可选 `date`；`days`/`weeks` 仅在请求未提供时为 `null`（`POST /api/calendar` 带 date 时可不传 days/weeks）。
- 循环课表块不带 `date`（`date,omitempty`，旧 v1 形状字节不变）；`timetable.blocks` 是准入/日期的真相源；旧数据不回填、无需迁移；v1 客户端忽略未知 `date` 键即可。
- 一次性 **reserved** 块（`POST /api/status-overrides` 的 `status=reserved`）**不进入** `state.calendar[]`，只进 `state.timetable.blocks`（`policy=busy`、`date` 为起始日）；`state.reservedLegacy[]` 由 `timetable.blocks` 转换派生，一次性 busy 会带 `date`；`state.reserved[]` 仍直接取存储数组（旧接口/旧数据），不保证包含所有一次性段；不新增别名。
- `Window` 现在支持可选 `date`（`omitempty`，旧循环段 JSON 字节不变；见 `state.reserved[]`/`reservedLegacy[]` 与导入）。语义与 `Block.Date` 一致：**`date` = 区间起始日**，一次性块只看具体日期、忽略 `days`/`weeks`。**写接口边界（C2-A）**：`POST /api/reserved` 仍只按星期写入（校验强制要求非空 `days`，不读取/不复制 `date`；带 `date` 的成功请求仍会按 `days` 每周重复）；一次性 reserved 请用 `POST /api/status-overrides` 的 `status=reserved`（按日生成 `date` 块）；`POST /api/calendar` 支持 `date`（一次性 free）；`POST /api/status-overrides` 的 free 同样生成按日块。
- **跨午夜（C1/C1-A）**：一次性块先算**完整绝对区间** `[Date+Start, Date+End+缓冲)`（`End<=Start` 时按跨午夜加 24h），再与查询日求交——`date=2026-12-17`、`23:00–01:00` 表示 12-17 23:00–24:00 与 12-18 00:00–01:00；更长区间/后缓冲可跨过第二甚至更多午夜（如 `23:55–23:50` = 到 12-18 23:50；后缓冲 30 到 12-19 00:20）：12-19 00:10 命中、00:20 不含、仅查 12-19 也能展开 00:00–00:20；`ActiveAt`/`ActiveOnDay`/`SpanOn`/`windowActiveAt` 与 ICS/forecast/awayWindows/free-slots 共用同一套边界，结束时刻不含在内；ICS 按设计去缓冲（23:55–23:50+30 在 ICS 中于 12-18 23:50 结束、不展 12-19）。
- **导入保留段（C2）**：v1 `reserved[]` 的 `date` 导入后保留在 `state.reserved[]` 与 `timetable.blocks`；`date+days` 并存时按日期优先判定、不会在下周同一星期重复；仅 `date` 无 `days` 的保留段也进入预测固定层与可用槽位判定。
- 已知范围外：桌面周/日/议程前端仍可能只按 `days` 展示（另卡）；`state.reserved[]` 不扩别名；签到窗口不涉及 date。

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
- **T52 桌面身份闸（放宽方向）**：请求里出现 `lanAccess` / `localAuthRequired` /
  `aiAccessMode` 且方向是**放宽**（开 LAN / 关严格模式 / AI 模式变宽）时，要求
  **本机 + 完整桌面身份**（桌面标记 + capability + 进程镜像 pin）：缺少/不符返回
  403 `desktop_capability_required` / `desktop_identity_mismatch`，设置不落库。
  整份回传但值没变、或收紧方向（关 LAN / 开严格模式 / AI 模式变窄）照旧放行。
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

### 局域网接入与令牌（T36 起 / T52 强化）

| 端点 | 方法 | 说明 |
|---|---|---|
| `/api/lan-info` | GET | **仅本机**。基础字段 `{lanAccess, lanPort, configured, urls}`；**已认证桌面端**额外拿到 `tls.fingerprintSha256` 与 `lanTokenStatus`；**不含令牌明文** |
| `/api/lan-token/reveal` | POST | **仅本机 + 完整桌面身份**；body `{"confirm":true}`；返回 `{"ok":true,"token":"<64 hex>"}` |
| `/api/lan-token/rotate` | POST | **仅本机 + 完整桌面身份**；body 可选 `{"ttl":"720h"}` 或 `{"ttlSeconds":2592000}`；返回 `{"ok":true,"rotatedAt":"…","expiresAt":"…"}`；**不返回令牌值** |

- 默认不回读令牌：只读 AI / MCP / 局域网调用方都拿不到令牌明文；要值必须显式 reveal。
  这是防「顺手把令牌带进日志/模型上下文」的止血。
- `configured` 只表示令牌是否已生成（惰性生成：只读 `/api/lan-info` 不会落盘令牌）。
- **T52 桌面身份**：`rotate` 要求**本机 + 桌面标记 + capability + 进程镜像 pin**
  （`RequireDesktopIdentity`）。非回环请求直接 403 `unauthorized`；本机普通进程只伪造
  `X-Arbiter-Client: desktop` 会被 403 `desktop_capability_required` /
  `desktop_identity_mismatch`。轮换等于重置局域网密码，不能让只读档下的本机进程顺手做掉。
  `reveal` **不要求完整身份链**（只要求本机 + `confirm:true`），属软边界，见下文。
- **T52 令牌有效期**：`rotate` 可带 `ttl`（Go duration 字符串，如 `"720h"`）或
  `ttlSeconds`（整数秒）；不传 / `0` = 永不过期（默认，与加 TTL 前一致）。
  非法 / 负值 / **超出上限（最长 10 年）→ 400 `invalid_param`**（`ttlSeconds` 先按秒
  比较再换算，避免接近 `MaxInt64` 时溢出成负数）。过期令牌与错令牌同口径
  （403 `unauthorized`，不泄露「过期」），恢复入口就是桌面端的 `rotate`。
- 严格模式下 `rotate` 对「本机 + 桌面标记」豁免令牌闸门（否则令牌过期后桌面端自锁死），
  但随后仍要过完整桌面身份链；非桌面/非本机请求照旧先过令牌闸门。
- `/api/lan-info` 的桌面专属字段（T52）：
  - `tls.fingerprintSha256`：叶证书 DER 的 SHA-256（小写 hex）—— 手机/PWA 首次信任
    自签证书时逐字比对；TLS 未启用时 `tls.enabled=false` 且无指纹。
  - `lanTokenStatus`：`{configured, rotatedAt, expiresAt, expired}`（不含令牌值；
    `expiresAt` 空 = 永不过期）。
- 令牌轮换审计写 `lan_token_rotated`（只记时间/TTL/来源，不记令牌值）。
- **T52 复审修复（仅本机端点矩阵）**：备份 / 恢复 / 导出 / 进程树上报在 LAN 侧一律
  403 `unauthorized`（见 `docs/LAN-ACCESS.md` §2.1），本机桌面端/脚本行为不变。
- reveal 属**软边界**：本机任意程序都能加 `confirm:true` 调用（伪造桌面头也拦不住），
  它只防无意识的顺手读取；真正防泄露靠默认不回读 + capability / 身份层 + T38 加固。
- 令牌只落盘（`<数据目录>\lan-token.txt` + `%PROGRAMDATA%\arbiter\lan-token.txt` 副本），
  不进日志、不进任何错误信息；`ARBITER_LAN_TOKEN` 环境变量注入时 `rotate` 返回
  409 `env_managed`（避免「轮换成功但重启又被环境变量盖回去」）。
- 桌面端行为（T36）：常态只显示 `configured` + `hint`（末尾 …xxxx）；**不把完整令牌
  贴进文档/聊天/回执**。仅在用户主动点「显示令牌」时调 `App.RevealLANToken()` 一次性
  reveal（30 秒后自动隐藏）；「复制」与 ICS 订阅地址生成也按需 reveal。轮换按钮成功后
  自动重新 reveal 刷新缓存，不再从轮换响应里取令牌。

### 安全档位预设（T52）

把三个访问控制开关（`aiAccessMode` / `localAuthRequired` / `lanAccess`）打包成 5 个档位：

| 档位 | aiAccessMode | 严格模式 | 局域网 | 二次确认 |
|---|---|---|---|---|
| `local-readonly`（默认推荐） | readonly | 否 | 否 | 否 |
| `local-write` | readwrite | 否 | 否 | 否 |
| `offline` | off | 是 | 否 | 是 |
| `lan-readonly` | readonly | 是 | 是 | 是 |
| `lan-write` | readwrite | 是 | 是 | 是 |

| 端点 | 方法 | 说明 |
|---|---|---|
| `/api/security/presets` | GET | 返回 `{presets, custom, current, currentLabel, settings}`；`settings` 的 `aiAccessMode` 已归一（空串=readonly） |
| `/api/security/preset` | POST | body `{"name":"<档位>","confirm":true}`；返回 `{ok,name,settings,restartRequired}` |

- **只允许本机**：非回环请求 403 `unauthorized`（局域网设备不能切档位）。
- `name` 必须是上表 5 个之一（`custom` 只是显示态，传它 → 400 `invalid_param`）；
  需二次确认的档位缺 `confirm=true` → 400 `confirm_required`。
- **放宽方向必须完整桌面身份（T52）**：当应用目标是「放宽暴露面」时要求
  **桌面标记 + capability + 进程镜像 pin**（`RequireDesktopIdentity`），否则 403
  `desktop_capability_required` / `desktop_identity_mismatch`，设置不落库。
  放宽 = 打开局域网 / AI 访问模式变宽（off < readonly < readwrite） / 关严格模式；
  **关 LAN 但 AI 模式同时变宽也算放宽**（`lan-readonly` → `local-write` 必须桌面端，
  T52 复审 P0 修复：旧实现关 LAN 时提前 `return false`，跳过 AI 模式判定）。
  收紧 / 同档重复应用不要求桌面身份（只读/off 档下仍能降档救急）。
- 只改三个访问控制字段，`lanPort` 等其它设置原样保留；`lanAccess` 变化 →
  `restartRequired=true`（监听地址在启动时定），另外两项立即生效。
- 严格模式从关→开时先确保令牌已生成（否则本机请求此后都要令牌却还没令牌，会自锁死）。
- 该端点**豁免 AI 访问模式**（`readonly` / `off` 下仍可读档位表并降档，是逃生口）；
  桌面身份闸在 handler 内做，严格模式令牌闸门照旧生效。
- 审计：成功应用写 `security_preset_applied`（detail 带 `preset/from/to/confirm/source`，
  source = `desktop` 或 `api`）。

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

### 通知渠道框架（T42）

外部通知渠道的管理与分发端点。**全部要求桌面身份 + capability**（本地库模式进程内
调用自动满足；普通本机脚本/AI 代理 403）。

| 端点 | 方法 | 说明 |
|---|---|---|
| `/api/notify/channels` | GET | `{"channels":[脱敏摘要...],"types":[支持的 type...]}` |
| `/api/notify/channels` | POST | 新建渠道，body 见下；返回 `{"channel":脱敏摘要}` |
| `/api/notify/channels/{id}` | PUT / POST | 更新渠道（字段缺省=保持原值） |
| `/api/notify/channels/{id}` | DELETE | 删除渠道；`{"ok":true}`；不存在 404 |
| `/api/notify/channels/{id}/test` | POST | 发一条测试消息（不受开关/级别/免打扰影响） |
| `/api/notify/deliveries` | GET | `?limit=1..100`（默认 50）；`{"deliveries":[...]}`，新的在前 |
| `/api/notify/send` | POST | 分发一条通知 |

新建/更新请求体：

```json
{"id":"ch-a","type":"webhook","name":"我的 Webhook","enabled":true,
 "minSeverity":"warn","quietHours":{"from":"23:00","to":"07:00"},
 "config":{"url":"https://hooks.example.com/xxx"}}
```

- `id` 可省略（自动生成 `ch-xxxxxxxx`）；只允许小写字母/数字与 `. _ -`；
- **更新语义**：`type/name/minSeverity/quietHours/enabled` 缺省 = 保持原值；
  `config` 出现时按键合并（空值删除该键），未提到的键保持原值 —— 前端不需要回填密钥；
- `config` 的键由 provider 校验（不区分大小写，未知键 400）；8 个 provider 与其配置字段
  见 `docs/NOTIFICATIONS.md` §0.2；
- 配置/校验错误返回 `400 {"error":"invalid_param","detail":"..."}`，错误文本不含配置值；
- 渠道不存在：`404 {"error":"notify_channel_not_found",...}`；
- 已存在：`409 {"error":"notify_channel_exists",...}`。

测试发送：成功 `200 {"ok":true,"delivery":{...}}`；配置不合法 `400`；上游发送失败
`502 {"ok":false,"error":"测试消息发送失败","detail":"..."}`（detail 已脱敏）。

分发 `POST /api/notify/send`：

```json
{"severity":"warn","title":"渲染失败","body":"GPU OOM","event":"task_done","dedupeKey":"optional"}
```

- `severity`：`info` / `warn` / `critical`（默认 info）；`title` 与 `body` 至少一个；
- 返回 `200 {"ok":true,"sent":1,"failed":0,"skipped":0,"deliveries":[...]}`；
  整体跳过时带 `"skipped":true,"reason":"notify_disabled|quiet_hours|duplicate|no_channels"`；
- 分发规则（级别过滤/渠道免打扰/去重 5 分钟/全局限流 10 条每分钟/重试分类）见
  `docs/NOTIFICATIONS.md` §0.3；
- 重要通知（warn/critical）投递失败时会额外写一条 `rule_notify` 审计事件进通知中心。

发送记录元素：

```json
{"channelId":"ch-a","type":"webhook","severity":"warn","status":"sent",
 "attempts":1,"lastError":"","at":"2026-12-02T14:00:00+08:00"}
```

`status` 取值：`sent` / `failed` / `auth_failed` / `rate_limited` /
`skipped_disabled` / `skipped_severity` / `skipped_quiet` / `invalid_config`。
`lastError` 已脱敏（不含 URL/token）。

审计：`notify_channel_created/updated/deleted/tested/migrated`，detail **只含**
`{"id","type","name"}`。

**legacy 微信兼容**：`POST /api/notify/wechat` 语义不变；服务端优先使用已启用的
`serverchan` 渠道，没有渠道时回退 `settings.notifyWechatURL`。启动时若 legacy URL 非空
且渠道文件不存在，会自动创建 `serverchan-legacy` 渠道（幂等，写
`notify_channel_migrated` 审计），详见 `docs/NOTIFICATIONS.md` §0.5。

---

## 6.4 手机端静态入口（M0）

```text
GET /m
```

托管手机端 M0 静态壳：不接 Wails、不带数据权限、不读取 API。
M1 才加入一次性二维码配对会话与只读/审批接口；日程编辑要等矩阵 v2 + S3。

## 6.5 短时用户授权 grant（U1–U5）

只有桌面 capability 能签发/查看/撤销；内存存储，服务重启即失效。

```text
POST /api/approval/grants
{"scope":"batch|gpu","batchId":"...","resources":{"cpu":1},"vramGB":8,"maxUses":1,"ttlMin":30}
GET  /api/approval/grants
POST /api/approval/grants/{id}/revoke
```

- `scope=batch` 必须带 `batchId`；`scope=gpu` 必须带 `vramGB>0`；
- `resources` 不允许 `foreground`；`maxUses` 1..100；`ttlMin` 1..240；
- `POST /api/tasks` / `POST /api/acquire` 可带 `grantId`：
  - batch 任务必须匹配 grant 的 batchId；
  - GPU 任务必须声明 GPU 且 vramGB 不超过 grant；
  - 校验通过自动 approved，写审计 `runtime_batch_grant_used`；次数/过期/撤销立即失效；
  - 同一 batch 重放按 batch 幂等返回已有任务，不重复消费 grant。
- **一次性 grant 失败不退回（W2，R1-06）**：create 路径在内存中先消费一次 grant；若随后主状态保存失败（返回 500、未创建任务/未提交），该次消费不退回，同一 grant 重试会得到 403；审计 `runtime_batch_grant_used` 带 `stateCommitted:false`。需要时请重新申请/签发 grant；不会重复使用或提权（fail-closed）。

---

## 7. 任务登记表

```json
POST /api/registry
{"name":"Daily-All","title":"原神+绝区零日常","resources":["foreground","gpu","cpu"],
 "durationMin":65,"priority":"P1","preapproved":true,"kind":"game","enabled":true,
 "mode":"foreground"}
```

`mode` 是可选、机器可读的运行模式：

| mode | 含义 | 资源约束 |
|---|---|---|
| `foreground` | 真占本地前台/键鼠 | 必须含 `foreground` |
| `cloud` | 云游戏/浏览器后台 | 不应含 `foreground`；含 `gpu` 只告警 |
| `background` | 本地后台任务 | 不应含 `foreground` |
| `headless` | 无界面/服务型任务 | 不应含 `foreground` |

空值兼容历史数据；更新时不传 `mode` 保留原值，显式传空串才清空。

`POST /api/registry/delete {"name":"Daily-All"}`

### 历史记录的实际前台归因（P1）

`GET /api/history` 的每条记录在旧字段之外可选包含：

- `foregroundSeen`（bool）：该 lease 运行期间，真实前台 PID 属于该租约的 HolderPID/TargetPID/ProcessReport 进程树；
- `foregroundProcess`（string）：命中的前台进程名。

旧 CSV 行没有这两列时为 `null`/省略。该字段只用于审计/告警，不参与准入。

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
| `GET /api/debts` | — | **令牌列表（T82 补回）**：`{debts,ledger,check}`，**是对象不是数组** |
| `POST /api/debts` | `{resource:{kind,amountGB,backend,model,port,label},snapshot,holder?,staleAfterMin?}` | 关闭资源时建令牌；`snapshot` 原样落库 |
| `POST /api/debts/take` | `{taskId,taskName}` | 把 arbiter 代持的令牌转给任务 |
| `POST /api/debts/repay-start` | `{id}` | 试还；成功则拿 5 分钟还原租约 |
| `POST /api/debts/done` | `{id,ok}` | 还原完成/失败 |
| `POST /api/debts/request-repay` | `{id}` | 只打标记 |
| `POST /api/debts/delete` | `{id}` | 人工清除；仅普通非归还债务（归还中/还原租约仍在 → 409 `debt_repaying`） |

语义：`used → reserved`（关）→ `reserved → used`（还）。归还判定用「装得下 + 小余量」，**不是**准入的 2GB。

R3-V8 边界：`debts/delete` 在债务 `state=repaying` 或 `restoreLeaseId` 仍指向现存租约时返回 409 `{"error":"debt_repaying"}`（不删债务/不删租约；普通非归还债务仍可删）；`repay-start` 幂等复用与 `debts/done` 释放租约前核对归属，错绑/错指返回 409 `{"error":"debt_lease_mismatch"}` 且不改动租约/债务。归还中请用 `debts/done` 完成/失败归还，或等还原租约到期；不要靠恢复期跳过孤儿校验。

### `GET /api/debts`

v1 `server.py` 的实现是 `{"debts": 原始数组, "ledger": 账本, "check": 逐令牌可还判定}`；
v2 拆分时只在同一路径注册了 POST，GET 落到建令牌逻辑返回 405/400 —— v1 消费方
`_debt.ps1::Get-ArbiterDebts` 读 `$r.debts` 直接失效（审计 P0，T82 补回）。

```json
{
  "debts": [
    {"id":"debt-ab12cd34","holder":"arbiter","holderName":"vram-prep",
     "chain":[{"at":"2026-12-02T18:40:00","who":"vram-prep","action":"created"}],
     "resource":{"kind":"vram","amountGB":19.5,"backend":"chat","model":"strata:iq3_s","port":0,"label":""},
     "snapshot":{"backends":[{"kind":"chat","model":"strata:iq3_s"}]},
     "state":"open","createdAt":"2026-12-02T18:40:00","staleAfterMin":240,
     "repayRequested":false,"tries":0}
  ],
  "ledger": { "...": "与 /api/state.ledger 同一份" },
  "check": {"debt-ab12cd34": {"repayable":true,
            "hint":"装得下：可用 20.0 GB，装完剩 15.0 GB（下限 0.5）","freeRealGB":20.0}}
}
```

- `debts[]` 是**原始令牌对象**，固定键集见上（可能多 `restoreLeaseId`）；空列表是 `[]`。
- `check[id]` 键固定为 `repayable` / `hint` / `freeRealGB`（**是 `hint`，不是 `repayHint`**）。
- 无快照时 `snapshot` 是 `{}`（v1 的 `p.get('snapshot') or {}` 语义），不是 `null`。
- 消费方：`_debt.ps1::Get-ArbiterDebts`。

### `GET /api/debts/due`

后台执行器轮询「现在能还的令牌」。v1 元素字段与 v2 新字段**并存**（只增，不替换）：

```json
{
  "ok": true,
  "due": [
    {"id":"debt-ab12cd34",
     "resource":{"kind":"vram","amountGB":5,"backend":"chat","model":"strata:iq3_s","port":18081,"label":"聊天"},
     "snapshot":{"backends":[{"kind":"chat","model":"strata:iq3_s"}]},
     "hint":"装得下：可用 20.0 GB，装完剩 15.0 GB（下限 0.5）",
     "debt": { "...": "v2 原始令牌对象" },
     "freeRealGB": 20.0}
  ],
  "ledger": { "...": "与 /api/state.ledger 同一份" }
}
```

- **v1 字段 `id` / `resource` / `snapshot` / `hint` 必须保留**：`arbiter-executor.ps1`
  读 `$d.id` 与 `$d.snapshot.backends`；少了不会报错，只会走「令牌没有后端快照 →
  留给人工」，显存自动恢复链静默失效。
- v2 的 `debt`（完整对象）与 `freeRealGB` 只增，不替换 v1 字段。
- 只列 `state ∈ {open, repaying}` 且现在装得下的令牌。

### 兼容层实现与已知差异（T82）

**兼容口径**：下面三个令牌端点是**关键端点，字段级兼容**（由
`scripts/ab_compare.py` 逐字段比对 + v2 单边断言）。JSON 键序、随机 id、时间戳
不要求逐字节一致；同域其它端点的差异见最后一行的 TODO。

| 项 | v1 行为 | v2 兼容层 |
|---|---|---|
| `GET /api/debts` | 200 + `{debts,ledger,check}` | 同一 handler 按方法分派，形状对齐 |
| `snapshot` | `p.get('snapshot') or {}`：缺省与 falsy（`null/false/0/""/[]`）都落 `{}` | `apibase.NormalizeSnapshot` 同一语义；视图输出 `{}` |
| `staleAfterMin` | 缺省 / `0` → 240；负数原样保留；非整数 `int()` 截断 | 0/负数已按 v1 处理；非整数入参 v2 返回 400（边界差异，正常调用不会出现） |
| `resource` 空字段 | 五个键都在（空串 / 0） | 兼容视图补回全部键（内部存储仍 omitempty） |
| `ledger.vram/ram.error` | 有该键（正常 null） | 补回键并固定 null；degraded 的文本看探针日志 |
| `ledger.foreground.detected` | 空检测恒 `[]` | `OrEmpty` 输出 `[]`（A/B 按真值比较，不做归一化） |
| `hint` / `repayHint` 文案 | `装得下：可用 x GB，装完剩 y GB（下限 z）` | 逐字对齐（`apibase.CanRepay`） |
| JSON 键序 / id / 时间戳 | — | 不保证逐字节一致；A/B 只做逐字段比较 |
| **同域其它端点（TODO）** | `done` 回 `{ok,restored}`、`take` 回 `{ok,took}`、`request-repay` 回 `{ok,repayable,detail,freeRealGB}` | 仍非 v1 逐字段（现有消费方都不读这些响应体）；后续按需统一，不在本次 P0 范围 |

实现集中在 `internal/apibase/debtview.go`（`CanRepay` / `NormalizeSnapshot` /
`DebtView` / `DebtCheckView` / `DebtStatusView` / `DebtViews`），三个关键端点共用，
避免各写一份形状漂移。
`scripts/ab_compare.py` 对这三个端点逐字段比对，并对 v2 单独断言
「v1 字段还在 + v2 新字段还在」（删字段立刻红）；另可用
`scripts/smoke-debt-compat.ps1` 用真二进制模拟 v1 消费方冒烟。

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
本机 AI 代理在只读档下 403 `read_only`；带桌面标记的请求还必须带正确 capability 并通过
桌面身份校验；GET 始终可读。

**P-1 禁止（T22 复审 P0-2）**：`queue_task` 动作的 `action.priority=P-1` 在保存时直接
400 `invalid_param`（P-1 只能由人工在桌面端设置）。升级前存下的历史规则若仍带 P-1，运行期
自动降档到 P0，并在 `/api/rules/run` 的 `fired[].detail` 里标
`priorityDowngraded:true` + `warning`。其它动作不建任务/不改优先级；`queue_task` 建任务仍走
与 `POST /api/tasks` 相同的批准规则，不能绕过审批。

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

## 13. 排期预测（T88）

> **新增**端点，v1 没有；只增不改，不改变任何既有路径/字段/字节。
> 两层模型、算法、置信度/阻塞原因与设计对标见 `docs/SCHEDULE-FORECAST.md`。

### `GET /api/schedule/forecast`（两层时间预测，只读）

- 参数：`days`（1..30，默认 7；非法值 400 `invalid_param`，不做静默夹取）。
- 访问控制与 `GET /api/state` 完全一致（同一条 `AccessMiddleware`：本机默认放行、
  局域网需令牌、严格模式本机也要令牌、AI 访问模式照常生效）；`HEAD` 只回头。
- 响应：`{ok,generatedAt,days,horizonStart,horizonEnd,fixed[],projected[],windows[],
  conflicts[],summary{}}`。时间格式与 v1 契约一致：本地 naive ISO8601，不带时区偏移。
  - `fixed[]` 精确层：`{id,kind(rule|window|signin|away|calendar),title,start,end?,
    sourceId,editable,confidence:"exact"}`；来源 = 保留段（`window`）/ 签到窗口
    （`signin`）/ 课表可用块（`calendar`=课表导入 source=semester/import，`away`=手工添加）/
    启用时间规则的**下一次**触发（`rule`）。课表块按 v1 语义是「上课时电脑可自动用」
    的可用窗口，forecast **不跳过**上课段；保留段 busy 才拦任务。保留段会镜像成一条
    busy 时间块，fixed 只从 `state.reserved` 出 `window`，不重复列镜像。
    任务没有窗口/到期字段，故任务显式时间不列（`nextRetryAt` 是重试冷却，只影响推算起点）。
  - `projected[]` 推算层：`{taskId,title,priority,tier,estimatedStart?,estimatedEnd?,
    earliestStart?,latestStart?,confidence(high|medium|low),blockedBy[],reasons[],
    durationMin,assumedDuration(history|fallback)}`；候选 = pending/approved，
    按「优先级 + DAG 拓扑」先后模拟，逐个占用资源槽位与可用窗口。
    `estimatedStart` 为空 = 预测范围内排不上，此时 `blockedBy` 非空。
    `earliestStart`/`latestStart` 是**纯窗口口径**（不含资源争用）。
  - `blockedBy` 取值：`pending_approval` / `dependency_blocked` / `resource_conflict` /
    `window_wait` / `signin_window` / `insufficient_history`。已排上的任务也可能带，
    表示「它为什么不在 now 开始」。
  - `windows[]`：`{type(free|reserved|signin|away|class),title,start,end}`，各层独立、
    允许重叠；`free`=可排期时间带，`class`=`PolicyBusy` 且不被保留段覆盖的占用段
    （正常配置下通常为空），`away`=课表声明的可用块（v1 awayWindows 语义），
    `reserved`/`signin`=保留段/签到窗口；后四类裁剪到预测区间，`free/class` 由分钟分类合并。
  - `conflicts[]`：`{kind(rule_in_reserved|rule_in_class|rule_in_signin|rule_collision),
    start,sources[],message}`；只报「规则触发落在不能跑的时间带」与「多条规则同一
    分钟触发」，不报课表与保留段之间的正常重叠。
  - `summary{}`：`fixed/projected/scheduled/blocked` 计数、`byConfidence`、
    `byReason`、`freeMinutes/reservedMinutes/signinMinutes/classMinutes`。
- 语义：`durationMin` 优先取 `logs/durations.csv`（`max(1, ceil(历史最长 × 1.2))`，
  与 `/api/schedule/suggestions`、`/api/duration-stats` 同一算法）；历史不足时用
  任务声明 `durationMin`，再不足用 30 分钟兜底并降低置信度。探针（VRAM/CPU/前台）
  只用于提示与降置信度，**不参与未来硬约束**（探针是当下快照）。
- 只读：不建任务、不改课表/保留段/租约、不写库、不落审计；**不自动排期**，
  `estimatedStart` 是预测不是承诺，调用方不得据此自动 `acquire`。

---

## 14. 兼容性承诺

- v1 路径与字段**只增不改**
- 新增字段客户端应忽略
- **安全例外（T36）**：`settings.notifyWechatURL` 不再回传（改回脱敏派生字段）、
  `POST /api/settings` 的空串单独出现不再等于「清除」（需 `notifyWechatClear:true`）、
  `/api/lan-info` 默认不再返回令牌明文 —— 这是有意的安全收紧，不属于「字段只增不改」
  的兼容承诺范围；旧客户端若依赖这些值，改用 reveal 端点或让服务端自己使用。
- **T42（只增）**：`/api/state` 新增 `notifyChannels` 脱敏摘要；新增
  `/api/notify/channels*`、`/api/notify/deliveries`、`/api/notify/send` 端点；
  `POST /api/notify/wechat` 的请求/响应语义保持 T36 契约不变
  （内部改为「serverchan 渠道优先、legacy URL 兜底」，调用方无感）；
  legacy `settings.notifyWechatURL` 字段保留。
- **T70（只增）**：新增 `GET /metrics`（Prometheus 文本）与 `GET /api/ready`
  （就绪探针）端点（访问控制同 `/api/state`）；`GET /api/health`、`GET /api/metrics`
  响应不变；所有 HTTP 响应新增 `X-Request-Id` 头（调用方可不理会）；
  HTTP 入口产生的审计事件 detail 新增可选 `requestId` 字段（桌面绑定/后台循环路径
  不写，既有字段形状不变）；`-log-format` / `ARBITER_LOG_FORMAT` 只改变日志格式，
  不改变任何 API 行为。
- 数值型资源字段保持 GB（浮点，两位小数）
- 时间格式保持 naive 本地时间；**不要**给客户端发带时区的时间戳
- 迁移期（v1 Python → v2 Go）两版可并行，端口不同即可；`state.json` 提供导入命令

---

## 任务通知反馈（C，2026-12-03，只增端点）

`GET /api/tasks/{id}/notify-feedback?limit=N`

- 仅本机（loopback）；GET 只读，不要求桌面 capability；`limit` 1..100，默认 50；
- 响应：`{ok, task:{id,title,kind,status,failureReason,reportedFailure,lastResult,leaseId,origin,ruleId?}, notifications:[...], summary:{count,returned,statuses,lastAt}, note}`；
- `notifications` 来自 notifylog，按 taskId 过滤，新→旧；只含时间/source/status/channel/title/errorCode/taskId/ruleId，不含正文/密钥；
- 未知任务 404 `task_not_found`；非法参数 400。
- 用途：自动化发起方查询任务失败与通知投递结果，不需要读桌面。

---

## R3-V2 行为变更（2026-12-18；详见 docs/R3-V2-FIXES.md）

- **B1 前台未知保守**：真实前台未知（无上报/过期/断流）且游戏列表为空时 acquire 返回 `409 foreground_probe_unavailable`；锁屏/idle≥300/胜出 free 离开块仍按设计放行；未知+游戏列表非空保持 fail-closed。
- **B3 重叠**：`ForegroundAway` 仅在 `PolicyAt(now)==free` 且当前存在 free 块时为真；宽 free 与窄 busy 重叠、busy 胜出时不得把落败 free 当离开；`currentAway/currentReserved` 仍只作展示。
- **B5 批准失效/重批**：`approvalFresh` 要求年龄 `[0, ttl]`；acquire 发现批准过期/负年龄/未来/scope 变化 → 写 `approvalInvalidatedAt`、清空 `approvedAt`（状态仍 approved）；仅带 `approvalInvalidatedAt` 的 approved 可重新 `POST /api/approve`（普通已批准仍 409 `bad_state`）。
- **B4 签到**：通用默认仅 `kind=signin`；标题含“签到”仅在 `settings.signinTitleCompat=true` 时生效（默认 false；创建写 warnings/审计）；`/api/settings` 支持 `signinTitleCompat`。
- **B2 回绕**：32 位模差计算输入空闲；>约 24.8 天不可信 → 0（保守留在场）；provider 上报的巨大/负 idle 在服务端钳为 0。
- **A2/A3 资源**：空库首次启动初始化 `cpu=2,gpu=0,foreground=1,network=1`；`resources.initialized` 标记区分未配置/显式零；新增 `GET/POST/PUT /api/resources`（本机；`{"resources":{...}}`；容量 0..1024；写 `resources_updated` 审计）。
- **A4 让路**：只向实际短缺资源（需求+已用>容量）的持有者发让路；单项需求 > 总容量 → `409 resource_busy` + `overCapacity:true`，不发无效让路；`holders` 不含无关持有者。
- **C2 恢复**：替换前校验备份 schema；高于当前 → `400 unsupported_backup_version`（`backupSchema`/`currentSchema`/`restored:false`，主库不变、不生成 pre-restore）；替换后迁移失败 → 自动回滚 pre-restore，`500 restore_migration_failed` 带 `preRestoreBackup`/`rolledBack`（失败带 `rollbackError`）。
- **C3 披露**：非受信桌面（无 `X-Arbiter-Client: desktop`）的 `/api/state`：`title`/`label` → `[redacted]`；`devices/gpuCards/cpuTopology` 不回传原始事实；`batchId` 作为协议幂等键保留（非硬件 ID）；409 `foreground.title` 仅受信桌面保留，外部为 `[redacted]`；受信桌面仍完整。
- **A1 发行**：首版排除 NSIS；`scripts/package.ps1 -Nsis` 未显式 `-AllowNsis` 被拒；`release-checklist.ps1` 增 `nsis-excluded` 检查（dist 安装器 FAIL；历史 build 产物 WARN，不随首版发行）。

---

## R3-V3 行为变更（2026-12-18；详见 docs/R3-V3-IMPL.md）

- **B5 批准失效/重批**：acquire 最前面统一评估批准有效性（同一 now/scope）；只能失效 `approved+ApprovedAt` 任务：写 `approvalInvalidatedAt`、清空 `approvedAt/TTL/scope`、**转为 pending**（旧桌面 pending 列表可见、可按原 ID 重批）；失效 pending 在保留时段仍 `409 reserved_now/pending_reserved`，但可用时段/manual/预批准等独立理由仍可放行；显式动作不再被旧批准授权（`403 explicit_approval_required`）；重批审计 `from=pending`+`reapproval:true`；普通重复批准仍 `409 bad_state`。
- **B4 签到统一**：`kind=signin` 或（仅 `settings.signinTitleCompat=true` 时）标题含“签到”才按签到类；该口径统一用于创建/规则入队/优先级/预测/让路/取租；强杀保护对标题“签到”仍保守禁止。
- **A2/A3 资源**：`/api/resources` `foreground` 只允许 0/1（>1→400）；旧值按 1 生效；`network` 显式 0=真禁用（未配置 key 才兼容按 1）；`GET/POST` 返回 `effective` 实际生效值（含按卡自动发现卡键）；整表替换语义不变；`resources_updated` 审计与状态同事务。
- **A4 让路**：任何网络让路前先做整单整数槽位硬约束；需求>总容量直接 `409 resource_busy`+`overCapacity:true`，不写任何 `yieldRequested`/holders。
- **C3 披露（C16）**：外部（非受信桌面）acquire 响应统一遮蔽 `title/label/*Title`（含 holders/blockers/byTitle/foreground/lease）；`blockedDetail` 不再拼接标题（按 taskId/leaseId/时间解释；受信桌面在 holders[].title 看标题）；state 外部 `gpuCards` 为 `{redacted:true}`（空数组=确实无卡）、`cpuTopology/devices` 为 `{redacted:true}`、`*Title` 含 `yieldRequested.byTitle` 遮蔽；`batchId` 保留为协议键，请只写入不含个人信息的业务 ID。
- **A2 首启/导入（C17）**：旧档导入缺 `resources`（或 null）→ 未配置，首启播种默认容量；显式 `{}`/显式零保持零；桌面壳 `-allow-local-write` 本地首启也播种默认容量；首版 README 明示“服务+桌面”；`gpuCards` 等见上。
- **release（C19）**：`taskId+leaseId` 冲突对保持 R1 幂等 `200 released:null` 且不释放任何租约（调用方核对 `released`）；不存在租约仍幂等 200；**未**引入 `409 lease_mismatch`。
- **C2 恢复（C10）**：恢复全流程（预检→预备份→替换→迁移→失败回滚）在服务锁+store 维护期写屏障内；并发 approve/acquire 等状态写不会在回滚前提交后被覆盖；回滚失败仍返回 `preRestoreBackup`/`rollbackError`/人工入口。

### 外部进程观测（F1-S1 只增字段；v1 兼容）

`GET /api/foreign-processes` 保留 `scannedAt`、`items` 与原行字段（`pid/name/image/startedAt/runningMin/workingSetMB/category/foreground/registered/registryName/ignored/protected`），并新增：

- `scanEnabled`: bool（F1-S1-01：服务端本次是否实际启用扫描；关闭时返回 `false` 且不枚举进程；桌面通知层用它确认快照可信；旧服务缺此字段时新桌面只展示不推送）

- `role`: `automation` | `game` | `emulator` | `helper_installer` | `unknown`
- `confidence`: `high` | `low`
- `match`: `name` | `path` | `none`（新角色的证据来源）
- `notifyEligible`: bool（显式 false；服务端按当前状态逐次计算：`role==automation && confidence==high && match==name && !registered && !protected && !ignored`）

旧 `category` 语义/空串/首个命中顺序/原入选范围/未知开关/缓存/顺序均不变；`notifyEligible` 只表示可能提醒，是否实际外发仍由桌面总开关、免打扰、渠道配置与每轮限量决定。高置信仅 `BetterGI.exe`/`March7thAssistant.exe`/`ok-ww.exe` 精确完整名（`ok-ww.exe` 旧 category 仍 `game`）；启动器/AutoHotkey/安装器/辅助为低置信，仅路径证据为 `path/low`（角色不明 `unknown`），游戏/模拟器精确名可为 high 角色但不通知；旧 category 与新 role 独立。混版：新桌面+旧服务只展示旧类别/未评估，不推通知；旧桌面+新服务旧通知仍可能按旧规则误报（需更新桌面），不伪造登记/保护/忽略标记；旧 MCP/严格解析器未全部验证。S1 不采集 cmdline。
