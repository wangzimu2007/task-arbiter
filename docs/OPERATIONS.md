# 运维手册

> 面向"每天要用它"的人。设计文档看 `ARCHITECTURE.md`，切换看 `SWITCHOVER-PLAN.md`。

## 1. 日常检查（30 秒）

```powershell
# v1（生产）
Invoke-RestMethod http://127.0.0.1:8787/api/health
Invoke-RestMethod http://127.0.0.1:8787/api/state | Select-Object mode, currentWeek

# v2（并行观察中）
Invoke-RestMethod http://127.0.0.1:8788/api/state | Select-Object mode, currentWeek
```

三个关键值：

| 字段 | 正常 | 异常含义 |
|---|---|---|
| `mode` | `available` / `reserved` | 与你的时间表不符 → 看 `currentReserved` / `currentAway` |
| `ledger.vram.freeRealGB` | 接近 `total - used` | 明显偏小 → 有令牌（借出未还）没销账 |
| `ledger.vram.ok` | `true` | `false` → GPU 探针挂了，准入会 fail-closed |

## 2. 路径与端口

| 项 | v1 | v2 |
|---|---|---|
| 服务端口 | 8787 | 8788（并行观察用；切换时改成 8787） |
| 数据 | `D:\AI\task-arbiter\data\state.json` | `E:\task-arbiter-v2\data\arbiter.db` |
| 日志 | `D:\AI\task-arbiter\logs\` | `E:\task-arbiter-v2\logs\` |
| 启动 | `start-arbiter.ps1` | `bin\arbiter.exe serve` 或桌面 exe |

**不要两个进程写同一个 .db**。并行时用不同的 `-db` 或环境变量 `ARBITER_DB`。

v2 的 `serve` / `service run` 启动前会抢 `<库路径>.lock`（操作系统内核级排他）：
同一个库第二个写者会被**拒绝启动**；进程崩溃/被强杀时由操作系统自动释放锁，
残留的锁文件没有锁效应、不需要手工清理。规则与平台边界见 `docs/SINGLE-WRITER.md`；
`busy_timeout(5000)` 让短写冲突先等 5 秒而不是立刻报错。桌面壳的只读回退
（T75-B）尚未实现，见该文 §7 的缺口说明。

## 3. 日志速查

| 文件 | 看什么 |
|---|---|
| `logs\wrap-YYYYMMDD.log` | 任务申请/租约/让路/延期；`reserved_now`、`signin_window` 都在这里 |
| `logs\health.log` | 看护脚本的探活记录 |
| `logs\guard.log` | 保护名单拦截记录（不该有人被误杀） |
| `logs\debt.log` | 令牌创建/归还 |
| `logs\service.log`（+ `.1`…`.5`） | 服务进程日志（service / deploy 场景）；T61 起按大小轮转 |
| `logs\deploy-elevated.log`（+ `.1`…`.5`） | 提权部署日志（ArbiterDeploy）；T61 起按大小轮转 |
| `logs\desktop.log`（+ `.1`…`.5`） | 桌面壳托盘/数据源日志；T61 起按大小轮转 |
| `logs\parallel-YYYYMMDD.csv` | v1/v2 逐列对比（`parallel-report.ps1` 出小结） |

**日志轮转（T61）**：`service.log` / `desktop.log` / `deploy-elevated.log` 按「大小 × 份数」
轮转，默认 **10 MB × 5 份**：主文件写满后改成 `.1`（旧的依次后移 `.2`…`.5`，最旧的删除）。
环境变量覆盖（Go 服务/桌面与 PowerShell 部署脚本读同一组）：

| 变量 | 默认 | 说明 |
|---|---|---|
| `ARBITER_LOG_MAX_MB` | `10` | 单文件上限（MB）；`0` = 关闭轮转 |
| `ARBITER_LOG_KEEP` | `5` | 保留旧文件份数；`0` = 关闭轮转 |

实现：Go 侧 `internal/logrotate`（标准库，Writer 内部互斥，并发写不丢行/不截断；
轮转/重开失败会返回错误并**在下一次写自动重试重开**，权限恢复后继续写——极端情况下重开持续失败时**当前那条**日志可能丢失，但 Writer 不永久失效）；PowerShell 侧 `scripts\log-rotate.ps1`（部署日志：轮转失败只告警，调用方继续追加）。
服务/桌面启动日志里会打印当前策略（如 `日志轮转=10MiB×5份`）。
metrics CSV（`metrics.csv`）另有 **7 天裁剪**：`internal/metrics` 的 `RetentionDays=7`，
采样循环每轮调用 `Prune`（按 `at` 列删旧行，表头保留）。

**T60 数据读权限**：普通用户不再能读 `data\arbiter.db`、`notify-channels.json`、凭据文件与
`data\backups`（详见 `docs/BACKUP.md` §7）；排查库/渠道配置需提权，或把数据复制到
`ARBITER_DATA_DIR` 指向的用户目录。`data\logs` / `logs\` 下的日志仍可直接读（不含密钥）。

## 3.1 局域网访问 / TLS / 令牌轮换（T52）

> 完整方案对比（自签 + 指纹核对 / Tailscale / 反向代理）与操作步骤见 `docs/LAN-ACCESS.md`；
> 这里只列运维要点。

- **默认仍是仅本机**：不开 `lanAccess` 时服务只监听 `127.0.0.1`，局域网连不上、也不碰防火墙。
- **放宽访问边界必须过桌面身份**：只读档下本机普通进程不能自己切到 `lan-write`、不能在
  `POST /api/settings` 里开 LAN / 关严格模式（403 `desktop_capability_required`，见
  `docs/LAN-ACCESS.md` §2）。收紧/降档不受限。
- **LAN TLS 可选、默认关**：`arbiter serve|service install` 加 `-tls-cert`/`-tls-key`
  （PEM，两个都给才启用）。启用后只有 LAN 通配监听走 HTTPS，**本机回环仍是 HTTP**，
  桌面端/脚本/调度器无需改。证书用 `scripts\new-self-signed-cert.ps1` 生成到
  `data\tls\`（私钥 ACL 自动收紧、不进仓库）。换证书要重启服务；手机/PWA 需按
  `/api/lan-info`（桌面端）里的 `tls.fingerprintSha256` 人工核对后信任。
- **令牌轮换**：`POST /api/lan-token/rotate` 现在要求**完整桌面身份**（只读档下本机普通
  进程不能把别人的设备踢下线）。body 可带 `{"ttl":"720h"}`（也支持 `ttlSeconds`）；
  **不传 = 永不过期**（默认，与旧行为一致）。过期后所有局域网请求 403，恢复入口是桌面端
  的 rotate（严格模式下该请求豁免令牌闸门，避免自锁死）。
- **凭据文件 ACL**：`data\lan-token.txt`、`data\lan-token-meta.json`、TLS 私钥都是
  `SYSTEM(F) + Administrators(F) + 当前进程用户(R)`，**不含 `BUILTIN\Users`**；
  交互程序要令牌读 `%PROGRAMDATA%\arbiter\lan-token.txt` 共享副本。
- **排障**：手机连不上先看服务日志「监听 0.0.0.0:<端口>」与 `scripts\lan-firewall.ps1`；
  403 先分 `unauthorized`（令牌）/`bad_host`/`bad_origin`/`desktop_capability_required`
  四类（详见 `docs/LAN-ACCESS.md` §6）。


## 4. 常见故障

**查服务状态（非管理员也能用，T85）**

```powershell
.\scripts\install-service.ps1 -Status   # 只读（sc.exe query/qc），不需要管理员/UAC
arbiter service status                  # 同上：SERVICE_QUERY_STATUS | SERVICE_QUERY_CONFIG
sc.exe query TaskArbiterV2              # 最底层的只读查询（任何权限受限时的兜底）
```

非管理员能看到「服务在不在、跑没跑」；启动类型/显示名/命令行这类详细配置在权限
收紧时提示「需管理员查看」。**退出码语义**：只有「未安装」这种信息性结论 -> 0；
SCM 真的查询出错 -> 非 0。安装/卸载仍要管理员（写 SCM 的操作）。

**服务连不上**

```powershell
# 看进程与端口
Get-NetTCPConnection -LocalPort 8787 -State Listen
Get-Process arbiter -ErrorAction SilentlyContinue
# v1 已退役（2026-12-01 切换，见 docs/V1-RETIREMENT.md）；生产是 v2 服务：
sc.exe query TaskArbiterV2
# 重启（管理员）：sc.exe stop TaskArbiterV2 && sc.exe start TaskArbiterV2
```

**任务一直等租约**

看 `wrap-*.log` 里的错误码：

| 错误 | 含义 | 处理 |
|---|---|---|
| `reserved_now` | 进入保留时段 | 正常，等空闲时段或人工批准 |
| `signin_window` | 签到窗口占用前台 | 等窗口结束（日志里有 `retryAfterSec`） |
| `not approved` | 任务还是 pending | 页面上批准，或确认 `preapproved` |
| `resource_busy` | 显存/内存/CPU 不够 | 看 `ledger.vram.freeRealGB`，等任务结束 |
| `yield_requested` | 有人在请求让路 | 等持有者到安全点释放 |
| `blocked_by_non_yieldable` | 占着的是游戏/签到/手动 | 只能等 |

**GPU 探针 `ok=false`**

`nvidia-smi` 不可用（驱动更新、GPU 被独占）。此时**准入 fail-closed**，不会瞎放行。
修好驱动后无需重启服务，下次采样自动恢复。

**数据库被锁**（`database is locked`）

多半是两个进程写了同一个 `.db`。查 `Get-Process arbiter`，只保留一个，或用不同 `-db`。
v2 从 T75-A 起还有另一道闸：`serve` / `service run` 启动前抢库写锁（内核级排他），
抢不到直接拒绝启动（错误里带持有者 pid/启动时间/版本与锁路径）。进程崩溃/被强杀时
锁由操作系统自动释放，**残留锁文件不需要手工清理、也不要删活进程的锁**；排障步骤见
`docs/SINGLE-WRITER.md` §5。

**令牌一直挂着（`reservedGB` 不降）**

```powershell
# 看还能不能还
Invoke-RestMethod http://127.0.0.1:8787/api/debts
# 还不了：看 hint。确认资源确实空闲后可人工清（仅普通非归还债务）
Invoke-RestMethod -Method Post http://127.0.0.1:8787/api/debts/delete -Body '{"id":"debt-xxx"}'
# 归还中（state=repaying 或还原租约仍在）delete 会 409 debt_repaying：
#   用 /api/debts/done 完成/失败归还（释放归属租约），或等还原租约到期后再删；
#   不要靠恢复时跳过孤儿检查；租约归属不一致时 repay-start/done 返回 409 debt_lease_mismatch，需人工核查。
```

## 5. 健康检查与看护

- `Arbiter-Health` 每 3 分钟：只查 `/api/health`（**不调 nvidia-smi**，GPU 忙时也能秒回）
- `Arbiter-Deferred-Resume` 每 15 分钟：只在 `available` 时续跑延期任务
- `Arbiter-AB-Daily` 每天 13:20：跑 A/B 对拍，写 `logs/ab-YYYYMMDD.log`

## 6. 备份与恢复

```powershell
# v1：state.json 每次 save 都会写 .bak
Copy-Item D:\AI\task-arbiter\data\state.json <备份路径>
# 损坏时
D:\AI\task-arbiter\restore-state.ps1 -List
D:\AI\task-arbiter\restore-state.ps1            # 自动挑最新可用

