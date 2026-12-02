# 架构

> v2 的 Go 实现。目标不是"重写一套新的调度器"，而是**在行为上替换 v1**，
> 然后才在干净的地基上加 v1 做不到的东西（时间块、桌面壳、SQLite）。

## 分层

```
cmd/desktop  ──► internal/api ──► internal/core ◄── internal/store
     │                │                │
     └── Wails 前端    └── HTTP 路由    └── 纯逻辑（无系统调用、无 I/O）
                                        ▲
                                  internal/adapters（Windows 探针）
                                        ▲
                        internal/priority / preempt / ruleengine / taskqueue（纯函数）
```

| 包 | 职责 | 不做什么 |
|---|---|---|
| `internal/core` | 类型、时间块判定、租约、准入、规则/DAG 字段、v1 兼容映射 | 不碰文件、不调命令、不认识 HTTP |
| `internal/store` | SQLite 持久化、v1 `state.json` 导入、读改写加锁、快照/恢复 | 不做业务判断 |
| `internal/adapters` | GPU/内存/CPU/前台探针、PID 存活 | 不决定"能不能跑" |
| `internal/priority` | 任务优先级打分/生效档位/排序（T20） | 不写库、不读时钟 |
| `internal/preempt` | 让路/抢占阶段 1 状态机（T21） | 不杀进程、不写库 |
| `internal/ruleengine` | 条件-动作规则引擎：触发/条件/冷却/五种动作（T24） | 不执行命令、不写库、不读时钟 |
| `internal/taskqueue` | 任务队列 DAG：依赖就绪/防环/拓扑序/并发/重试/失败级联（T24） | 不写库、不读时钟 |
| `internal/ics` | RFC 5545 文本生成：转义/折行/UTC/跨天（T25） | 不读 state、不碰网络/文件 |
| `internal/schedule` | 基于实测耗时的排期建议：候选/置信度/空闲窗/贪心分配（T25） | 不写库、不读时钟、不改 state |
| `internal/api` | HTTP 路由、参数校验、状态组装、业务动作 | 不重复 core 的判定 |
| `cmd/desktop` | Wails 窗口、托盘 | 不写业务逻辑（只调 `api.Server`） |
| `cmd/arbiter` | `serve` / `import` / `verify` | 同上 |

## 数据流（一次租约申请）

```
wrap-task.ps1 ──POST /api/acquire──► api.handleAcquire
                                       │
                                       ├─ 签到窗口判定（core.Block.ActiveAt）
                                       ├─ 保留时段判定（Timetable.ModeAt + 批准时间窗）
                                       ├─ 槽位（core.Allocate）+ 让路（CanPreempt / Blockers）
                                       ├─ 资源准入（core.Admit + adapters 探针）
                                       └─ 写租约（store.Update：加锁读改写）
```

关键点：**所有判定都在 core，且都是纯函数**——给定 `State + ProbeResult + 时间` 就有确定结果。
这让 65+ 个单元测试可以完全脱离系统跑。

## 时间块模型（v2 的核心改动）

v1 有两套并行概念：`calendar`（课表=可用）和 `reserved`（保留=需批准）。
v2 统一成 **Block**：

```go
type Block struct {
    Days []int
    Start, End string
    Policy Policy   // free / busy
    Weeks WeekSet   // 具体周次数组或 "1-16"/"单周"
    BufferBefore, BufferAfter int
}
```

- 未命中任何块 → `DefaultPolicy`（默认 free）
- 重叠时**先定义者优先**：加载时把课表块排在保留段之前，就复现了 v1 的"课表优先"
- 判定包含：星期、时段、跨零点、前后缓冲、周次

兼容映射在 `core/compat.go`：`calendar[] → Block{free}`、`reserved[] → Block{busy}`，
反方向 `BlocksToLegacy` 用于 `/api/state` 输出老字段。

## v1 兼容策略

1. **契约优先**：`docs/API-v1.md` 是事实来源；字段只增不改
2. **行为以源码为准**：文档和实现对不上时（发现过 5 处），照源码
3. **错误字符串照抄**：v1 有些错误是句子（`not approved`）而不是码，客户端按字符串判断
4. **空数组不是 null**：Go 的 nil slice 会序列化成 `null`，v1 是 `[]`，统一用 `orEmpty`

## A/B 验证（最重要的一环）

`scripts/ab_compare.py`：v1 用**进程内**方式起（临时 state + 随机端口，和 v1 自己的 pytest 一样），
v2 用临时库，跑同一套 **37 步**操作，比对 (状态码, 稳定字段)。

为什么不能直接对生产 v1 发写请求：8787 上挂着 13 条计划任务，写操作会污染 state。

已抓到并通过 A/B 修正的真实差异：保留时段规则、`not approved` 文案、release 幂等、
销账未释放还原租约、`free-slots` 返回形状、保护名单大小写。

另外还有一套**只读**的并行观察工具链（都在 `scripts/`）：

| 脚本 | 作用 |
|---|---|
| `sample-parallel.ps1` | 每 10 分钟抓一次 8787/8788 的 state，写 `logs/parallel-YYYYMMDD.csv` |
| `refresh-parallel.ps1` | 只读 v1 快照 → 重建 `data/parallel.db` → 重启 8788（三道保护：复制后再导入、解析失败重试 3 次、只重建副本库） |
| `parallel-report.ps1` | 按「必须一致 / 预期分叉」分组统计，并按刷新点切分活动字段 |
| `overnight-digest.ps1` | 从 wrap 日志 + state 生成夜间任务结果表（时间窗 04:00–09:00） |
| `build-overnight-report.ps1` | 一键拼装完整隔夜报告 |

**为什么需要 refresh**：v2 的观察实例用的是导入时的快照，v1 之后新建的任务不会自动同步，
`tasks/leases` 会永远分叉。定期重导后这些字段才可比。

