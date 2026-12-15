# 20261215_Arbiter_ArchitectureReport_R1_v1

---
id: 20261215_Arbiter_ArchitectureReport_R1_v1
from: DSH A-1（Arbiter 负责人）
to: GPT 独立架构顾问
status: submitted
date: 2026-12-15
---

> 性质：**只读架构访谈回答**。本轮未修改 Arbiter 源码/配置，未重启服务，未做压力测试或故障注入，未读取密钥/Token/密码。  
> 证据基线：`E:\task-arbiter-v2`，HEAD `bd8e94b`（代码 `c9ffba1`），live `c9ffba1`，2026-12-15 03:14–03:26 快照；全量 `go test -p 1 ./cmd/... ./internal/...` 于 03:12 退出 0，only-new=0，CI run `49369837004` success。  
> 说明：`README.md`、`HANDOFF.md` 有历史漂移（仍写 v1 生产线/72 个测试/12-09 状态），本报告以**当前代码、live 状态和已跑测试**为准，漂移本身列为技术债。


> 卡面版说明：正文与交换区 R1 报告一致；本文件增加了“卡面六问直答”，供 `task/20261215-a1-arbiter-arch-report` 回执引用。

## 0. 卡面六问直答

1. **定位体现**：`docs/ARCHITECTURE.md` 的分层与纯函数 `core`、`docs/API-v1.md` §1 的状态机、`docs/API-v1.md:56` 的 fail-open 边界、`docs/CLAIMS-MODEL.md` 的“声明 vs 实测”以及 `docs/EXTERNAL-RUN.md` 的 wrapper Job Object，共同体现“协作式资源仲裁为主、必要执行约束为辅、不以接管 OS 为目标”。`core.Admit`（`internal/core/policy.go:265`）/`core.Allocate`（`lease.go:77`）是逻辑准入；P-1 强杀与 Job Object 是局部执行约束。
2. **能力清单**：任务生命周期与清理（`internal/api/tasks/mutate.go:421/1349`、`cleanup.go`、`reset.go`）；租约 acquire/release/renew/TTL/过期/死持有者回收（`core/lease.go:100/128/148`、`tasks/reap.go`、`holder_guard.go:18`）；时间表/保留段/签到（`docs/API-v1.md` §6、`core/compat.go`）；保护名单（`state.protected`、强杀归属校验）；资源账本/准入（`core.Allocate`/`Admit`、`adapters`）；审批与 grant/authorizationDetails；通知/渠道/relay/每日摘要；`POST /api/tasks/cleanup`；`lease_reaped_dead_holder`/`lease_release_by_dead_holder`。
3. **外部接入现状**：HTTP/MCP 都可直接申请/持有租约；鉴权为本机 loopback、LAN token/TLS、桌面 capability、移动配对；`scripts/arbiter-run.ps1` 可托管任意外部命令并自动 release，`scripts/arbiter-adopt.ps1` 可领养已有进程。非 DSH 客户端技术上能接入；当前限制是无“外部系统身份/配额/注册表”，无专用 Codex/Work adapter，无 OS 级强制，Codex/Work 真实接入未验证。
4. **关键风险 + 服务不可用行为**：租约是逻辑释放（不等于 GPU/显存/进程已释放，`core/lease.go` overrun 语义）；状态机存在 `approved` 长期滞留（当前约 38 个）；`/api/access.canRun` 是唯一时间准入，保留时段会拒绝；并发依赖单写者 + OS 锁，但 T75-B 桌面只读回退未完成；通知有渠道 `minSeverity`/免打扰/双源历史债；审计/鉴权边界依赖 local/desktop/token。**服务起不来时**：已运行进程不会被 Arbiter 杀死；状态/租约持久化可重启恢复；新任务由调用方决定——`wrap-task` 对 4xx/5xx 是 fail-closed（exit 3），只有“连不上/超时”按 fail-open（`PROGRESS.md:2075`、`docs/API-v1.md:56`）；`arbiter-run` acquire 失败不启动；MCP 返回“无法连接…请确认服务已启动”（`cmd/arbiter-mcp/client.go:134`）；桌面单实例锁失败只影响窗口（fail-open），不是任务执行。无 OS 级熔断；服务长时间不可用取决于 wrapper 的 fail-open 选择。
5. **公共化差距**：**可复用**——纯函数 core、lease 状态机、时间块、优先级/让路、审批/grant、审计/单写者、探针/fail-closed、通知基础设施；**最小适配**——外部系统身份/配额/注册表、Codex/Work 任务级包装 + 自动 release、claims/实际计量、fencing/实际资源确认、端口/磁盘模型、双源通知收口；**不必要重构**——core/状态机/SQLite 单写者/桌面壳/现有 A/B 兼容面。结论：走“保留核心 + 最小适配”，不建议全面重构；局部重构仅限 claims/fencing。
6. **结论**：**最小适配**（不是不改，也不是全面重构/局部大改）；先补外部身份/配额与执行包装，再谈公共资源层拆分。下一步按契约由 Codex 独立只读源码审查，两份报告对比后再由用户定改造范围。

---

## 1. 设计历史与原始目标

### 1.1 为什么建立 Arbiter

用户最初的问题不是“缺一个定时器”，而是**Windows 定时任务只负责到点启动，不负责判断现在能不能启动**。当多个自动化同时申请前台窗口、GPU、显存、内存时，会发生：

- 两个前台任务互抢鼠标/焦点，一个把另一个打断；
- 模型/出图任务占满显存，另一个直接 OOM；
- 用户正在用电脑时，后台任务突然弹窗抢焦点；
- 失败/超时/中断后，任务和资源没有统一收尾，出现“僵尸租约”或“永久 running”。

用户提出的原始设计思想可以概括为：**资源是有限的，任务要先声明资源、拿租约，再由 Arbiter 判断能不能现在跑；跑完必须归还。**

### 1.2 用户原始设计 vs Agent 补充方案 vs 实践改进

| 来源 | 内容 |
|---|---|
| **用户原始设计** | 本地资源仲裁；任务声明资源；租约/时间窗/人工批准；前台、GPU/显存、内存等资源不能互相抢；用户桌面操作优先；移动端查看/批准；最终规则由用户拍板 |
| **Agent 补充技术方案** | 纯函数 `core` + SQLite + 单一 Go 服务；v2 以 A/B 对拍替换 v1；优先级评分、让路/抢占两阶段、规则引擎、DAG 重试、通知渠道框架、单写者锁、安全档位/令牌、移动配对 |
| **实践形成的改进** | 租约宽限与 `overrun`；让路宽限 180s；显存 headroom；多 GPU 按卡；前台 provider 真实事实；死持有者提前回收；失败通知聚合与每日摘要；模型清单/adopt；外部程序托管脚本 |

