# 任务优先级（T20）：机器打分 + 人工钉住

> 一句话：**优先级 = 机器分数 + 人工钉住**。机器分按可解释的加减分因子算（0..100），
> 映射成 `P-1 / P0 / P1 / P2 / P3` 五档；`P-1` 只能人工设置。
>
> 本文件主体是 T20 的「模型 + 排序数据 + 界面展示与钉住」。**T21 阶段 1 的让路判定
> 已经接上这份优先级事实**（`priority.CanPreempt`，规则见 §5），不再按裸 `task.priority`
> 字段比较；**T22 阶段 2 的强制终止也以它为准**：只有人工钉住的 P-1 能发起强杀，
> 且必须显式确认 + 持有者上报过进程树（§5 阶段 2.5）。
>
> 事实源：机器分/生效档位在 `/api/state` 里**现场计算**（不落库）；人工钉住存在
> `task.priority` 字段（空 = 交给机器）。下游「让路/排期」只读这份结果，不再自己猜。

## 1. 档位与来源

| 档位 | 含义 | 谁能产生 |
|---|---|---|
| `P-1` | 最高（人工钦定，插到所有自动档之前） | **只能人工** |
| `P0` | 机器分 ≥ 70 | 自动 / 人工 |
| `P1` | 机器分 40..69 | 自动 / 人工 |
| `P2` | 机器分 15..39 | 自动 / 人工 |
| `P3` | 机器分 < 15 | 自动 / 人工 |

`source`（来源）只有两个取值：

- `auto` = 机器判断（`task.priority` 为空；或写了非法值被忽略）；
- `explicit` = 人工钉住（`task.priority` 是合法档位）。

**P-1 永不由自动路径产生**：`TierFor` 只会返回 P0..P3，所以想拿到 P-1 必须有人显式写
（`POST /api/tasks/priority`，或建任务时传 `priority: "P-1"`）。这条规则是给下游的
「人力否决权」：机器可以决定顺序，但最终最高档只由人给。

## 2. 打分公式

`score = clamp(Σ 因子, 0, 100)`，每个因子都会在 `priorityReasons` 里留一条「因子 +N」
的可解释明细。权重常量集中在 `internal/priority/priority.go` 顶部（`W*`），改权重只改那里。

| 因子 | 条件 | 分值 | 说明 |
|---|---|---|---|
| 签到类 | `kind=signin` 或标题含「签到」 | **+50** | 签到永不拦截，优先级也最高一类 |
| 手动任务 | `manual=true` | **+30** | 人在等它 |
| 预批准 | `preapproved=true` | **+5** | 调度脚本声明过不用再批 |
| 签到窗口紧迫 | 当前签到窗口剩余分钟 ∈ (0,15) | **+25** | 再不做就错过窗口 |
| 等待时长（aging） | `now - createdAt`，每分钟 +0.5 分（每 10 分钟 +5），向下取整 | **+0..+30** | 先到先得的机器化表达；25 分钟 = 12 分，60 分钟封顶 30 |
| 短任务 | `durationMin < 10` | **+10** | 占坑时间短，先放它 |
| 长任务 | `durationMin > 60` | **−10** | 占坑久，往后放 |
| 失败/告警 | 每条 `warnings` | **−5/条，最多 −20** | 有告警的任务更可能失败 |
| 保留时段 | 当前为保留时段且非手动、非签到 | **−10** | 把前台让给用户 |

边界口径：

- `durationMin` 恰好 10 / 60 分钟**不加不减**（阈值是严格小于 / 严格大于）；
- 创建时间在未来 / 缺失时 aging 记 0（不会产生负分）；
- 分数被裁剪时会额外留一条「分数裁剪到上限 100」/「分数裁剪到下限 0」。

### 可解释 reasons 示例

一个「签到 + 手动 + 等 25 分钟 + 短任务」的任务：

```
score = 50 + 30 + 12 + 10 = 102 → clamp 100
priorityReasons = [
  "签到类 +50",
  "手动任务 +30",
  "等待 25 分钟 +12",
  "短任务（5 分钟）+10",
  "分数裁剪到上限 100"
]
```

界面上鼠标悬停徽标 / 点击徽标即可看到这份明细（`评分 N` + 逐条加减分），
所以「为什么它排在前面」永远能当场解释，不靠猜。

## 3. 钉住（人工设置优先级）

- 钉住就是把 `task.priority` 写成合法档位（`P-1`/`P0`/`P1`/`P2`/`P3`）；
- **清除钉住** = 把 `task.priority` 写空，回到机器判断；
- 非法值（如 `P9`）会被**忽略**：`Effective` 退回机器判断，不会因为一条脏数据把任务
  钉死在怪档位；
- 显式钉住的档位**不受机器分影响**（分数照算、照展示，只是不参与档位映射）。

