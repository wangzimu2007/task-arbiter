# 备份与恢复（T32）

> 一句话：数据库定时做一致性快照（滚动保留）、可手动备份、可一键恢复（恢复前自动备份当前库）、
> 可导出全量数据 zip；所有操作都能从桌面端「设置 → 数据与历史」完成，也提供 HTTP API。
>
> 本功能**不改变数据库表结构**，只在 `settings` 的 JSON 里加两个字段
> （`backupRetention` / `backupIntervalHours`），老库直接可用。

## 1. 快照机制（VACUUM INTO）

快照用 SQLite 的 `VACUUM INTO '<path>'` 生成：

- **一致性**：它在一次读事务里把当前库完整写成一个新文件，不会读到"写了一半"的状态；
- **不需要停服务**：快照期间服务照常读写（store 层把快照与「读-改-写」串行化，最多几十毫秒）；
- **不覆盖**：目标文件必须不存在；同一秒内多次备份会自动加 `-2`/`-3` 后缀。

落盘位置（数据目录 = 服务启动时的数据目录，环境变量 `ARBITER_DATA_DIR`，默认 `data`；
桌面本地库模式 = 库文件所在目录）：

```
<数据目录>\backups\arbiter-YYYYMMDD-HHmmss.db          自动 / 手动快照
<数据目录>\backups\pre-restore-YYYYMMDD-HHmmss.db      每次恢复前自动生成
<数据目录>\exports\arbiter-export-YYYYMMDD-HHmmss.zip  全量导出
```

文件名里的时间戳是**本地时间**，同一秒重复时追加 `-2`/`-3`；`GET /api/backups` 返回的
`createdAt` 就是这个时间（`YYYY-MM-DDTHH:MM:SS`），不依赖文件系统 mtime。

## 2. 恢复语义（先自动备份 → ATTACH 事务覆盖 → 失败回滚）

`POST /api/restore {"name":"arbiter-....db"}` 的顺序是固定的：

