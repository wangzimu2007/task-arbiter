# 边界验证（T74）：睡眠/唤醒、系统时钟跳变、时区变更、RDP/多会话

> 一句话：本项目大量时间事实是**墙钟**（租约 `expiresAt`、规则 `lastFiredAt`、签到
> 窗口、备份文件名、审计 `at`）。T74 把「机器睡眠、NTP 校时/手工改时间、运行中改
> 时区、session 0 + RDP 多会话」这些边界逐个验证了一遍，修了 3 个会实际出错的点
> （时钟跳变误判租约过期/永不过期、回拨后规则重复触发、回拨后新备份被保留策略当场
> 删掉），其余行为固化成测试并写明预期。以下「实测」全部来自单元/集成测试
> （可注入时钟，不真睡眠、不真改系统时间、不动真实会话）。

- 代码：`internal/clockguard/`（新）、`internal/core/lease.go`（`RebaseLeaseDeadlines`）、
  `cmd/arbiter/main.go`（60s tick 接线 + 启动时区日志）、`internal/backup/backup.go`
  （`RetainExcept`）、`internal/ruleengine/engine.go`（回拨冷却防护）。
- 测试：`internal/boundary/`（跨包场景）、`internal/clockguard/*_test.go`、
  `internal/core/lease_rebase_test.go`、`internal/backup/boundary_test.go`、
  `internal/apibase/boundary_rdp_test.go`、`internal/apibase/boundary_time_test.go`、
  `cmd/arbiter/clock_jump_test.go`、`internal/api/boundary_uptime_test.go`。
- 审计事件：新增 `clock_jump`（见 `docs/AUDIT-LOG.md`）。

## 1. 时间事实一览与防护策略

| 时间事实 | 落点 / 格式 | 语义 | 跳变处理 |
|---|---|---|---|
| 租约截止 `expiresAt` | 库内 `core.Time`，本地 naive 时间戳（无时区、无单调读数） | **真实流逝时间**（TTL） | 检测到跳变时按跳变量平移（`core.RebaseLeaseDeadlines`） |
| 过期宽限基准 `expiredAt` | 同上 | 真实流逝时间 | 随 `expiresAt` 一起平移（否则宽限期被拉长/缩短） |
| 规则 `lastFiredAt` / 冷却 | 同上 | 墙钟日历语义 + 冷却秒数 | 回拨时 `now` 早于 `lastFiredAt` → 保守阻断（防重复触发）；前跳漏掉的分钟不补 |
| 签到窗口 / 课表块 | 设置里的 `HH:MM` + 星期；按「传入时间的时区字段」判定 | 墙钟日历 | 跳变后按新墙钟重新判定（窗口可能提前结束/重新打开，见 §3） |
| 备份文件名 | `arbiter-YYYYMMDD-HHMMSS[-N].db`（墙钟） | 墙钟 + 防冲突后缀 | 同秒/回拨都用 `-2/-3` 后缀防覆盖；本轮刚创建的快照不被保留策略误删 |
| 审计 `events.at` | 本地 naive 时间戳 | 当时墙上显示的时刻 | **历史不重写**；跳变本身写 `clock_jump` 供追溯 |
| 实测耗时（duration） | CSV：起止墙钟 + `actualMin` | 墙钟差（含睡眠） | 生产释放路径已把负值钳成 0 |
| uptime | `CurTime() - StartedAt` | 墙钟差 | 对外钳成 ≥0（health/metrics） |
| 导出/迁移时间戳 | `migrations` 的 UTC 秒级戳 | 一次性 | 同秒冲突由调用方/唯一路径处理，非高风险 |

时钟来源事实（决定「睡眠」不会被误报成「跳变」）：

- 生产用 `time.Now()`。Go 的 `time.Time` 同时带墙钟与单调读数；`time.Since(start)`
  用单调读数，不随 NTP 跳变。