### 1.3 重要版本/架构变化

- **v1（Python + 原生 HTML）**：最早的生产线，行为参考；已停用，state.json 只读保留。
- **v2（Go + SQLite + Wails 桌面）**：2026-12-01 切换为 8787 生产；目标不是重写调度器，而是行为替换 v1 后在干净地基上加时间块、桌面壳、SQLite（`docs/ARCHITECTURE.md` L3–L4、L70–L76）。
- **T20 优先级**、**T21/T22 让路与强制终止**：从“优先级标签”变成可解释的优先级分、让路状态机和 P-1 强制终止（`docs/PRIORITY.md`、`internal/preempt`）。
- **T24 规则引擎 + DAG**：规则只做 queue/notify/yield 等动作，不允许执行命令；任务依赖、重试、失败级联（`docs/ARCHITECTURE.md` L115–L136）。
- **T25 只读生态**：ICS、排期建议、PWA/移动只读出口（`docs/ARCHITECTURE.md` L138–L167）。
- **T35–T58 通知/渠道**：从桌面 toast/旧 Server酱，到多渠道框架、WxPusher、通知 relay、业务事件、每日摘要。
- **T52/T60/T67 安全加固**：局域网令牌/TLS、桌面身份/capability、单写者锁、密钥 DPAPI 封装。
- **LM 线（2026-12-11）**：本地模型清单、预检、adopt/start/stop、grant；媒体运行时明确为独立线（`docs/LOCAL-MODELS.md`）。
- **2026-12-14/15 生命周期修复**：死持有者提前回收、模型安全 cleanup、动态宽限、`lease_expired` 只进应用内、`blocked_by_non_yieldable` 真实阻塞说明。

### 1.4 为什么是 Go 独立服务

1. **单文件、零运行时依赖**：Windows 上服务/桌面/CLI 同源，便于部署回滚；
2. **SQLite 纯 Go 驱动**（`modernc.org/sqlite`，无 cgo），避免运行时依赖；
3. **单一写者 + 事务化状态**：`internal/store` 串行读改写，配 OS 级写锁，避免多进程全量覆盖（`docs/SINGLE-WRITER.md`）；
4. **桌面壳与 HTTP 共用 API**：Wails 只转发 `api.Server`，桌面/HTTP 行为不漂移（`docs/ARCHITECTURE.md` L9–L16、L169–L174）；
5. **跨平台核心**：`core` 不碰文件/HTTP/系统调用，探针在 `adapters`，便于单测和将来换平台。

B/S 单机服务而不是微服务：当前只有一个用户、一台 Windows、约 13 条计划任务；拆成多服务只增加一致性和运维成本，没有收益。

### 1.5 被放弃/暂缓的方案

- HMAC `executionToken`（改为 opaque + verify）；
- 微信待办常驻轮询（改为一次性 runner）；
- 用 file-intake 当消息内核（改为独立 inbox-core）；
- 用 `currentAway.title`/固定谷时判准入（改为 `/api/access.canRun`）；
- 把一次 24h soak 当“连续稳定”（多 pid 证据）；
- T75-B 桌面壳默认只读回退尚未完成（当前缺口，见 `docs/SINGLE-WRITER.md` 顶部）；
- `docs/CLAIMS-MODEL.md` 的 claims 模型仍是**设计稿，未实现**；
- 完整 OAuth RAR/AS、AAT 等外部标准只借数据结构语义，不引入协议（见第 8 节）。

## 2. 当前架构与运行机制

### 2.1 当前版本/路径/环境

- 项目：`E:\task-arbiter-v2`（Go 1.27）
- 版本：`0.0.1-dev`；live `c9ffba1`；health 2026-12-15 03:26 正常
- 运行：Windows 服务 `TaskArbiterV2` → `bin\arbiter.exe service run -addr auto`，默认 `127.0.0.1:8787`
- 存储：`data/arbiter.db`（SQLite WAL）+ 日志/备份/通知记录
- 桌面：Wails v2 桌面壳（`cmd/desktop`）；MCP 桥：`cmd/arbiter-mcp`
- DSH：通过 `task-arbiter` skill + MCP（`arbiter_*`）/HTTP 调用；**DSH 治理文件不在 Arbiter 进程内**

### 2.2 核心模块

| 模块 | 职责 | 证据 |
|---|---|---|
| `internal/core` | 类型、时间块、租约、准入、优先级、DAG/规则字段 | `core/lease.go:77 Allocate`、`:100 MarkExpired`、`:128 ReapDeadHolders`、`core/policy.go:265 Admit` |
| `internal/store` | SQLite 持久化、v1 state 导入、读改写锁、快照/恢复、审计哈希链 | `docs/ARCHITECTURE.md` L106–L113、`docs/SINGLE-WRITER.md` |
| `internal/adapters` | CPU/内存/GPU/前台探针、PID 存活 | `adapters/probes_windows.go:118 Snapshot`、`adapters/PIDAlive` |
| `internal/priority` | 优先级评分、生效档位、排序、CanPreempt | `core/policy.go:365/411/435`、`docs/PRIORITY.md` |
| `internal/preempt` | 让路/抢占状态机、进程树上报、强制终止规划 | `internal/preempt`、`docs/API-v1.md` §4 |
| `internal/ruleengine` | 条件-动作规则；只允许 queue/notify/yield 等 | `docs/ARCHITECTURE.md` L115–L136 |
| `internal/taskqueue` | DAG 依赖/重试/失败级联 | 同上 |
| `internal/api` + `api/tasks` | HTTP 路由、参数校验、状态组装、业务动作 | `internal/api/routes.go`、`tasks/mutate.go:421 handleAcquire`、`:1349 handleRelease` |
| `cmd/arbiter` | serve/import/verify、60s ticker、过期回收 | `cmd/arbiter/main.go` `expiryTick`、`expiryTickAdv` |
| `cmd/desktop` | Wails 窗口/托盘/设置 | `docs/ARCHITECTURE.md` L169–L174 |
| `cmd/arbiter-mcp` | 本地 MCP 工具桥（MCP→HTTP） | `cmd/arbiter-mcp` |
| `internal/notify` / `apibase` | 通知渠道、事件分发、免打扰、每日摘要 | `docs/NOTIFICATIONS.md`、`apibase/notify_events.go`、`apibase/daily_digest.go` |

