# 时间段语义三层化 + 后台轻任务标准（评审稿）

> 来源：`20261204-104000-approval-rule-consistency.md` 的用户提问
> 状态：设计评审，不改代码；需要用户拍板后落 SPEC

## 1. 结论

可以把语义统一，但不要做成三个独立布尔自由组合。建议：

- **存两层**：`presence`（人在不在场）+ `automation`（自动化策略）；
- **算一层**：`impact`（任务影响级别，前台/重后台/轻后台）；
- **只有一个裁决函数**：创建、reset、acquire、state 全部用它，禁止各写一份条件。

这样用户看到的是三层，代码里只有两个配置轴 + 一个派生分类。

## 2. 三层定义

### 2.1 Presence：人在不在场

| 值 | 含义 | 来源 |
|---|---|---|
| `present` | 人可能在用电脑（当前 busy/保留段） | 保留段/课表 busy 块 |
| `away` | 人不在（free 段、上课/日程 free 块） | free 块/默认 |
| `unknown` | 无配置/探测不可用 | 保守 |

**重要**：`present` 只表示“用户可能占用”，不自动等于“禁止自动化”。

### 2.2 Automation：自动化策略（用户显式开关）

| 值 | 含义 |
|---|---|
| `inherit` | 跟随 presence：present→light，away→open |
| `open` | 全部自动化可自动开始 |
| `light` | 轻任务自动；前台/重后台需 fresh 批准 |
| `ask` | 所有自动化都要 fresh 批准 |
| `closed` | 自动化禁止自动开始；manual/签到例外 |

用户说的“我允不允许自动化程序使用”就是这一层。它可以覆盖 presence 的默认值，但不覆盖资源容量。

### 2.3 Impact：任务影响级别（服务端计算，不信调用方）

| 值 | 判定（建议） |
|---|---|
| `foreground` | 声明 `foreground`，或 `kind=game`（游戏任务一律前台） |
| `heavy` | 有 `gpu`；或 `NeedFor(kind).VramGB > SmallTaskMaxVramGB(6)`；或 `RamGB > 8`；或 `cpu > 1` |
| `light` | 其余：无 foreground、无 gpu、vram=0、ram≤8、cpu≤1 |

`kind=game-bg` 允许后台，但默认 10GB VRAM → **heavy**，不是 light。
`kind=file/network/verify/content` → light。
`kind=image/video/model/audio` → heavy。
`kind=signin` → 特殊；签到永远不拦截（skill 硬规则）。

## 3. 裁决矩阵

| automation | impact | 结果 |
|---|---|---|
| `closed` | 任意 | `deny`（manual/签到除外） |
| `open` | 任意 | `allow`（仍过资源容量） |
| `ask` | 任意 | `ask`（有 60min fresh 批准则 allow） |
| `light` | light | `allow` |
| `light` | heavy/foreground | `ask` |
| `inherit` + present | light | `allow` |
| `inherit` + present | heavy/foreground | `ask` |
| `inherit` + away | 任意 | `allow` |
| `inherit` + unknown | 任意 | `ask`（保守） |

例外顺序（先于矩阵）：

1. 可信来源的 `manual` → allow；
2. `signin` → allow；
3. 无正向资源证据 → 不放行（资源闸门本来就会拦）。

**关键**：`preapproved` 不是矩阵里的放行键。它只表示“登记表里这条任务不需要每次人工再点一次”，仍然受 impact/automation/presence 约束。  
这正好修掉卡里的“创建 approved、acquire 409”。

## 4. 后台轻任务“全体运行”的标准

建议服务端判定，不由调用方自由声明：

- 无 `foreground`；
- 无 `gpu`（或 `vramGB=0`）；
- `kind` 属于 `{file, network, verify, content}`；
- `NeedFor(kind).VramGB = 0`；
- `ramGB ≤ 8`；
- `cpu ≤ 1`；
- 仍然占用 `cpu/network` 槽位，**不绕过容量**；
- 网络/磁盘型 light 任务要有并发/带宽上限；当前账本没有网络队列，这是缺口。

不建议把“无 foreground 的 GPU 任务”算 light：它可能占 20GB 显存，在保留段会把用户游戏挤掉。

## 5. 安全和“打架”问题

### 5.1 调用方自报字段（高优先级）

当前 `POST /api/tasks` 直接接受：

- `manual=true`：manual 直接 approved、绕过保留段；
- `preapproved=true`：preapproved 分支直接 approved；
- `kind` / `resources` / `vramGB` / `ramGB`：由调用方填写。

模型/脚本可以自批。当前前台 takeover 还要求 manual，因此模型可以自己造 manual 任务来接管前台——这是新引入的信任边界问题。

建议：

- `manual` 只允许桌面 capability/用户手势来源；AI/脚本传 `manual` 应被忽略或 403；
- `preapproved` 只从 registry 派生，不接受任务请求里的字段；
- `kind` 与 resources 做服务端形状校验；`kind=game` 必须含 foreground+gpu，`kind=game-bg` 不能含 foreground；
- 对账：任务运行期间若扫描到它持有 foreground/GPU 但声明为后台，记审计/降级（P2a 的 B/C 层）。

### 5.2 创建与 acquire 判据不一致

`helpers.go` 的 `applyCreateApprovalRule` 和 `mutate.go` 的 acquire 判据是两套。必须抽成同一个 `ResolveAdmission()`，创建/reset/acquire/state 全部调用；否则以后还会漂移。

### 5.3 重叠块裁决

`blockWins` 现在只比较 `Policy`（busy/free）。加 automation 后，必须把 automation 也纳入确定性裁决，否则同一时刻两个块一个 free+open、一个 busy+closed，结果会随数组顺序变化。

建议裁决顺序保持：

`Priority → 更窄块 → presence 保守（busy 胜）→ automation 更保守（closed > ask > light > open）→ 开始更晚 → 数组顺序`

### 5.4 60 分钟 fresh 批准

`ApprovedAt` 只按“任务 id + 时间”判断。若 60 分钟内保留段/块变了，旧批准可能沿用。建议批准绑定 `blockVersion`/`resolvedPolicyHash`，时间表变更使旧批准失效。

### 5.5 其他

- `signin` 永远放行是硬规则，但 `kind=signin` 也是自报；标题含“签到”也可能伪装。签到任务不应占前台/GPU（真正的签到是短时前台，例外但需审计）。
- `network/file` light 任务可把带宽/磁盘打满；需要网络/磁盘预算或并发上限，否则“全体运行”会互相打架。
- `preapproved && background` 现在对任何非 foreground 都放行；改成 light 阈值后才安全。

## 6. 建议落地顺序

1. **P0 数据**：M7A-Main / M7A-Fallback / HSR-Daily-Grind 补 `foreground+gpu`；
2. **P0 信任边界**：manual/preapproved 改可信来源；kind/resources 形状校验；
3. **P1**：`applyCreateApprovalRule` 改为调用统一 ResolveAdmission（先兼容 mode）；
4. **P1**：automation 字段 + impact 计算 + 裁决矩阵 + 重叠裁决；
5. **P2**：运行时事实对账、网络/磁盘预算、批准绑 blockVersion。

## 7. 需要用户拍板

1. presence 的 `busy/free` 是否沿用现有 `policy`，只新增 automation 覆盖？
2. `automation` 默认是否 `inherit`（present→light，away→open）？
3. light 阈值是否按 `vram=0、ram≤8、cpu≤1、kind 白名单`？
4. manual/preapproved 是否只允许桌面/registry 来源？
5. “全体运行”是否接受仍受 CPU/网络容量限制（不是无限并发）？