写入入口：

```
POST /api/tasks/priority
{"id": "task-xxxx", "pinned": "P-1"}   // 钉住
{"id": "task-xxxx", "pinned": ""}      // 清除，回到自动
```

- `id` 必填；不存在 → `404 task_not_found`；
- `pinned` 不是合法档位 → `400 invalid_param`（大小写 / 首尾空格容错）；
- 成功返回 `{"ok":true,"task":{...}}`，task 带读时计算字段；
- 该接口在**只读档白名单**里（与建/删任务同组）：调度脚本按天改档不需要切读写模式；
- 写一条审计事件 `task_priority_pinned`（detail = `{id, from, pinned}`）。

也允许建任务时直接带优先级（`POST /api/tasks` 的 `priority` 字段）：传了就是显式钉住。
**不传不伪造默认值**：以前建任务会默认写 `P2`，那会让所有任务都变成「人工钉住 P2」，
机器打分永远不生效；现在空 `priority` = 交给机器（`source=auto`）。`task.priority`
为空字符串时响应里仍带该键，语义与老客户端读到的「有值」不冲突。

## 4. 排序规则（下游事实源）

`priority.SortTasks(tasks, scores)` 返回**新切片**（不改调用方原顺序），顺序口径：

1. 生效档位升序：`P-1` 最强 … `P3` 最弱；
2. 同档按机器分**降序**；
3. 再按 `createdAt` **升序**（先到先得）；
4. 最后按传入顺序（同分同刻时结果确定，便于复现）。

`/api/state` 的读法：

- `tasks` 数组**保持库里顺序不变**（A/B 契约：只允许加字段，不重排）；
- 新增 `tasksByPriority`：按上述规则排好的 **id 数组**，下游与界面都读它；
- `pending`（待批准）里的任务同样带计算字段，界面按 `tasksByPriority` 排序展示。

计算字段（只在读响应里出现，**不落库**）：

| JSON 字段 | 类型 | 含义 |
|---|---|---|
| `priorityScore` | int | 机器分 0..100（0 分带 `omitempty` 省略） |
| `priorityReasons` | string[] | 加减分明细（可解释） |
| `priorityTier` | string | 生效档位 `P-1/P0..P3` |
| `prioritySource` | string | `auto` / `explicit` |

「不落库」是硬约束：存储层只保存用户输入（`priority` 等）。否则某一次打分的快照会被
固化，之后时钟走、告警变，读出来的分数却是旧的。`/api/state` 每次都按当前状态重算。

## 5. 与后续阶段的衔接

**阶段 1（T20，已完成）：只排序。**
不改变任何 `acquire` / 让路行为：排期建议、界面展示、`tasksByPriority` 只是「事实」，
没有任何抢占副作用。

**阶段 2（T21 阶段 1，已完成）：让路用优先级决定谁让。**
`acquire` 发现槽位不够时，不再看裸 `task.priority`，而是：

1. 对 requester 与 holder 现场调用 `priority.Score` 算机器分；
2. 用 `priority.Effective` 取**生效档位**（人工钉住优先，否则分数映射）；
3. 交给 `core.CanPreemptWith` 做唯一比较（`internal/priority.CanPreempt` 封装）：
   - holder 不可让路（签到/游戏/手动/P-1/`needsManual`）→ 不让；
   - requester 是手动任务 → 可要求任何可让路任务让（保留 v1 语义）；
   - 档位更高者胜；同档比机器分；再同则**先到先得**（请求方创建更早才要求）。

**P-1 永远不让**：它只可能来自人工钉住（`TierFor` 不会产生 P-1），
`core.IsYieldable` 对 P-1 持有者直接返回 false，所以自动路径永远挤不走人工钉住的任务。

让路落地细节（宽限期 180s、`preempted` 状态、中断快照、冷却/指数退避、超时转人工）
在 `internal/preempt` 与 `docs/API-v1.md` 的状态机/租约小节；本文件只定义「谁让谁」。

**阶段 2.5（T22 阶段 2，已完成）：宽限期后强制终止。**
P-1 请求方显式确认后，可以强制终止「让路超时」持有者的进程树：

1. **只在 P-1 且显式确认**：`POST /api/preempt/force-kill` 的发起方必须是人工钉住的
   P-1（`core.PriorityRank(task.Priority) < 0`），且请求体 `confirm=true`；
2. **宽限期已过**：租约上的 `yieldRequested.timedOut=true` 才允许（宽限期内只能等）；
3. **持有者绝不杀的边界**：签到 / 游戏 / 手动 / P-1 自己（`kill_forbidden`）；
   保护名单（RustDesk/ToDesk/Tailscale…）与系统关键进程命中即**整单拒绝**，不杀一半；