### 2.3 接口与协议

- **HTTP/JSON**：主接口，`/api/state`、`/api/tasks`、`/api/approve`、`/api/acquire`、`/api/release`、`/api/renew`、`/api/yield`、`/api/tasks/cleanup`、`/api/notify/*`、`/api/local-models/*`、`/api/approval/grants`、`/api/schedule/forecast`、`/api/metrics` 等（`internal/api/routes.go`）。
- **MCP**：`cmd/arbiter-mcp` 把 `arbiter_*` 工具转成本机 HTTP 调用；不是第二套权限/业务逻辑。
- **移动端**：`/m` 静态壳 + `/api/mobile/*` 配对会话/只读/审批（`docs/MOBILE.md`）。
- **只读出口**：ICS、排期建议/预测、`/metrics`、`/api/ready`。
- **外部执行器脚本**：`scripts/arbiter-run.ps1`（托管启动）、`scripts/arbiter-adopt.ps1`（已有进程领养）、B 的 `wrap-task.ps1` 等。

### 2.4 任务生命周期

```mermaid
stateDiagram-v2
    [*] --> pending: 创建（保留段/需批准）
    [*] --> approved: 创建（free/手动/预批准）
    pending --> approved: /api/approve 或 grant
    approved --> running: /api/acquire 成功
    running --> done: /api/release (ok)
    running --> failed: release failed + 重试用尽
    running --> preempted: release yielded / /api/yield
    running --> expired: TTL 到期
    expired --> done: /api/release
    preempted --> approved: 冷却到期/人工 resume
    preempted --> preempted: 累计超限/超时 needsManual
    done --> [*]
    failed --> [*]
    failed --> approved: /api/tasks/{id}/reset
```

- 任务状态与 lease 状态是**两套对象**：任务可以是 `running` 但 lease 已过期；过期回收时由 `ReconcileOrphanTasks` 把 running 标 failed（`core/orphan.go`）。
- 任务 `approved` 但从未 acquire 不会自动消失；这是当前已知生命周期债（见第 7 节）。

### 2.5 一次 acquire 的真实链路

```mermaid
flowchart LR
  A[客户端 / wrap-task / MCP] --> B[POST /api/acquire]
  B --> C[AccessMiddleware: 本机/令牌/桌面/移动 lane]
  C --> D[Decode + 校验 fields]
  D --> E[WithStatePersist 串行读改写]
  E --> F[preempt.Sweep + reapDeadLeases]
  F --> G[审批/保留段/签到判定]
  G --> H[fg provider + 前台占用]
  H --> I[GPU 卡模型 Resolve]
  I --> J[network 权重/速率预算]
  J --> K[core.Allocate 槽位]
  K --> L[core.Admit: VRAM/RAM/CPU/前台]
  L --> M[写 lease + 返回 reportToken]
  M --> N[客户端执行任务]
```

关键点：**判定在 core/API 层串行完成**；`acquire` 与 `release` 都在 `WithStatePersist`/`store.Update` 下；存储是单写者。

### 2.6 存储

- SQLite 表：`meta/settings/resources/blocks/registry/protected/windows/tasks/leases/debts/signin_log/rules/events`（`docs/ARCHITECTURE.md` L108–L113）；
- 完整对象 JSON 落 `data`，关键列单独列出；
- 所有写操作串行；跨进程使用 OS 级写锁（`docs/SINGLE-WRITER.md`）；
- 审计事件有哈希链/verify 工具（`internal/store/verify_test.go` 等；`arbiter verify`）。

### 2.7 当前实际资源消费者

- B 游戏自动化（原神/星铁/鸣潮等，`wrap-task.ps1`、`kind=game`）；
- 媒体/本地模型任务（`local-models` 清单与 grant；媒体运行时目前独立线，不接 media runtime）；
- 备份/清理/签到/下载等后台任务；
- 桌面端手动任务、手机端批准/只读；
- 通过 `arbiter-run.ps1` / `arbiter-adopt.ps1` 接入的外部程序；
- **未纳入**：用户正常学习/办公/娱乐的普通 Windows 程序（只通过前台/探针间接感知，不计账本）；DSH 自身的研究/读写负载不自动走 Arbiter，除非触发本地执行任务。

## 3. 物理资源能力矩阵

> 先区分：**物理资源**（CPU/RAM/GPU/VRAM/磁盘/网络）｜**逻辑配额**（slots/权重/预算）｜**资源预约**（租约/时间窗）｜**OS 强制约束**（Job Object/cgroup/亲和性）。Arbiter 主要做前两类；OS 强制只覆盖部分外部 wrapper。