1. **校验名字**：必须是本功能生成的文件名（`arbiter-*` / `pre-restore-*`），
   不含路径分隔符，且必须位于 `<数据目录>\backups\` —— 不接受任意路径；
2. **先自动备份当前库**：生成一份 `pre-restore-<时间戳>.db`。这一步失败就**直接返回错误、
   一个字节都不改主库**；
3. **ATTACH 事务覆盖**：把快照 `ATTACH` 成 `backup_src`，先校验快照里业务表齐全
   （缺表直接失败、不动主库），然后在一个事务里逐表
   `DELETE FROM main.<表>` → `INSERT INTO main.<表> SELECT ... FROM backup_src.<表>`；
4. **失败整体回滚**：事务里任何一步出错都 `ROLLBACK`，主库保持恢复前状态；
   `pre-restore-*.db` 文件仍然留着，可以再恢复回去；
5. 成功后写审计事件 `backup_restored`（详情含恢复的备份名与 pre-restore 文件名）。

覆盖的业务表（`internal/store.BackupTables`）：`meta`、`settings`、`resources`、`blocks`、
`registry`、`protected`、`windows`、`tasks`、`leases`、`debts`、`signin_log`、`events`。
`sqlite_sequence` 等内部表不覆盖；未来版本新增但恢复逻辑不认识的表**不碰**（避免丢数据）。

> 注意：`events` 也一起回到快照时刻，恢复动作本身的事件是在恢复**之后**追加的，
> 所以"最近一条事件 = backup_restored"是正常现象，不是旧事件丢了。

恢复期间 API 层会串行化 HTTP 写（`Server.Lock`）：防止别的请求先读到旧状态、恢复完再
整库 `Save` 回去（`Save` 是全量替换，会静默覆盖刚恢复的数据）。

## 3. 全量导出 zip

`POST /api/export` 生成 `<数据目录>\exports\arbiter-export-YYYYMMDD-HHmmss.zip`，固定 4 个条目：

| 条目 | 内容 |
|---|---|
| `arbiter.db` | 当前库的一致性快照（可直接用 SQLite 打开/替换） |
| `settings.json` | 当前全局设置（**脱敏版**：不含 `notifyWechatURL` 等敏感字段，T36） |
| `calendar.json` | `{blocks, defaultPolicy, termStart}` 课表数据 |
| `events.json` | 最近 1000 条审计事件（新的在前；**敏感字段的旧值会被清洗成 `[REDACTED]`**，T36） |

导出是**只读**操作：临时快照打包完立刻删除；桌面端点「导出全量数据」会弹「另存为」
让你选保存位置（服务端生成 zip → 桌面端复制过去）。

**机密性（T36 起）**：`settings.json` / `events.json` 已脱敏，但 `arbiter.db` 是完整库
快照 —— **数据库里仍含微信推送 URL 等密钥明文**（不改库结构无法脱敏）。导出 zip 必须
当作机密数据处理：别放网盘公开链接、别提交进仓库；后续 T38 做加密导出。备份目录
`data\backups\*.db` 同理（权限基线见 §7）。

## 4. 保留策略（自动清理）

两个设置（`POST /api/settings`，也参与底部「保存」整份提交）：

| 字段 | 默认 | 合法范围 | 含义 |
|---|---|---|---|
| `backupRetention` | 7 | 0–90 | 自动快照最多保留几份；**0 = 不自动删除** |
| `backupIntervalHours` | 24 | 0–720 | 距上次自动快照满这么多小时才拍；**0 = 关闭定时快照** |

语义细节：

- 服务**启动时立即检查一次**，之后**每小时检查一次**（T59 起由 `internal/apibase`
  的自动备份调度负责，见 §4.1）；
- 只有"距最新一份 `arbiter-*.db` 满 `backupIntervalHours` 小时"才真的拍；
- 拍完按 `backupRetention` 滚动删除最旧的自动快照；
- **只删 `backups\arbiter-*.db`**：`pre-restore-*.db`、用户自己放的文件、导出 zip
  一律不碰（硬约束：不删非备份文件）。`pre-restore` 备份因此会一直累积，
  需要清理时请手动删（保留几份恢复点通常是有意的）；
- 手动备份也享受滚动保留（点几次「立即备份」不会把磁盘塞满）；
- 两个字段都是可空指针：`nil`（没设置过）= 默认值；显式 `0` = 用户关掉。
  所以老库 serialized settings 里不会多出字段（`/api/state` 响应字节不变）。

### 4.1 T59：自动备份的调度、失败可观测与状态暴露

自动快照的**动作**在 `internal/backup`（到点才拍 + 滚动保留）；T59 把**调度与可观测性**
放在 `internal/apibase/backup_auto.go`，并保持旧行为不变：

| 能力 | 实现 |
|---|---|
| 服务内定时 | 启动时立即检查一次，之后每小时检查（是否真拍由 `backupIntervalHours` 决定，默认 24 = 每日一次） |
| 可测注入时钟 | `backup.Manager.Now` 注入 `api.Server.CurTime`；单测把 `s.Now` 拨到未来即可触发「到点」，不依赖真实 ticker |
| 复用保留策略 | 拍完按 `backupRetention` 滚动删除旧的 `arbiter-*.db`（与手动备份同一套 `Retain`） |
| 失败审计 | 写事件 `backup_auto_failed`（detail：`{at,error}`，error 里的本机绝对路径已脱敏为 `<path>`）；成功拍快照写 `backup_auto_created`（detail：`{name,size,retention,encrypted}`） |
| 失败通知 | 走 T58 通知（事件 `backup_failed`，severity=critical，去重键 `backup_failed:自动备份`）；正文里的本机绝对路径已脱敏为 `<path>`；通知失败只写日志/`rule_notify`，不影响调度 |
| 特殊组合 | 快照已拍成、但拍完的滚动清理失败时：`lastRunCreated=true` + `lastRunOK=false` + `lastError` 说明清理失败（**不能**当成「没拍成」；新备份确实已落盘） |
| 状态暴露 | `GET /api/state` 新增只增字段 `backupAuto`（见下表） |
| T50 加密兼容 | 当前明文备份；`backupAuto.encrypted`、`/api/backup`、`/api/backups[].encrypted`、`/api/export` 都预留 `encrypted` 字段（当前恒 `false`） |

`/api/state.backupAuto` 字段（只增，不改既有键）：

| 字段 | 含义 |
|---|---|
| `enabled` | `backupIntervalHours > 0`（定时快照是否开启） |
| `intervalHours` / `retention` | 当前生效的间隔（小时）与保留份数 |
| `latestBackupAt` / `latestBackupName` | `backups\` 里最新一份自动快照（持久化事实，重启后仍可读；没有则缺省） |
| `lastRunAt` / `lastRunOK` / `lastRunCreated` / `lastRunSkipped` | 本进程最近一次自动检查的时间与结果（重启后在首次检查前缺省） |
| `lastBackupName` / `lastError` | 最近一次成功快照名 / 失败错误摘要（**已脱敏**：本机绝对路径替换为 `<path>`；截断 ≤300 字符） |
| `encrypted` | T50 预留，当前 `false` |

注意：**手动**备份/恢复/导出的失败也会走同一条 `backup_failed` 通知（动作名区分：
`手动备份` / `恢复` / `导出`），但不会写 `backup_auto_failed` 审计（它们各自已有
`backup_created` / `backup_restored` / `export_created` 成功事件与原有错误响应）。

## 5. 手动操作

### 桌面端（推荐）

「设置（齿轮）→ 数据与历史」：

- **立即备份**：生成快照并刷新列表，toast 显示文件名与大小；
- **备份列表**：名称 / 大小 / 时间，最多显示 10 条（「刷新」重新拉取）；
- **恢复**：**双重确认**（第一次说明会覆盖当前数据并先自动备份；第二次再确认），
  取消任意一次都不会发请求；
- **导出全量数据**：「另存为」选路径后复制导出 zip。

### HTTP API

| 方法 | 路径 | 说明 |
|---|---|---|
| POST | `/api/backup` | 立即快照；返回 `{ok,name,path,size,createdAt}`；写事件 `backup_created` |
| GET | `/api/backups` | `{items:[{name,size,createdAt}],totalBytes,retentionDays,intervalHours}`（`retentionDays` 是保留**份数**，沿用任务契约字段名） |
| POST | `/api/restore` | 请求体 `{name}`；返回 `{ok,restoredFrom,preRestoreBackup}`；写事件 `backup_restored` |
| POST | `/api/export` | 返回 `{ok,name,path,size,createdAt}`；写事件 `export_created` |
| GET | `/api/state` | 只增字段 `backupAuto`：自动备份策略/最新快照/上次结果（见 §4.1） |

T59 起 `/api/backup`、`/api/export` 响应与 `/api/backups` 列表项都带 `encrypted`
字段（T50 预留：明文备份当前恒 `false`，接入加密后为 `true`；前端可据此显示「已加密」）。

错误语义：

- `400 invalid_param`：名字不合法 / 缺 `name` / 设置越界；
- `404 not_found`：备份文件不存在；
- `405 method_not_allowed`：方法不对；
- `500 backup_failed` / `restore_failed` / `export_failed` / `io_error`：IO/恢复失败
  （恢复失败时错误文本里会带上 pre-restore 备份名，可用它回滚）。

访问闸门：4 条写接口**故意不加入只读白名单**。默认只读档（`aiAccessMode=readonly`）下
本机 AI 代理/脚本调 backup/restore/export 会 403 `read_only`（恢复会覆盖整库、导出会写全量
数据，属于危险操作）；桌面端带 `X-Arbiter-Client: desktop` 豁免。要允许本机代理做，先把
访问模式切到 `readwrite`（或套用 `local-write` 档位）。

**仅本机（T52 复审修复）**：`/api/backup`、`/api/restore`、`/api/export` 在 handler 里
再加一层「非回环 → 403 `unauthorized`」闸（`RequireLoopback`）。备份写主机磁盘、恢复覆盖
本机整库、导出把全量数据落到主机 —— 局域网设备（含 `lan-write` 档拿到令牌的设备）没有
合法用途；此前 lan-write 下 backup/export 会直接 200、restore 能进 handler。
本机桌面端与本地脚本都在回环，行为不变。`GET /api/backups` 只列名字/大小（无绝对路径），
仍按 AI 访问模式放行读。

## 6. 故障排查

### 库损坏 / 服务起不来，怎么用备份恢复？

自动备份是标准 SQLite 文件，可以**脱离本程序**恢复：

1. 停服务（`Stop-Service`；桌面端从托盘退出）；
2. 把当前库挪走留证：`data\arbiter.db` → `arbiter.db.broken`（同目录的 `-wal`/`-shm` 一并挪走）；
3. 从 `data\backups\` 里挑一份最新可用的 `arbiter-*.db`，**复制**（不要移动，保留备份）
   并重命名为 `arbiter.db`；
4. 起服务，用 `arbiter verify -db data\arbiter.db` 或桌面端核对任务/课表数量；
5. 确认无误后再删 `arbiter.db.broken`。

> 也可以把备份文件放到任意位置用 `arbiter verify -db <路径>` 先验证再替换。

### 备份成功但列表为空？

先确认两边的"数据目录"是不是同一个：服务模式看启动日志里的数据目录；桌面本地库模式看
「设置 → 关于与更新 → 目录」里的数据目录。`GET /api/backups` 只列 `<数据目录>\backups\`。

### 自动备份一直不跑？

- 设置里 `backupIntervalHours` 是不是 0（关闭）？
- 距最新一份 `arbiter-*.db` 是否已满间隔小时数？（刚手动备份过会重置计时）
- `GET /api/state` 的 `backupAuto`：`enabled` 是否为 true？`lastRunOK` / `lastError`
  是否显示失败（T59 起本进程每次检查的结果都在这里）；
- 审计日志搜 `backup_auto_failed`（detail 含 `at`/`error`）；
- 配了通知渠道的话会收到 `backup_failed`（critical）；没配渠道时只写审计 + 服务日志
  「自动备份失败：...」（磁盘满 / 权限不足最常见）。

### 恢复失败了怎么办？

错误响应/界面里会带 `pre-restore-<时间戳>.db` 文件名 —— 当前库已回滚到恢复前状态；
如果想回到最初的样子，用这份文件再执行一次 `POST /api/restore` 即可。

### 磁盘占用

`backups` 目录大小 ≈ 库大小 × 保留份数。库大时把 `backupRetention` 调小（例如 3），
或定期清理不需要的 `pre-restore-*.db`。

## 6.5 自动备份测试（T59）

```powershell
# 注入时钟：首次到点创建 / 间隔内跳过 / 跨间隔再拍 / 保留份数一致 / 失败审计+通知+state 暴露
go test ./internal/api -run "BackupAuto|BackupAPIsExpose"

