# R3-V5 隔离恢复流程（C21；C1 R3-V4 复审 §2.2）

> **状态：待 C1 复核**。本文替代 R3-V4 的“直接替库”人工恢复说明（已撤回，`21d9cdf`）。
> **禁止**：按文件名直接覆盖/替换主库、删除 `-wal/-shm`、删除 `.write-frozen` 哨兵、直接解除冻结。
> 默认配置下，pre-restore 文件可能是 **ABK1 加密封装**（`Settings.BackupEncrypted` 默认 true），扩展名仍是 `.db`；加密封装不能原样当 SQLite 主库。格式/恢复条件/校验不明时**保持冻结、保留现场**。

## 1. 格式识别（不靠扩展名）

- 明文 SQLite：文件头 `SQLite format 3\0`；`backup.ReadHeader` 返回 `ErrNotEncrypted`。
- 加密备份：ABK1 封装（`backup.ReadHeader` 返回 Header，无错）；机器密钥（默认）来自 `<数据目录>\backup-key.bin`（DPAPI 封装，同机同用户可解）；口令加密需要口令。
- 不认识的格式/损坏/口令不明 → 不尝试替库、不猜；保留冻结与文件，记录证据，停止。

## 2. 最小离线恢复入口：`arbiter recover`（R3-V5 新增；不依赖 HTTP/不改原现场）

```powershell
# 机器密钥加密：先把原数据目录的 backup-key.bin 复制到独立恢复目录（同机同用户）
# 口令加密：不需要 key 文件，用 -passphrase 或环境变量 ARBITER_BACKUP_PASSPHRASE
arbiter recover -from <pre-restore 文件路径> -out <新候选库.db> -data-dir <独立恢复目录> `
    [-passphrase <口令>] [-expect-task <恢复前独有任务ID> ...]
```

- `-from`：要恢复的 pre-restore/备份文件（明文或 ABK1；只读，不修改）；文件名须为受支持名称（`pre-restore-*` / `arbiter-*`）。
- `-out`：**必须不存在**的新候选库路径；不得等于 `-from`（拒绝覆盖恢复源/原库）。
- `-data-dir`：独立恢复目录（默认 `-out` 所在目录）；**不得等于恢复源所在目录、不得含 `arbiter.db`/`arbiter.db.write-frozen`（会直接拒绝）**；CLI 把恢复源复制到 `<data-dir>\backups\`；机器密钥加密时要求 `<data-dir>\backup-key.bin` 已存在（不自动读取/复制生产密钥）；口令备份不需要。
- `-expect-task`（可重复）：必须存在于候选库的恢复前独有任务 ID；缺一即失败，不返回可用候选。
- 退出码：0 成功（stdout JSON 摘要：`schemaVersion/tasks/leases/auditEvents/auditOk/stateWriteOk/auditProbeOk/reopenOk/expectFound/out/from`）；1 失败（原现场不动；独立目录内可能留下候选/中间文件供排障，重试请换新 `-out`）。
- 口令只经内存/环境变量，不写日志；建议用环境变量避免出现在命令行历史。**口令加密源目前未纳入自动化测试**（经 `RestoreWith` 复用同一路径；后续补例）。

**内部流程（受支持路径，不是手工拼库）**：复制恢复源到隔离 `backups` → `backup.Manager.RestoreWith`（格式识别/解密/schema 预检/事务替换）→ 候选库 `MigrateTo(当前 schema)`（迁移失败回滚空候选并报错）→ 校验**真实库结构版本** `StoredSchemaVersion()==store.SchemaVersion`（不把 `Load` 的常量字段当版本）→ `Load` 状态/任务数 → `VerifyAuditChain` → 指定任务 ID 核对 → 状态写探针 + 审计写探针 → 关闭并重开候选库再校验版本/状态/审计 → 输出 JSON。**不触碰原库、原 `-wal/-shm`、原哨兵、原日志**。

> 为什么不写“用隔离实例 `POST /api/restore`”：`serve` 的 `DataDir` 只认 `ARBITER_DATA_DIR` 或默认 `data`（不是 `-db` 所在目录），新建空库默认 `aiAccessMode=readonly`，`/api/restore` 会被 403 挡住；在没有桌面身份链时不可用。`arbiter recover` 是经测试的受支持离线入口，不依赖这些前置。

## 3. 核验与切换

- 必过：`arbiter recover` exit 0，JSON 中 `schemaVersion==当前 schema`、`auditOk/stateWriteOk/auditProbeOk/reopenOk==true`、`expectFound` 含全部预期独有任务 ID；候选库可被 `arbiter verify`（若适用）/`store.Open` 读取；原现场各文件未被改动（大小/sha 与操作前一致）。
- 候选查看优先用离线 `arbiter verify`/`arbiter recover` 结果；如确实起隔离实例查看：**必须**显式设置 `ARBITER_DATA_DIR=<独立恢复目录>`（否则备份/密钥/日志会落到 `cwd\data` 或生产数据目录）。注意默认 `aiAccessMode=readonly` 仍放行部分调度写（如 `/api/tasks`、`/api/acquire`），`serve` 也写全局 `service-addr.json`；不要用隔离实例做写/恢复验证或绕过访问档。
- **切换与解除原冻结**：即使候选全部通过，是否切换生产、何时解除原冻结仍需**用户/C1 另行批准**；切换是独立步骤，需另立回滚基线/备份/复验；本文不提供直接覆盖主库命令。
- 失败/格式不明/`expectFound` 缺/版本不符/审计或重开失败：**停止**，保留原冻结与现场，记录失败输出；不删哨兵、不解除冻结、不覆盖主库。

## 4. 隔离验收证据与边界

- 测试：`TestR3V5_C21_IsolatedPreRestoreRecovery`（`internal/api/r3_v5_test.go`）**调用与 CLI 相同的 `backup.RecoverIsolated` 核心**，对默认加密与显式明文 pre-restore 各一份：
  - 异内容主库+恢复源（迁移失败自动回滚产生 pre-restore）；`backup.ReadHeader` 识别 ABK1/明文；
  - 独立目录新候选库 + 复制机器密钥（加密时）；`RecoverIsolated` 全流程；
  - 校验真实 `StoredSchemaVersion()==store.SchemaVersion`（恢复后/重开）、恢复前独有任务存在（`ExpectTaskIDs`）、审计链、状态写/审计写探针、关闭重开；
  - 原库未改动、原进程未冻结（源场景回滚成功）；
- **边界（不冒称）**：C21 测试为**同机临时目录隔离副本 + 离线 CLI 核心**，**未**在独立 Windows VM/第二台机器演练，未做真实生产故障/停机演练（C1 §4 序 3 的“独立 Windows 隔离实例”尚未关闭）；`pre-restore` 机器密钥跨机不可用；口令备份跨机需口令；不新增完整运维平台。