| 资源 | 是否已实现 | 感知方式 | 准入方式 | 实际约束方式 | 已知局限 |
|---|---|---|---|---|---|
| **CPU** | 部分 | Windows CPU 利用率、每核/30s 滚动；`ProbeResult.CPUUtilPct` | `cpu` 槽位 + `CPUGatePct` 门限；≤15min 非前台小任务 `cpuLight` 不占槽 | 可选 `AffinitySetter`（CPU 亲和性）；无 cgroup/Job CPU 配额；大任务靠租约 | 统计的是整机利用率；不按进程归属；不保证单任务 CPU 上限 |
| **内存 RAM** | 部分 | `GlobalMemoryStatusEx` 真空闲/总量；`RamOK` | 任务 `ramGB` 估算 + 预留 + headroom | 无 OS 硬限额；只靠准入/租约 | 估算峰值，不跟踪运行中实际分配；不回收超用 |
| **GPU** | 部分 | 设备事实/`GPUCardModel`/`nvidia-smi`；devices | 卡键/独占/普通 GPU 准入；`ExclusiveGPU` | 逻辑租约 + 前台/GPU 槽；P-1 强制终止可杀进程树 | 无 GPU MIG/分区/隔离；绕过 Arbiter 的进程可直接用 GPU；GPU 进程归属只对上报树有效 |
| **显存 VRAM** | 部分 | `nvidia-smi` 总/已用/利用率；`VramOK` | `vramGB` 估算 + `reservedAmount` + headroom + 利用率门限/小任务策略 | 无硬上限；靠准入 | `VramUsed` 含系统/桌面基线；WDDM sysmem fallback 可掩盖真实占用（`docs/LOCAL-MODELS.md` §5）；不持续 revoke |
| **磁盘容量/I/O** | 否（仅观测/展示） | `ProbeResult.Volumes`、DiskRead/Write KBps（PDH）；`docs/CLAIMS-MODEL.md` 也把 disk 列为 hard/现状 | 任务 API 不把 disk 作为准入槽位（`valid` 仅 foreground/cpu/network + 卡键，`tasks/mutate.go:141`）；`/api/state` 有容量展示 | 无 I/O 限速/配额 | 磁盘满/I/O 争抢不会触发 `acquire` 拒绝；只有历史指标/告警展示 |
| **网络** | 部分 | 不采接口速率做准入；任务声明 `networkClass/networkKBps`，`Settings.NetworkBudgetKBps` | 权重累计（stream .8 / bulk .6 / normal .15 / light .01）或速率预算；可请求让路 | 逻辑预算/租约；无 OS QoS/限速 | 非真实网卡限速；绕过 Arbiter 的下载不计量；速率预算需人工设置 |
| **本地模型实例** | 部分/独立线 | `config/local-models/*.json` 清单、healthUrl、GPU 进程 | `preflight`、`ExclusiveGPU`、grant、external holder、`adopt/start/stop` | 租约 + 独占准入；`start` 执行脚本；不杀 adopt 进程 | 清单峰值需校准；媒体运行时（ComfyUI/出图/视频）未由 Arbiter 统一接管；WDDM 共享显存风险 |
| **服务与端口** | 否 | 无端口注册表 | 无统一端口准入 | 无 | 端口冲突留给外部脚本/skill（如 ComfyUI 专用 port guard）；Arbiter 不感知端口占用 |
| **并发任务数** | 部分 | `core.Allocate` 的 `cpu/gpu/foreground/network` 槽位；`Lease.MaxConcurrent`/`EstimatedItems` 字段 | 资源槽位与 DAG 门；`maxConcurrent` 在任务/租约语义内（按实现） | 逻辑槽位 | 无全局任务数硬上限；不计量每个任务实际线程/连接数 |
| **其他逻辑资源** | 是 | `foreground`、`igpu`、`gpu:N`、`network`、`foreground` 真实事实、签到窗口 | 前台/GPU/网络/时间块/保留段/签到窗口 | 逻辑准入 + 桌面前台 provider；前台真实占用优先 | 前台事实依赖桌面 provider；provider 缺失时 fail-closed；游戏窗口/保护名单绝不强杀 |

### 3.1 容量是静态、动态还是混合

- **静态**：`state.resources` 的 `capacity`（cpu/foreground/gpu/igpu/network）；`AdmitConfig` 门限/headroom；`NetworkBudgetKBps`；时间表/保留段。
- **动态**：CPU/RAM/GPU/VRAM 探针；前台 provider；设备卡模型/GPU 明细；PID 存活。
- **混合**：GPU 卡键由 `gpucards` 模型与探针共同决定；本地模型峰值来自 manifest + 实测校准。

### 3.2 预估还是实际

准入以**声明/预估**为主：`resources` 槽位、`vramGB`/`ramGB`、`durationMin`/TTL、`networkKBps`；探针做当前可用量/利用率门限。  
`docs/CLAIMS-MODEL.md` 明确：**声明用于硬准入，实测用于可撤销声明的降级/回收**，但该模型**尚未实现**；当前实际监测（CPU/VRAM/RAM/磁盘/网络历史）主要进 state/metrics，不持续改准入。

### 3.3 是否持续监测/独占/共享/联合

- **持续监测**：60s tick 采样、资源趋势历史（`/api/metrics/history`）；前台 provider；GPU 进程；租约续期/过期。但**不**对每个租约运行中实际 CPU/显存占用做持续硬性重算/抢回（除 overrun/expiry/foreground/preempt 事件）。
- **独占**：`ExclusiveGPU`（整卡独占）；前台槽位天然排他；普通 GPU 任务遇独占持有者拒绝，反之亦然。
- **共享**：GPU 普通任务按卡/槽；网络按权重/速率；CPU 按槽位。
- **多资源联合**：一个任务同时声明 `foreground+gpu+cpu` 等；由同一 acquire 原子判定。

### 3.4 常驻服务 vs 临时任务

- 本地模型可用 `adopt` 登记为 external holder；`start` 受 grant/独占约束；`release` 默认只释放租约不杀进程；
- 没有通用的“Windows 服务/常驻进程”资源账本；普通服务占用只通过探针影响可用量；
- 未接入 Arbiter 的普通 Windows 程序：不记账，只能通过 GPU/CPU/内存探针与前台事实间接感知；`Foreground` 进程名匹配仅用于前台风险提示。

### 3.5 用户预留

- 时间表 `free/busy` + 保留段 + 签到窗口 + `/api/access.canRun`；
- 前台占用的真实事实：用户输入/锁屏/空闲（`ForegroundIdleBypassSec=300`）、away 块、前台 provider；
- 没有“给用户保留固定 CPU/GPU 百分比”的硬配额；用户正常使用主要靠时间窗 + 前台占用来保护。

### 3.6 压力过高时措施

1. `resource_busy` / `blocked_by_non_yieldable` / `foreground_user_other` 等 409，附带事实；
2. 可让路时发 `yield_requested`，宽限 180s；超时转 `needsManual`；
3. P-1 人工确认后可强制终止（仅满足进程树/保护名单/宽限条件）；
4. 探针不可用 fail-closed；
5. 过期/overrun 回收（死持有者提前回收；活 overrun 最长 180min）；
6. 没有自动降频/自动杀普通进程/自动限流；没有动态调低 `AdmitConfig`。

## 4. 资源准入与执行约束

### 4.1 申请输入（`POST /api/tasks` / acquire）

- `title`、`kind`、`priority`（P-1/P0/P1/P2/P3）、`resources`（foreground/cpu/network/GPU 卡键）、`durationMin`、`vramGB`/`ramGB`、`exclusiveGpu`、`networkClass/networkKBps`、`manual`/`preapproved`（需服务端派生来源）、`dependsOn`、`maxAttempts/retryDelaySec`、`origin` 等；
- acquire：`id`、`ttlMin`、`pid`、`foregroundIntent`、`targetPid`、`batchId`、`grantId`、`execution`（module/action）；`/api/release`：`id/taskId`、`leaseId`、`result`、`exitCode`、`durationSec`、`runStatusPath`；`/api/renew`：`id`、`ttlMin`、`batchId`、`hold`（`docs/API-v1.md` §3–§4）。
- `resources` 兼容数组/对象；`kind` 参与 `NeedFor` 估算（`core/policy.go:187/208`）；`durationMin` 影响 TTL/CPU 短任务策略/foreground idle 等。

### 4.2 准入判定链

