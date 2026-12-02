# GPU-CARDS · 多 GPU 按卡分配与核显兼容（T49）

> 状态：**已实现**。资源键 / 默认卡 / 核显共享预算 / 按卡准入 / 租约与 state 字段 /
> 兼容与 A/B 归一化以本文为准。
> 代码：`internal/gpucards/`（纯函数卡模型）、`internal/api/tasks/mutate.go`（acquire 接线）、
> `internal/api/server.go`（state 输出）、`internal/apibase/gpucards.go`（服务端助手）、
> `internal/apibase/ledger.go`（`ledger.vramCards`）。
> 设备事实来自 T48（`internal/devices`，见 `docs/DEVICES.md`）。

---

## 1. 目标与边界

调度器之前只有**一个聚合 `gpu` 槽**：显存/算力看 nvidia-smi 的 GPU 0（整机聚合），
一台机器只能同时跑一个 GPU 任务；只有核显的机器因为「GPU 探针不可用」被一刀切拒绝。

T49 做三件事：

1. **每张卡一个资源键**（capacity = 1/卡），任务可以指定「跑哪张卡」，不同卡上的任务可并行；
2. **按所选卡准入**：显存、利用率、借出未还都按这张卡算，而不是整机聚合值；
3. **核显不再一刀切**：核显按共享显存预算 + 小任务上限判定，小任务可以跑；
   超预算时拒绝并明确说明「核显共享预算」。

**不做**：不改变 CPU / 内存 / 前台 / 网络的语义与阈值；不新增第三方依赖；
不改旧响应字段含义（只加字段）。

---

## 2. 资源键约定

| 键 | 含义 | 出现在哪些机器 |
|---|---|---|
| `gpu` | **默认卡**：有独显时 = 第一块可用独显；没有独显时 = 核显 | 所有机器 |
| `gpu:1`、`gpu:2` … | 第二块、第三块…独显（按 DXGI 枚举顺序） | 多卡机器 |
| `igpu` | 核显（独立成键） | 有多张卡且其中有核显 |

规则：

- **单卡机器保持旧语义**：整机只有一块卡（不管独显还是核显）时，只保留 `gpu` 一个键，
  不新增 `gpu:1` / `igpu`（避免无意义改动；旧客户端/旧任务完全不受影响）。
- **多卡机器**：`gpu` 是默认卡（第一块独显），其它独显依次 `gpu:1`、`gpu:2`…，
  核显是 `igpu`。
- 只有核显的机器：`gpu` 就是核显（旧客户端写 `gpu` 即可），只有一个键。
- 一个任务**只能指定一张卡**：`resources` 里同时出现两个卡键 → 400
  （`一次只能指定一张 GPU 卡（收到 …）`）。任务模型里没有「占两张卡」的语义。

`resources` 里每张卡的 `capacity` 恒为 1（`gpu` 在旧库里可能是别的值；按卡模式下读路径
统一归一为 1，见 §6）。

---

## 3. 卡识别：去重与数据来源

`internal/gpucards.Build` 从 `devices.Snapshot.GPUs` 建模型：

1. 跳过软件适配器（`software=true` **或** `kind=software`；实测 Windows 的
   Microsoft Basic Render Driver 只有后一种）；
2. 跳过 `duplicate=true`，并按 **LUID 去重**（Hyper-V / WSL / 显示复用会重复枚举同一张卡）；
3. 按 DXGI `index` 稳定排序；独显在前、核显在后；
4. 每张卡的显存/利用率：
   - 独显优先用 nvidia-smi 的**该卡**数据（`nvidia.memoryTotalMB / memoryUsedMB / utilPct`）；
   - 缺少 nvidia 数据时用 DXGI `dedicatedVramGB` 作为总量，已用显存视为「未知」；
   - 核显没有独立显存：可用上限 = 共享预算（见 §5），已用/利用率未知（state 里输出 `null`）。

`gpuCards[].id` 优先用 LUID（同一张卡跨重启稳定），没有 LUID 时退化为资源键。

