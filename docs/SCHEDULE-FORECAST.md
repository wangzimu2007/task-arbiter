# 排期预测（T88）：两层时间表达

> 端点：`GET /api/schedule/forecast?days=7`（只读）
> 实现：`internal/schedule/forecast.go`（纯函数 `BuildForecast`）+ `internal/api/schedule.go`（HTTP 组装）
> 规则下次触发：`internal/ruleengine/nextfire.go`（与规则引擎共用 cron-lite 判定）
> API 契约：`docs/API-v1.md` §13

## 1. 要解决什么

task-arbiter 里已经有两类与「时间」有关的东西，但它们一直混在一起：

1. **确定的时间**：课表块、保留段、签到窗口、时间规则的触发时刻——这些已经写进配置，
   到点就是那个时间；
2. **待跑任务**：队列里的 pending/approved 任务，只知道要跑、大概多久，不知道
   「按现在的规则和资源，它大概什么时候能开始」。

`GET /api/schedule/forecast` 把这两类**分开输出**：

- `fixed[]`（精确层）：已设置 → 精确时间，`confidence` 恒为 `exact`；
- `projected[]`（推算层）：未定时间 → 估算区间 + 置信度 + 阻塞原因。

**边界（安全红线）**：只读、只预测、**不自动排期**。不建任务、不改课表/保留段/租约、
不写库、不落审计；`estimatedStart` 不是排期承诺，调用方不得据此自动 `acquire`。

## 2. 两层模型

### 2.1 精确层 `fixed[]`

来源（按优先级）：

| 来源 | 状态字段 | kind | editable |
|---|---|---|---|
| 保留段 | `state.reserved`（enabled） | `window` | true |
| 签到窗口 | `state.signinWindows`（enabled） | `signin` | true |
| 课表导入的可用块 | `state.timetable.blocks`（policy=free 且 source=semester/import） | `calendar` | true |
| 手工添加的可用块 | `state.timetable.blocks`（policy=free 且 source=manual） | `away` | true |
| 时间规则 | `state.rules[].trigger`（kind=time 且 enabled） | `rule` | false |

**为什么「上课」是可用而不是跳过（重要语义）**：本项目 v1/v2 里课表块（v1 `calendar`
的 `type=away`、`allowAutomation=true`）语义是「**上课时电脑可自动用**」——
`docs/TIMETABLE-POLICY.md` §4 例 1 的典型配置就是「课表块 free 覆盖保留段 → 上课时可自动
跑」。所以 forecast 把课表块计入**可排期窗口**，不跳过；「跳过保留」仍然成立（保留段
busy 才是不可自动跑）。课表块按来源拆 kind：课表导入（`source=semester` = v1 calendar
迁移、`source=import` = CSV/ICS 导入）→ `calendar`；手工 `/api/calendar` 添加
（`source=manual`）→ `away`。

**保留段镜像去重**：`POST /api/reserved` 会同时写 `state.reserved` 与一条
`policy=busy` 的时间块（同 ID）。fixed 层只从 `state.reserved` 出 `window`，
不再把 busy 镜像块重复列成 `calendar`；无法对应保留段的 busy 块（脏数据）只在
`windows[].type=class` 里体现。

**任务显式时间（来源 3）目前不列**：`core.Task` 没有「窗口/到期」字段。`nextRetryAt`
是重试冷却闸门（到点前 `acquire` 返回 `retry_pending`），不是排期窗口；它只影响推算层
的起点游标（见 3.2）。将来若给 `Task` 加窗口/到期字段，再作为新 kind 追加（只增字段）。

字段：

```json
{
  "id": "reserved:rw:20261202T0900",
  "kind": "window",
  "title": "保留",
  "start": "2026-12-02T09:00:00",
  "end": "2026-12-02T12:00:00",
  "sourceId": "rw",
  "editable": true,
  "confidence": "exact"
}
```

- `end` 可省略：规则触发时刻没有结束时间（`rule`）。
- `id` 在响应内唯一：同一窗口跨天出现时带开始时间。
- 时间格式与 v1 契约一致：**本地 naive ISO8601，不带时区偏移**。
- 跨零点块（如 23:00–01:00）的 `end` 落在次日。
- 只列与 `[now, now+days×24h)` 有交集的条目（`start < horizonEnd && end > now`；
  规则触发只要求 `nextFire < horizonEnd`）。

### 2.2 推算层 `projected[]`

字段：