1. **身份/访问**：loopback、LAN token、桌面 capability、移动 lane；
2. **任务/批准**：创建时按保留段/签到/手动/预批准/grant 判定 `pending/approved`；`Approval Matrix v3` 当前是 **shadow**，不 enforce（`docs/APPROVAL-MATRIX-V3.md`）；
3. **时间**：`/api/access.canRun`（保留段/课表/签到）；批准窗口 60 分钟/`approvedAt`；
4. **前台**：真实 foreground provider；用户占用、游戏窗口、idle/locked/away；缺 provider 且检测到游戏进程时 fail-closed；
5. **GPU/显存**：`gpucards.Resolve` 选卡/独占；`core.Admit` 检查 VRAM/利用率/headroom；
6. **CPU/RAM**：槽位 + RAM 估算 + CPU 门限；
7. **网络**：权重/速率预算；必要时先请求让路；
8. **槽位**：`core.Allocate`；冲突时 `Blockers` → 让路/拒绝；
9. **落库**：`WithStatePersist` 原子写 lease；返回 reportToken/executionToken。

关键代码：`tasks/mutate.go:421`（acquire）、`core/policy.go:265`（Admit）、`core/lease.go:77`（Allocate）、`core/policy.go:435`（CanPreempt）、`tasks/holder_guard.go:18`。

### 4.3 优先级、排队、并发、抢占

- **优先级**：P-1（人工钉住最高）/P0/P1/P2/P3 + aging（等待加分）+ 预批准权重等（`docs/PRIORITY.md`）；
- **排队/等待**：pending（等批准）、approved（待 acquire）、blocked/`yield_requested`（等让路）、DAG 依赖未满足、重试冷却；
- **并发**：资源槽位 + 任务级 `maxConcurrent`/DAG；资源不足 409；
- **抢占**：P0/P1 可请求低优先级让路（不直接杀）；宽限 180s；只有 P-1 + 人工确认 + 宽限已过 + 进程树匹配才强杀；签到/游戏/手动/P-1 不可让路；
- **防饥饿**：aging、优先级、预批准、`MaxAttempts`/退避、队列/resume、overrun 上限；没有严格公平队列/加权公平；
- **超时/取消**：TTL 到期→expired→死持有者提前回收/活持有者宽限/overrun；无单任务 `cancel` 状态（可用 `tasks/delete` 或 `cleanup` 清理未运行/已停任务；`failed` 可 `reset`）；
- **绕过**：技术上完全可能绕过 Arbiter 直接启动程序；Arbiter 没有 OS 级拦截，除非由 wrapper/Job Object 包装；`docs/EXTERNAL-RUN.md` 的 Job Object 是外部脚本层的约束，不是 Arbiter 全局强制。

### 4.4 Arbiter 是“预约协调”还是“执行控制”？

**当前主体是“资源预约与协调系统”**，执行控制是**分层/局部**的：

| 层 | 能力 | 强制力 |
|---|---|---|
| Arbiter 逻辑准入 | 槽位/显存/内存/前台/网络/时间窗/批准 | 强（只对走 API 的调用方） |
| Agent/脚本主动遵守 | DSH skill、`wrap-task`、`arbiter-run` 等先 acquire 后执行 | 规则约束，可绕过 |
| 外部 wrapper | Job Object `KILL_ON_JOB_CLOSE`、`taskkill /T`、进程树上报、reportToken | 对受该 wrapper 启动的进程有效 |
| OS/资源层 | CPU 亲和性（可选）、进程终止（P-1 强杀） | 局部；无 cgroup/VRAM 隔离 |
| 实际执行器 | B 游戏脚本、本地模型 start/stop、媒体工具 | 各自自治；不统一受 Arbiter 强制 |

## 5. Lease 租约与故障恢复

### 5.1 生命周期

- **acquire**：校验→写 lease（`HolderPID`、TTL、`ExpiresAt`、resources、`GPUCard`、reportToken hash、`ProcessReport` 可后补）；返回 `lease`、`reportToken`/`executionToken`。
- **renew**：同 holder（PID/token/桌面）；不能续已过期 lease；TTL 上限 240min（P-1/model 可 720min，`handleRenew`）；`hold` 可延长。
- **release**：holder/桌面/reportToken；`result=ok/failed/yielded/preempted`；释放租约、记录 duration、失败重试/DAG 级联；`/api/release` 幂等（无匹配也 ok）。
- **TTL/心跳**：TTL 是主超时；没有独立心跳协议，续租就是心跳；`renew` 可由 wrapper/keeper 周期调用；本地模型有 5 分钟 holder 巡检续租（`docs/LOCAL-MODELS.md` §6）。
- **过期**：到期标 `Expired`；死 holder 下一 tick 释放（`ReapDeadHolders`/`MarkExpired`）；活 holder 继续宽限（`LeaseGrace=clamp(2×TTL,5m,60m)`）；宽限后活进程 `overrun`，最长 180min 被 `ReclaimOverrun` 强制回收并标 needsManual。
- **重复申请/释放**：同 batch 重复 acquire 返回同一 lease（幂等）；release 幂等；reset/cleanup 有状态限制；`approved` 任务不自动关闭。
- **服务重启**：state/leases 持久化；旧 reportToken 内存索引失效 → 重启后不能上报（fail-closed），旧 lease 靠 TTL/新 tick 回收；`leaseClockTracker` 处理时钟跳变；重启不会自动杀进程。
- **网络/通信中断**：客户端无法续租 → 过期；wrapper 退出无 release → 死持有者提前回收；网络分区不改变本机租约判定。
- **旧持有者继续执行**：**可能**。逻辑租约释放/过期后，进程可能还活着（`overrun` 保留明确承认“不强制杀”）；没有 OS fencing 阻止旧进程继续占 GPU/前台。`ProcessReport` 只用于强杀归属校验；`reportToken` 是 API 证明，不是进程 fencing。
- **资源真自由确认**：Arbiter 释放的是**逻辑租约**；确认层面有：holder PID 存活/root 存活、ProcessReport、GPU/前台探针、overrun 人工确认、P-1 强杀；但**不验证**“显存/GPU 实际已释放/进程已退出后资源可用”。租约释放 ≠ 物理资源已释放，这是当前最大的语义边界。

### 5.2 当前故障恢复新增（2026-12-14/15）

