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

**机密性（T36 + T50 + T67 起）**：`settings.json` / `events.json` 已脱敏，但 `arbiter.db` 是完整库
快照 —— **数据库里仍含微信推送 URL 等密钥明文**（不改库结构无法脱敏）。所以 T50 起
**快照与导出默认加密**（ABK1 封装）：导出物拿走后无法直接解压/用 SQLite 打开，需要
本机机器密钥或导出时给的口令才能解密（见 §3.5）。T67 起机器密钥本身也是 DPAPI 机器
作用域封装（见 §3.5.3），**机器密钥模式 = 本机恢复**；需要跨机请用口令导出。明文时代的
老备份仍可直接恢复（向后兼容），但新产生的备份请按机密数据对待，别放网盘公开链接、
别提交进仓库。备份目录 `data\backups\*.db` 的权限基线见 §7。

## 3.5 加密（T50）

> 一句话：**新建快照/导出默认 AES-256-GCM 加密**（机器密钥），可选口令加密用于跨机
> 恢复；恢复时按文件头 magic 自动识别加密/明文，旧明文备份照常恢复；密钥文件按
> T60 秘密文件基线收紧（SYSTEM/Administrators F，**Users 不可读**）。

### 3.5.1 为什么加密

T36 只能脱敏导出物里的 `settings.json` / `events.json`；`arbiter.db` 快照本身含
微信推送 URL 等密钥明文（改库结构才能脱敏，代价太大）。备份文件一旦被拷走/同步到
网盘/随目录打包发出去，就等于泄漏。T50 在**外层**加加密信封：文件被拿走也打不开；
T36 的脱敏继续保留（两层防护互不替代）。

### 3.5.2 开关与默认值

| 设置字段 | 默认 | 含义 |
|---|---|---|
| `backupEncrypted` | **true（开）** | 新建快照/导出是否加密。`POST /api/settings` 可改，**立即生效**（下一次备份就按新值），`restartRequired=false` |

- 三态指针语义：`nil`（没设置过）= 默认**开**；显式 `false` = 用户关掉（明文）；
  `true` = 显式开。`/api/state` 的 `settings.backupEncrypted` 回传**生效值**（默认开
  时也明确给 `true`），前端可据此回显开关。
- 关闭只影响**新**备份：已经加密的备份照旧可恢复，旧明文备份也照旧可恢复。
- 自动备份（T59）与手动备份走同一套策略；`/api/state.backupAuto.encrypted` 反映
  当前生效策略。

### 3.5.3 机器密钥（默认方案）