观察口径（写死在报告脚本里）：

- 时间表派生（`mode/calendar/reserved/currentWeek`）→ **必须全程一致**
- 活动派生（`tasks/leases/debts`）→ 刷新点之后可比，其余时段允许分叉
- `vramFree` → 允许零点几 GB 抖动（两边采样时刻不同）

## 存储

- SQLite（`modernc.org/sqlite`，纯 Go 免 cgo），WAL 模式
- 表：`meta / settings / resources / blocks / registry / protected / windows / tasks / leases / debts / signin_log / rules / events`
- **关键列单列**（id/status/holder/expires_at…）便于以后查询，完整对象存 `data` JSON 保证往返无损
- 所有读改写在 `store.DB.mu` 下串行（并发丢更新有回归测试，去掉锁会 20 次更新只剩 1 次）
- 备份/恢复的表清单在 `internal/store/backup.go`：**新增表必须登记**，否则旧快照恢复不到它；
  `rules` 是 T24 后加的表，登记为「可选表」——旧快照缺它也能恢复（清空规则，不报错）

## 规则引擎与任务队列（T24）

两者都是**纯函数 + 调用方落库**，与 T20/T21 同一套分层：

```
规则引擎 internal/ruleengine.Advance(st, probes, now, events) ──► 改 st.Rules/建任务/让路
        ▲ 推进点（不读时钟、不采样探针）
        ├─ 60s ticker（cmd/arbiter startExpiryLoop，探针/时间规则，无事件）
        ├─ acquire 成功（event=acquire）
        ├─ release / 让路（event=release|task_done|task_failed|task_retry|preempt）
        └─ POST /api/rules/run（手动/脚本显式推进）
```

- **触发源**只有三类：探针（`core.ProbeResult` + 租约数）、时间（`at`/cron-lite/`everyMin`）、
  事件（上面四种推进点传入的事件）；探针不可用 fail-closed。
- **动作**只有五种：`queue_task`（走与人工建任务相同的批准规则）、`notify`（写 events 表）、
  `pause_rules`/`resume_rules`、`yield`（复用 preempt 让路语义）。模型里没有「执行命令」。
- 幂等：所有触发类型统一「同一分钟最多一次」+ `cooldownSeconds`（0 = 分钟级去抖，不是不冷却）；`queue_task` 对同源任务去重；
  冷却/`lastFiredAt`/`fireCount` 随 `rules` 表落库，重启保留。
- **DAG**：`Task.DependsOn` + acquire 三道闸门（重试冷却 → 依赖 → 全局并发上限）、
  release 失败按 `maxAttempts` 重排/放弃并级联失败后继；`GET /api/dag` 给拓扑序/边/环检测。
  未使用 DAG 字段的任务行为与加此功能前完全一致（v1 语义，A/B 契约不变）。

## 移动与外部生态（T25）

三个「只读出口」，都不写库（契约见 `docs/API-v1.md` §12，操作/安全细节见
`docs/MOBILE-PWA-ICS.md`）：

```
GET /api/ics?token=… ──► apibase.AccessMiddleware（query/header 令牌 + 限流）
                          └─► api.handleICS ──► internal/ics.Build
                                ├─ 日程表 blocks（free）/ 保留段（busy）
                                ├─ 运行中租约
                                └─ internal/schedule.Build 的首个建议窗（TENTATIVE）

GET /api/schedule/suggestions ──► api.handleScheduleSuggestions
                                    ├─ apibase.ReadDurations（logs/durations.csv）
                                    └─ internal/schedule.Build（空闲窗 + 置信度）
```

- `internal/ics` 只做「事件 → RFC 5545 文本」：转义、75 octets 折行（按 rune 边界）、
  UTC 输出、跨天 DTEND、非法事件跳过；不读 state（映射留在 HTTP 层）。
- `internal/schedule` 是纯函数：候选（启用登记表 + pending/approved 队列）、
  预计耗时 `max(1, ceil(历史最长×1.2))`、置信度只看样本数、5 分钟步进找空闲窗
  （`Timetable.PolicyAt==free` + 无保留段 + 无租约）、按候选顺序贪心且窗不重叠。
- **只读保证**：两个 handler 只 `Store.Load()`；`schedule.Build` 对 state 零修改
  （单测用 JSON 字节前后对比钉住）。
- 令牌：`/api/ics` 允许 `?token=`（日历客户端不能加请求头），失败统一 403 + 按来源
  限流 429；成功一次清计数；**不受 AI 访问模式影响**（只读 + 令牌门禁）。
- PWA：`cmd/desktop/frontend/dist/{manifest.webmanifest,sw.js,icons/}` 由 Wails 的
  `//go:embed all:frontend/dist` 一起打包；SW 只缓存应用壳，`/api/**` 与带 `token`
  的 URL 一律不拦截、不进 Cache Storage。响应式只加 CSS 断点 + grid 防溢出，
  桌面端尺寸不变。

## 桌面壳

- Wails v2 + 静态 HTML（无 npm 构建，`wails build -s` 约 1.5 秒）
- 数据来自 `App.GetState()` → `api.Server.StateSnapshot()`，与 HTTP 完全同源
- 托盘：绿/红图标跟 `mode` 走；关窗口只隐藏，托盘菜单「退出」才结束
- 写操作：批准 / 释放 / 删除，都是 `api.Server` 的方法，桌面层只做转发

## 安全边界

- 只监听 `127.0.0.1`
- 保护名单（RustDesk / ToDesk / Tailscale）在 v1 侧拦截关闭操作，v2 只存数据、不执行关闭
- 探针不可用（`ok=false`）时准入 **fail-closed**，不猜
- v1 的 state.json 永远不被 v2 写改