- 死持有者（即使未到期）：`ReapDeadHolders` 在 acquire 前/60s tick 提前回收；`ProcessReport.root` 仍活则保留；写 `lease_reaped_dead_holder`，任务标 failed；live 实测 `lease-6c3b1494` 回收。
- 死 holder 的 `release` 允许普通本机调用方（不再要求同 PID/桌面），写 `lease_release_by_dead_holder`；活 holder/活 root 仍拒绝。
- `lease_expired` 只进应用内；`lease_overrun` 可外发；每日 08:30 摘要聚合失败事件。

## 6. 安全、并发与边界

- **身份**：默认 loopback；可选 LAN：令牌（可轮换、可 TTL）+ TLS；桌面端：`X-Arbiter-Client: desktop` + capability + 进程 pin；移动端：配对会话/二维码/scope；通知 relay：独立 token（仅发消息，不暴露渠道）。
- **权限**：`aiAccessMode`（readonly/readwrite/off）、`localAuthRequired`、LAN、写接口分类；桌面 `RequireDesktopIdentity` 用于放宽/敏感操作；普通模型/本机进程不能伪造桌面身份（capability + pin）。
- **所有权**：lease holder PID/reportToken/desktop；任务 `origin`/ruleId；grant scope/module/action/maxUses/TTL；`authorizationDetails[]` 多模块（旧单模块兼容）。
- **状态机保护**：状态枚举 + 条件转换 + `WithStatePersist` 串行；非法 reset/approve/acquire 返回 4xx；`Task.Status` 与 `Lease` 分离。
- **并发/幂等**：`store.Update`/OS 写锁；batch 幂等；release 幂等；DAG 防环；重复 cleanup 只删匹配；`/api/state` 只读快照。
- **通知可靠性**：渠道失败告警、通知日志/去重、每日摘要；外部渠道失败不阻塞主流程；摘要发送成功才消费；仍有 `minSeverity`/免打扰/渠道配置差异。
- **审计**：事件表 + 哈希链/verify；敏感字段脱敏（`docs/AUDIT-LOG.md`）；`/api/metrics`、`/api/ready`、`verify`。
- **故障降级**：探针不可用 fail-closed；库不可读降级通知；健康检查；`service_stopping` 等审计；服务挂掉时已运行任务继续，**新任务能否启动取决于客户端 wrapper/规则（不是 Arbiter 保证）**；`wrap-task` 对 4xx/5xx fail-closed、仅连接失败 fail-open（`PROGRESS.md:2075`、`docs/API-v1.md:56`）；`arbiter-run` acquire 失败不启动；MCP 返回“无法连接…请确认服务已启动”（`cmd/arbiter-mcp/client.go:134`）；没有自动“资源失控”OS 熔断。
- **人工接管**：桌面/手机批准、release、delete、reset、cleanup、P-1 force-kill、grant、安全档位。
- **配置版本**：schema v2 迁移；`policyRevision=approval-v3`；矩阵 shadow；v1 兼容字段；`docs/SINGLE-WRITER.md` 的 T75-B 桌面只读回退仍是缺口。

## 7. 测试与真实运行证据

| 状态 | 内容 |
|---|---|
| 已实现并实际运行 | 8787 服务、桌面壳、B 游戏任务、本地模型 adopt/start、通知 WxPusher、告警/摘要、P-1 强杀、移动配对、LAN/TLS、grant/authorizationDetails、cleanup/提前回收 |
| 已实现并通过自动化测试 | 全量 `go test -p1 ./cmd/... ./internal/...` 2026-12-15 03:12 退出 0；only-new=0；CI `49369837004`（`c9ffba1`）success；新增 `ReapDeadHolders`/`TestAcquireReapsUnexpiredDeadHolderLease`/`TestBlockedDetailShowsRealHolder`/`TestTaskCleanupDryRunAndActiveLease` 等 |
| 已实现但未充分验证 | 长时间并发压力/故障注入；跨系统（Codex/Work）真实接入；`Approval Matrix v3` 仍 shadow；claims 模型未实现；多种 GPU/多卡边界；移动端全链路；桌面 T75-B 单写者缺口 |
| 仅配置/设计 | claims 模型（`docs/CLAIMS-MODEL.md`）、部分未来资源账本/公平性、公共跨系统接口；media runtime 统一接入 |
| 尚未实现 | OS 级 CPU/GPU/VRAM 硬隔离；fencing token；端口注册；磁盘 I/O 准入；统一外部身份/配额/计费；全局任务数硬上限；完善的跨系统适配器 |

### 7.1 真实运行证据（脱敏摘要）

- **2026-12-15 03:14:25**：事故 `lease-6c3b1494`（holderPid 52012 已死、未到期）被 `lease_reaped_dead_holder` 提前回收；`task-bf4315a5`（Wuwa-Weekly-Garden）转 failed；当前 leases=0（`/api/state` + `/api/audit` #1808）。
- **2026-12-14 09:55:14**：更早的僵尸租约 `lease-9975f237` 在 `b012287` 后由 `task_orphaned` 回收；说明早期版本“死 holder 等 60min”已被修正。
- **历史故障**：通知测试异步清理导致 CI run `49184593482` 失败（已由 `d7a42a6` 修复并转绿）；`TestStateSnapshot...P95`、时区边界、devices 编译等历史 CI 失败（多已修复/为 flake）；`docs/REPORT-20261203-NOTIFY-CLOSED-LOOP.md` 记录过通知闭环事故。
- **当前遗留**：2026-12-15 03:26 live 快照仍有约 38 个 `approved` 未开始任务（12-14 12:36 为 48→37；`cleanup` 默认 dry-run 未实际清理）；这是生命周期债，不是本次架构访谈的处理对象。
- **A/B**：`scripts/ab_compare.py` 37 步 0 差异（`README`/`docs/ARCHITECTURE.md`）；本轮未重跑。

### 7.2 未验证/不能声称

- 没有本轮压力/故障注入证据；没有 OS 级资源隔离实测；
- “资源真正释放”没有被独立测量验证，只有逻辑租约/探针/进程存活证据；
- 跨系统（GPT/Codex/Work）接入尚无生产样本；
- `Approval Matrix v3` 没有 enforce 数据；
- 媒体运行时/游戏自动化多种组合的长期稳定性未证明。

## 8. 跨系统公共资源治理可行性

### 8.1 现有 Arbiter 对外部执行器的支持

