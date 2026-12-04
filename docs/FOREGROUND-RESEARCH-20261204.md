# 前台检测 / takeover / handoff 调研（2026-12-04）

> 目的：为 task-arbiter 的“用户手动调完 → 模型接管同一游戏/窗口”设计做技术选型。
> 本文是调研结论，不是已实现接口的承诺；当前已实现部分见 `FOREGROUND-TAKEOVER.md`。

## 结论摘要

1. **Session 0 服务不能直接读用户前台**，这不是实现细节，而是 Windows 的受支持边界。服务侧必须有一个用户会话代理；当前“桌面端 reporter”可用，但不应作为长期唯一方案。
2. **推荐每登录会话一个隐藏 agent**：LocalSystem 服务用 `WTSQueryUserToken` + `CreateProcessAsUser` 启动；agent 用 `SetWinEventHook(EVENT_SYSTEM_FOREGROUND)` + 心跳 + 按需采样；经带安全描述符的命名管道回传。
3. **当前“原子替换租约”只是简化 handoff**，对“用户手动开的游戏、没有旧 lease”足够；对“旧自动化 holder 还在驱动”不够，需要两阶段 handoff + yield-ack + reservation。
4. **审批与让出确认是两件事**：模型只能发起请求，不能批准；普通 automated holder 必须有独立的让出确认，不能把“没响应”当成“已停”。
5. **fencing token 不是银弹**：只有当所有自动化输入都经过可校验的网关，fence 才能真正防双驱动；否则只能检测、告警、交给用户裁决，不能宣称物理上只有一个控制器。
6. **不要引入分布式共识**：单机单写者 + 原子状态 + 单调计数已经足够；Redlock/ZooKeeper/etcd 是过度设计。

## 1. 用户会话 provider

### 当前实现

`desktop` 进程每秒采样真实前台并 POST `/api/foreground/report`；服务保存 5s TTL 内存快照。实测可用，但依赖桌面 UI 进程运行。

### 推荐

**服务 + 每会话隐藏 agent**

- 服务：`WTSEnumerateSessions` / `WTSGetActiveConsoleSessionId`；接收 `SERVICE_CONTROL_SESSIONCHANGE`；
- 启动：`WTSQueryUserToken` + `CreateProcessAsUser`，`lpDesktop = "winsta0\\default"`，用户环境块，关闭继承句柄；
- agent：无可见 UI，消息循环线程安装 `SetWinEventHook`；心跳 1s；acquire 时 sample-now；
- IPC：每会话命名管道，显式 DACL + logon SID + `PIPE_REJECT_REMOTE_CLIENTS` + `FILE_FLAG_FIRST_PIPE_INSTANCE`；
- 服务校验：`GetNamedPipeClientSessionId` + `ImpersonateNamedPipeClient` 的令牌 SID/会话 + 启动 nonce + 镜像路径；
- 降级：agent 缺失/心跳超时 → `UNKNOWN`，前台任务拒绝；不是 free。

**备选**：登录计划任务（`TASK_LOGON_INTERACTIVE_TOKEN`）或 HKLM Run 键；比服务拉起简单，但缺少统一监督/重试。

**不要做**：Wails 窗口 tick 采前台；服务直接 `OpenInputDesktop`；给 agent 提权（中完整性更稳，读不到的提权进程信息由 SYSTEM 侧补全）。

### 关键证据

- 微软 Interactive Services：服务不能直接与用户交互，推荐隐藏 GUI + IPC；多用户可用每会话 Run 键。https://learn.microsoft.com/en-us/windows/win32/services/interactive-services
- `WTSQueryUserToken`：必须 LocalSystem + `SE_TCB_NAME`。https://learn.microsoft.com/en-us/windows/win32/api/wtsapi32/nf-wtsapi32-wtsqueryusertoken
- `GetLastInputInfo` 只对调用会话有效、tick 不保证递增。https://learn.microsoft.com/en-us/windows/win32/api/winuser/nf-winuser-getlastinputinfo
- Chromium 用 `WTSSessionInfoEx.SessionFlags` 判断锁屏。https://chromium.googlesource.com/chromium/src/+/d6ecd7f19f0e6afee661589a11deb780af705c64/ui/base/win/lock_state.cc
- WireGuard Windows 服务的每会话 UI 进程启动/重试模式（独立生产实现）。https://github.com/WireGuard/wireguard-windows/blob/master/manager/service.go

## 2. 锁屏 / UAC / 空闲

- 锁屏：服务侧 `WTSINFOEX_LEVEL1_W.SessionFlags`（`WTS_SESSIONSTATE_LOCK`）；Win7/2008R2 语义反转，需版本处理。
- UAC/安全桌面：`OpenInputDesktop` 返回的桌面不是 `Default`；锁屏标志不会因 UAC 改变，必须单独识别。
- 空闲：agent 侧 `GetLastInputInfo` 只作启发式；服务侧可读 `WTSINFOEX.LastInputTime` 做交叉校验，但有“恒为 0/常量”的社区报告，不能当唯一依据。
- 状态：`userPresence` 与 `desktopUsability` 分开；`LOCKED`、`SECURE_DESKTOP`、`NO_AGENT` 都拒绝前台任务，不归为 free。

## 3. Handoff / takeover

### 当前实现的问题

当前 `handoffFromTaskId` 在同一个状态事务里移除旧租约、旧任务 `done`、签发新租约：