```json
{
  "taskId": "task-abc",
  "title": "渲染视频",
  "priority": "P0",
  "tier": "P0",
  "estimatedStart": "2026-12-02T13:00:00",
  "estimatedEnd": "2026-12-02T14:12:00",
  "earliestStart": "2026-12-02T13:00:00",
  "latestStart": "2026-12-08T21:48:00",
  "confidence": "high",
  "blockedBy": [],
  "reasons": ["耗时依据：历史实测样本 5 条，最长 60 分钟 ×1.2（T25 口径）"],
  "durationMin": 72,
  "assumedDuration": "history"
}
```

- `priority` = 任务上原样写着的档位（可能为空 = 交给机器判断）；
  `tier` = **生效档位**（`priority.Enrich` 同一口径：人工钉住优先，否则机器分映射）。
- `estimatedStart/End`：模拟出的预计起止；**排不上时为空**。
- `earliestStart`：只看窗口（保留/上课/签到）时最早的可行起点，**不含资源争用**。
- `latestStart`：还能在预测区间内跑完的最晚窗口起点（不含资源争用），
  即 `horizonEnd − duration` 之前最后一个合法窗口起点。
- `confidence`：`high` / `medium` / `low`，只看耗时依据与是否待批准（见 §3.5）。
- `blockedBy`：影响开始时间的**阻塞因素码**。已排上的任务也可能带（表示它为什么
  不在 `now` 开始）；`estimatedStart` 为空才是「预测范围内排不上」，此时 `blockedBy`
  必非空。
- `reasons`：给人看的中文解释，与 `blockedBy` 对应，可多于码（含耗时依据）。
- `durationMin`：本次估算使用的分钟数。
- `assumedDuration`：`history`（来自 `logs/durations.csv`）或 `fallback`（历史不足，
  退回任务声明时长或 30 分钟兜底）。

### 2.3 共用输出

```json
{
  "ok": true,
  "generatedAt": "2026-12-02T10:00:00",
  "days": 7,
  "horizonStart": "2026-12-02T10:00:00",
  "horizonEnd": "2026-12-09T10:00:00",
  "fixed": [],
  "projected": [],
  "windows": [],
  "conflicts": [],
  "summary": {}
}
```

- `windows[]`：时间带分类，`{type,title,start,end}`，`type` ∈
  `free` / `reserved` / `signin` / `away` / `class`。
  - `free`：可排期时间（非保留/非签到/非 busy）的合并区间；这是**非签到类任务**的口径；
  - `class`：`PolicyBusy` 且**不被保留段覆盖**的时间带（真正的「占用」；正常配置下
    保留段覆盖所有 busy 块，所以通常为空）；
  - `away`：课表里声明的可用块（v1 `awayWindows` 语义，含课表导入与手工添加），
    裁剪到预测区间；它落在 `free` 内（除非被签到窗口盖住）；
  - `reserved` / `signin`：保留段 / 签到窗口展开，**裁剪到预测区间**；
  - 各层独立，允许重叠（例如 `away` 落在 `free` 内；签到窗口可能覆盖课表块）。
    前端画时间轴时按层叠放，不要假设互斥。
- `conflicts[]`：固定层内部的矛盾，`{kind,start,sources[],message}`：
  - `rule_in_reserved` / `rule_in_class` / `rule_in_signin`：规则触发时刻落在保留/
    busy 占用/签到时间带里；
  - `rule_collision`：多条规则在同一分钟触发。
  - **不报**「课表与保留段重叠」：保留段默认就覆盖上课时段，两者的重叠是正常配置
    （规则裁决见 `docs/TIMETABLE-POLICY.md`），报出来只是噪音。上限 100 条
    （按时间排序，结果确定）。
- `summary{}`：
  - `fixed` / `projected` / `scheduled` / `blocked` 计数；
  - `byConfidence`：恒含 `high`/`medium`/`low` 三个键；
  - `byReason`：恒含全部 6 个 `blockedBy` 码（没有就是 0，形状稳定）；
  - `freeMinutes` / `reservedMinutes` / `signinMinutes` / `classMinutes`：预测区间内
    各时间带的分钟数（1 分钟精度，**互斥口径**：签到 → free → class（busy）→ 其余保留，
    四者之和 = `days × 1440`）。

## 3. 算法

### 3.1 时间轴分类（1 分钟精度）

对 `[now, now+days×24h)` 的每一分钟：

- `busy` = `st.Timetable.PolicyAt(t)` 返回 busy（与 `/api/state` 的 `mode`、T25
  `Build` 的空闲判定同一份实现；含 `DefaultPolicy=busy` 的默认覆盖）；