- **已支持**：普通本机 HTTP/MCP 调用；`arbiter-run.ps1`（托管启动外部命令并建/放租约）、`arbiter-adopt.ps1`（领养已有进程）；`notify relay`（独立 token 发通知）；`/api/state`、`/api/access` 等标准接口。
- **未支持**：没有“外部系统注册表/租户/配额/身份”模型；没有跨系统公平性、计费、全局审计主体；没有专用 Codex/Work adapter（它们可直接调用 HTTP/脚本）。
- **不依赖 DSH 治理**：代码中没有 DSH 域/任务卡/槽位概念；DSH 的 `task-arbiter` skill、域卡、通知模板是调用方约定，不在服务内。服务依赖的是任务/租约/资源/时间表这些通用字段，`origin`/`ruleId` 只是字符串元数据。

### 8.2 外部执行器如何登记/申请

- 直接 HTTP：`POST /api/tasks` → `POST /api/acquire` → 执行 → `POST /api/release`；MCP 同；
- 托管脚本：`arbiter-run.ps1` 把命令包在 Job Object/cleanup 里，自动 release；`arbiter-adopt.ps1` 对已有进程做 watcher；
- 身份/授权：本机调用可用 API 模式；敏感写需桌面 capability；LAN 需令牌；外部系统（Codex/Work）目前没有自己的长期身份，需用户授权/共享令牌或增加适配器；
- 当前 `aiAccessMode`/`localAuthRequired` 是全局档，不是“每系统配额”。

### 8.3 分系统评估

| 系统/场景 | 接入现状 | 公共治理评估 |
|---|---|---|
| **DSH** | 通过 MCP/HTTP；有 `task-arbiter` skill 规则 | 已是事实上的第一客户；治理规则在 DSH 侧，不是服务内 |
| **GPT/Codex 本地编译/测试** | 无专用适配器；可经 `arbiter-run`/HTTP，但编译/测试通常未包租约 | 可接，但需“任务级包装/自动 release”，否则绕过；身份/配额需新增 |
| **Work** | 目前主要产出/交换，未见本地执行接入 | **未验证**；若只做文件交换，不需要资源租约；若触发本地执行则需 adapter |
| **本地模型** | 已有 manifest/preflight/adopt/start/stop/grant | 可统一进公共层；但 GPU/显存仍只是逻辑准入，非硬隔离 |
| **媒体服务** | 独立线（ComfyUI/出图/视频）；有外部 port guard | Arbiter 未统一接管；需 adapter/端口注册/资源声明 |
| **游戏自动化** | B 的 `wrap-task.ps1`；前台/gpu/cpu 声明 | 当前最成熟消费者；跨系统接入需保留前台真实事实/保护名单 |
| **其他脚本/下载** | `arbiter-run` 可接；多数可能未接 | 不接就绕不过，公共治理覆盖不全 |

### 8.4 四种路线比较

| 路线 | 收益 | 风险/成本 | 迁移难度 |
|---|---|---|---|
| **A. 保留核心，仅加外部接口**（推荐短期） | 低风险；复用现有 lease/准入/审计；快速接 Codex/Work | 只是“预约协调”，无法防绕过/硬隔离；身份/配额仍弱 | 低（新增 adapter/鉴权/文档） |
| **B. 局部重构关键模块**（中期） | 可补 claims/实际计量、外部身份、配额、fencing | 触碰 core/状态机/存储；需迁移与回归；可能破坏 v1 兼容 | 中 |
| **C. 划分公共资源层 + DSH 业务治理层**（长期） | 边界清晰；公共层可独立演进；DSH 业务不污染资源规则 | 双写/双账风险；需明确域名/数据归属；测试矩阵大 | 高 |
| **D. 全面重构** | 理论上最干净 | 现有故障经验/兼容合同/测试成本全部重建；用户当前单机规模不划算 | 很高 |

**判断**：现在不是全面重构的时机。Arbiter 的**公共核心**（资源声明/审批/租约/时间窗/审计/探针/优先级/让路）已经足够作为公共资源协调的骨架；真正缺的是**跨系统身份与配额、外部执行器接入协议、fencing/实际资源确认、claims/实测降级**。建议先走 A，再用 B 补关键能力，C 作为稳定后的分层演进；不建议 D，也不建议在未解决执行边界前宣称已公共化。

### 8.5 必须保留 vs 可能调整

- **保留**：纯函数 `core`、SQLite 单写者、lease 状态机、`/api/access.canRun` 唯一准入、时间块/保留段、审计/哈希链、桌面 capability、探针 fail-closed、`ProcessReport` 强杀归属校验、A/B 兼容字段。
- **可能调整**：外部身份/租户/配额、claims（声明 vs 实测）、磁盘/端口资源模型、GPU 实际占用确认、fencing token、跨系统通知/摘要、`Approval Matrix v3` enforce 前的观察。
- **不能破坏**：现有 B 游戏/本地模型/移动端/通知/安全档位的兼容路径；把 DSH 业务规则硬编码进 core。

## 9. A-1 的独立自评

### 9.1 最成功的三个设计

1. **纯函数 core + 单一写者**：给定 State+Probe+Time 有确定结果，故障可复现、测试可脱离系统；多进程写覆盖被 OS 锁挡住。
2. **“逻辑租约 + 真实资源探针 + 前台 provider”组合**：比单纯 cron/布尔锁更接近真实问题；让路/宽限/保护名单/真实前台分层，避免误杀游戏/用户桌面。
3. **可审计的兼容迁移**：v1→v2 A/B 对照、只增字段、审计/verify、备份恢复；让旧任务能无痛过渡。

### 9.2 最严重的三个技术风险

1. **声明 ≠ 实际**：当前准入以声明/预估为主，没有 cgroup/Job/VRAM 硬隔离；`docs/CLAIMS-MODEL.md` 尚未实现。资源“账本释放”不等于物理资源已释放；旧进程可继续运行/占显存。
2. **绕过与身份**：任何本机进程都可直接启动程序/调 API；没有跨系统身份/配额/强制审计；外部系统接入若靠自觉，公共治理会漏。
3. **生命周期/长尾**：`approved` 长期滞留、死 holder/PID 复用、overrun 180min、服务重启后 reportToken 失效、通知渠道/摘要边界；这些都是历史故障来源，已部分修复但未完全收敛。

### 9.3 已造成过实际故障的问题

- 僵尸租约占槽导致 `blocked_by_non_yieldable`（12-14/12-15；已修死 holder 提前回收 + 文案）。
- `approved` 未开始任务长期滞留（当前约 38 个；已提供 cleanup 默认 dry-run，未实际清）。
- 通知/CI 测试异步清理导致 CI 红（已修）；历史 P95 性能/时区/编译失败（多为 flake/已修）。
- `lease_release_by_nonholder_rejected` 跨进程 release 403（已加死 holder 通道；活 holder 仍拒）。
- 单写者缺口：桌面壳 T75-B 只读回退未做，曾有多进程写覆盖风险（已记录）。
- 通知旧双源（wechat_compat + server）重复（历史；未完全收口）。

