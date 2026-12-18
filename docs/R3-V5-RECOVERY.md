# R3-V5 隔离恢复流程（C21；C1 R3-V4 复审 §2.2）

> **状态：待 C1 复核**。本文替代 R3-V4 的“直接替库”人工恢复说明（已撤回，`21d9cdf`）。
> **禁止**：按文件名直接覆盖/替换主库、删除 `-wal/-shm`、删除 `.write-frozen` 哨兵、直接解除冻结。
> 默认配置下，pre-restore 文件可能是 **ABK1 加密封装**（`Settings.BackupEncrypted` 默认 true），扩展名仍是 `.db`；加密封装不能原样当 SQLite 主库。格式/恢复条件/校验不明时**保持冻结、保留现场**。

## 1. 格式识别（不靠扩展名）

- 明文 SQLite：文件头 `SQLite format 3\0`；可被 `backup.ReadHeader` 判为 `ErrNotEncrypted`。
- 加密备份：ABK1 封装（`backup.ReadHeader` 返回 Header，无错）；机器密钥（默认）来自 `<数据目录>\backup-key.bin`（DPAPI 封装，同机同用户可解）；口令加密需要口令。
- 不认识的格式/损坏/口令不明 → 不尝试替库、不猜；保留冻结与文件，记录证据，停止切换。

## 2. 隔离恢复流程（不改原现场，用受支持路径生成候选库）

1. **保全原现场**：不要删除/覆盖原数据目录里的 `arbiter.db`、`-wal/-shm`、日志、`backups\pre-restore-*.db`、`<db>.write-frozen`、`.restore-failure.json`。记录 `live commit`、数据目录、`pre-restore` 文件名、异常响应（`preRestoreBackup`/`rollbackError`/`faultRecord`/`writesFrozen`/`restartProtected`）。原服务可停可留（冻结状态下只读）。
2. **建独立恢复目录**（在生产数据目录之外，例如 `E:\task-arbiter-recovery\<时间>\`）：
   - 新建空库（不要复制原 `arbiter.db`；候选库从 pre-restore 出发，原库不动）；
   - 把要核验的 `pre-restore-*.db` 复制到 `<rec>\backups\`；
   - 若 pre-restore 是**机器密钥加密**：把原 `<数据目录>\backup-key.bin` 复制为 `<rec>\backup-key.bin`（同机同用户；跨机需改走口令备份/另定恢复方案）；口令加密则不需要密钥文件、恢复时提供口令；
   - **不要**复制 `<db>.write-frozen` 或故障记录到恢复目录（候选是隔离实例，不是原现场）。
3. **起隔离实例**（独立端口/独立数据目录）：按部署/本机 CLI 以 `<rec>\arbiter.db` 为库启动**独立** arbiter（例如 `arbiter serve -db <rec>\arbiter.db -addr 127.0.0.1:<隔离端口>`；以实际 CLI 为准）；确认只连隔离库，不连生产端口/不替换服务。
4. **经受支持的 `POST /api/restore`** 在隔离实例上恢复：
   ```json
   {"name":"pre-restore-YYYYMMDD-HHMMSS.db","passphrase":"（口令加密时）"}
   ```
   该路径负责格式识别/解密/schema 预检/事务替换/迁移失败回滚；不要手工解密/拼 SQLite。
5. **核验候选**（全部通过才可进入切换评估）：
   - `GET /api/health`（隔离实例）、`GET /api/state` 可读；
   - 恢复前独有记录（pre-restore 时刻的任务/租约/设置等）存在；schema 版本符合预期；
   - 审计链完整（`/api/audit/verify` 或 `arbiter verify` 对应校验；以实际命令为准）；
   - 隔离实例可写（批准/创建一条测试或内部验证写）、**完全退出后重启隔离实例**，数据与审计仍可读；无 `.write-frozen` 哨兵；
   - 原现场未被改动（原库/哨兵/备份文件 sha/大小与前一致）。
6. **不可还原/校验不明/格式不明**：停止切换；保留原冻结与现场，记录失败证据；不要解除冻结、不要覆盖主库、不要删日志。
7. **切换与解除冻结**：即使候选核验通过，是否切换生产、何时解除原冻结仍须**用户/C1 另行批准**；切换是独立步骤，需另立回滚基线、备份与复验；本文不提供直接覆盖命令。

## 3. 离线工具

现有 `POST /api/restore`（隔离实例）+ `backup.ReadHeader`/密钥文件/备份文件即可完成候选生成与核验；**本轮不新增完整运维平台/离线 CLI**。若现场工具无法完成上述任一步（例如隔离实例无法启动/密钥不可用），停止并上报，不降级为手工替库。

## 4. 隔离验收证据（本轮）

- `TestR3V5_C21_IsolatedPreRestoreRecovery`（`internal/api/r3_v5_test.go`）：
  - 默认加密与显式明文各一份 pre-restore（由迁移失败自动回滚场景产生，源主库与恢复源异内容）；
  - 独立恢复目录新空库 + 复制 pre-restore（加密时复制机器密钥）；经 `backup.Manager.RestoreWith`（与 `/api/restore` 同一受支持路径）恢复：
    - 恢复前独有记录存在、schema 正确、审计链可校验；
    - 候选可写、关闭重开后可读；
    - 原库未被改动、原进程未冻结（源场景回滚成功）；
  - 格式识别：默认加密 pre-restore `backup.ReadHeader` 无错（ABK1）；显式明文为 `ErrNotEncrypted`。
- **边界**：本轮为**同机临时目录隔离副本**（httptest/API 级），**未**在独立 Windows VM/第二台机器或真实生产数据上演练；生产故障注入未做；`pre-restore` 机器密钥跨机不可用；口令备份跨机需口令。C1 §4 序 3 的“独立 Windows 隔离实例”需在真实隔离机上复验（首次停机/重启流程未实测）。