---

## 4. 选卡（`gpu` 未指定到具体卡时）

任务 `resources` 只写 `gpu`（含全部旧客户端）时，`internal/gpucards.Resolve` 按下面顺序
逐个试，选第一张「槽位空闲 + 按卡显存/算力达标」的卡：

1. 默认独显（`gpu`，即第一块独显）；
2. 其它独显（`gpu:1`、`gpu:2` …，按 DXGI 顺序）；
3. 核显（`igpu`，或只有核显机器的 `gpu`）。

显式写 `gpu:1` / `igpu` 时**钉住这张卡**，不会自动改派到别的卡；这张卡现在放不下就按
「槽位不足 / 显存不足 / 算力已占」拒绝。

> 语义说明：`gpu` = 「任意独显，优先默认卡」，不是「钉死默认卡」。这样旧任务在默认卡被
> 占用/显存不够时能自动落到第二块独显，而不是直接失败。需要钉住具体卡时用 `gpu:N` / `igpu`。
> 所有卡都不可用时，拒绝原因指向「最该解释」的那张卡（槽位被占的优先），调用方可以继续
> 走既有的让路（preempt）流程。

---

## 5. 按卡准入

准入分两步（`acquire`）：**槽位 → 按卡 GPU 判定 → Admit（内存/CPU/前台/其它资源）**。

### 5.1 槽位

每张卡 capacity = 1：同一张卡上的第二个任务被拒。

旧路径的让路/抢占仍然生效：槽位不足时按 `Allocate` + `Blockers` 找持有者，
可让路的照旧发让路请求（`yield_requested`），不可让路的返回 `blocked_by_non_yieldable`。
卡模式下槽位不足文案**带卡键与卡名**，例如：

```
gpu:1（NVIDIA GeForce RTX 4090）槽位不足：可用 0/1
```

### 5.2 独显（按卡）

沿用 `AdmitConfig` 的阈值（**默认值不变**）：

- 真可用 = 该卡总显存 − 该卡已用显存 − 借出未还（`debts` 里 vram 令牌）；
- `need.VramGB > 0` 且 `真可用 < need.VramGB + VramHeadroomGB` → 拒绝「显存不足」；
- 该卡利用率 `≥ GPUShareCeilingPct`（85）→ 拒绝「算力已占」；
- 该卡利用率 `> GPUExclusiveLinePct`（60）且需求 `> SmallTaskMaxVramGB`（6）→
  拒绝「只放小任务」；
- 数据缺失的兜底：只有「整机唯一独显」允许用聚合探针（nvidia-smi GPU 0 就是它）兜底；
  多卡机器上某块卡没有 nvidia 已用数据、又没有唯一独显兜底时**拒绝**而不是把「查不到」
  当成「空闲」（fail-closed）。

文案带卡键与卡名，例如：

```
gpu（NVIDIA GeForce RTX 5090）显存不足：真可用 1.0GB < 需 20.0+2.0GB
gpu（NVIDIA GeForce RTX 5090）算力已占 90% ≥ 85%
```

### 5.3 核显（共享预算）

核显没有独立显存，按共享显存预算判定：

```
可用预算 = min(igpuSharedBudgetGB（默认 8）, RAM 总量 / 4)
```

（`RAM` 取当前探针的 `ramTotalGB`；预算可在 `AdmitConfig.IGPUSharedBudgetGB` 调，
`/api/state.policy.igpuSharedBudgetGB` 会回显。）

- `need.VramGB > 预算` → 拒绝：`… 核显共享预算不足：需 10.0GB > 预算 8.0GB（min(igpuSharedBudgetGB, RAM/4)）`
- 预算内但 `need.VramGB > SmallTaskMaxVramGB`（6）→ 拒绝：`… 核显只放小任务：需 7.0GB > 6GB`
- `need.VramGB == 0`（file/verify 这类不声明显存的 kind）→ 直接放行（占位/前台类小活）。
- 核显的「已用显存」不可测：`gpuCards[].vramUsedGB = null`，`vramFreeGB` 即预算；
  同时只有一个任务能占核显（槽位 capacity=1）。