- **Windows**：Go 的单调读数取自 `KUSER_SHARED_DATA` 的 interrupt time，**包含待机/
  休眠时间**；睡眠 2h 后墙钟与单调时钟都前进 2h，漂移≈0 → 不会被判成跳变，租约
  TTL 在睡眠期间照常消耗（符合用户对“墙钟时间”的预期）。
- **Linux**：`CLOCK_MONOTONIC` 不含待机时间，睡眠会表现为「墙钟比单调时钟多走」。
  本项目主目标是 Windows 服务；非 Windows 上该信号只能当「疑似跳变/睡眠」提示，
  文档如实标注（见 §7 缺口）。

## 2. 睡眠/唤醒

测试口径：**不真睡眠**，用注入的 `now` 模拟「下一次 tick 看到的时间已过去 30min/2h」
（Windows 上墙钟与单调时钟同步前进，等价于真实睡眠）。用例见
`internal/boundary/sleep_test.go`。

| 场景 | 预期 | 实测 | 结论 |
|---|---|---|---|
| 60min TTL 租约，睡 30min 后 tick | 未到期、不变化 | `MarkExpired` 无变化 | ✅ |
| 再睡 2h（累计越过 TTL） | 标过期（仍占槽；下一 tick 若进程已死则释放） | 标过期且写 `expiredAt` | ✅ |
| 宽限期内、持有进程还活着/未知 | 保留 | 保留 | ✅ |
| 未到期但 holder 已死 | acquire 前/60s tick 提前回收；root 活着则保留 | `ReapDeadHolders` 测试 | ✅ |
| 过期后 holder 死、root 活 | 按仍有工作负载保留到宽限结束；之后转 `overrun`（180min 硬上限不变）；root 也死才释放 | `TestMarkExpiredRootAliveProtection` | ✅ |
| PID 查询失败/拒绝访问 | 视为**未知→按存活**，不提前回收、不标死、不放行 dead-holder release；只有明确不存在才 Dead | `TestClassifyOpenProcessError` / `PIDState` | ✅ |
| 宽限期按 TTL 分级 | `clamp(2×TTL, 5m, 60m)`；holder 明确死亡且 root 无/也明确死亡才下一 tick 释放（root 活或未知不早释） | `LeaseGrace` / `TestMarkExpiredRootAliveProtection` | ✅ |
| 宽限期内、持有进程已死且 root 也死 | 释放槽位，不等宽限 | 下一 tick 从列表移除 | ✅（`TestMarkExpired` 3b） |
| 宽限期后 holder 或 root 还活着 | 转 `overrun`、保留（不杀） | 转 overrun | ✅ |
| 宽限期后进程已死 | 释放槽位 | 从列表移除 | ✅ |
| 睡醒后对已过期租约续租 | `lease_expired` 拒绝 | `Renew` 返回错误 | ✅ |
| 窗口 07:20–07:40，10:00 睡到 12:00 醒来 | 窗口已过；不得凭空补签 | `CurrentSignin=nil`；超 30min 宽限的 `MarkSigninDone` 返回 nil | ✅ |
| 窗口结束 10min 后醒来（07:50） | 宽限内允许补签、日期记当天 | 记录 `2026-12-02` 并生效 | ✅ |
| 09:00–11:30 保留段，睡到 12:30 | 醒来按空闲 | `PolicyAt` 返回 free | ✅ |
| At 10:00 规则，10:00 前入睡、10:30 醒 | 不补触发；下次触发次日 10:00 | `Advance` 不触发；`NextFire` = 次日 10:00 | ✅（墙钟语义，漏了就漏了） |
| cron 同一分钟多次 tick（睡醒补偿轮询） | 只触发一次 | `sameMinute` 去重，`FireCount` 不变 | ✅ |
| 睡 2h 后释放任务 | 实测耗时=墙钟差（含睡眠） | CSV `actualMin=120`，读回正常 | ✅（预期语义，不是 bug） |