- 优点：无重启、无游戏重启、最多一条租约；
- 不足：旧 holder 是否已经停手没有确认；如果旧自动化仍在 `SendInput`，会双驱动。

### 推荐状态机

`idle → active → requested → approved → reserved → yield_acked → committed`

- `requested`：模型发请求，旧租约不动；
- `approved`：仅用户渠道批准，签发一次性 grant；旧租约标 pending；
- `reserved`：grant 被消费，只有匹配 taskId 能提交；旧 holder 收到 yield 请求；
- `yield_acked`：旧 holder 带 leaseSecret 确认已停；或进程已消失可推定；
- `committed`：旧租约释放、新租约 active、fence+1；
- 超时：`stale`，新任务 blocked；用户可 `force`（风险接受）或 `cancel`；不自动杀进程。

**建议单独 `/api/handoff`**，不要给 `/api/acquire` 加隐式抢占：acquire 是两方一步幂等；handoff 是三方、两个提交点、审批状态需要跨请求存活。

**审批**：模型只能 request；approve 端点只允许用户渠道/桌面 capability，不放进模型 MCP 工具面。一次性 grant 绑定 `taskId + targetPid + creationTime + sessionId + hwnd + fence`，短 TTL。可加“同 target 10 分钟 relay 窗口”，但目标身份/用户输入/模型会话变化即撤销。

**holder 身份**：`leaseSecret` + `(pid, creationTime, sessionId)`；不要用 PID 单独作身份，不要用 ParentPID 授权；release 必须 secret；renew 必须进程存活；进程消失可凭 secret release，但不可 renew。

**fencing**：每个 target 单调 `fence`，commit 时 +1；所有输入批次经过网关校验 fence。做不到“所有输入走网关”，就只能检测双驱动并告警，不要宣称防止。

### 关键证据

- Kubernetes Lease/协调选主：`resourceVersion` 乐观并发、renew 间隔 `leaseDuration/2`。https://kubernetes.io/docs/concepts/cluster-administration/coordinated-leader-election/
- Kleppmann：锁服务不能阻止被暂停的旧进程，必须由资源端校验 fencing token。https://martin.kleppmann.com/2016/02/08/how-to-do-distributed-locking.html
- Kubernetes Drain：先禁止新消费者，再优雅退出旧 holder。https://kubernetes.io/docs/tasks/administer-cluster/safely-drain-node/
- Kubernetes `validationActions: Audit | Warn | Deny`：holder 校验从审计到强制的迁移范本。https://kubernetes.io/docs/reference/access-authn-authz/validating-admission-policy/
- MCP Elicitation：用户三态 accept/decline/cancel，审批不得只绑 sessionId。https://modelcontextprotocol.io/specification/2025-11-25/client/elicitation
- OWASP LLM06 Excessive Agency：高风险动作在下游系统审批，模型不能自批。https://genai.owasp.org/llmrisk/llm062025-excessive-agency/
- `AllowSetForegroundWindow`：一次性、按 PID、用户下一次输入即失效。https://learn.microsoft.com/en-us/windows/win32/api/winuser/nf-winuser-allowsetforegroundwindow

## 4. 与当前实现的差距

| 能力 | 当前 | 目标 |
|---|---|---|
| provider 独立性 | 依赖桌面 UI | 每会话隐藏 agent |
| 锁屏/UAC | 未接入 | WTSINFOEX + OpenInputDesktop |
| takeover 审批 | manual 任务授权 | 独立 request/approve，模型无 approve |
| handoff 双驱动 | 原子替换，无旧 holder ack | 两阶段 + yield-ack + reservation |
| holder 身份 | release 越权只审计 | leaseSecret + 进程身份，audit→warn→enforce |
| fencing | 无 | 单调 fence + 输入网关注入 |
| 前台失败降级 | unknown fail-closed | 保持，并区分 LOCKED/UAC/NO_AGENT |

## 5. 建议顺序

**P0（先保证正确性/安全）**

1. holder proof（secret + pid/creationTime/session）覆盖 release/renew/yield-ack；
2. 锁屏/UAC 状态接入，前台任务明确拒绝；
3. `/api/handoff` 两阶段 + 用户审批，模型无 approve；
4. 旧 holder yield-ack 或 stale 用户裁决，不自动杀。

**P1（体验/独立性）**

5. 每会话隐藏 agent + 命名管道，替代桌面 UI reporter；
6. 同 target relay 窗口 + 前台变化撤销；
7. 双驱动检测/告警、审批 UI 显示窗口标题/镜像/creationTime；
8. 输入网关 + fence 校验（需先盘点所有模型输入通道）。

**不做**

- 分布式共识/Redlock/ZooKeeper/etcd；
- 自动 `TerminateProcess`；
- 用 PID/ParentPID 单独做身份；
- 把 approve 放进模型可调用工具；
- 宣称 fence 能防住所有双驱动（做不到时只做检测）。

## 6. 置信度与未决

- 高：Session 0 不可直接读用户前台；WTSQueryUserToken 前提；命名管道/会话校验优于回环 HTTP；K8s 租约/乐观并发；holder 身份需绑进程创建时间；unknown 不能当 free。
- 中：WTSQueryUserToken 在所有机器稳定成功（需 fallback）；`LastInputTime` 可靠性；提权进程标题/路径可读性；输入网关能否覆盖全部模型通道。
- 未决：是否接受“审批是用户手势 + 审计”的规程级保证，还是用独立 OS 用户/Windows Hello 提高；RDP/多会话语义；relay 窗口长度与默认策略。