# backup.Manager 级：RunOnce 记录上次结果、失败可观测、
# 以及「快照成功但滚动清理失败 → Created=true + 错误单列」语义
go test ./internal/backup -run "RunOnce|Auto"

# 自动备份循环骨架（启动立即检查 + 可注入间隔）与读设置失败时的键集合稳定性
go test ./internal/apibase -run "StartBackupAutoLoop|BackupAutoStateKeySet"

# 路径脱敏：state / 通知正文 / 审计 detail 三处出口都不含本机绝对路径
go test ./internal/apibase -run "RedactLocalPaths"
go test ./internal/api -run "BackupAutoFailureRedacts"

# 60s tick 接线：租约过期 / overrun / 服务降级通知
go test ./cmd/arbiter -run "ExpiryTickNotifies"
```

测试不依赖真实时间与 ticker：`newTestServer` 注入固定时钟，用例里直接拨 `*clock`
越过 24 小时间隔；失败场景用「把 `backups` 目录换成普通文件」构造，不写本机绝对路径。

## 7. 数据目录权限基线（T37 + T60，安全审计 P0-2）

> 背景（2026-12-02 实测）：`E:\task-arbiter-v2\data` 与 `arbiter.db` 对
> `Authenticated Users` 有「修改（M）」→ 任意本机用户可改库 / 删库 / 篡改审计 /
> 替换凭据文件（`lan-token.txt` 等）。
>
> **T60 补充（2026-12-02）**：`notify-channels.json`（含 Server酱 SendKey）此前仍是
> `Users:(RX)`，`arbiter.db` 与备份同样能被普通用户读。T60 起**读权限也收紧**：
> 敏感数据与凭据对 `BUILTIN\Users` 不可读。

基线（脚本 `scripts\harden-data-acl.ps1` 实施）：

| 对象 | 断继承 | ACE |
|---|---|---|
| `data`（根目录） | 是（`/inheritance:r`） | `SYSTEM (OI)(CI)F` + `Administrators (OI)(CI)F` + `Users RX`（**不带 OI/CI**：可进入/列出；读不到目录里的文件，新建文件也不继承 Users 读权限） |
| `data\backups` | 是 | `SYSTEM (OI)(CI)F` + `Administrators (OI)(CI)F`（**无 Users**：整库副本，与 arbiter.db 同级敏感） |
| `data\logs` / `data\exports` | 是 | `SYSTEM/Administrators (OI)(CI)F` + `Users (OI)(CI)RX`（不含密钥的排查/脱敏导出材料，本机可读） |
| `<工作目录>\bin`（服务可执行）/ `<工作目录>\logs`（生产日志） | 是 | `SYSTEM/Administrators F` + `Users (OI)(CI)RX`（普通用户不能替换 `arbiter.exe`） |
| 敏感文件：`arbiter.db` / `arbiter.db-wal` / `arbiter.db-shm` / `arbiter.db-journal` / `lan-token.txt` / `force-kill-auth.json` / `service-addr.json` / `notify-channels.json` / `backup-key.bin`（存在才处理） | 是 | `SYSTEM F` + `Administrators F`（文件级，**无 Users**：不可读也不可写） |
| `-IncludeRepoRoot` 时：`<工作目录>` 根 + `scripts\` | 是 | 同上目录基线（`Users (OI)(CI)RX`；**默认关**，开发环境 P0 残余） |

- **为什么 data 根的 Users 只给「不带 OI/CI 的 RX」**：服务以 SYSTEM 运行时会新建
  `arbiter.db-wal/-shm`、原子重写 `notify-channels.json`；这些新文件只继承可继承的
  SYSTEM/Administrators ACE，所以不会重新变成 Users 可读。只做文件级 ACL 不持久
  （原子重写/新建后 ACL 会按目录继承重新生成）。
- SID 动态派生（S-1-5-18 / S-1-5-32-544 / S-1-5-32-545），不写死用户名；授权前先
  `/remove:g` 清掉三个基线主体的旧 ACE（`icacls /grant:r` 对同 SID 不同继承标记的
  旧 ACE 不会稳定替换，实测会残留 `Users:(OI)(CI)(M)`），再按基线授权并清理
  三个基线主体之外的显式 ACE（含 `Authenticated Users`）。
- **不加 Authenticated Users 写权限**；脚本不删除任何文件，只改 ACL。
- **上线硬前提**：部署/启用服务前必须以管理员执行
  `scripts\harden-data-acl.ps1 -IncludeRepoRoot`，并确认 `scripts\check-data-acl.ps1` exit 0
  （或 `harden-data-acl.ps1 -VerifyOnly` exit 0）。仓库根/`scripts\` 未收紧时本机用户可
  改写部署脚本，提权任务执行它们 = 提权执行任意代码。`package.ps1` 只读检查 ACL 并
  醒目告警「未收紧 ACL，禁止上线」（不阻断打包）；`deploy-elevated.ps1` 记录 acl-check
  步骤（不阻断，避免自锁）。
- `arbiter.db-wal` / `arbiter.db-shm` / `arbiter.db-journal`：存在的会被单独收紧；以后新生成的由 data 根 ACL
  保证普通用户不可读（见上面的继承说明）。
- **必须管理员执行**：非管理员实际运行 harden 直接拒绝（exit 2 + 中文提示），避免
  「删掉当前用户 ACE 后半途失败自锁」；`-DryRun` 不需要管理员；`-VerifyOnly` 是只读
  验收（转调 check）。生产 data 收紧后**复核读 ACL 需要管理员身份**（普通用户读不到
  data 下的安全描述符）；临时目录（owner = 当前用户）不受限。
- 工作目录按 `-DataDir` 的父目录推导；生产部署把脚本放 `<工作目录>\scripts\` 运行即可
  同时覆盖 data/bin/logs。仓库根/`scripts\` 默认**不收紧**（开发/agent 还要写文件），
  生产交付时用 `-IncludeRepoRoot`；部署脚本需要写 `bin\` 时由 ArbiterDeploy 等提权任务执行。
- 先记录 before（`icacls` 原样输出），改后记录 after；`-DryRun` 只打印命令 + 当前 ACL。
- 幂等：重复运行不报错、结果一致。

**T60 的影响与例外**：

- 服务以 SYSTEM 运行：数据/凭据照常读写；
- 桌面端生产走本机服务 API（服务模式），不直接读 `data`；桌面**本地库模式**请把
  `ARBITER_DATA_DIR`/`ARBITER_DB` 指向用户自己可写的目录，否则读不到收紧后的 data；
- 本机开发/排查要直接读 `data`（arbiter.db、渠道文件、备份）：**提权**执行，或把数据
  复制到 `ARBITER_DATA_DIR` 指向的用户目录；普通用户不再能读这些文件；
- `data\logs` / `data\exports` 仍可直接读（不含密钥的排查材料）；
- `data\backups` 里**已存在**的旧备份文件会保留收紧前的继承 ACE（目录改 ACL 不会回溯改
  子文件）；但目录本身已无 Users ACE，普通用户无法进入/列出/读取，T60 之后新生成的备份
  只继承 SYSTEM/Administrators。需要彻底清掉旧文件上的历史 ACE 时，由管理员对
  `data\backups` 重设继承（不影响新备份）。
- 运行时令牌：`internal/apibase` 写 `data\lan-token.txt` 时按新规则收紧
  （SYSTEM F + Administrators F + 当前进程用户 R，**不给 BUILTIN\Users**）；需要令牌的
  交互程序读 `%PROGRAMDATA%\arbiter\lan-token.txt` 共享副本（仍 Users R）。
  `scripts\fix-token-acl.ps1` 已同步（旧机器上残留的 Users ACE 会被清掉）。

用法（先 DryRun 预览，再由管理员/服务账户实际执行）：

```powershell
# 预览（不改 ACL，不需要管理员；只读复核也走它）
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\harden-data-acl.ps1 -DryRun
# 实际收紧（管理员；默认 data + 工作目录 bin/logs，可用 -DataDir 指定）
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\harden-data-acl.ps1 -Log C:\temp\arbiter-acl.log
# 生产/交付：连工作目录根与 scripts\ 一起收紧（开发机不要开）
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\harden-data-acl.ps1 -IncludeRepoRoot -Log C:\temp\arbiter-acl.log
# 只读验收：等价于 check-data-acl.ps1（合规 exit 0 / 违规 exit 1；生产收紧后需管理员）
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\harden-data-acl.ps1 -VerifyOnly
# 只读复核（独立入口，规则同上）
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\check-data-acl.ps1
```

⚠️ **serve 模式若需要用「当前用户」直接读写数据目录**（SQLite/日志）：收紧后普通用户
对 data 只有「进入/列出」（连读文件都不行）。这种部署请改用用户可写目录：
`$env:ARBITER_DATA_DIR = Join-Path $env:LOCALAPPDATA 'arbiter\data'`。
服务/安装器以 **SYSTEM 或管理员**运行时才适合直接收紧 `data`。
⚠️ `-Log` 不要指向被收紧的数据目录（收紧后当前用户失去写权限），指到 `C:\temp` 之类。
⚠️ **旧文档里的只读查看用法** `arbiter -db E:\task-arbiter-v2\data\arbiter.db ...` 在收紧后会
失败（普通用户对 data 只有遍历权、对库文件没有读权限，SQLite 还要写 `-wal`/`-shm`）。
只读查看请用 `arbiter verify -db <路径>`（提权），或把库复制到用户可写目录再打开。

> 本轮（T60）**未对生产 `E:\task-arbiter-v2\data` 执行收紧**（等 Lead 复核后提权跑）。
> 临时目录验证脚本 `scripts\test-data-acl.ps1` 覆盖：不安全基线 check exit 1；harden
> `-DryRun` 不改 ACL；收紧后 check/`-VerifyOnly` exit 0 且幂等；把
> `notify-channels.json` 改回 Users 可读后 check 立即 exit 1（读权限也检查）；敏感文件
> 内容确认不可读；data 根 Users ACE 无 OI/CI（新文件不会继承读权限）。

---

## 8. 3-2-1 备份策略（T72）

**3-2-1 = 至少 3 份数据、2 种介质、1 份异地/离线。** 本项目的落法：

| 份数 | 介质 | 位置 | 由谁产生 | 说明 |
| --- | --- | --- | --- | --- |
| 第 1 份 | 本机磁盘 | `<数据目录>\backups\arbiter-YYYYMMDD-HHmmss.db` | 服务自动（`backupIntervalHours`，默认 24h）+ 手动 `POST /api/backup` | 已有能力，见 §1/§4；VACUUM INTO 一致性快照，滚动保留默认 7 份 |
| 第 2 份 | 第二块介质 | 网盘同步目录 / 移动硬盘 / UNC | `scripts\backup-offsite.ps1 -Destination <目录>` | 复制最新快照 → SHA256 校验 → 按份数滚动清理；见 §8.1 |
| 第 3 份 | 离线/异地 | 拔下来的移动硬盘 / 另一台机器 / 云盘历史版本 | 人定期把第 2 份再拷走（或网盘版本历史） | 防勒索软件加密同步目录：离线副本不常连 |

> 只有第 1 份时，**盘坏/误删/勒索**三者任一都会让备份和主库一起消失 —— 那不是备份，
> 只是「同一块盘上的另一个文件」。

### 8.1 第二副本：`scripts\backup-offsite.ps1`

```powershell
# 复制最新备份到网盘目录（保留 30 份）
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\backup-offsite.ps1 -Destination '<网盘同步目录>'

