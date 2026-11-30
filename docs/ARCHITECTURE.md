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
```

| 包 | 职责 | 不做什么 |
|---|---|---|
| `internal/core` | 类型、时间块判定、租约、准入、v1 兼容映射 | 不碰文件、不调命令、不认识 HTTP |
| `internal/store` | SQLite 持久化、v1 `state.json` 导入、读改写加锁 | 不做业务判断 |
| `internal/adapters` | GPU/内存/CPU/前台探针、PID 存活 | 不决定"能不能跑" |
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

另外 `scripts/sample-parallel.ps1` 做**只读**并行采样（每 10 分钟），
把 8787 与 8788 的 state 逐列写进 `logs/parallel-YYYYMMDD.csv`，用于长时间观察。

## 存储

- SQLite（`modernc.org/sqlite`，纯 Go 免 cgo），WAL 模式
- 表：`meta / settings / resources / blocks / registry / protected / windows / tasks / leases / debts / signin_log / events`
- **关键列单列**（id/status/holder/expires_at…）便于以后查询，完整对象存 `data` JSON 保证往返无损
- 所有读改写在 `store.DB.mu` 下串行（并发丢更新有回归测试，去掉锁会 20 次更新只剩 1 次）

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