---

## 6. 租约、任务与 state 字段

### 6.1 租约（`lease`）

| 字段 | 说明 |
|---|---|
| `resources` | 多卡机器上带**实际落到的卡键**（`gpu` / `gpu:1` / `igpu`）数量 1；单卡机器仍是 `gpu`（与旧版一致） |
| `gpuCard` | 实际卡的资源键（T49 新增，`omitempty`；无设备事实时为空） |
| `gpuCardName` | 同一张卡的人话名称（如 `NVIDIA GeForce RTX 5090`） |

任务上也记录最近一次运行用的卡（`task.gpuCard` / `task.gpuCardName`，`omitempty`）；
权威占用以租约为准（任务重试可能换卡）。

### 6.2 `/api/state`

- `resources`：存储里的资源表 + 卡键（每卡 `capacity=1`）。**不落库**，按当前硬件实时合并；
  热插拔后库里残留的旧卡键（如 `gpu:9`）不会再出现。
- `usage`：租约占用的资源；多卡机器上会出现 `gpu` / `gpu:1` / `igpu` 各自的占用数。
- `gpuCards[]`（新增）：

  | 字段 | 说明 |
  |---|---|
  | `id` | 稳定标识（LUID 优先，否则资源键） |
  | `key` | 资源键（`gpu` / `gpu:1` / `igpu`） |
  | `name` | 适配器名 |
  | `kind` | `discrete` / `integrated` |
  | `index` | DXGI 枚举序号 |
  | `vramTotalGB` | 该卡「可用显存」：独显=总显存；核显=共享预算 |
  | `vramUsedGB` | 已用显存；核显/数据缺失时 `null` |
  | `vramFreeGB` | 总−已用（核显=预算）；未知时 `null` |
  | `utilPct` | 当前利用率；未知时 `null` |
  | `capacity` | 槽位容量（恒 1） |
  | `used` | 当前租约数 |
  | `leases` | 占用这张卡的任务 id 数组 |
  | `source` | `nvidia-smi` / `dxgi` / `shared-budget` |

- `ledger.vramCards`（新增）：与 `gpuCards` 同源的每卡账本；`ledger.vram` 的聚合字段
  （`totalGB` / `usedGB` / `freeRealGB` / `utilPct` …）**保持原语义**，旧客户端不用改。
- `policy.igpuSharedBudgetGB`（新增）：核显共享预算上限。
- `GET /api/free-slots` 的 `slots` 也会带上卡键（多卡机器）。

---

## 7. API 行为

- `POST /api/tasks` 的 `resources` 接受 `foreground` / `cpu` / `network` / `gpu` /
  `gpu:1` / `gpu:2` … / `igpu`：
  - 卡不存在或编号越界 → **400** `invalid_param`，
    原因形如 `GPU 卡不存在：gpu:2（本机可用：gpu、gpu:1、igpu）`；
  - 一个任务写多个卡键 → 400 `一次只能指定一张 GPU 卡（收到 …）`；
  - 未检测到多卡设备事实时只接受 `gpu`（其它卡键 400 并说明）。
- `POST /api/acquire`：按 §4 选卡、按 §5 判定；成功时响应里的 `lease.gpuCard` /
  `lease.gpuCardName` 是实际卡。失败时错误码沿用既有语义：
  - `resource_busy`：按卡显存/算力不达标（detail 是中文原因）；
  - `yield_requested` / `blocked_by_non_yieldable` / `resource_busy`：槽位冲突，走既有让路流程；
  - `resource_busy`：声明的卡不存在（规则/旧库残留的卡键）。
- `POST /api/rules` 的动作 `resources` 接受卡键语法（`gpu:1` / `igpu`），
  但规则引擎不知道具体机器有几张卡：**存在性由 acquire 按卡模型判定**（卡不存在 → 409 中文原因）。
