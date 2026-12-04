# 批准规则一致性：创建时与 acquire 时判据不一致（状态误导）

- 发现方：调度会话（用户核对时间口径时发现）
- 时间：2026-12-04 10:40
- 性质：**UX/状态一致性 bug**，不是安全漏洞（acquire 仍有第二道闸，不会真的越权放行）
- 涉及文件：`internal/api/tasks/helpers.go`、`internal/api/tasks/mutate.go`

## 一、背景：两套时间口径是**故意分开**的

用户明确区分，二者不要混：

| 概念 | 归属 | 作用 |
|---|---|---|
| **谷时** | DSH 模型 / AGENTS.md | 对话里任务的默认开工排期（到点自动开工，除非用户指定立即或指定时刻） |
| **arbiter free** | 自动化 | 计划任务默认能跑的时间段；保留段内前台/重占用需批准 |

**用户期望的 arbiter 语义**：
1. 后台低占用任务 → **全天免批准**
2. 保留时段 → 挡住「前台 / 重占用」自动化
3. 上课 / 日程安排期间（人不在电脑前）标为 `free`，**覆盖**保留段的 `busy`

## 二、现状核对（逐条对照源码）

### ✅ 1. 后台低占用全天免批准 —— 已实现

`internal/api/tasks/mutate.go:377-387`（acquire 路径）：

```go
if mode != core.ModeAvailable && !signin && !t.Manual {
    background := !requiresForeground(t)
    fresh := false
    if t.ApprovedAt != nil && now.Sub(t.ApprovedAt.Std()) <= time.Hour { fresh = true }
    if !fresh && !(t.Preapproved && background) {
        return 409 reserved_now
    }
}
```

`preapproved && background` 直接放行，与保留时段无关。
现状数据：registry 41 条中 **31 条后台任务全部 `preapproved=true`**，即实际上已经全天免批准。

### ✅ 2. 保留时段挡前台 —— 已实现

同上：前台任务在保留时段必须有「60 分钟内被批准过」（`ApprovedAt` 新鲜度），
`preapproved` 对前台**无效** —— 这正是用户要的效果。

### ✅ 3. 上课/日程 free 覆盖保留 busy —— 已实现

`internal/core/window.go:165 blockWins` 裁决顺序：

```
priority 高者胜 → span 更窄者胜 → busy 胜 free → 开始时间更晚者胜
```

保留段 `resv-day-evening` 是 15 小时宽块（busy），课程/日程块是 1–3 小时窄块（free），
**窄块优先** → free 正确覆盖 busy。缓冲区（`bufferBefore` / `bufferAfter`）已计入 span（`spanDetail`）。

## 三、⚠️ 发现的问题：创建时判据比 acquire 时宽

### 现象

`internal/api/tasks/helpers.go:51 applyCreateApprovalRule`（建任务路径）：

```go
case t.Preapproved:
    t.Status = core.TaskApproved
    t.Reason = "预批准"
```

**无条件** approved，**不区分前后台**。

而 acquire 时（mutate.go:383）对前台任务是 `!(t.Preapproved && background)` → 前台 preapproved **不算数**。

### 后果

在保留时段创建一个 **foreground + preapproved** 的任务：
- 创建返回：`status=approved`、`reason=预批准` → 调用方以为已放行
- 真正 acquire：`409 reserved_now「已进入保留时段，需要批准（前台任务必须刚刚批准过）」`

**状态与实际能力不一致**，`wrap-task` 这类调用方会把「approved」当绿灯，再被 409 打回；
如果 acquire 端走 fail-open，还会变成「以为批准了，其实是硬撞」。

### 现状数据（这不是理论问题）

registry 41 条中 **10 条前台任务全部 `preapproved=true`**：

```
Salvage, Daily-All, BGI-DogFood-1100, Rescan-Once-0200,
Tonight-Artifact-Scan-Once, Weekly-Artifact-Scan, Weekly-Cultivate,
WeeklyBoss-Friday-0730, Lumine2-Gameplay, ZZZ-Weekly
```

它们每天都在「创建 → 显示 approved → 保留时段 acquire 被 409」的路径上跑。

### 建议改法（极小改动）

`applyCreateApprovalRule` 里把 preapproved 分支收窄，与 acquire 对齐：

```go
case t.Preapproved && !requiresForeground(t):
    t.Status = core.TaskApproved
    t.Reason = "预批准（后台任务）"
```

前台任务则在保留时段落到 `default` 分支 → `pending`，状态与能力一致。
`requiresForeground()` 已在该包（helpers.go:18），无需新依赖。

**注意**：`reset.go` 复用同一函数，改了会同时生效，符合注释里「两个入口用同一份判定」的意图。

## 三点五、【P0】登记数据声明不足 → 绕过所有保护（比 §三 的代码 bug 更危险）

规则再对，**声明写错就全部失效**。实测发现 3 条崩铁自动化任务是**游戏任务**（占前台键鼠 + GPU），
却登记成「后台」：

| 任务 | 标题 | 当前声明 | 实际占用 |
|---|---|---|---|
| `M7A-Main` | M7A 星铁完整运行 | `cpu+network` | **foreground + gpu + cpu** |
| `M7A-Fallback` | M7A 兜底 | `cpu+network` | **foreground + gpu + cpu** |
| `HSR-Daily-Grind` | 星铁每日刷取 | `cpu+network` | **foreground + gpu + cpu** |

