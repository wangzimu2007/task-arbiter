# CPU 拓扑、用户预留核与 SMT 感知放置建议（T46）

> 状态：2026-12-02 落地（分支 `overnight/cpu-topology`）。本功能**只增加事实与建议**，
> 不改变任何业务准入规则：`resources.cpu` 槽位语义、CPU 利用率门限（默认 95%）保持原样。
>
> 代码入口：
> - 纯函数（拓扑模型/预留核/放置建议）：`internal/cpuplace/`
> - Windows 探测与亲和性设置：`internal/adapters/topology_windows.go`、`cpu_util_window_windows.go`
> - API 组装/自动绑定闸门：`internal/apibase/cpu.go`、`internal/api/cpu.go`
> - 测试：`internal/cpuplace/*_test.go`、`internal/adapters/topology_windows_test.go`、
>   `internal/api/cpu_test.go`

## 1. 拓扑模型

一次探测得到 `Topology`（`/api/state.cpuTopology` 的骨架）：

| 字段 | 含义 |
|---|---|
| `logicalCores` | 逻辑核总数（= `cores` 长度） |
| `physicalCores` | 物理核数（按 `physId` 去重） |
| `cores[]` | 每个逻辑核：`index / group / physId / coreId / class / siblings[] / usable / reserved / excludedReason / utilPctAvg30s` |
| `groups[]` | 处理器组：`index / logicalCores / usableCores` |
| `groupCount` | 处理器组数（>64 逻辑核的机器才会 >1） |
| `hasSmt` | 是否存在「一个物理核多个逻辑线程」 |
| `hasEfficiencyClasses` | 是否探测到 P/E 差异（true 时 `class` 才有 `P`/`E`，否则全是 `unknown`） |
| `allowedMask` | 当前进程可用逻辑核位掩码（`"0x..."`，按 `index` 置位） |
| `detectedBy` | 探测方式说明（排障用） |
| `strategy` | 生效的放置策略 |
| `reservedCores` | 展开后的用户预留核（逻辑核编号） |
| `reservedThreads` | 预留语义（true=只留单线程） |
| `affinityAuto` | 自动绑定开关（默认 false） |
| `utilSource` | 每核占用数据来源：`avg30s`（30s 滚动平均）/ `instant`（单次采样）/ `none` |
| `placement` | 当前策略对「后台任务、1 个 cpu 槽位、30 分钟」的示例建议 |

### 1.1 逻辑核序号约定

`index` = 处理器组号 × 64 + 组内位序。它与以下三者**指向同一个核**：

- Windows 的处理器编号；
- `NtQuerySystemInformation(SystemProcessorPerformanceInformation)` 的每核采样下标；
- `SetProcessAffinityMask` 的掩码位。

> 已知限制：>64 逻辑核时，`NtQuerySystemInformation` 的每核采样在部分 Windows 版本上
> 只覆盖当前处理器组；拓扑与建议仍然全量（`groups` 会如实给出所有组），只是
> 非当前组的 `utilPctAvg30s` 可能缺失（`utilSource` 会说明）。

### 1.2 SMT 兄弟

同一 `physId` 的多个逻辑核互为 SMT 兄弟。`siblings` 是**不含自身**的其它逻辑核序号，
无 SMT 时是空数组（`[]`，不是 null）。兄弟关系双向对称（测试里会钉住）。

### 1.3 处理器组与进程亲和性

- 组数用 `GetActiveProcessorGroupCount`；
- 每个物理核的逻辑线程从 `GetLogicalProcessorInformationEx(RelationProcessorCore)`
  的 `GroupMask[]` 得到（跨组时也能正确归属）；
- 当前进程的可用核用 `GetProcessAffinityMask`；多组机器上再配合
  `GetProcessGroupAffinity` 取主组（进程级掩码只对主组生效）。
- 不在进程亲和性内的核：`usable=false`、`excludedReason="affinity"`，
  永不出现在放置建议里。

### 1.4 探测失败/非 Windows 的回退

非 Windows、`GetLogicalProcessorInformationEx` 失败、或探针不实现拓扑能力时，
退化为 `cpuplace.Homogeneous(runtime.NumCPU())`：