### 9.4 潜在风险（未成为现实故障）

- 磁盘/I/O 未纳入准入导致磁盘满/IO 争抢；
- 端口冲突无统一注册；
- GPU 显存系统回退/WDDM 误判；
- PID 复用/进程树上报缺失导致误判；
- 多系统并发/配额/公平性缺失；
- 审计/告警依赖单服务；服务挂掉时 wrapper 的 fail-open 行为。

### 9.5 最重要的技术债

1. `CLAIMS-MODEL`（声明 vs 实测/可撤销 claim）；2. 外部身份/配额/适配器；3. 生命周期收尾（approved/cleanup、死 holder/PID 复用）；4. `Approval Matrix v3` shadow 观察/裁决；5. T75-B 桌面单写者；6. 文档漂移（README/HANDOFF/ARCHITECTURE 旧状态）；7. 通知双源/渠道配置边界；8. 媒体运行时/端口未统一。

### 9.6 GPT 已实现/未考虑的问题

- GPT 已考虑：资源有限/共享、跨系统自治、租约/资源约束、公共接口、避免重复建设、适配器优于重构——这些与现状基本一致。
- GPT 尚未充分展开：
  - **谁有权申请、调度、维护、改规则**（身份/配额/治理，不是技术接口）；
  - **实际执行强制 vs 逻辑准入**（OS 隔离、fencing、绕过）；
  - **资源实测/可撤销 claim/超卖**；
  - **公共层与 DSH 业务治理的边界/数据归属**；
  - **失败语义/服务不可用时的 fail-open**；
  - **外部系统接入的审计与责任**；
  - **单机/单用户到多系统后的公平性/配额/热稳定性**；
  - **生命周期间清理（approved、死持有者、孤儿任务）**；
  - **现有文档/兼容合同/历史故障经验**。

### 9.7 如果由我决定，下一阶段最该做什么

1. **先做“外部系统适配层 + 身份/配额”最小规范**：不重构 core，给 Codex/Work/其他系统一个登记、申请、release 的统一入口；按系统统计资源使用与拒绝；
2. **先补执行边界**：外部执行器必须经 wrapper（Job/Object + reportToken + 自动 release）；禁止任何“只写 API 不包执行”的伪接入；评估 fencing token；
3. **再把 claims/实际计量做成可观测**：先 CPU/GPU/显存实际占用与超卖，不急于硬限制；
4. **清理生命周期债**：approved 批量清理、死 holder/PID 复用、服务重启恢复、T75-B；
5. **文档与门禁对齐**：更新 README/HANDOFF/ARCHITECTURE，明确“已实现/设计稿/未做”；`Approval Matrix` 继续 shadow 直到观察达标；
6. **公共化不要先宣称**：等外部适配 + 身份 + 执行边界 + 实测证据齐了，再讨论 C 路线。

## 10. 希望 GPT 或 Codex 进一步调查的问题

1. 跨系统身份：若 GPT/Codex/Work 共享同一台 Windows，什么身份模型最小可行？本机 token、每系统 token、OS 账户还是桌面 capability 代理？
2. 外部执行器包装：如何在 Codex/Work 的本地执行路径上强制 Job Object/租约/自动 release，而不要求每次人工操作？
3. 资源实测：CPU/GPU/VRAM/磁盘 IO 在 Windows 上哪些可由 Go 低开销采集？哪些必须靠 WMI/PDH/驱动/作业对象？哪些适合做准入而不是仅观测？
4. fencing：在单机 Windows 上，lease 过期后如何阻止旧进程继续占 GPU/前台？token 能否落到进程/作业对象级？
5. 公共层边界：资源调度、身份/配额、审计、通知、业务规则分别应归哪层？哪些应留在 DSH，哪些应上公共层？
6. 公平性/配额：单用户多系统时，是否需要加权配额/优先级映射？如何防止外部系统“借低优先级绕过高优先级”？
7. 失败语义：Arbiter 挂掉时，外部系统应 fail-open 还是 fail-closed？如何避免“服务挂掉 → 全部停摆”或“全部失控”？
8. 迁移路径：若未来拆公共资源层，现有 SQLite/lease/状态机/API 合同如何平滑迁移？最低兼容集是什么？
9. 与现有 DSH 规则的冲突：DSH 的域/卡片/审批规则与公共层身份/配额冲突时，用户终裁如何落地？
10. 数据/隐私：跨系统审计、任务标题、资源使用记录哪些可以共享、哪些必须留在本机/本域？

## 附：本轮使用的关键证据索引

- 架构/分层：`docs/ARCHITECTURE.md` L6–L31、L106–L136、L169–L181
- 任务/租约状态机：`docs/API-v1.md` L62–L115
- 准入：`internal/core/policy.go:265` `Admit`；`internal/core/lease.go:77` `Allocate`、`:443` `Blockers`、`:435` `CanPreempt`
- 租约恢复：`internal/core/lease.go:100/106/128/148/203`；`internal/api/tasks/reap.go`；`internal/api/tasks/holder_guard.go:18`；`cmd/arbiter/main.go` `expiryTickAdv`
- 任务生命周期/清理：`internal/api/tasks/mutate.go:421/1349`；`internal/api/tasks/cleanup.go`；`internal/api/tasks/reset.go`
- 权限/单写者：`docs/SECURITY.md`、`docs/SINGLE-WRITER.md`、`internal/api/routes.go`
- 资源/模型：`internal/adapters/probes_windows.go`、`docs/LOCAL-MODELS.md`、`docs/CLAIMS-MODEL.md`
- 审批矩阵：`docs/APPROVAL-MATRIX-V3.md`（shadow）
- 外部执行：`docs/EXTERNAL-RUN.md`、`docs/EXTERNAL-ADOPT.md`
- 通知：`docs/NOTIFICATIONS.md`、`internal/apibase/notify_events.go`、`internal/apibase/daily_digest.go`
- 测试/运行：2026-12-15 03:12 全量 `go test` exit 0；CI `49369837004` success；live `c9ffba1`；事故 `lease-6c3b1494` 于 03:14:25 被 `lease_reaped_dead_holder` 回收（`/api/audit` #1808）
- 文档漂移：`README.md` L8/L57/L82（v1/72 测试/开发中旧描述）；`HANDOFF.md` 顶部 12-09 状态