**CPU 槽位与时间的关系。** 发租时按任务声明时长确定 `cpuSlotExempt`。续租、睡眠或时钟校正
不会改变标记。旧租约缺少标记时按原声明计数，不能从剩余时间推断豁免。任务仍占一份并发名额。
详见 [API 的 CPU 短任务规则](API-v1.md) 和 [排程预测资源模型](SCHEDULE-FORECAST.md)。

## 3. 系统时钟跳变（NTP 校时 / 手工改时间）

实现：`internal/clockguard` 每次 60s tick 比较「墙钟增量 − 单调时钟增量」；
`|漂移| ≥ 2s` 判为跳变，重新锚定后返回 `Jump{Delta, Forward}`；单调读数回退标
`Reset`（不给 Delta）。`cmd/arbiter` 的 `expiryTickAdv` 收到跳变后：

1. 先 `core.RebaseLeaseDeadlinesIf(st.Leases, Delta, eligible)` 平移租约截止/宽限基准；
   `eligible` 只放行**上一轮 tick 已经见过**的租约（它们一定创建于本次跳变之前）——
   跳变被检测到之前新建的租约截止时间已是新墙钟纪元，不能再平移（向后跳变会把它们
   误移成“已过期”）；
2. 再走原有 `MarkExpired`（过期→宽限→overrun/释放）；
3. 写 `clock_jump` 审计（`at/deltaSec/direction/reset/leaseDeadlinesRebased`）并打日志。

| 场景 | 修复前 | 修复后 | 证据 |
|---|---|---|---|
| 租约还有 30min，NTP 前跳 +2h | 立刻判过期（持有者失去续租/上报能力） | 截止时间前移 2h，不判过期 | `core/lease_rebase_test.go`、`cmd/arbiter/clock_jump_test.go` |
| 租约实际已到期，墙钟回拨 -2h | 显示“还有 90min”，槽位最长被多占 2h | 截止时间后移，正确判过期；死进程下一 tick 释放，活进程等宽限 | 同上 |
| 前跳越过规则触发分钟 | 漏触发（不补） | **保持不变**：墙钟日历语义；`NextFire` 如实指向次日 | `internal/boundary/clockjump_test.go` |
| 回拨后规则在极短真实时间内重复触发 | `sameMinute` 挡不住不同分钟（如每 15 分钟规则） | `CooldownOK`：`now` 早于 `lastFiredAt` 时阻断，墙钟追上后恢复 | `ruleengine.CooldownOK` + `internal/boundary/clockjump_test.go` |
| 回拨后同一墙钟分钟再次到达 | 同分钟去重，不重复 | 不变（仍去重） | 同上 |
| 跨午夜回拨重新打开昨天签到窗口 | 会再拦人（固有限制） | 保持不变，写明限制；`clock_jump` 审计可查 | 同上 |
| 回拨后备份文件名时间戳变小 | 保留策略把新快照当“最旧”当场删掉 | `RetainExcept` 保护本轮刚创建的那份（本轮多留 1 份） | `internal/backup/boundary_test.go` |
| 同秒多次备份 | — | `-2/-3` 后缀，不覆盖 | 同上 |
| 前后跳变后备份间隔判断 | 回拨后 `now-last<0` 会立即再拍/反复拍 | 视为“刚备份过”跳过；前跳到点正常拍 | 同上 |
| 回拨后 uptime | 可能为负数 | health/metrics 对外钳 0 | `internal/api/boundary_uptime_test.go` |
| 回拨后审计时间戳 | 历史事件可能被改写 | 历史不改写；新事件用新墙钟 | `internal/apibase/boundary_time_test.go` |

阈值说明：2s 以下视为正常 NTP slew/精度误差，只重新锚定不写审计——避免每 60s 一条
噪音。检测粒度 = tick 间隔（60s），±2s 内的跳变对租约 TTL（分钟级）无可见影响。

## 4. 时区变更（进程运行中改系统时区）