对照：其他 7 个游戏任务（`Salvage` / `Daily-All` / `BGI-DogFood-1100` / `Rescan-Once-0200` /
`Tonight-Artifact-Scan-Once` / `Weekly-Artifact-Scan` / `Weekly-Cultivate` / `WeeklyBoss-Friday-0730` /
`Lumine2-Gameplay` / `ZZZ-Weekly`）均正确声明 `foreground+gpu+cpu`。

### 后果（三重，且当前就在生效）

1. **保留时段免批准直接抢前台**：`mutate.go:378` 用 `background := !requiresForeground(t)` 判定，
   这 3 条被判为后台 → `preapproved && background` 条件成立 → 09:00–24:00 保留段**不做任何批准**就放行。
2. **不参与 foreground 槽位竞争**（capacity=1）：可能与真正声明前台的任务并发，双方互抢键鼠。
3. **资源账本失真**：它们不占 `gpu` 名额，GPU 准入与 VRAM 预算都少算了。

> 实证：2026-12-04 04:05 `HSR-Daily-Grind` 确实启动了崩铁（当时在谷时，未暴露问题）；
> 若换到白天触发，就是静默劫持前台。调度会话此前把这当作「历史欠账」，现已确认是活跃风险。

### 立即修（数据修正，不需改代码）

给这 3 条 registry 记录补上 `gpu` 与 `foreground`：

```
POST /api/registry
{"name":"HSR-Daily-Grind","title":"星铁每日刷取","resources":["foreground","gpu","cpu"],
 "durationMin":120,"priority":"P1","kind":"game","preapproved":true,"enabled":true}
```

（`M7A-Main` 22 分、`M7A-Fallback` 40 分同理补 `foreground`+`gpu`。）

### 底层设计需要补的机制（这才是根治）

声明是人工写的，写漏了没有任何提示。建议至少加一道：

- **A. 一致性校验**：`kind=game` 且 `resources` 不含 `foreground` → 创建/更新时直接拒绝
  （或 `needDefaultsGB[kind].vramGB > smallTaskMaxVramGB` 却声明成纯 CPU 后台 → 警告）
- **B. 事实对照**：acquire/hold 期间若探测到该任务持有了 `foreground` 槽或真实 GPU 占用，
  而声明里没有 → 记一条审计并（可选）降级/中止
- **C. 定期审计**：每日把「声明后台但实际出现前台进程 / GPU 占用」的任务列出来，
  与 `foregroundProcesses` 名单（`yuanshen`/`starrail`/`zenlesszonezero` 等）交叉比对

**A 最便宜、收益最大**；B/C 是保险层。
## 四、需要决策的两点（不是 bug，是策略）

### 4.1 「低占用」目前只看有没有声明 `foreground`

用户说的是「后台**低占用**全天免批准」，但实现判据只有 `requiresForeground(t)`——
只要不声明 `foreground` 就算后台，即使它是 `gpu+cpu` 的重负载任务（如出图、跑模型）。

是否要加真正的负载阈值？例如：
- `preapproved && !foreground && vramGB <= smallTaskMaxVramGB(6) && ramGB <= 8` 才免批准
- 超阈值的重后台任务在保留时段仍需批准（或至少要求 fresh 批准）

现状：31 条后台里有没有超阈值的？需要负责人按 `needDefaultsGB`（game 12/8、model 16/22、image 16/20）
核对一遍。**我倾向：当前先不改**——不加 `foreground` 的后台任务本来就不抢键鼠，保留段的初衷是保护前台。

### 4.2 周末 09:00–24:00 是否保留 —— 已确认：保持现状，不改

`resv-day-evening` 是 `days=[1,2,3,4,5,6,7]`，**含周六日**；课程表的块只有 `days` 1–5，
所以周六日 09:00–24:00 全是 busy。

**用户 2026-12-04 明确：周末白天也可能用电脑 → 保留段应继续覆盖周六日，不要加周末 free 块。**

由此产生的约束（不是 bug，是设计结果）：任何需要前台时段的自动化在周末白天都跑不了，
必须排到 00:00–09:00 谷时。实例：`ZZZ-Weekly` 原定周六 09:40，已由调度会话挪到周六 02:00。

## 五、请负责人处理的清单

| # | 项 | 类型 | 建议 |
|---|---|---|---|
| **0** | **3 条崩铁任务补 `foreground`+`gpu` 声明** | **数据修正（P0）** | **立即做**，否则保留段被静默绕过 |
| 1 | `applyCreateApprovalRule` 的 preapproved 分支加 `!requiresForeground(t)` | 代码改动（小） | **建议做**，修状态误导 |
| 2a | `kind=game` 强制含 `foreground` 的一致性校验（§三点五 A） | 代码/设计 | 建议做，根治声明写漏 |
| 2 | 是否给后台任务加真实负载阈值 | 策略（用户正在设计底层口径） | 暂不动；用户先定设计再落地 |
| 3 | 周末 09:00–24:00 保留 | **已确认不改** | 用户周末白天可能用电脑，保留段继续覆盖周六日 |

改完请回一行回执：改了哪个文件哪一行 + 是否跑了 `go test ./...`。

## 六、附：本次涉及的源码路径（供核对）

```
internal/api/tasks/helpers.go:18  requiresForeground()
internal/api/tasks/helpers.go:51  applyCreateApprovalRule()   ← 问题所在
internal/api/tasks/mutate.go:377  acquire 保留时段判定（正确基准）
internal/core/window.go:165       blockWins() 裁决顺序
internal/core/window.go:194       PolicyAt()
internal/core/window.go:228       ModeAt()
```