| 项 | 值 |
|---|---|
| 路径 | `<数据目录>\backup-key.bin`（与 `arbiter.db` 同级；**不在** `backups\` / `exports\` 里） |
| 内容 | **T67 起是 DPAPI 机器作用域封装文本**（`arbiter-secret:v1:dpapim:...`），解封后是 32 字节 `crypto/rand` 随机数（AES-256 主密钥）；**文件字节里没有明文密钥** |
| 创建时机 | **首次执行加密备份时惰性创建**；`O_CREATE\|O_EXCL` 原子创建，不会覆盖已有密钥；创建后立刻封装（封装失败 → 放弃创建，绝不退回明文） |
| 旧格式兼容 | 升级前留下的 32 字节裸密钥仍可读，并**就地迁移**为封装文本（先自检解封一致再原子替换；失败保留原文件继续用，下次再试）。迁移**不换密钥**，迁移前的机器模式备份仍可恢复 |
| 权限 | 文件 `0600`；并按 T60 秘密文件规则收紧 ACL：**SYSTEM(F) + Administrators(F) + 当前进程用户(R)，不给 BUILTIN\Users**（普通交互用户读不到）。`scripts\check-data-acl.ps1` 的 T60 基线已包含 `backup-key.bin` |
| 外泄边界 | **绝不进日志 / `/api/state` / 审计 / 错误文本**；错误只描述「密钥缺失/长度不对/解封失败」 |
| 可移植性 | **机器绑定**：把 `backup-key.bin` 单独拷到另一台机器/重装系统后**解不开**（DPAPI 主密钥在系统里）。机器密钥模式因此 = **本机恢复** |
| 轮换 | 没有「轮换」入口：替换密钥会让**所有旧的机器密钥加密备份永久无法解密**。需要换机/长期离线请用口令加密导出 |

> ⚠️ **密钥丢失 = 加密备份永久无法恢复**（这正是加密的意义）。删库/重装/换机/换
> Windows 用户配置前，务必先做一份**口令加密导出**并记住口令（见 §3.5.4）。

### 3.5.4 口令加密（跨机恢复 / 长期离线）

- 在 `POST /api/backup` 或 `POST /api/export` 请求体里带
  `{"passphrase":"至少 8 个字符"}` → 强制口令加密（即使设置里关掉了加密也加密）；
- 口令经 `PBKDF2-HMAC-SHA256`（200,000 轮 + 每文件随机 16B salt）派生 256 位文件密钥；
  口令**只在本次请求内存里使用**，不落盘、不进日志/审计/state；API 层限制
  8 字符（按 Unicode 字符计）～1024 字节；
- 在别的机器上恢复：把备份文件放进目标机 `<数据目录>\backups\`，然后
  `POST /api/restore {"name":"arbiter-....db","passphrase":"..."}`（文件名必须符合
  `arbiter-*` / `pre-restore-*` 规则）；
- 解密导出物（zip）：把目标机上的加密文件用 CLI 解回明文 zip 再解压：
  ```powershell
  # 口令来源优先级：-passphrase > 环境变量 ARBITER_BACKUP_PASSPHRASE > -passphrase-stdin
  # 推荐用环境变量/stdin —— -passphrase 会进入命令行历史与进程列表（本机其它用户可读 argv）。
  $env:ARBITER_BACKUP_PASSPHRASE = '<口令>'
  arbiter backup decrypt -in arbiter-export-20261202-010203.zip -out export.zip
  # 或者从 stdin 读一行（避免 argv 留痕）：echo '<口令>' | arbiter backup decrypt -in ... -out ... -passphrase-stdin
  # 机器密钥加密的备份（同机）不用口令，默认读 <数据目录>\backup-key.bin
  arbiter backup decrypt -in data\backups\arbiter-20261202-010203.db -out plain.db
  ```
  `-data-dir` 可指定数据目录（缺省 `ARBITER_DATA_DIR`，否则 `data`）；解密到已有文件
  需 `-force`。**`-in` 与 `-out` 指向同一个文件会被直接拒绝**（先截断再读会丢数据，
  库层同样兜底）。退出码：**0 成功 / 1 用法错误（含同文件拒绝）/ 2 解密失败（口令错、
  密钥缺失、密文被篡改、不是加密备份）**。
- 只想知道一个文件加没加密（不接触密钥）：
  ```powershell
  arbiter backup info -in data\backups\arbiter-20261202-010203.db
  # → ABK1 v1，密钥模式 machine，分块 1048576 字节，…  / 明文（未加密，…）
  ```

### 3.5.5 文件格式与算法（ABK1 v1）

```
偏移  长度  内容
0     4     magic "ABK1"
4     1     version = 1
5     1     flags（bit0-1 密钥模式：0=machine，1=passphrase）
6     1     saltLen = 16
7     1     nonceLen = 8
8     4     chunkSize（大端，默认 1 MiB）
12    16    salt（每文件随机）
28    8     noncePrefix（每文件随机）
36    ...   记录序列：[uint32 大端 sealedLen][sealed]
```

- 每个分块用 `AES-256-GCM` 加密：nonce = `noncePrefix(8B) + 块序号(4B 大端)`，
  AAD = 文件头(36B) + 块序号；每块 sealedLen = 明文长度 + 16B tag；
- 最后一条是**结束标记**（明文长度 0、sealedLen = 16）：在块边界截断、乱序/重放分块、
  尾部拼接垃圾都会被检测出来；
- 机器密钥模式：文件密钥 = `HMAC-SHA256(backup-key.bin, "arbiter-backup-file-key-v1" || salt)`
  —— 每个文件用自己的 salt 派生不同密钥；口令模式：`PBKDF2-HMAC-SHA256(口令, salt, 200000, 32B)`；
- 全程**流式**：快照/导出 zip 多大都只占约两个分块缓冲，不一次性读进内存；
- 只依赖 Go 标准库（`crypto/aes`、`crypto/cipher`、`crypto/hmac`、`crypto/sha256`），
  PBKDF2 按 RFC 2898 手写，不引入第三方依赖。

### 3.5.6 兼容性与错误语义

- **旧明文备份**：文件头不是 `ABK1`（SQLite 头 `SQLite format 3\0` / zip 头 `PK`）→
  按明文走原恢复路径，不需要迁移、不需要先解密；
- **恢复自动识别**：按 magic 判断加密/明文；加密时再按 flags 判断机器密钥/口令，
  口令模式必须提供 `passphrase`；
- **明文兼容不受开关影响**：即使当前设置 `backupEncrypted=true`，旧的明文备份照样能恢复
  （恢复前自动快照则跟随当前设置加密）；
- **错误语义**（不泄露密钥/口令）：
  - 口令备份没给口令 / 口令错 → `400 invalid_param`（提示「该备份用口令加密」「备份口令不正确」，主库不变、不生成 pre-restore）；
  - 机器密钥缺失 → `500 restore_failed`（「机器备份密钥缺失，无法解密该备份」；**不会**自动生成新密钥掩盖问题）；
  - 密文被篡改/文件损坏/截断 → 机器密钥模式是 `500 restore_failed`，**口令模式是
    `400 invalid_param`**（口令错与密文被篡改在 GCM 层不可区分，统一按「口令不正确或
    文件损坏」提示；这是有意为之，错误码差异按密钥模式区分）；
  - 所有失败都发生在动主库之前（解密 → pre-restore 快照 → ATTACH 事务），**不产生半成品、
    主库一个字节都不改**；加密失败时也不会留下半成品备份文件；
- **审计**：`backup_created` / `export_created` / `backup_auto_created` 的 detail 只记
  `encrypted:true/false` 真值，不记任何密钥/口令材料；
- **临时明文文件的边界（复审 P0 修复）**：加密/导出过程中的明文临时件（VACUUM INTO
  的库快照、尚未加密的导出 zip、恢复时解密的库）**不放 `exports\`** —— T60 只给
  `data\exports` `Users(OI)(CI)RX`，放那里等于导出窗口内本机任意用户可读整库明文。
  统一落 `<数据目录>\.backup-tmp`：目录 ACL 为 SYSTEM(F)+Administrators(F)+当前进程
  用户(F)、**无 BUILTIN\Users**，新文件继承同一套 ACL（Windows 实现见
  `internal/secretfile.HardenSecretDir`），与数据目录同盘。正常路径结束即删、异常路径
  `defer` 也会删；只有**进程被强杀/断电**才可能残留一个受秘密 ACL 保护的明文临时文件
  （名字以 `.` 开头，列表/滚动保留/导出契约都不会把它当备份）。发现残留时按机密文件
  处理并直接删除。若目标文件系统不支持 ACL（FAT32 等），服务日志会警告「临时目录 ACL
  收紧失败」，此时只能依赖数据目录基线 + 0600。

### 3.5.7 手工恢复（服务起不来，加密备份）

> **R3-V5 注意**：若现场存在 `<db>.write-frozen` 哨兵（恢复双失败/停写冻结），**不要**按本节/§6 手工替换主库、删哨兵或解除冻结；按 `docs/R3-V5-RECOVERY.md` 用 `arbiter recover` 在独立候选库恢复并另行审批切换。本节仅适用于无冻结哨兵的普通备份恢复。

加密备份**不能**直接改名成 `arbiter.db` 用 SQLite 打开；需要先解密成明文快照再按 §6
的流程恢复：

```powershell
# 1) 解密（机器密钥模式：用本机 data\backup-key.bin；口令模式：加 -passphrase）
arbiter backup decrypt -in data\backups\arbiter-20261202-010203.db -out plain.db
# 2) 用解密出的明文快照替换库（先停服务、先留证，见 §6）
arbiter verify -db plain.db
```

## 4. 保留策略（自动清理）

两个设置（`POST /api/settings`，也参与底部「保存」整份提交）：

| 字段 | 默认 | 合法范围 | 含义 |
|---|---|---|---|
| `backupRetention` | 7 | 0–90 | 自动快照最多保留几份；**0 = 不自动删除** |
| `backupIntervalHours` | 24 | 0–720 | 距上次自动快照满这么多小时才拍；**0 = 关闭定时快照** |
| `backupEncrypted` | **true** | 布尔 | 新建快照/导出是否加密（T50，见 §3.5）；`nil` = 默认开、显式 `false` = 明文 |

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
- **T50 起**：`backupEncrypted` 默认开（加密见 §3.5）；关闭后新备份才是明文，
  已有加密/明文备份都不受影响。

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
| 加密（T50） | 自动快照与手动快照走同一套加密策略（默认开，机器密钥；见 §3.5）；`backup_auto_created` 的 `encrypted` 是实际落盘真值 |

`/api/state.backupAuto` 字段（只增，不改既有键）：

| 字段 | 含义 |
|---|---|
| `enabled` | `backupIntervalHours > 0`（定时快照是否开启） |
| `intervalHours` / `retention` | 当前生效的间隔（小时）与保留份数 |
| `latestBackupAt` / `latestBackupName` | `backups\` 里最新一份自动快照（持久化事实，重启后仍可读；没有则缺省） |
| `lastRunAt` / `lastRunOK` / `lastRunCreated` / `lastRunSkipped` | 本进程最近一次自动检查的时间与结果（重启后在首次检查前缺省） |
| `lastBackupName` / `lastError` | 最近一次成功快照名 / 失败错误摘要（**已脱敏**：本机绝对路径替换为 `<path>`；截断 ≤300 字符） |
| `encrypted` | 当前生效的备份加密策略（T50：`settings.backupEncrypted` 生效值，默认 `true`；实际落盘真值另见 `lastRun` 对应快照的 `encrypted`） |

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
| POST | `/api/backup` | 立即快照；可选请求体 `{"passphrase":"..."}` 强制口令加密；返回 `{ok,name,path,size,createdAt,encrypted}`；写事件 `backup_created` |
| GET | `/api/backups` | `{items:[{name,size,createdAt,encrypted}],totalBytes,retentionDays,intervalHours}`（`retentionDays` 是保留**份数**，沿用任务契约字段名；`encrypted` 按文件头探测，真值） |
| POST | `/api/restore` | 请求体 `{name}`（口令加密备份再加 `passphrase`）；自动识别加密/明文；返回 `{ok,restoredFrom,preRestoreBackup}`；写事件 `backup_restored` |
| POST | `/api/export` | 可选请求体 `{"passphrase":"..."}`；返回 `{ok,name,path,size,createdAt,encrypted}`；写事件 `export_created` |
| GET | `/api/state` | 只增字段 `backupAuto`：自动备份策略/最新快照/上次结果（见 §4.1）；`settings.backupEncrypted` 是生效值 |

T50 起 `/api/backup`、`/api/export` 响应与 `/api/backups` 列表项的 `encrypted` 是
**实际落盘真值**（默认加密 → `true`；设置关闭且没给口令 → `false`）。加密备份/导出物
是 ABK1 封装，需用 §3.5 的 CLI 或口令恢复；`passphrase` 只用于该次请求，不回显、不落盘。

错误语义：

- `400 invalid_param`：名字不合法 / 缺 `name` / 设置越界 / 口令太短（<8 字符）/
  口令备份没给口令 / 口令不正确；
- `404 not_found`：备份文件不存在；
- `405 method_not_allowed`：方法不对；
- `500 backup_failed` / `restore_failed` / `export_failed` / `io_error`：IO/恢复失败
  （恢复失败时错误文本里会带上 pre-restore 备份名，可用它回滚；加密备份的机器密钥
  缺失/密文被篡改也走 `500 restore_failed`，错误文本不含密钥）。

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

> **冻结/双失败现场**（存在 `<db>.write-frozen`）：不要停下述手工步骤直接挪库/替换/删哨兵；先按 `docs/R3-V5-RECOVERY.md`（`arbiter recover` 生成独立候选库并核验），切换/解除冻结另行审批。

备份默认加密（ABK1 封装），**先判类型再替换**，不能一律改名成 `arbiter.db`：

1. 停服务（`Stop-Service`；桌面端从托盘退出）；
2. **先判断文件类型**（只读、不接触密钥）：
   ```powershell
   arbiter backup info -in data\backups\arbiter-20261202-010203.db
   # → 明文（未加密，…）  或  ABK1 v1，密钥模式 machine / passphrase
   ```
3. **若是加密备份：先解密成明文快照**（见 §3.5.7）：
   - 机器密钥模式（同机）：默认读本机 `<数据目录>\backup-key.bin`；
   - 口令模式（跨机/长期离线）：加 `-passphrase`、环境变量 `ARBITER_BACKUP_PASSPHRASE`
     或 `-passphrase-stdin`；
   ```powershell
   arbiter backup decrypt -in data\backups\arbiter-20261202-010203.db -out plain.db
   ```
   拿不到机器密钥（换机/重装/换 Windows 用户配置/密钥被删）时，机器密钥模式的备份
   **永久无法解密**；只能用此前做过的口令加密导出（见 §3.5.4、§8.2）。
4. 把当前库挪走留证：`data\arbiter.db` → `arbiter.db.broken`（同目录的 `-wal`/`-shm` 一并挪走）；
5. 把（解密后的）明文快照**复制**（不要移动，保留备份）并重命名为 `arbiter.db`；
6. 起服务，用 `arbiter verify -db data\arbiter.db` 或桌面端核对任务/课表数量；
7. 确认无误后再删 `arbiter.db.broken`。

> 也可以把备份/解密文件放到任意位置用 `arbiter verify -db <路径>` 先验证再替换。
> ⚠️ **加密备份不能直接换名当库用**：ABK1 文件不是 SQLite，改名后服务/`arbiter verify`
> 会报 `file is not a database` —— 先回头看第 2、3 步是不是漏了解密。旧明文备份则是
> 标准 SQLite 文件，可跳过第 3 步。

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

### 恢复加密备份报「解密失败 / 机器密钥缺失 / 需要 passphrase」？

- **需要 passphrase**：这是口令加密的备份（导出到别的机器/长期离线保存的那种），恢复时
  必须带口令：`POST /api/restore {"name":"...","passphrase":"..."}`；
- **解不开（口令不正确 / 密文被篡改）**：先确认口令大小写/空格；文件被改动过（网盘同步
  冲突、复制中断）会触发 GCM 认证失败，这种文件不可信，换一份备份；
- **机器备份密钥缺失/解封失败**：`<数据目录>\backup-key.bin` 被删/被换/换了 Windows 用户配置
  → 机器密钥模式的备份**永久无法解密**（这是加密的语义，不会自动重建密钥糊弄过去）。
  T67 起该文件是 **DPAPI 机器作用域封装**：换机器/重装系统/换用户后即使文件还在也解不开
  （日志/响应会描述「解封失败」而不是「缺失」），属于同一个不可恢复边界。
  以后请定期做口令加密导出到离线介质；升级/重装/换机前尤其要先做；
- **想手工打开加密备份**：先 `arbiter backup decrypt`（见 §3.5.7），不要直接改名成
  `arbiter.db`。
- **不确定文件加没加密**：`arbiter backup info -in <文件>`（只读，不接触密钥）。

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

# T50 备份加密：机器密钥/口令 roundtrip、GCM 篡改检测、密钥丢失、旧明文兼容、
# 并发备份、大文件（多分块/整块边界）、导出物解密、Windows 密钥文件 ACL
go test ./internal/backup -run "Crypto|Encrypted|Key|Passphrase|Legacy|Concurrent"

# API 端到端：默认加密/关闭明文、口令创建与恢复、错口令/缺口令、机器密钥缺失、
# 旧明文备份兼容、导出加密、/api/state 与审计不泄漏密钥/口令
go test ./internal/api -run "BackupEncrypted|EncryptedBackup|PassphraseBackup|MachineKeyMissing|LegacyPlaintext|ExportEncrypted"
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
| `data\.backup-tmp`（T50 明文临时目录，首次加密/导出时自动创建） | 是 | `SYSTEM (OI)(CI)F` + `Administrators (OI)(CI)F` + 当前进程用户 `(OI)(CI)F`（可继承；**无 Users**：VACUUM 明文快照/未加密导出 zip/解密临时库只在这里短暂存在） |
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
- **T50 备份密钥**：`backup-key.bin` 在首次加密备份时由服务创建，并**立刻**按上面的
  秘密文件基线收紧 ACL（与 `lan-token.txt` 同一套逻辑；失败只记警告、可用本脚本
  补收紧）。文件不存在时脚本按「存在才处理」跳过，所以新机器不必先跑脚本也能正常
  加密备份；生产验收时若已产生密钥，`check-data-acl.ps1` 会一并校验它。
- **T50 明文临时目录**：`.backup-tmp` 由服务在首次需要时创建并**立刻**按秘密目录基线
  收紧（可继承 ACE，子文件自动继承；失败只记警告）。它只放短生命周期的明文临时件
  （VACUUM 快照 / 未加密导出 zip / 解密临时库），正常结束即删、异常断电最多残留受
  秘密 ACL 保护的文件。**为什么不能放 `data\exports`**：T60 给 exports 的是
  `Users(OI)(CI)RX`（本机可读的排查/脱敏材料），明文整库临时件放那里 = 导出窗口内
  任意本机用户可读整库明文（复审 P0）。
- ⚠️ **关闭加密后的最终导出物是明文**：`backupEncrypted=false` 时 `POST /api/export`
  产物是未加密 zip，落在 `data\exports`（Users 可读，T60 有意保留的排查材料）。这是
  用户显式降级；如果数据目录有其它可读用户，不要关闭加密，或导出后立即把文件移到
  受控位置。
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
- **加密兼容（T50，必须知道）**：默认备份是**机器密钥加密**的 —— `backup-key.bin` 只
  在本机数据目录，换机器/重装/换 Windows 用户配置后**无法恢复**。所以第 2/3 份异地
  副本必须二选一：
  1. **口令加密导出（推荐）**：`POST /api/export {"passphrase":"..."}`（或
     `POST /api/backup {"passphrase":"..."}`）生成跨机可恢复的 ABK1 文件，口令单独
     保管（不进网盘明文、不写脚本）；恢复时用 `-passphrase`/环境变量；
  2. **连机器密钥一起备份**：把 `<数据目录>\backup-key.bin` 与副本放同一受控介质。
     密钥本身是 S3 机密，和备份同盘等于「锁和钥匙放一起」，只适合同机灾难恢复，
     不能防介质被盗。
  - 明文旧备份不需要密钥（能直接恢复），但按机密数据保护，且不再推荐新产生；
  - 只把**加密备份**拷到异地、却不拷密钥也不给口令 = 那份副本不可用（3-2-1 的
    「可恢复性」不成立）。

### 8.3 恢复演练（必须有，且要定时做）

备份不演练 = 不知道能不能恢复。演练脚本：`scripts\test-restore-drill.ps1`。

```powershell
# 用最新本地备份演练（没有现成备份时会现场造一份样本，仍然完整走 备份→恢复→verify）
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\test-restore-drill.ps1

