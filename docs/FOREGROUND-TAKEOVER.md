# 真实前台 / takeover / handoff（P0-P1）

## 为什么需要

服务运行在 Session 0，`GetForegroundWindow` 看不到用户 Session 1。旧准入把“游戏进程存在”当成“前台被占”，导致用户自己开着游戏、无 lease 时自动化也拿不到租约。

P0 起：

- **桌面端**每秒采集用户会话真实前台（PID/进程/标题/会话），上报 `/api/foreground/report`；
- 服务保存 5s TTL 内存快照，不写 SQLite；
- 准入区分“游戏进程在跑（detected）”与“真实前台被用户占用”；
- 真实前台/未知前台默认 fail-closed，返回 `code`；例外：`Locked=true` 或 `IdleSec>=300`（userAway）时计划任务可放行；
- 显式 `foregroundIntent=takeover` 接管已存在窗口；
- `handoffFromTaskId` 可把旧 manual 租约原子移交给新任务。

## 用法

### 1. 模型接管用户已打开的游戏

```powershell
powershell -NoProfile -File .\scripts\arbiter-run.ps1 `
  -Title "接管原神" `
  -Command "C:\path\to\game-driver.exe" `
  -Resources foreground,gpu,cpu `
  -ForegroundIntent takeover -TargetPid 23456
```

或已有脚本：

```powershell
# wrap-task 会因 takeover 把任务标 manual
...
-ForegroundIntent takeover -TargetPid 23456
```

要求：任务必须是 `manual=true`（`arbiter-run` 自动如此；`wrap-task` 在 takeover 时自动置 manual）。这样后台定时任务不能自批抢前台。

### 2. 用户调试任务结束，交给模型（active lease）

```powershell
# 旧任务/租约是 manual 前台任务；新任务带 handoffFromTaskId
powershell -NoProfile -File .\scripts\arbiter-run.ps1 `
  -Title "模型接力" `
  -Command "C:\path\to\automation.ps1" `
  -Resources foreground,gpu,cpu `
  -ForegroundIntent takeover -TargetPid 23456 `
  -HandoffFromTaskId task-old
```

服务在同一个状态事务里：移除旧租约 → 旧任务 `done(lastResult=handoff)` → 签发新租约；不杀旧进程，旧 watcher 重复 release 幂等。

### 3. 领养已运行进程

```powershell
powershell -NoProfile -File .\scripts\arbiter-adopt.ps1 `
  -ProcessId 23456 -Resources cpu -Title "领养"
```

租约会记录 `targetPid`；已领养 PID 拒绝重复领养。

## 错误码

响应保留 `error=resource_busy`（旧客户端），新增 `code`：

- `foreground_user_playing`：真实前台是用户在玩的游戏；
- `foreground_user_other`：真实前台是用户其他窗口；
- `foreground_probe_unavailable`：provider 缺失/过期且检测到游戏进程；若同时 `Locked=true` 或空闲 ≥300s，走 userAway 放行；
- `takeover_approval_required`：takeover 但任务不是 manual；
- `target_identity_mismatch`：targetPid 与真实前台不一致；
- `foreground_other_task`：handoff 来源不存在/非 manual。

`wrap-task` 已把这些 `code` 当确定性拒绝，不会 10 分钟后 fail-open。

## 验收

- 游戏进程存在但最小化/后台，且无真实前台事实：不再仅凭进程名拒绝；
- 游戏真实前台、无 lease、普通 acquire：409 `foreground_user_playing`；
- manual + takeover + 正确 targetPid：200，无游戏/服务重启；
- 旧 manual lease + handoff：只保留一条 foreground lease，旧任务 done；
- provider 缺失且游戏进程存在、且未锁屏/未空闲：409 `foreground_probe_unavailable`，不静默放行；锁屏/空闲时按 userAway 放行；
- `wrap-task` 收到新 code 立即拒绝。

## 已知限制

- 桌面端必须运行才能提供真实前台；桌面退出后服务属于 unknown，前台任务 fail-closed。
- takeover 首版只允许 `manual` 任务；没有独立桌面“批准”弹窗（manual 本身就是用户授权）。
- handoff 是显式、原子的租约替换；旧进程不会被杀；若旧自动化仍在驱动游戏，用户应先停止它。
- release/renew/delete 越权已强制拦截（T1）：能反查 callerPID 且与 holderPid 不同 → 403 `not_lease_holder`；桌面身份豁免；反查不到 PID 时要求 per-lease `reportToken`，否则 403。
- 没有 per-process GPU VRAM 限额；前台/窗口所有权只覆盖 arbiter 能仲裁的租约。
- `inputDesktopLocked()` 打不开输入桌面即按锁定处理，UAC 安全桌面/权限降级可能被误判为“用户离开”；当前无可见用户窗口，风险低，后续可用 WTS 锁屏标志区分。
## 实机验证（2026-12-04 08:42，部署后）

- 服务 pid 42336；桌面安装 sha `996C898C3735AF9F`；provider 状态：
  `known=true, pid=43096, process=arbiter.exe, title="任务仲裁 · task-arbiter", sessionId=1`。
- 普通 manual 前台 acquire → 409 `code=foreground_user_other`（不再只报笼统 resource_busy）。
- manual + `foregroundIntent=takeover` + 正确 `targetPid` → 200，租约 `targetPid=43096`、`foregroundMode=takeover`。
- 旧 manual 租约 + 新 manual 任务 `handoffFromTaskId` → 200；最终 `leases=1`，旧任务 `done(lastResult=handoff)`，无重启。
- `arbiter-adopt` targetPid 实测：领养 ping → `durationSec=4` 自动 release，leases 回 0。
- provider 上报后 `/api/state.ledger.foreground` 不再把“进程存在”当 busy；detected/foreground 字段分开。
- 24h soak 已按新服务重启：`deploy-artifacts/soak-24h-20261204-084244`。