- `reserved` = 任一启用保留段在该分钟生效（`windowActiveAt`，支持跨零点）；
- `signin` = 任一启用签到窗口在该分钟生效；
- `free` = `!busy && !reserved && !signin`（非签到类任务可排期）；
- `signinAllowed` = `!busy && !reserved`（**签到类任务**可排期，签到窗口对它开放）。

窗口判定用前缀和做到 O(1)：「区间内每一分钟都满足」等价于前缀和差值 = 区间长度。
分钟索引以 `now`（取整到分钟）为 0 点。

### 3.2 推算层：顺序 + 起点

1. **候选**：`state.tasks` 中 `status` ∈ {pending, approved}（done/failed/preempted/
   expired/running 不参与推算；running 的占用按租约计入资源，见 3.4）。
2. **排序**：先 `priority.Enrich`（与 `/api/state` 的 `tasksByPriority` 同一口径）
   再 `priority.SortTasks`（档位 → 机器分 → 先到先得）。
3. **拓扑约束**：在候选子图上做 Kahn 拓扑排序，每轮从 ready 集合里取**优先级最高**
   的候选。于是「前驱一定先排」与「高优先级先排」同时成立；成环的候选（正常写入
   路径会被 `ValidateDeps` 挡住）统一标 `dependency_blocked`。
4. **依赖口径**（与 `taskqueue.DependenciesMet` 一致，done 才算满足）：
   - 前驱是候选 → 用它的**推算结束时间**当起点下界；
   - 前驱是 running → 按它的租约 `expiresAt` 预计结束；
   - 前驱 failed / 不存在 / preempted / expired 等 → `dependency_blocked`（预测不
     假设它会自动恢复）；
   - 前驱本身排不上 → 本任务 `dependency_blocked`。
5. **起点游标** = max(`now`, 前驱完成时间, `task.NextRetryAt`)。
6. **找起点**：从游标开始逐分钟找「连续 `durationMin` 分钟窗口可行 **且** 整段资源
   槽位够用」的最早区间（资源算法见 3.4）。找不到时按原因分类：
   - 窗口层面就没有足够长的连续空窗 → `window_wait`；
   - 窗口有、但资源在整个预测区间都等不到 → `resource_conflict`。
7. **占用**：找到后写入一条模拟租约（按资源键），供后续任务判冲突；
   同时输出 `earliestStart` / `latestStart`（纯窗口口径，见 §2.2）。

### 3.3 为什么 blockedBy 也会出现在已排上的任务上

`blockedBy` 的语义是「**影响开始时间的阻塞因素**」，不是「排不上」：

- 任务在保留段内提交，估算起点 12:00 → `window_wait`，但它确实排上了；
- 高优先级任务先占 GPU，低优先级要等 45 分钟 → `resource_conflict`；
- 任务还是 pending → `pending_approval`（起点按「批准后立即可跑」估算，置信度降档）。

只有 `estimatedStart` 为空才表示「预测范围内排不上」。这样调用方既能看「什么时候」，
也能看「为什么不是现在」。

### 3.4 资源模型

- **硬约束 = 资源槽位 + 并发上限**，与 `core.Allocate` 同一语义：
  `state.resources[key].capacity` vs 「已有租约 + 已排任务」的占用；
  某类资源 `已占用 + 需求 > 容量` 即不够。
- **CPU 槽位**。已有租约只认 `cpuSlotExempt`，缺失或为 `false` 时按声明数量计入。
  候选按声明的 `durationMin` 判定。声明 CPU、无前台的 1 至 15 分钟普通任务，在寻找起点
  和排入后都只免 CPU 槽位。历史耗时只影响预测区间。GPU 等其他需求及全局并发名额仍保留。
  签到任务不套用普通短任务规则。预测不会模拟实际签到准入的所有例外。
- **时间维度**：已有租约按 `[startedAt, expiresAt)` 占用（到期即视为释放，不假设
  expiredGrace 宽限或超期占用）；已排任务按估算区间占用。检查区间时用事件边界
  （区间端点 + 区间内租约起止）分段判占用，遇到冲突就跳到「最早一条相关租约结束」
  再试，不做无意义逐分钟扫描。
- **并发上限**：`settings.maxConcurrentTasks`（0 = 不限）按「同一时刻活跃租约数」
  折算成并发槽位（与 `taskqueue.RunningCount` 的「按租约计」口径一致）。
- **按卡分配（T49）**：预测**不模拟「落哪张卡」**，把 `gpu` / `gpu:N` / `igpu`
  折叠成聚合 `gpu` 槽位比较；精确落卡属于 acquire/设备层。单卡/legacy 机器上
  key 本来就存在，行为不变。