- 每个逻辑核视为一个物理核；
- 无 SMT 兄弟、无 P/E 标签（`class="unknown"`）；
- 全部可用；
- `detectedBy` 以 `runtime-fallback` 开头并带上失败原因（排障可见）。

回退**只影响建议与展示**，不影响准入，也不会让服务启动失败。

## 2. 用户预留核

设置字段（`POST /api/settings`）：

```json
{
  "cpuReservedCores": [0, 8],
  "cpuReservedThreads": false
}
```

### 2.1 语义

- `cpuReservedCores` 是**逻辑核编号**（与 `cores[].index` 一致），保存时去重升序；
- 默认**按物理核预留**：勾选逻辑核 N，则 N 所在物理核的全部 SMT 兄弟一起预留。
  这是用户真正想表达的意思：「这个物理核别给我用」；
- `cpuReservedThreads=true` 是高级配置：只预留勾选的那一个逻辑线程
  （例如 8 核 16 线程机器上只留 0 号线程，让 1 号线程仍可调度）；
- 预留核**永不**出现在放置建议里；自动绑定也**永不**包含预留核（两道复核）；
- 在 `/api/state` 里展开后体现在 `cpuTopology.reservedCores`，单核上体现为
  `reserved=true`、`excludedReason="reserved"`。

### 2.2 校验（`POST /api/settings`，400 invalid_param）

1. 编号必须存在：`0..逻辑核数-1`，不存在的编号会逐个列出；
2. **不允许预留全部可用核**：按当前语义展开后，必须至少剩 1 个
   「可用且未预留」的逻辑核给调度（预留亲和性之外的核不消耗可用余量）；
3. 校验失败不落库，原设置保持不变；
4. 改完立即生效（acquire / 建议每次现读设置），`restartRequired=false`。

## 3. 槽位 → 核映射规则

需求 n 个 `cpu` 槽位（`resources.cpu`；缺失按 1 处理）：

1. **优先 n 个空闲物理核，每物理核先取 1 个线程**（多线程吞吐最好）；
2. **n > 物理核数时溢出使用 SMT 兄弟线程**（不禁用超线程）；
3. 溢出时同一物理核的两个线程**成对分给同一个任务**（缓存友好），
   不会把一对兄弟拆给两个任务；
4. 排除：用户预留核、进程亲和性之外的核、近 30s 平均占用 ≥80% 的核
   （阈值见 `cpuplace.DefaultBusyThresholdPct`；数据缺失时按 0% 保守处理）；
5. 尽量避开当前租约已建议/占用的核（见第 4 节），空闲核不足时才共享；
6. 建议里给不满时如实返回「需求 n / 实际 m」并降低置信度，不虚构核。

## 4. 放置建议器（纯函数、可解释）

纯函数入口：`cpuplace.Suggest(topo, input, request)`；输入=拓扑 + 每核 30s 平均 +
预留核 + 租约已占核 + 任务分类；输出：

```json
{
  "strategy": "balanced-stagger",
  "suggestedCores": [2, 3],
  "mask": "0xc",
  "reasons": ["策略=balanced-stagger（默认）：…", "任务=重后台（cpu 2 槽位 / durationMin=30）→ 优先P核",
              "核12 近30s 平均84%（避开）", "核2 近30s 平均0% 且独占物理核 2", "…"],
  "confidence": 1
}
```

### 4.1 任务分类（所有策略共用）

| 分类 | 判定 | P/E 偏好 |
|---|---|---|
| 前台/低延迟 | `resources.foreground > 0` | 优先 P 核 |
| 重后台 | `cpu 槽位 ≥ 2` 或 `durationMin ≥ 30` 或 `kind ∈ {video, game}` | 优先空闲 P 核 |
| 轻后台 | `cpu 槽位 = 1` 且 `durationMin < 30` | 优先 E 核 |

「空闲度优先于 P/E 偏好」：先排除高占用核，再在剩余候选里按策略排序；
E 核全忙时轻后台任务会退到空闲 P 核（理由里会说明）。

### 4.2 策略枚举（`Settings.cpuPlacementStrategy`，空 = 默认）