# v2：SQLite
.\scripts\migrate.ps1 -Rollback                 # 用最近备份还原
```

## 7. 并行观察怎么做

```powershell
# 1) 用仓库脚本起（默认跑副本库 data/parallel.db）
.\bin\arbiter.exe serve -addr 127.0.0.1:8788 -db data\parallel.db

# 2) 采样（每 10 分钟一行，跑到次日 08:30；每 6 个点自动重导一次 v1 快照）
powershell -NoProfile -File scripts\sample-parallel.ps1

# 3) 需要立刻对齐数量时，手动刷新一次（只读 v1，只重建 parallel.db）
powershell -NoProfile -File scripts\refresh-parallel.ps1

# 4) 小结（按"必须一致 / 预期分叉"分组）
powershell -NoProfile -File scripts\parallel-report.ps1
```

判定标准分两类：

| 类别 | 字段 | 期望 |
|---|---|---|
| 时间表派生 | `mode / calendar / reserved / currentWeek` | **全程必须一致** |
| 活动派生 | `tasks / leases / debts` | 刷新点之后可比；v1 有新活动后会分叉，属正常 |
| 探针 | `vramFree` | 允许零点几 GB 抖动（采样时刻不同） |

`refresh-parallel.ps1` 的三道保护：复制 v1 的 `state.json` 再导入（不写 v1）、
快照解析失败重试 3 次后放弃、只重建 `data/parallel.db`。

## 7.1 改完脚本先跑 BOM 检查

```powershell
powershell -NoProfile -File scripts\check-bom.ps1
```

Windows PowerShell 5.1 在没有 UTF-8 BOM 时按 GBK 读 `.ps1`：中文注释和字符串会乱码，
严重时直接 ParserError。今夜踩过一次（编辑工具写文件不带 BOM）。

## 8. 升级与回滚（v2）

```powershell
# 升级：替换 exe；数据库结构变更会走 schemaVersion 迁移（当前 v1）
# 回滚：换回旧 exe 即可；若库已升级，用 .bak 还原
Copy-Item data\arbiter.db.bak-<时间戳> data\arbiter.db
```
## 7.2 耗时校准（durationMin 怎么变准）

`durationMin` 原先是估算，会随版本/季节漂移。2026-12-01 实测 8 条任务里 6 条真实耗时不到预估的 1/10。
现在有两个数据源：

| 来源 | 内容 |
|---|---|
| v1 `wrap-*.log` | `执行结束 ... 耗时=X秒`（成对解析，丢弃含 DryRun 的块） |
| v2 `logs/durations.csv` | v2 释放租约时追加：at/title/taskId/startedAt/endedAt/actualMin/result |

校准命令：

```powershell
.\scripts\calibrate-durations.ps1          # dry-run 看建议
.\scripts\calibrate-durations.ps1 -Apply   # 写回 8787 登记表
```

算法：`max(1, ceil(最大实测耗时 × 1.2))`，且**样本 < 3 只建议不写回**。
用最大值而不是中位数，是因为日志里混有试跑（0.2 秒那种），而且 TTL 是兜底、估长无代价。

## 9. `arbiter verify`：只读校验库

用途：迁移验收、备份可用性检查、排障时确认库结构与数据完整。**全程只读**——不建库、不建表、不写任何文件，所以可以在服务运行中、数据目录已收紧 ACL（普通用户不可写）时使用。

```powershell
.\bin\arbiter.exe verify -db data\arbiter.db          # 人读报告
.\bin\arbiter.exe verify -db data\arbiter.db -json   # 机器读报告（JSON）
```

检查项（每项都有结论）：

| 检查 | 不通过时 |
|---|---|
| `PRAGMA integrity_check` | 报损坏（含 `database disk image is malformed` 之类的读取错误） |
| 必需表是否齐全（13 张） | 报缺表清单，缺表时对应实体计数按 0 显示 |
| 库内 `meta.schemaVersion` vs 当前期望版本 | 报「库内 X，期望 Y」 |
| settings / 各实体读取 | 读失败或 settings 不是合法 JSON 时报错 |

只读语义的保证方式（T84）：

- 文件不存在 → **直接报错**（旧实现会新建空库并回 `OK schema=0`）；
- 一律用 `file:` URI + `mode=ro` 打开（普通文件名后跟 `?mode=ro` 会被 SQLite 驱动忽略并按读写+创建打开）；
- 没有 `-wal` 时追加 `immutable=1`：SQLite 完全不碰 `-shm/-wal`，只读目录也能校验；有 `-wal`（服务在写）时不加，保证读到最新提交；
- 只读连接 `Save` 直接拒绝，连误写的机会都不留。

退出码：

| 码 | 含义 |
|---|---|
| 0 | 校验通过（输出一行 `OK schema=… tables=13/13 integrity=ok …`） |
| 1 | 校验不通过：文件不存在 / 打不开 / schema 不符 / 缺表 / integrity 非 ok |
| 2 | 参数错误（flag 解析失败，与其他命令一致） |

文本模式失败时输出 `FAIL <路径>` + `schema=` / `tables=` / `integrity=` 三行结论 + 逐条 `problem:`；
`-json` 模式行为一致，只是把同一份报告（`ok=false` + `problems[]`）以 JSON 输出。
`scripts/migrate.ps1` 仍按 `blocks=` / `tasks=` 等 `key=数字` 解析成功行，格式未变（新增 `rules=`）。

## 10. 运行健壮性（T53）：优雅停止 / 环境变量注入 / 端点限流

### 10.1 优雅停止

服务收到停止请求（SCM `Stop`/`Shutdown`、`arbiter serve` 的 Ctrl+C、`SIGTERM`）时按固定顺序收尾：

1. **置位停止标记**：`/api/acquire` 立即返回 **503 `service_stopping`**（带 `Retry-After`），
   不再签发新租约；`/api/release`、`/api/renew` 与所有读端点照旧（运行中任务要能正常交还/续租）；
2. **写审计 `service_stopping`**：detail = `{"reason":"service_stop","at", "stateReadable",
   "runningTasks","activeLeases","preemptedTasks"}`，作为「停止时状态快照」的证据；
3. **等在途 HTTP 请求收尾**，上限 `ARBITER_STOP_TIMEOUT_SEC`（默认 **5 秒**；0/负数/非法值按默认）；
   超时只记一行 `优雅停止超时` 日志，然后照常关库退出；
4. 停旁路采样/备份循环 → 删除 `service-addr.json` 公布文件 → 关库。

**不硬断**：停止过程不杀任何持有进程、不主动释放租约、不改任务状态。重启后由既有的
过期清理循环按原规则处理（服务停止超过租约 TTL 的，下次启动会被判过期）。

排障：

```powershell
# 停止时/停止后看审计（最近事件里找 service_stopping）
Invoke-RestMethod 'http://127.0.0.1:8787/api/audit?limit=20'
# 手动指定更长的收尾超时（例如有 30s 级大导出请求）
$env:ARBITER_STOP_TIMEOUT_SEC = '20'
# 看日志是否走了超时分支（service.log / 控制台）
Select-String -Path logs\service.log -Pattern '优雅停止'
```

### 10.2 令牌/密钥的环境变量注入（优先级与安全影响）

**优先级（从左到右，前者优先）：环境变量 > 文件（T67 加密封装） > 自动生成**。

T67（DPAPI/CNG 密钥封装）已落地：`notify-channels.json` 的秘密字段与 `backup-key.bin`
落盘时被封装（Windows DPAPI **机器作用域**；非 Windows 用 AES-GCM + 本机 keyfile 兜底），
**文件里没有明文密钥**。因此优先级精确表述为：

```
环境变量 > DPAPI 封装文件 > 旧明文文件（读到会一次性自动迁移）> 自动生成
```

其余密钥（`lan-token.txt`、`force-kill-auth.json`）**不在 T67 封装范围**，仍按明文 +
ACL（T37/T60）保护——理由见 `docs/SECURITY.md` §10.2（令牌要交付给外部消费方、强杀
密码本身已是不可逆哈希）。

| 环境变量 | 覆盖的文件 | 格式 | 行为 |
|---|---|---|---|
| `ARBITER_LAN_TOKEN` | `<数据目录>\lan-token.txt`（及 ProgramData 副本） | 64 个 hex 字符 | 命中即用，**不落盘、不写 ProgramData 副本**；`POST /api/lan-token/rotate` 返回 409 `env_managed`（更新环境变量并重启才生效） |
| `ARBITER_DESKTOP_CAP` | `%PROGRAMDATA%\arbiter\desktop-cap.txt` / `%LOCALAPPDATA%` / 数据目录 | 64 个 hex 字符 | 服务端与桌面壳都优先读它，**不生成/不覆盖文件**；桌面壳命中时不再读文件 |
| `ARBITER_NOTIFY_SECRET_<CHANNEL_ID>_<CONFIG_KEY>` | `<数据目录>\notify-channels.json` 里该渠道的 `config[key]` | 任意非空文本 | 只在发送/「已配置」判定时**只读注入**，绝不写回文件；渠道 id 的大写形式，非字母数字换成 `_`（例：渠道 `ch-ab12cd34` 的 `token` → `ARBITER_NOTIFY_SECRET_CH_AB12CD34_TOKEN`） |

安全影响（务必看完再用）：

- 环境变量对**能读该进程环境**的身份可见（管理员、同会话进程、崩溃转储/进程查看工具），
  并不比「ACL 收紧后的文件」更强的隔离——它解决的是「不想把密钥写盘」而不是「密钥不会泄露」；
- 不要把密钥写进计划任务/服务命令行（会出现在进程列表）、不要写进日志或提交到仓库；
- 服务重启后环境变量仍然生效（不是一次性）；演练/CI 用完请清理，避免长期固定；
- 环境变量注入的渠道密钥**不会出现在** `/api/state`、`/api/audit`、`/api/notify/*`
  响应里（仍是脱敏摘要）；管理 UI 里该字段可能显示「未配置」——这是预期行为，
  环境变量是运维侧覆盖，不是渠道存储的一部分；
- 编辑这类渠道（改名/改地址等）时，密钥字段可以留空：完整性校验会用环境变量补齐后
  判定，**落盘仍只写文件配置**，环境变量值不会被写回 `notify-channels.json`
  （有 API 级回归测试锁死这条红线）；
- 严格模式（`localAuthRequired=true`）或局域网访问下，如果只给服务进程注入了
  `ARBITER_LAN_TOKEN`，桌面端/脚本需要**用同样方式**拿到令牌（不能再去读 ProgramData 副本，
  因为服务不会写它）。

#### 10.2.1 T67 静态加密的运维要点（迁移 / 换机 / 回滚）

- **升级**：停服务 → 整份备份数据目录 → 起新版。首次读取渠道文件时，旧明文密钥字段
  会被**自动封装并原子回写**（幂等：第二次启动不再改写；日志出现一次
  「通知渠道密钥已迁移为静态加密封装」）。`backup-key.bin` 若还是 32 字节裸密钥，
  第一次加密备份/恢复时同样就地封装（不换密钥，旧备份仍可解）。
- **换机 / 重装系统 / 换 Windows 用户配置**：DPAPI 机器作用域**解不开**——
  渠道会显示「配置不完整」（日志 `无法解封`），机器密钥模式备份报密钥损坏。
  处理：重新录入渠道密钥；或用 `ARBITER_NOTIFY_SECRET_*` 环境变量注入应急；
  备份改用**口令模式**（`POST /api/export {"passphrase":"..."}`）。
- **回滚到 T67 之前的二进制**：旧版读不懂封装值。回滚前先保留数据目录备份；回滚后
  用环境变量注入需要的渠道密钥，**不要**用旧版 UI 改这些渠道（它可能把不可读的封装值
  当新值写回）。详见 `docs/SECURITY.md` §10.3。
- **排障**：封装算法/版本/平台不匹配会明确报错（`ErrUnsupportedAlgorithm` /
  `ErrOpenFailed`），不会静默当「未配置」；错误文本不含明文/密文。

### 10.3 关键端点限流

对高频只读端点做 per-IP + per-token 令牌桶，防失控脚本/AI 代理把 CPU 打满：

| 项 | 值 |
|---|---|
| 受限端点 | `GET /api/health`、`GET /api/state`、`GET /api/audit`、`GET /api/audit/verify`、`GET /api/metrics`（T71 只读抓取点）、`GET /metrics`、`GET /api/ready`（T70 监控/就绪抓取点） |
| 桶 | 每个来源 IP 一个；带 `X-Arbiter-Token` 时该令牌再一个（同一令牌换 IP 也受限）；任一耗尽即 429 |
| 默认 | **1200 次/分钟，突发 200**（桌面 1 次/秒轮询、watchdog 3 分钟一次，远低于阈值） |
| 关闭 | `ARBITER_RATE_LIMIT_PER_MIN=0` |
| 调参 | `ARBITER_RATE_LIMIT_PER_MIN`（正整数）、`ARBITER_RATE_LIMIT_BURST`（正整数） |
| 超限响应 | **429** + 头 `Retry-After: <秒>` + 体 `{"error":"too_many_requests","retryAfterSec":N}` |

未列出的端点完全不受影响（调度脚本的建/删任务、租约、审批等照旧）。
多个客户端共用同一个 NAT/代理出口 IP 时共享 IP 桶——局域网多设备同时高频拉
`/api/state` 时若见到 429，调大 `ARBITER_RATE_LIMIT_PER_MIN` 或给各客户端配令牌
（令牌桶另算）。限流状态是内存态，服务重启清空。