平台事实（Go 标准库实现，已核对 `E:\Go\go\src\time\zoneinfo.go` / `zoneinfo_windows.go`）：
`time.Local` 由 `sync.Once` 调 `initLocal()` 初始化一次，Windows 上只读一次
`GetTimeZoneInformation`。因此**进程运行中改系统时区不会被已运行进程感知**：它继续
按启动时缓存的时区解释墙钟。

| 场景 | 预期 | 实测 | 结论 |
|---|---|---|---|
| 启动时记录生效时区 | 日志可见时区名 + UTC 偏移 | `runServeWithDB` 打印 `本机时区：CST（UTC+08:00）…` | ✅（新增） |
| 无时区时间戳解析 | 按解析那一刻的 `time.Local` | `core.Time.UnmarshalJSON` 按 Local 解析 | ✅ |
| 已解析的历史时间 | 不随 `time.Local` 变化 | Location 保持、格式化稳定 | ✅ |
| 同一瞬间换时区表示 | 09:00–11:00 窗口判定整体平移 1h | +8 的 10:00 命中；+9 的 11:00 不命中 | ✅（`internal/boundary/timezone_test.go`） |
| 签到日期键 | 取 now 时区字段 → 换时区可能跨天 | 同瞬间 +8=12-02 / -8=12-01 | ✅（写明风险） |
| `settings.timezone` | **不参与调度**（只用于 ICS 提示） | 改它不改变签到窗口判定 | ✅（现状，已注明） |

**结论与操作建议（写进运维口径）：时区以系统为准；在服务运行期间修改系统时区后，
必须重启服务才会生效（否则时间表/签到窗口仍按旧时区计算，与用户看到的墙钟错位）。
当天签到在大幅时区变更后可能被当成“另一天”，需要人工核对。**

## 5. RDP / 多会话（服务 session 0 + 桌面 session 1）

| 事实 | 位置 | session 0（LocalSystem 服务） | session 1 / RDP（交互用户） |
|---|---|---|---|
| capability | `%PROGRAMDATA%\arbiter\desktop-cap.txt` 首选，`%LOCALAPPDATA%` 回落 | 系统 profile 的 LOCALAPPDATA **用户读不到**，所以首选必须是 ProgramData | 读到同一份 ProgramData（机器级共享，**设计如此**） |
| 桌面 exe pin | `%PROGRAMDATA%\arbiter\desktop-exe.json` 首选，`%LOCALAPPDATA%` 回落 | 同上 | 同上 |
| 服务地址公布 | `service-addr.json` 三级回落（ProgramData → LOCALAPPDATA → 数据目录） | 写 ProgramData | 读 ProgramData |
| 局域网令牌副本 | `%PROGRAMDATA%\arbiter\lan-token.txt` | 写 | 读（同一份） |

身份校验（`X-Arbiter-Client: desktop` + capability + 调用方 PID 反查 + 镜像路径/哈希
pin）在 RDP 会话下的行为（`internal/apibase/boundary_rdp_test.go`，用假
`PROGRAMDATA`/`LOCALAPPDATA` + 注入 PID/镜像路径模拟）：

| 场景 | 预期 | 实测 |
|---|---|---|
| 同一安装路径的桌面壳，控制台 vs RDP 两个会话（不同源端口） | 都通过 | `ok`（两次） |
| 另一个用户把同名 exe 拷到自己的目录运行 | 路径不匹配 → 拒 | `image_path_mismatch` |
| 部署漏收紧 ACL（pin 目标可被非管理员写） | 即使哈希一致也拒 | `image_writable` |
| 服务端口未知（启动早期/注入缺失） | 拒（不能盲信） | `listen_port_unknown` |
| 进程内调用（本地库模式，源端口 0） | 可信（无网络伪造可能） | `in_process` |
| 普通本机读（脚本/CLI，无桌面标记） | 不走身份层 | `not_desktop` |
| pin 只在 user A 的 `%LOCALAPPDATA%`，user B 登录 | B 必须 fail-closed，不能串到 A 的目录 | ✅ 读不到 → 拒 |
| 无 ProgramData 时两个用户各自跑 serve | capability 各自落在自己用户目录，互不干扰 | ✅ 路径不同 |