| 策略 | 行为 |
|---|---|
| `balanced-stagger`（默认） | 空闲度优先 → 每物理核 1 线程错开 → P/E 只作同档次级偏好 |
| `prefer-p` | 所有任务优先 P 核（前台优先的显式选择）；无 P/E 时退化同上 |
| `background-aware` | 按任务分类**强偏好** P/E（同为空闲档先按 P/E），仍不用高占用核换 P/E |
| `off` | 只给拓扑事实，不给建议；自动绑定随之停用 |

### 4.3 理由与置信度

- `reasons` 永远非空，且**具体到核号与数字**，例如：
  - `核12 近30s 平均88%（避开）`
  - `用户预留核 0/2（永不参与放置）`
  - `亲和性不可用核 0/1（进程 mask 之外，排除）`
  - `核4/5 是同一物理核 0 的 SMT 兄弟，成对分给本任务（缓存友好）`
  - `任务=轻后台（cpu 1 槽位且 durationMin<30）→ 优先E核`
  - `未检测到P/E差异（AMD/同质核）→ 只按空闲度与物理核错开`
  - `可用核不足：需求 40 个线程，实际给出 32 个…`
- `confidence`：1.0 全空闲且偏好满足；0.9 缺 30s 采样（按 0% 保守）；
  0.8 需与在跑任务共享核；0.6 被迫使用高占用核；0.35 给不满。

### 4.4 30s 每核平均从哪来

`internal/adapters/cpu_util_window_windows.go`：探针里维护 30s 滚动窗口。

- 后台采样协程每 5s 用 `NtQuerySystemInformation` 采一次每核计数，与上次求 delta，
  放进窗口（最多 12 个样本）；启动时由 `cmd/arbiter`、`cmd/desktop` 拉起；
- `Snapshot` 的每核瞬时值也会按 5s 去重入窗（采样器没起时的兜底）；
- 窗口内同长度样本求平均 → `ProbeResult.CPUPerCoreAvg30s`；
- 数据不足时退化为单次采样值，API 的 `utilSource` 会如实标注 `avg30s`/`instant`/`none`。

## 5. 自动绑定（默认关）

设置字段：`Settings.cpuAffinityAuto`（bool，默认 **false**；`omitempty`，未开启时
API/落库字节与加字段前一致）。

### 5.1 生效条件（全部满足才调用 `SetProcessAffinityMask`）

1. `cpuAffinityAuto=true`，且放置策略不是 `off`，能给出非空建议核；
2. 只对 **arbiter 管理任务** 生效：有租约且 `lease.holderPid > 0`
   （v1 契约：`POST /api/acquire` 可带 `pid`，服务端写进 `holderPid`；
   本项目同时补上了 v2 之前漏掉的这个字段）；
3. 只在**任务启动时（acquire 成功后）设置一次**，续租/释放不再重设；
4. 安全闸门，任一命中即跳过（只记日志）：
   - 前台任务（`resources.foreground > 0`）——交互任务不限制 CPU；
   - 命中保护名单（按任务标题/名称做不区分大小写匹配，远控/隧道等绝不动）；
   - `holderPID` 是系统关键进程（≤4）或 arbiter 自身；
   - 多处理器组机器（`groupCount>1`，进程级掩码语义不同）；
   - 建议核里有不可用核或用户预留核（放置器已排除，这里再复核一层）；
   - 未注入 `AffinitySetter`（测试/非 Windows 环境）；
5. `SetProcessAffinityMask` 失败（权限/进程已退出等）：**只记日志，不阻断任务**。

### 5.2 成功后的副作用

- `lease.suggestedCores` 记录实际绑定的核组（只增字段，`omitempty`）；
  后续放置建议会避开这些核；
- acquire 响应追加只增字段 `cpuAffinity`：
  `{"applied":true,"cores":[...],"mask":"0x…","strategy":"…"}`；
- 写审计事件 `cpu_affinity_applied`，detail 只含
  `taskId / pid / cores / mask / strategy / taskClass`（无敏感信息）：

```json
{"taskId":"task-abc","pid":1234,"cores":[4],"mask":"0x10",
 "strategy":"balanced-stagger","taskClass":"light-background"}
```