- `POST /api/registry`（登记表）资源名按 `state.resources` 视图校验，多卡机器可直接登记到某张卡。

---

## 8. 兼容与 A/B 归一化

### 8.1 兼容

- 旧响应字段**不删不改语义**：`resources.gpu`、`usage.gpu`、`ledger.vram.*`、
  `lease.resources`；单卡机器（含探针/设备层不可用时）行为与加卡模型之前一致。
- 单卡机器不新增卡键，旧客户端/脚本完全无感；多卡机器上旧客户端只写 `gpu` 也照常工作
  （自动选空闲独显 → 其次核显）。
- 设备层不可用（`-probe fake`、非 Windows、探针未注入）→ `ModeLegacy`：
  资源键、聚合探针、`Admit` 阈值全部走旧路径。

### 8.2 A/B 对拍（`scripts/ab_compare.py`）

A/B 的 v2 用 `-probe fake` 启动，设备层被禁用 → 永远走 `ModeLegacy`，
**不会新增任何卡键**，所以 46 步对拍结果与 T49 之前一致。

即便如此，脚本里仍显式声明了归一化范围（未来 A/B 若在真机设备层上跑也不会误报）：

- `GPU_CARD_KEY_RE = ^(gpu:\d+|igpu(:\d+)?)$`：`resources` / `usage` 里只忽略这些卡键；
- `GPU_CARD_EXTRA_STATE_KEYS = ("gpuCards",)`：只忽略这些新增字段；
- 其它资源键、其它契约字段**逐项比较，不得借机放宽**。

理由：v1 没有多卡资源模型，`gpu:N` / `igpu` / `gpuCards` 是 v2 的**有意扩展**，
不是行为差异；聚合 `gpu` 与 `ledger.vram` 仍然保留并被比较。

---

## 9. 实现位置

| 文件 | 职责 |
|---|---|
| `internal/gpucards/cards.go` | 卡模型（Build）、资源键、`Resolve` 选卡/按卡判定、`CardsState` 视图 |
| `internal/gpucards/cards_test.go` | 纯函数单测（多卡/核显/去重/选卡/文案） |
| `internal/apibase/gpucards.go` | 服务端助手：`GPUCardModel*` / `StateResourceView` / `GPUCardsView` |
| `internal/api/tasks/mutate.go` | 建任务卡键校验、acquire 选卡/按卡准入/租约字段 |
| `internal/api/server.go` | `/api/state` 的 `resources` 合并、`gpuCards`、`policy.igpuSharedBudgetGB` |
| `internal/apibase/ledger.go` | `ledger.vramCards` |
| `internal/api/debts/freeslots.go` | `/api/free-slots` 卡键 |
| `internal/api/admin/registry.go` | 登记表资源名按视图校验 |
| `internal/ruleengine/validate.go` | 规则动作接受卡键语法 |
| `internal/core/types.go` | `Lease.gpuCard/gpuCardName`、`Task.gpuCard/gpuCardName` |
| `internal/core/policy.go` | `AdmitConfig.IGPUSharedBudgetGB`、`NeedFor`、`ReservedAmount` |
| `internal/api/gpucards_test.go` | API 集成测试（多卡并行/自动选卡/同卡拒绝/核显/旧租约/单卡） |

---

## 10. 排障