4. **归属校验**：租约必须带 `reportToken`（acquire 下发的 per-lease 令牌）上报过根进程
   （`POST /api/processes`，只报 `rootPid` + `rootStartedAt` + `reportToken`）；**子树由
   服务端从真实进程快照按 PPID 枚举**（客户端 `children` 一律不信任），根进程启动时间要
   与上报吻合、且必须落在本次租约窗口内（`acquiredAt-5s`~now）；acquire 时服务端从 TCP
   源端口反查调用方 PID 记为 `holderPid`，**根必须是 holderPid 本身或其后代**（`holderPid=0`
   时 fail-closed `holder_unknown`）；报告来源不是 `server` 的旧数据一律拒绝
   （`no_process_report`）。对不上（疑似 PID 复用/上报了别人的进程）就拒绝，避免误杀；
5. **结果**：全部终止 → 任务进 `preempted`（快照标记 `forceKilled`）按冷却自动重排队，
   P-1 请求方可以立刻 acquire；部分/全部失败 → 任务保持 running + `needsManual`，
   保留租约、逐 PID 记失败原因（**不假装成功**）。状态迁移有 CAS：强杀执行期间任务已完成/
   释放/进入下一轮时，结果只写 `task_force_kill_superseded` 审计、不改终态（200
   `{superseded:true,status}`）；重复请求幂等：此前成功 → 200 `alreadyKilled`，此前失败 →
   409 `ok:false/alreadyApplied/needsManual`（都写 `task_force_kill_duplicate`）。

**阶段 2.5 加固（T22 加固第一轮，2026-12-02）：威胁模型 + 默认关闭的开关。**

review 实测过一条完整攻击链：任意本机程序伪造 `X-Arbiter-Client: desktop` 头绕开只读档
→ 把与租约无关的进程写成该租约的 `processReport` → 自助建 P-1 任务/钉优先级触发让路 →
180s 后伪造桌面头强杀那棵「被指定」的进程树。**教训：「root 由调用方指定 + 启动时间窗」
不是归属证明**，它只排除 PID 复用，不排除「调用方本来就想杀别人」。加固后的口径：

- **归属证明由服务端给出**：per-lease `reportToken`（只有持有者拿到）+ 服务端 TCP 表
  反查的 `holderPid` + OS 父进程链（root 必须是 holderPid 后代）+ 服务端自己枚举的树；
- **桌面能力不可伪造（软边界）**：`X-Arbiter-Client: desktop` 不再是授权，敏感操作还要
  服务启动时随机生成、写到 ProgramData/LOCALAPPDATA 的 `X-Arbiter-Desktop-Cap`
  （服务重启即轮换）。同用户程序仍能读文件，属残余风险；它挡的是「不知道文件的本机进程」；
- **强杀默认关闭**：`settings.forceKillEnabled=false`；只有用户本人用密码
  （PBKDF2-HMAC-SHA256 哈希存独立文件、连续失败 5 次锁 60 秒）在桌面端点开，
  再用密码换 5 分钟短时令牌才能调用；`POST /api/settings` 不接受这个字段；
- **P-1 不能自助**：建任务 `priority=P-1` / 钉住 `pinned=P-1` 必须桌面 capability，
  否则 403 `p1_requires_desktop`（这两条接口在只读白名单里，不能只靠访问模式兜底）。
- **Duplicates 语义**：成功重复 = ok:true/alreadyKilled；失败重复 = ok:false/needsManual，
  不把「上次失败」伪装成「已经杀好了」。


为什么只给 P-1：强制终止会丢未保存进度，是用户级「否决权」的最后一档；P0 及以下
仍走「请求让路 + 宽限 + 超时转人工」，避免自动化互相残杀。UI 上的入口也只在
「P-1 请求方 + 宽限已过 + 有进程树上报」的租约行出现，并强制两次确认。

**阶段 3（建议/排期）：给出「现在该跑什么」的建议。**
用 `tasksByPriority[0]` + 资源/时段可行性，给出「建议先跑 X」的提示（仍然不自动抢占）。
此时优先级已经同时被「人（钉住）」「机器（打分）」表达，建议可信度高于纯手工排序。

## 6. 如何调权重

1. 改 `internal/priority/priority.go` 顶部的 `W*` 常量（一处集中定义，带注释）；
2. 同步本文件第 2 节的权重表（两处必须一致，reviewer 会对照）；
3. 跑 `go test ./internal/priority/`：表驱动用例固定了每个因子的分值、阈值边界、
   裁剪与档位映射，改错了会直接红；
4. 跑 `go test ./internal/api/ -run Priority`：`/api/state` 的分数/排序/字段填充有端到端断言；
5. 跑 `priority.test.js`：前端「分数→档位 / 徽标 / 下拉 payload」与前文口径一致；
6. 跑 `run-scenarios.mjs --scenario t20-priority`：界面徽标、钉住下拉、原因展开的回归。