# 指定数据目录/指定文件（默认 ARBITER_DATA_DIR\backups，再默认 <仓库根>\data\backups）
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\backup-offsite.ps1 `
    -Source '<数据目录>\backups' -Destination '<移动硬盘盘符>\arbiter-backups' -Keep 60

# 换介质前先预览（不复制、不删除）
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\backup-offsite.ps1 -Destination '<目录>' -DryRun
```

行为与约束：

- 默认取源目录里**最新**的 `arbiter-*-.db`；`-File` 可指定某一份；
- 先写 `<目标>.partial` → 校验 SHA256 一致 → 改名成正式文件（断电不会留半截「看起来是
  备份」的文件）；目标已有同内容副本时跳过覆盖；
- `-Keep N` 只清理**目标目录里本功能命名**的旧副本（`arbiter-<时间戳>.db`），用户自己
  放的文件不删；`-Keep 0` = 不清理；
- 目标目录不能等于源目录（同一位置不算第二副本），脚本直接拒绝并退出 1；
- 退出码：`0` 成功且哈希一致；`1` 任何失败（源不存在/不可写/哈希不符/清理失败）。

### 8.2 离线/异地

- **网盘同步目录**：脚本把文件放进同步目录即可；注意「网盘删除会同步删除」—— 离线副本
  仍要靠 §8.3 定期拷走，或开启网盘「历史版本/回收站保留」。