# 指定要演练的备份文件 / 指定可执行文件
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\test-restore-drill.ps1 `
    -SourceBackup '<backups目录>\arbiter-20261202-010203.db' -Exe '<arbiter.exe 路径>'

# T50 加密备份的两种演练口径：
#  a) 机器密钥加密（同机）：脚本自动从 <源数据目录>\backup-key.bin 复制密钥进隔离实例；
#     源备份不在 *\backups\ 下时用 -SourceKeyFile 显式指定：
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\test-restore-drill.ps1 `
    -SourceBackup '<X>\backups\arbiter-20261202-010203.db' -SourceKeyFile '<X>\backup-key.bin'

#  b) 口令加密（跨机）：用 -Passphrase 或环境变量（推荐，argv 不留痕）：
$env:ARBITER_BACKUP_PASSPHRASE = '<口令>'
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\test-restore-drill.ps1 `
    -SourceBackup '<导出的备份>\arbiter-20261202-010203.db'
```

脚本做什么（全程隔离，不碰生产）：

1. 建临时目录 + 临时库 + 临时端口；`PROGRAMDATA`/`LOCALAPPDATA` 也指到临时目录；
2. `ARBITER_NOTIFY_DISABLED=1`，绝不对外发通知；
3. 用 `arbiter import` 写入一个 `aiAccessMode=readwrite` 的种子库（恢复端点要写权限，
   只影响临时库）；