| 现象 | 可能原因 / 处理 |
|---|---|
| `resources` 里没有 `gpu:1` / `igpu` | 设备层未启用（`-probe fake` / 非 Windows / 探针未注入），或整机只有一张卡（单卡机器按设计不新增键） |
| 建任务报 `GPU 卡不存在：gpu:2（本机可用：…）` | 编号越界；按报错里列出的可用卡键改，或先把设备层打开 |
| 多卡机器里某个 GPU 任务被拒「显存占用数据不可用」 | 该卡没有 nvidia-smi 已用数据且不是整机唯一独显（多卡 fail-closed，见 §5.2）；用 NVIDIA 卡或只保留一张可观测独显 |
| 核显任务被拒「核显共享预算不足」 | 需求显存超过 `min(igpuSharedBudgetGB, RAM/4)`；降低需求 / 抬预算 / 换独显 |
| 核显任务被拒「只放小任务」 | 需求显存超过 `SmallTaskMaxVramGB`（6GB）；核显只接小任务 |
| 两台任务想跑同一张卡 | 同卡 capacity=1，第二个会被拒（或触发让路流程）；显式指定别的卡键，或只写 `gpu` 让它自动选空卡 |
| `gpuCards[].vramUsedGB = null` | 核显（共享显存不可测）或该卡 nvidia-smi 数据缺失；不是 bug |

---

## 11. 已知边界

- 多块核显的机器：第一块映射 `gpu`，第二块起用 `igpu` / `igpu:1`（常见机器只有一块核显）。
- 非 NVIDIA 多卡：DXGI 能给出总显存，但拿不到「已用显存」；多卡时按 fail-closed 拒绝
  （见 §5.2），单卡时可用聚合探针兜底。
- 动态插拔 eGPU：模型每次请求按当前设备快照重建，卡键会随之变化；库里残留的旧卡键在
  `resources` 视图里会被清掉，历史租约若指向已消失的卡仍按原键计数（不会被静默改写）。
- 前端暂未新增「GPU 卡」面板；卡信息通过 `/api/state.gpuCards`、`/api/free-slots`、
  `ledger.vramCards` 暴露，桌面端旧界面不受影响（资源列显示原始键名 `gpu:1` / `igpu`）。

---

## 12. 真机实测（本机 RTX 5090 Laptop + Intel 核显，临时实例）

启动方式：`arbiter.exe serve -addr 127.0.0.1:<临时端口> -db <临时库> -import <临时 state>`，
`PROGRAMDATA` / `LOCALAPPDATA` 指向临时目录，不走 `-probe fake`（真实设备层 + 真实探针）。
**未触碰生产 8787 / bin / data**，测完进程与临时目录均已清理。

```
gpuCards:
  id=0x...5108 key=gpu  kind=discrete   name=NVIDIA GeForce RTX 5090 Laptop GPU
      total=23.9 used=2.1 free=21.8 util=0  cap=1 slotsUsed=0 source=nvidia-smi
  id=0x...8715 key=igpu kind=integrated name=Intel(R) Graphics
      total=8    used=null free=8  util=null cap=1 slotsUsed=0 source=shared-budget
resources: cpu=2, foreground=1, gpu=1, igpu=1, network=1
ledger.vramCards: 2
```

- `resources={"gpu":1}` → acquire 200，`lease.gpuCard=gpu`、`gpuCardName=NVIDIA GeForce RTX 5090 Laptop GPU`；
- `resources={"igpu":1}` → acquire 200，`lease.gpuCard=igpu`；两条租约并行，`usage={"gpu":1,"igpu":1}`；
- 同一张核显再申请 → **409** `blocked_by_non_yieldable`，
  detail=`igpu（Intel(R) Graphics）槽位不足：可用 0/1`；
- `resources={"gpu:9":1}` → **400** `invalid_param`，
  detail=`GPU 卡不存在：gpu:9（本机可用：gpu、igpu）`；
- 释放核显后，`kind=image`（需 20GB）申请核显 → **409** `resource_busy`，
  detail=`igpu（Intel(R) Graphics）核显共享预算不足：需 20.0GB > 预算 8.0GB（min(igpuSharedBudgetGB, RAM/4)）`。

这次真机跑还抓到一个只在真机上暴露的 bug：`Microsoft Basic Render Driver` 在设备层
`kind=software` 但 `software` 布尔没置位，曾被误当成第二块可调度独显（出现假的 `gpu:1`）。
已在 `gpucards.physicalCards` 同时按 `Kind` 与 `Software` 过滤，并补了单测。