- **探针（VRAM/RAM/CPU/前台）不参与硬约束**：探针是**当下快照**，拿它预测未来 7 天
  的占用会得出「当前显存紧 → 七天后也排不上」的假结论。它只做两件事：
  1. 在 `reasons` 里提示「当前显存/CPU/前台紧张，实际开始可能推迟」；
  2. 给该任务的置信度**降一档**。
  真正的未来资源判定用槽位/租约账本（`state.resources` / `leases` / 借出未还
  `core.ReservedAmount`）。

### 3.5 耗时与置信度

耗时优先级（与 T25 建议包同一算法）：

| 依据 | `durationMin` | `assumedDuration` | 基准置信度 |
|---|---|---|---|
| `logs/durations.csv` 有样本 | `max(1, ceil(历史最长 × 1.2))`（`EstimateMinutes`） | `history` | 样本 ≥5 `high`；3–4 `medium`；1–2 `low` |
| 无样本、任务声明了 `durationMin` | 任务声明值 | `fallback` | `medium` |
| 都没有 | `ForecastFallbackMinutes` = 30 | `fallback` | `low` |

然后：

- pending 任务（还没批准）降一档：`high→medium`、`medium→low`、`low→low`；
- 探针显示当前资源紧张（显存/CPU/前台）再降一档（见 3.4）。

> `assumedDuration` 只有 `history` / `fallback` 两个值：任务声明时长属于 fallback
> 的一种（原因文本会写明「使用任务声明时长」），便于调用方二分「有没有实测历史」。

### 3.6 阻塞原因码

| 码 | 含义 |
|---|---|
| `pending_approval` | 任务 pending，需要人工批准；起点按「批准后立即可跑」估算 |
| `dependency_blocked` | 前驱 failed/缺失/未完成的暂停态/成环，或前驱本身排不上 |
| `resource_conflict` | 资源槽位在预测区间等不到释放（容量不够/被长期占用/并发上限） |
| `window_wait` | 预测区间内没有足够长的连续可用窗口（保留/上课/签到占用） |
| `signin_window` | 被签到窗口挡住（签到窗口只给签到类任务） |
| `insufficient_history` | 无历史样本且任务未声明时长，按 30 分钟兜底（低置信） |

### 3.7 冲突

只报两类（见 §2.3）：规则触发落在保留/上课/签到时间带；多条规则同一分钟触发。
不报课表与保留段之间的重叠（那是正常配置）。上限 100 条，按时间排序保证输出稳定。

## 4. 与现有「排期建议」的区别

| | `GET /api/schedule/suggestions`（T25） | `GET /api/schedule/forecast`（T88） |
|---|---|---|
| 问题 | 「这些任务大概要多久、建议放哪个空闲窗」 | 「接下来几天哪些时刻确定、哪些任务推算到什么时候」 |
| 输出 | 每个候选 1~N 个建议窗 | `fixed[]` 精确层 + `projected[]` 推算层 + 时间带 + 冲突 |
| 排队模拟 | 不做：只按顺序贪心占建议窗 | 做：优先级 + DAG 拓扑 + 资源槽位 + 依赖完成时间 |
| 时间来源 | 只扫空闲窗 | 课表/保留/签到/规则触发（fixed）+ 推算（projected） |
| 置信度 | 只看历史样本数（含 `insufficient`） | 历史/声明/兜底三档 + pending/探针降档 |
| 阻塞原因 | `no_samples` / `no_free_window` | 6 个原因码（见 §3.6） |
| 参数 | `days/hourFrom/hourTo/maxWindows` | `days`（1..30，默认 7） |

两者都是只读；`forecast` 不替代 `suggestions`（后者仍有「每个任务给多个候选窗」的用途）。

## 5. 设计对标

这套两层模型不是凭空发明的，下面是同类系统里对应的概念（如实现细节不同，只借用
「确定 vs 推算」与「下次触发/预计运行」的表达方式）：