多用户「串号」结论：**机器级文件（capability/pin/service-addr/lan-token）是共享的，
这是 LocalSystem 服务 + 交互用户的唯一可行形态**；per-user 回落路径按用户隔离，
指错用户只会 fail-closed（找不到 pin 就拒），不会读到别人的副本。安全边界仍是
「能运行安装目录里的桌面 exe 的本机用户」——多用户机器上这等价于“本机交互用户可信”，
与 `docs/DESKTOP.md` 的威胁模型一致。

## 6. 长时间运行后的时间计算

| 场景 | 预期 | 实测 |
|---|---|---|
| 睡眠 2h 后释放任务 | 实测耗时含睡眠（用户感知的墙钟耗时） | CSV 读回 120min ✅ |
| 回拨导致负耗时 | 不写负值（钳 0）；读取侧把负 actualMin 当坏行跳过 | ✅ |
| 30 天留存，墙钟回拨 30 天 | 不裁剪 | ✅ |
| 30 天留存，墙钟前跳 400 天 | 按墙钟全部超期被裁（墙钟语义；NTP 不会跳这个量级） | ✅（写明风险） |
| 回拨后 uptime | 对外 ≥0 | ✅ |
| 回拨后审计历史 | 不改写 | ✅ |
| 秒级时间戳冲突（备份/导出） | 唯一路径 + 后缀，不覆盖 | ✅ |

## 7. 未覆盖 / 缺口（如实列出）

1. **真实睡眠/唤醒未做**：没有真的让机器待机（会打断其它会话；任务书也明确要求用
   可注入时钟模拟）。Windows 上 Go 单调读数含睡眠时间这一点来自标准库实现与平台
   文档，未在本机做真机待机采样。
2. **真实 RDP / 真实 session 0 未做**：需要服务以 LocalSystem 安装运行 + 两个真实
   RDP 会话；本机没有可用的第二会话环境，且任务边界不允许动真实服务。身份校验用
   注入依赖 + 假路径模拟；**跨会话 `QueryFullProcessImageNameW` / 受保护进程句柄权限
   未验证**（T66 专用服务账号形态下需真机补测）。
3. **真实系统时区变更未做**（需要管理员权限且会影响本机其它程序，任务边界禁止）。
   时区行为用单元测试验证「按传入时间时区判定」+ Go 源码事实（`sync.Once` 缓存）。
4. **非 Windows 平台**：单调读数不含待机时间，睡眠会被测成跳变；本项目主目标是
   Windows 服务，非 Windows 只作为开发/测试环境。
5. **大幅前跳（快照恢复/虚拟化回滚）**：审计/备份/留存都按墙钟语义处理，可能一次
   性裁掉“旧”记录、跳过触发分钟；已用 `clock_jump` 审计留痕，但不做自动补偿。
6. **跳变前不到一个 tick 内新建的租约**：无法从落库数据判断它属于旧/新墙钟纪元，
   `leaseClockTracker` 保守跳过（`docs` 本节 §3）；服务重启后第一轮 tick 的跳变也
   不平移租约（seen 为空）。这类残余窗口 ≤60s，概率极低；极端情况下该租约 TTL 仍会
   受一次跳变影响。
7. **多用户下的“同机用户可信”边界**：能运行安装目录桌面 exe 的本机用户可通过身份
   校验（与 `docs/DESKTOP.md` 现有威胁模型一致，不是本次引入）。

## 8. 复跑

```powershell
# 边界场景（含时间/时区模拟）
go test -count=1 ./internal/boundary/ ./internal/clockguard/ ./internal/core/ ./internal/ruleengine/
go test -count=1 ./internal/backup/ ./internal/apibase/ ./internal/api/ ./cmd/arbiter/
```

`internal/boundary` 是**独立测试包**（会临时改写 `time.Local`），与业务包的并行测试
互不影响。