### 5.3 已知限制

- Windows 的 `SetProcessAffinityMask` 只作用于进程主处理器组：>64 逻辑核机器
  自动跳过（拓扑/建议不受影响）；
- Windows 的 `PROCESSOR_RELATIONSHIP` 不提供系统原始 CoreID，
  `cores[].coreId` 当前与 `physId` 同源（保留字段给将来平台扩展）；
- 自动绑定只影响**新启动**的任务；已经在跑的任务不会被改。

## 6. API 字段

### 6.1 `GET /api/state`

新增顶层 `cpuTopology`（结构见第 1 节）。既有字段语义完全不变；
`settings` 里新增：

- `cpuReservedCores`（[]int，省略 = 空）
- `cpuReservedThreads`（bool）
- `cpuAffinityAuto`（bool，默认关，省略）
- `cpuPlacementStrategy`（string，省略 = 默认）

### 6.2 `GET /api/cpu/placement`

只读端点，两种用法（二选一）：

```
GET /api/cpu/placement?taskId=task-abc
GET /api/cpu/placement?slots=2&kind=video&durationMin=60&foreground=1&manual=1
```

- `taskId`：按任务事实算（槽位=resources.cpu、kind、durationMin、是否占前台）；
- 手工参数：`slots` 1..256（默认 1）、`durationMin` 0..1440（默认 30）、
  `kind`、`foreground`/`manual`（1/0/true/false/yes/no/on/off）；
- 响应：`ok / strategy / suggestedCores / mask / reasons / confidence /
  taskClass / slots / reservedCores / utilSource`（有 taskId 时回显 `taskId`）；
- 错误：`400 invalid_param`（参数非法）、`404 task_not_found`、`405 method_not_allowed`。

### 6.3 其他只增字段

- `POST /api/acquire`：请求可带 `pid`（v1 契约恢复）；成功且自动绑定生效时响应带
  `cpuAffinity`；
- `GET /api/state.leases[].suggestedCores`：自动绑定实际生效的核组（仅开启时出现）；
- 审计：`cpu_affinity_applied`（成功时一条）。

## 7. 测试

```powershell
go test -count=1 ./internal/cpuplace/        # 纯函数：拓扑/预留核/放置建议
go test -count=1 ./internal/adapters/        # WinAPI 关系表解析 + 真机探测 smoke
go test -count=1 ./internal/api/             # state 字段 / settings 校验 / placement / 自动绑定
```

覆盖点：

- 纯函数假数据：Intel 8P+8E+超线程（24 逻辑核）、AMD 16 核无 SMT、AMD 16 核 32 线程、
  >64 逻辑核双处理器组、EfficiencyClass 全相同（不标 P/E）；
- 预留核：按物理核连带兄弟、`cpuReservedThreads=true` 单线程、非法编号、
  全预留被拒绝、亲和性之外的核不消耗可用余量；
- 槽位映射：1/2/超过物理核数/溢出 SMT 兄弟/成对分配/给不满；
- P/E 偏好：重后台 vs 轻后台、空闲度优先于 P/E、AMD 回退无 P/E；
- 建议可解释：`reasons` 非空且含具体核号与占用数字；
- API：`/api/state.cpuTopology` 字段、settings 预留核校验、placement 参数错误、
  自动绑定开关默认关（注入 setter 断言没被调用）、开启后 mask 正确 + 审计 +
  租约 `suggestedCores`、失败不阻断任务、前台/无 PID/保护名单/off 跳过；
- 真机（本机 Intel Core Ultra 9 290HX Plus，24 逻辑核 = 24 物理核、8P+16E、无 SMT）：
  `state` 输出 24/24、P=8/E=16、单组、`allowedMask=0xffffff`；
  预留 2 个核后 placement 不再出现；`cpuAffinityAuto=false` 时 acquire 不设置亲和性。

## 8. 桌面端 UI（T47，2026-12-02）

UI 只消费 `/api/state.cpuTopology` 与 `/api/settings`，**不新增后端字段、不改 Go**。
操作说明与卡片结构见 `docs/DESKTOP.md` §17；这里只列字段 ↔ UI 映射（排查「界面为什么这样显示」用）。