- **移动硬盘**：每月至少接上跑一次 `backup-offsite.ps1 -Keep 60`，拔下离线保存；
  勒索软件运行期间硬盘不在线，这是 3-2-1 里「1 份离线」的价值。
- **另一台机器（UNC）**：目标写 `\\host\share\arbiter-backups`；跨机器时注意 ACL：
  目标目录只给运行备份的账号写权限。

### 8.3 恢复演练（必须有，且要定时做）

备份不演练 = 不知道能不能恢复。演练脚本：`scripts\test-restore-drill.ps1`。

```powershell
# 用最新本地备份演练（没有现成备份时会现场造一份样本，仍然完整走 备份→恢复→verify）
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\test-restore-drill.ps1

# 指定要演练的备份文件 / 指定可执行文件
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\test-restore-drill.ps1 `
    -SourceBackup '<backups目录>\arbiter-20261202-010203.db' -Exe '<arbiter.exe 路径>'
```

脚本做什么（全程隔离，不碰生产）：

1. 建临时目录 + 临时库 + 临时端口；`PROGRAMDATA`/`LOCALAPPDATA` 也指到临时目录；
2. `ARBITER_NOTIFY_DISABLED=1`，绝不对外发通知；
3. 用 `arbiter import` 写入一个 `aiAccessMode=readwrite` 的种子库（恢复端点要写权限，
   只影响临时库）；
4. 起临时实例 → `POST /api/restore` 恢复备份 → 检查 `/api/health`、`/api/state`、
   `/api/metrics`；
5. 停进程 → `arbiter verify` 必须退出码 0（顺便验证非优雅退出后库仍可读）；
6. 清理临时目录（`-KeepTemp` 可保留排障）。

**频率建议**：每月 1 次恢复演练；每次升级/改备份逻辑后加跑 1 次；换机器/迁移后必须跑。
演练失败按「备份不可用」处理，先修链路再谈其它。

### 8.4 演练记录

| 日期 | 命令 | 结果 |
| --- | --- | --- |
| 2026-12-02 | `.\scripts\test-restore-drill.ps1`（无现成备份 → 现场造样本） | **PASS**：备份成功 → 恢复成功（`restoredFrom`/`preRestoreBackup` 正常）→ `state.tasks=1`、`metrics.dbHealthy=true` → 停进程后 `arbiter verify` 退出码 **0**（`schema=1 tables=13/13 integrity=ok tasks=1`） |
| 2026-12-02 | `.\scripts\backup-offsite.ps1 -Source <tmp>\backups -Destination <tmp>\offsite -Keep 2` | **PASS**：复制 1 份并 SHA256 一致；目标预置 4 份 → 清理到 2 份（只删 `arbiter-*`，`user-note.txt` 保留）；重复跑命中「同内容跳过」；`-DryRun` 不写盘；同目录/源不存在均退出 1 |
| 2026-12-02 | 故障注入里的备份失败场景（`docs/FAULT-INJECTION.md` S3） | **PASS**：备份目录不可写 → 审计 `backup_auto_failed` + `state.backupAuto.lastRunOK=false`，服务不崩 |

> 演练记录按次追加；至少保留最近 6 个月。失败记录也要写（写明根因与修复），
> 不能只在成功时记录。

### 8.5 与 §1–§7 的衔接

- 第 1 份的生成/保留/恢复语义**不变**（§1/§2/§4）；3-2-1 只是在外层加「第二副本」与
  「离线/异地」两项；
- 加密备份（T50）仍预留：当前明文备份，异地副本要按**机密数据**保护（网盘加密目录/
  加密移动硬盘），`encrypted` 字段接入后本策略不变；
- 可观测性：备份成功/失败计数见 `GET /api/metrics.counters.backup`，失败原因见
  `state.backupAuto.lastError` 与审计 `backup_auto_failed`（`docs/OBSERVABILITY.md`）。
