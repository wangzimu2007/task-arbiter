# R3-V5/V6 隔离恢复流程（C21 + R3-V6 C27；C1 R3-V4 复审 §2.2 / R3-V5 复审 P1/P2）

> **状态：R3-V6 待 C1 复核**。直接替库人工恢复说明保持暂停（`21d9cdf`）。
> **禁止**：直接覆盖/替换主库、删除 `-wal/-shm`、删除 `.write-frozen` 哨兵、直接解除冻结。
> 默认配置下 pre-restore 可能是 **ABK1 加密封装**（`Settings.BackupEncrypted` 默认 true），扩展名仍是 `.db`；格式/恢复条件/校验不明时**保持冻结、保留现场**。

## 1. 格式识别（不靠扩展名）

- 明文 SQLite：文件头 `SQLite format 3\0`；`backup.ReadHeader` 返回 `ErrNotEncrypted`。
- 加密备份：ABK1 封装；机器密钥（默认）来自原数据目录 `backup-key.bin`（DPAPI，同机同用户）；口令加密需口令。
- 不认识的格式/损坏/口令不明 → 不替库、不猜；保留冻结与文件，记录证据，停止。

## 2. 最小离线入口：`arbiter recover`（R3-V6：C27 工作目录/文件身份隔离 + 完整性）

```powershell
# 机器密钥加密：-key-file 指向原数据目录 backup-key.bin（只读；会被复制到隔离 engine）
# 口令加密：不需要密钥，用 -passphrase 或环境变量 ARBITER_BACKUP_PASSPHRASE
arbiter recover -from <pre-restore/备份文件> -work-dir <本次新建工作目录> `
    [-out <work-dir 内候选库>] [-key-file <机器密钥文件>] `
    [-expect-task <任务ID> ...] [-expect-title '<任务ID>=<标题>' ...]
```

- `-from`：要恢复的 pre-restore/备份（明文或 ABK1；**只读**）；文件名须为受支持名称（`pre-restore-*` / `arbiter-*`）。
- `-work-dir`：**必须不存在**的新目录（本次运行独占新建；`os.Mkdir` 独占；已存在/位于恢复源目录/恢复源在其中的情形直接拒绝）；父目录须存在。预置输入与本次新建写分区：
  - `input/`：恢复源只读副本（O_EXCL 新建）；
  - `engine/`：Manager DataDir——`backups/` 内 O_EXCL 预置源 + 本次 `pre-restore-*` 新快照、`backup-key.bin`（由 `-key-file` 只读复制，O_EXCL）；
  - 候选库：默认 `<work-dir>/candidate.db`；`-out` 必须在 work-dir 内、不在 `input/`/`engine/` 下、不得已存在（O_EXCL 占位）；不得等于/位于恢复源目录。
- `-expect-task`（可重复）：必须存在于候选库的任务 ID；`-expect-title 'ID=标题'`（可重复）：关键内容（标题）必须匹配；缺/错即失败。
- 原件/密钥前后 SHA256 对比：恢复源或 key-file 在恢复期间发生变化 → 拒绝为可用候选。失败保留独立 work-dir 现场（重试换新目录）。
- 退出码：0 成功（stdout JSON：`workDir/out/from/fromSha256/keyFileSha256/schemaVersion/.../integrityOk/auditOk/titleChecks/stateWriteOk/auditProbeOk/reopenOk`）；1 失败（原现场不动；work-dir 保留）。
- 口令只经内存/环境变量，不写日志；建议用环境变量避免出现在命令行历史。**口令加密源当前未纳入自动化测试**（经同一 `RestoreWith` 路径；后续补例）。

**内部流程（受支持路径，不手工拼库）**：恢复源只读复制（input + engine/backups，O_EXCL，摘要核对）→ `backup.Manager.RestoreWith`（格式识别/解密/schema 预检/事务替换；新 pre 快照 O_EXCL）→ 候选 `MigrateTo(当前 schema)`（失败回滚空候选并报错）→ **完整性/结构** `store.VerifyExpected(SchemaVersion)`（含 `PRAGMA integrity_check`/缺表/settings JSON）→ 真实 `StoredSchemaVersion` → `Load` 业务状态可解码 → `VerifyAuditChain` → 期望任务 ID + 标题 → 状态写 + 审计写探针 → 关闭并重开候选库 → 再核完整性/版本/Load/审计/探针事件持久 → 原件/密钥前后摘要。**不触碰原库/原哨兵/原日志/既有副本。**