4. **先选外部备份并判加密类型**（`arbiter backup info`）：机器密钥模式在启动实例
   **之前**把源 `backup-key.bin` 复制进临时数据目录（否则实例启动时的自动备份会生成
   一份新密钥，源备份就永远解不开了）；口令模式把 passphrase 放进恢复请求；明文不需要；
5. 起临时实例 → `POST /api/restore` 恢复备份 → 检查 `/api/health`、`/api/state`、
   `/api/metrics`（**外部备份**的内容由备份本身决定：不强制任务非空；实例启动时若已有
   最新备份会跳过自动备份，`counters.backup.ok=0` 属正常，只校验接口可读）；
6. 停进程 → `arbiter verify` 必须退出码 0（顺便验证非优雅退出后库仍可读）；
7. 清理临时目录（`-KeepTemp` 可保留排障）。

**频率建议**：每月 1 次恢复演练；每次升级/改备份逻辑后加跑 1 次；换机器/迁移后必须跑。
演练失败按「备份不可用」处理，先修链路再谈其它。

### 8.4 演练记录

| 日期 | 命令 | 结果 |
| --- | --- | --- |
| 2026-12-02 | `.\scripts\test-restore-drill.ps1`（无现成备份 → 现场造样本） | **PASS**：备份成功 → 恢复成功（`restoredFrom`/`preRestoreBackup` 正常）→ `state.tasks=1`、`metrics.dbHealthy=true` → 停进程后 `arbiter verify` 退出码 **0**（`schema=1 tables=13/13 integrity=ok tasks=1`） |
| 2026-12-02 | `.\scripts\backup-offsite.ps1 -Source <tmp>\backups -Destination <tmp>\offsite -Keep 2` | **PASS**：复制 1 份并 SHA256 一致；目标预置 4 份 → 清理到 2 份（只删 `arbiter-*`，`user-note.txt` 保留）；重复跑命中「同内容跳过」；`-DryRun` 不写盘；同目录/源不存在均退出 1 |
| 2026-12-02 | T50 复审修复后：加密备份演练（机器密钥 `-SourceKeyFile` / 口令 env / 缺 key 负例） | **PASS**：机器密钥与口令两种加密备份均恢复成功、`arbiter verify` 退出码 0；缺机器密钥时脚本明确失败（非 0，提示 key/口令）；外部备份场景不再误报「任务为空/计数为 0」 |
| 2026-12-02 | 故障注入里的备份失败场景（`docs/FAULT-INJECTION.md` S3） | **PASS**：备份目录不可写 → 审计 `backup_auto_failed` + `state.backupAuto.lastRunOK=false`，服务不崩 |

> 演练记录按次追加；至少保留最近 6 个月。失败记录也要写（写明根因与修复），
> 不能只在成功时记录。

### 8.5 与 §1–§7 的衔接

- 第 1 份的生成/保留/恢复语义**不变**（§1/§2/§4）；3-2-1 只是在外层加「第二副本」与
  「离线/异地」两项；
- 加密备份（T50）已落地：默认机器密钥加密（本机副本天然加密）；**异地/离线副本必须
  口令加密**（见 §8.2），否则换机器不可恢复；加密只防「文件被拿走」，介质本身仍按
  机密数据管理（网盘加密目录/加密移动硬盘依然推荐）；明文旧备份仍可恢复；
- 可观测性：备份成功/失败计数见 `GET /api/metrics.counters.backup`，失败原因见
  `state.backupAuto.lastError` 与审计 `backup_auto_failed`（`docs/OBSERVABILITY.md`）。