| 系统 | 对标概念 | 说明 |
|---|---|---|
| Google Calendar | event `status: confirmed / tentative` | 已确认的事件 vs 暂定的事件；本项目的 `fixed`（exact）vs `projected`（high/medium/low）是同一类分层思路。[Events 参考](https://developers.google.com/workspace/calendar/api/v3/reference/events) |
| Quartz Scheduler | `CronTrigger.getNextFireTime()` / `getFireTimeAfter(after)` | 由触发器直接算出「下一次触发时刻」，而不是把 cron 再实现一遍；本项目的 `ruleengine.NextFire` 复用引擎同一套判定。[CronTriggerImpl API](https://www.quartz-scheduler.org/api/2.4.x/org/quartz/impl/triggers/CronTriggerImpl.html) |
| Kubernetes CronJob | `status.lastScheduleTime`（现稳定字段）/ `nextScheduleTime`（KEP 提案） | 社区长期诉求是「不用自己解析 cron 就能回答下次何时运行」；`nextScheduleTime` 目前仍是 alpha 提案（KEP #6281），本项目对应 `fixed[]` 里的 `rule` 条目不依赖该字段。[KEP #6281](https://github.com/kubernetes/enhancements/issues/6281) |
| Airflow Schedule Insights（社区插件） | 「预测未来 runs / 哪些 DAG 不会跑」 | 说明「未来排期 + 为什么不会跑」是调度系统常见的可解释性需求；本项目用 `projected[] + blockedBy` 表达。[airflow-schedule-insights](https://pypi.org/project/airflow-schedule-insights/) |
| Sonarr | air date（日历）vs download queue（队列） | 首播时间（确定）与下载队列进度（推算）分开呈现，不混成一条时间线；对应 `fixed[]` 与 `projected[]` 的分层。[Servarr Wiki](https://wiki.servarr.com/sonarr) |
| GitHub Actions | Insights 的 “Avg queue time”（排队时间） | 排队/等待时间与执行时间分开统计；本项目的 `window_wait` / `resource_conflict` 就是「排队原因」的可解释化。[社区说明](https://github.com/orgs/community/discussions/188437) |

## 6. 已知限制（如实记录）

- **探针不是预测**：显存/CPU/前台是当下快照，只降置信度、不做未来硬约束（§3.4）。
  因此「现在显存紧、但明天会释放」的场景，预测仍可能给出偏早的估计。
- **租约按 expiresAt 释放**：不模拟 expiredGrace 宽限、超期占用与进程还活着的情形；
  预测区间内如果一条租约一直不到期，它后面的任务会被判 `resource_conflict`。
- **按卡分配折叠**：T49 的 `gpu:N` / `igpu` 在预测里折叠成聚合 `gpu`，不区分落卡。
- **不做抢占**：预测不模拟「高优先级任务让路抢占运行中任务」，只在资源槽位层面排队。
- **课表块按 v1 语义计入可用**：课表块（policy=free）是「上课时电脑可自动用」，forecast
  不跳过上课段；只有 busy（保留段及其镜像）与签到窗口才拦任务。若某项课不该自动化，
  用保留段覆盖它（`docs/TIMETABLE-POLICY.md` 的裁决规则）。
- **规则只算下一次触发**：`fixed[].kind=rule` 只列最近一次触发（`NextFire` 严格晚于
  now）；`everyMin` 之类的规则不会展开成几十条。
- **任务显式时间不列**：`core.Task` 没有窗口/到期字段（§2.1）；`nextRetryAt` 只影响
  推算起点。
- **时间格式**：本地 naive ISO8601（与 v1 契约一致），不做时区换算。
- **`days` 上限 30**：HTTP 层 1..30（非法 400），纯函数对 0/负数回默认 7、>30 夹到 30。

## 7. 验收口径

- 纯函数（`internal/schedule/forecast_test.go`）：
  - 规则 `At` / `EveryMin` / cron 下次触发（跨天/边界，`internal/ruleengine/nextfire_test.go`）；
  - 保留段/上课段内任务不排、窗口等待原因；
  - 优先级顺序（P0 先于 P2）、依赖未完成 → `dependency_blocked`、DAG 链式顺序；
  - 资源争用（GPU/CPU 满时后一个等待）、容量 0 → 资源阻塞；
  - 历史样本 vs 任务声明 vs 30 分钟兜底的 `confidence`/`durationMin`；
  - `days=0/负数/31` 的 clamp、空 state/空指针不 panic；
  - 调用前后 state JSON 深比较相等（只读）。
- HTTP（`internal/api/schedule_forecast_test.go`）：GET 200 形状、HEAD、405、
  `days` 参数校验（0/-1/31/abc/1.5 → 400 `invalid_param`）、只读、
  访问控制与 `/api/state` 一致（非本机无令牌 403 / 带令牌 200）。
- 门禁：`gofmt -l`、`go build ./...`、`go vet ./...`、`go test -p 1 -count=1 ./...`、
  `scripts/ab_compare.py`（只增端点，49 步不包含它；A/B 仍 49/0）、前端 20 套单测、
  harness 26/26、`scripts/check-bom.ps1`、`scripts/check-hardcodes.ps1`。