想换档位阈值（比如 70 提到 75）时同样改 `TierFor` + 本文件；`P-1 只能人工`这条不要动。

## 7. 代码位置

| 位置 | 职责 |
|---|---|
| `internal/priority/priority.go` | 纯模型：Score / TierFor / NormalizeTier / Effective / SortTasks / Enrich / **CanPreempt（T21）** |
| `internal/apibase/priority.go` | 打分上下文派生（当前时段 + 签到窗口剩余分钟），读写两侧共用 |
| `internal/api/server.go` | `/api/state` 现场填充计算字段 + `tasksByPriority`（不重排 `tasks`） |
| `internal/api/tasks/priority.go` | `POST /api/tasks/priority`（钉住/清除/校验/审计事件） |
| `internal/api/tasks/mutate.go` | `acquire` 的让路判定（生效档位 + 宽限期）/ `release result=yielded` 进 preempted / `POST /api/yield` ack / `POST /api/tasks/resume` |
| `internal/core/policy.go` | `IsYieldable`（签到/游戏/手动/P-1/需人工不让）与 `CanPreemptWith`（唯一机械比较规则） |
| `internal/preempt/preempt.go` | 让路宽限期、preempted 状态机、中断快照、自动重排队冷却/退避、超时转人工（纯函数） |
| `internal/preempt/process.go` | **T22** 进程树归属校验 / 服务端进程树枚举（`BuildProcessTree`）/ 保护名单 / 强杀计划（纯函数，不枚举真实进程） |
| `internal/preempt/force.go` | **T22** 强杀状态迁移 CAS（`CheckForceKillCAS`）/ 成功 → preempted 自动重排队 / 部分失败 → needsManual（纯函数 + 事件） |
| `internal/procctl/windows.go` | **T22** Windows 进程枚举（父 PID/启动时间）+ TerminateProcess；**T22 加固** 调用方 PID 反查（`GetExtendedTcpTable`）；非 Windows 明确不支持 |
| `internal/apibase/guard.go` | **T22 加固** 强制终止密码（PBKDF2-HMAC-SHA256）/失败限流/短时令牌/per-lease reportToken 索引（纯内存，秘密不进 state/日志） |
| `internal/apibase/capability.go` | **T22 加固** 桌面 capability：启动生成、ProgramData/LOCALAPPDATA 落盘（ACL 收紧）、重启轮换、恒定时间比较 |
| `internal/api/tasks/guard.go` | **T22 加固** `/api/preempt/guard` 与 `/api/preempt/auth` 端点（本机 + 桌面 capability + 密码/限流 + 审计） |
| `internal/core/types.go` | `TaskPreempted` 状态、`InterruptSnapshot` 快照、`YieldRequest.deadline/timedOut`、任务上的 preempted 字段；**T22** `ProcessReport` / `ForceKillRecord` / `Lease.processReport` |
| `cmd/arbiter/main.go` | 每分钟 ticker：过期租约 + `preempt.Sweep`（让路超时 / 自动重排队）+ 审计事件 |
| `cmd/desktop/main.go` | 桌面绑定 `App.SetTaskPriority` / `App.ResumeTask` / **`App.ForceKillTask`（T22）** |
| `cmd/desktop/frontend/dist/index.html` | 徽标 / 钉住标记 / 行内下拉 / 评分依据展开 + 主题 token；**T22** 让路中断折叠区 / 恢复按钮 / 强杀二次确认 |
| `cmd/desktop/frontend/priority.test.js` | 前端纯函数 + 源码 + i18n key 回归 |
| `cmd/desktop/frontend/preempt.test.js` | **T22** 强杀入口条件 / 快照事实 / 二次确认 / 文案与安全断言 |
| `cmd/desktop/frontend/tools/scenarios.mjs` | harness 场景 `t20-priority`、**`t22-preempt`** |
| `scripts/report-process-tree.ps1` | **T22** wrapper 接入层：上报根进程 PID + 启动时间 + **reportToken**（`POST /api/processes`；服务端枚举子树，脚本不再上报 children；自动读 capability 以通过只读档，fail-open） |
| `internal/api/preempt_test.go`、`internal/preempt/preempt_test.go` | T21 端到端与状态机回归（让路/P-1/签到/preempted 恢复/超时转人工/冷却防循环） |
| `internal/api/forcekill_test.go`、`internal/preempt/process_test.go` | **T22** 端到端与纯函数回归（服务端枚举/伪造 children 无效/root 时间窗/归属校验/PID 复用/保护名单/部分失败/CAS superseded/幂等/恢复排队）；**T22 加固** reportToken/holderPid/开关+密码/capability/P-1 防自助/重复失败语义 |