| 字段 | UI 位置 | 说明 |
|---|---|---|
| `cores[].index` | `.cpu-core[data-cpu-index]` / 建议核 chip | 逻辑核编号（预留核设置用的就是它） |
| `cores[].physId` | `.cpu-phys[data-phys]` 分组 | 同一物理核的 SMT 兄弟渲染在同一组 |
| `cores[].siblings` | 组内成对显示 + 「同物理核」标注 | 点一个核默认连带兄弟一起预留 |
| `cores[].class` + `hasEfficiencyClasses` | P/E 标签 | `hasEfficiencyClasses=false` 时不显示 P/E（AMD/同质） |
| `cores[].usable` + `excludedReason="affinity"` | 灰化 + `disabled` + tooltip | 进程亲和性之外，永不可分配 |
| `cores[].reserved` / `reservedCores` | 斜纹 + 红框 + tooltip | 用户预留核；默认按物理核展开 |
| `cores[].utilPctAvg30s` | 占用百分比 + 热力（低/中/高） | 缺失（null）显示「—」，不伪造 0% |
| `excludedReason="busy"` | 暖色边框 + tooltip「建议避开」 | 只是建议避开，仍是可用核 |
| `reservedThreads` / `settings.cpuReservedThreads` | 「只预留单逻辑线程」勾选 | 勾选后切换预留语义（单线程） |
| `strategy` / `settings.cpuPlacementStrategy` | 策略下拉当前值 | 4 种枚举；空 = balanced-stagger |
| `affinityAuto` / `settings.cpuAffinityAuto` | 自动绑定开关 + 警告 | 默认关 |
| `utilSource` | 概览「占用来源」 | avg30s / instant / none |
| `detectedBy` | 概览「探测：…」 | 排障用；`runtime-fallback` 表示回退 |
| `placement` | 建议核组 chip / 理由 / 置信度 | 示例建议：后台任务、1 槽位、30 分钟 |

交互写入：点核 → `POST /api/settings {cpuReservedCores, cpuReservedThreads}`；
高级选项 / 策略 / 自动绑定各自 partial update。失败（400）→ 中文 toast（服务端 detail 原样透传）
+ 回滚本次点击。「重新计算建议」重拉 `App.GetState`（桌面壳没有 `/api/cpu/placement` 绑定；
state 里的 `placement` 与 `GET /api/cpu/placement?slots=1&durationMin=30` 的计算口径一致）。

## 9. 排障

| 现象 | 先看 |
|---|---|
| `detectedBy` 是 `runtime-fallback` | 探测失败原因就写在括号里；非 Windows 属预期回退 |
| `hasSmt=false` 但硬件有超线程 | 看 `cores[].siblings` 是否为空；可能是 BIOS 关了 SMT / 虚拟机拓扑 |
| `hasEfficiencyClasses=false` | 机型没有大小核差异，或驱动/固件未上报 EfficiencyClass（AMD 属预期） |
| `utilSource=none/instant` | 后台采样器没起或样本不足；服务模式下由 `cmd/arbiter` 启动，桌面本地库由 `cmd/desktop` 启动 |
| 建议里全是 E 核 | 重后台任务应优先 P；若 P 核近 30s 高占用会被避开（理由里有具体核号与百分比） |
| 预留了核但建议里还有 | 确认 `cpuReservedCores` 的编号是 `cores[].index`；看 `state.cpuTopology.reservedCores` 是否展开到兄弟 |
| 自动绑定没生效 | 依次查：设置开关、`lease.holderPid`（acquire 是否带 pid）、是否前台/保护名单、是否多处理器组、审计/日志里的跳过原因 |
| acquire 返回 400 pid | `pid` 必须是非负整数 |
| 保存设置返回 400 预留核 | 错误详情会列出非法编号，或说明「不能预留全部可用核」 |

日志关键词：启动时 `CPU 拓扑：…`；绑定成功 `自动绑定成功：task=… pid=… cores=… mask=…`；
跳过/失败统一 `自动绑定跳过：…` / `自动绑定失败（不阻断任务）：…`。