## 3. 核验与切换

- 必过：`arbiter recover` exit 0，JSON `schemaVersion==当前 schema`、`integrityOk/auditOk/stateWriteOk/auditProbeOk/reopenOk==true`、`expectFound` 含全部预期 ID；原件/密钥/既有副本未被修改；失败保留 work-dir 排障。
- 候选查看优先用离线 `arbiter verify`/`recover` 结果；如确实起隔离实例查看：**必须**显式 `ARBITER_DATA_DIR=<隔离数据目录>`（否则备份/密钥/日志落到 `cwd\data` 或生产目录）。默认 `aiAccessMode=readonly` 仍放行部分调度写（`/api/tasks`、`/api/acquire` 等），`serve` 也写全局 `service-addr.json`；不要用隔离实例做写/恢复验证或绕过访问档。
- **切换与解除原冻结**：即使候选全部通过，是否切换生产、何时解除原冻结仍需**用户/C1 另行批准**；切换独立步骤，另立回滚基线/备份/复验；本文不提供直接覆盖主库命令。
- 失败/格式不明/`expectFound` 缺/标题不符/完整性/审计/重开失败/原件摘要变化：**停止**，保留冻结与现场；不删哨兵、不解除冻结、不覆盖主库。

## 4. 隔离验收证据与边界

- C21（R3-V5 复审接收）：默认加密 + 明文两份 pre-restore；`RecoverIsolated`（独立 WorkDir + 机器密钥/口令）全流程；`TestR3V5_C21_IsolatedPreRestoreRecovery`。
- **R3-V6 C27**：`TestR3V6_C27_RecoverWorkDirIdentityAndIntegrity`：合法 WorkDir/默认 Out、重复 WorkDir 拒绝、Out 越界/落在 engine/backups 或 input 拒绝、WorkDir 位于源目录拒绝、同名异源两份不互相截断且原件摘要不变、标题关键内容不符失败（work-dir 保留）、坏源失败、自定义 Out 允许。
- **R3-V6 C26**：`TestR3V6_C26_BadJSONNewContentRollsBackVerified`、`_BadAuditChainNewContentRollsBackVerified`、`_BadRollbackTargetStaysFrozen`：解冻前只读核验（版本/完整性/Load/审计/不变量）；坏新内容→受控回滚并核回滚目标；坏回滚目标→留冻；排队写对照（成功各一次/冻结全拒）。
- **边界（不冒称）**：同机临时目录隔离 + 离线 CLI 核心；**未**在独立 Windows VM/第二台机器演练（C1 §4 序 3 / R3-V6 C31 仍开放）；未做真实生产故障/停机；机器密钥跨机不可用；口令备份跨机需口令且未自动化；不新增完整运维平台。

## 5. R3-V5 复审留项对应

- C21 P1 路径身份：work-dir 独占 + 分区 + O_EXCL + Out 限制 + 摘要前后（C27）。
- C21 P2 完整性：`VerifyExpected` 完整性/版本/Load/审计/标题/探针/重开（C27）。
- C26 C20/C22 解冻前核验：见 `docs/R3-V6-IMPL.md`。
- 独立 Windows 演练（C31）：未做，保留为开放项，不称“普通用户可独立停机恢复”。

## 6. R3-V7 C35 补充（目录保护边界；2026-12-18）

- 源在 `<数据根>\backups\` 下（含其任意更深子目录）时，`-work-dir` **不得位于该数据根内**（包括数据根其他子目录）；必须使用独立私有写区。
- `-work-dir` 父链若含 symlink/junction（reparse point）或路径身份检查失败 → **fail-stop**（不创建、不写入）；不靠字面父链证明排除；身份不明即停。
- 失败时保留独立 work-dir 材料供排障；**受控保存**（不复制到原现场/不覆盖既有副本）；本机无需为测试开启 symlink 权限。
- 以上不声称覆盖所有并发/别名路径变化；C31 独立 Windows 演练仍开放；不切库/不解除冻结/不部署。
