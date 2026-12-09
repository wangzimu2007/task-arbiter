# 安全事件响应手册（T68）

> 面向：本机用户 / 维护者。**先取证、再止损、最后恢复**；每一步都留时间线与证据。
> 相关：`docs/SECURITY.md`（威胁与残余风险）、`docs/OPERATIONS.md`（日常运维）、
> `docs/BACKUP.md`（备份恢复）、`docs/AUDIT-LOG.md`（审计链语义）、
> `docs/SINGLE-WRITER.md`（双写处置）。
>
> 本文所有命令只做**只读取证**；标「处置」的才是改状态动作。命令里的
> `<工作目录>` / `<数据目录>` / `<安装目录>` 按部署实际填（生产典型为
> `<工作目录>\bin\arbiter.exe`、`<数据目录>\arbiter.db`、`C:\Program Files\arbiter`），
> 不写死路径。**生产 data 收紧后，读库/ACL 需要管理员 PowerShell**。
> 最后更新：2026-12-02（main `6fe68fe`）。

---

## 0. 通用原则与准备

1. **先取证，后动手**：在重启/杀进程/改 ACL 之前，先记录当前状态（服务、进程、端口、
   文件哈希/mtime、审计事件、日志尾部）。重启会轮换 capability、可能改变证据。
2. **时间线**：所有步骤记录 `Get-Date -Format o` + 命令 + 输出摘要到一份临时记录
   （不要写进生产 data 目录；放 `%TEMP%` 或你自己的排障目录）。
3. **只跑只读命令**：不要在生产库上跑测试/对拍；任何测试实例必须
   `ARBITER_NOTIFY_DISABLED=1` + 临时 `-workdir`（见 `docs/TESTING.md`）。
4. **不自行扩大破坏**：不确定时先停服务不如先取证；确认要止损时优先「切断入口」
   （关 LAN/轮换令牌/停服务），而不是删数据。
5. **恢复后复盘**：每次事件都要回答「检测手段是否有效 / 处置是否最小 / 需要什么永久修复」，
   并把缺口写进 `docs/PENDING-FIXES.md` 或安全文档，而不是只在聊天里说。

**通用取证包（先跑这一组）**

```powershell
# 1) 服务与进程
Get-Service TaskArbiterV2 | Format-List Name,Status,StartType
Get-CimInstance Win32_Service -Filter "Name='TaskArbiterV2'" |
  Select-Object Name,State,StartName,PathName,StartMode,ProcessId

# 2) 端口绑定（应只有 127.0.0.1:<port>；出现 0.0.0.0/:: 说明 LAN 开了）
Get-NetTCPConnection -State Listen |
  Where-Object { $_.LocalPort -eq 8787 } |
  Select-Object LocalAddress,LocalPort,OwningProcess

# 3) 健康与版本
Invoke-RestMethod http://127.0.0.1:8787/api/health | ConvertTo-Json -Compress

# 4) 最近审计事件（新的在前；kind 支持前缀匹配）
Invoke-RestMethod 'http://127.0.0.1:8787/api/audit?limit=50' | ConvertTo-Json -Depth 6

# 5) 服务日志尾部
Get-Content '<工作目录>\logs\service.log' -Tail 80
```

> 严格模式（`localAuthRequired=true`）下上面这些本机请求也要令牌：从
> `%PROGRAMDATA%\arbiter\lan-token.txt` 读（普通用户可读），请求带
> `-Headers @{ 'X-Arbiter-Token' = (Get-Content ... -Raw).Trim() }`。**不要把令牌贴进记录**。

---

## 1. 疑似局域网令牌（lan-token）泄露

**症状**：令牌出现在聊天/日志/截图/提交里；或发现陌生设备访问过；或 `/api/lan-info`
显示 `configured=true` 而你没开过 LAN。

### 1.1 检测

```powershell
# 令牌位置（数据目录副本 + 机器级只读副本）
Get-Item '<数据目录>\lan-token.txt','%PROGRAMDATA%\arbiter\lan-token.txt' -ErrorAction SilentlyContinue |
  Select-Object FullName,Length,LastWriteTime

# 当前是否开了局域网 / 严格模式（看 settings）
Invoke-RestMethod http://127.0.0.1:8787/api/security/presets | ConvertTo-Json -Depth 5

# 近期有没有令牌相关动作（轮换不写独立审计事件，只能看整体时间线 + 文件 mtime + 服务日志）
Invoke-RestMethod 'http://127.0.0.1:8787/api/audit?since=2026-12-01T00:00:00%2B08:00&limit=200' |
  Select-Object -ExpandProperty items |
  Where-Object { $_.kind -match 'security_preset|lan|token|settings' } |
  Format-Table at,kind,actor
Select-String -Path '<工作目录>\logs\service.log' -Pattern '令牌|token|监听' | Select-Object -Last 20
```

### 1.2 确认

- 令牌文件是否在**非预期时间**被读过/改过（mtime）；
- 是否 `lanAccess=true`、是否有防火墙入站规则（`Get-NetFirewallRule -DisplayName 'task-arbiter LAN API'`）；
- 路由/代理日志（如果有）里是否有 `<本机IP>:8787` 的访问。

### 1.3 处置（止损，按顺序）

1. **如果不是你开的 LAN**：切回 `local-readonly` 档（关 LAN，需 `confirm` 对 lan 档才需要；
   从 `lan-*` 切到 `local-readonly` 不需要 confirm）：

   ```powershell
   $body = @{ name = 'local-readonly' } | ConvertTo-Json
   Invoke-RestMethod -Method Post -Uri http://127.0.0.1:8787/api/security/preset `
     -ContentType 'application/json' -Body $body
   # 生效后建议重启服务（lanAccess 变化需要重启才改绑定；预设接口返回 restartRequired）
   Restart-Service TaskArbiterV2
   ```

2. **轮换令牌**（等同重置局域网密码；仅本机可调）：

   ```powershell
   Invoke-RestMethod -Method Post -Uri http://127.0.0.1:8787/api/lan-token/rotate | ConvertTo-Json
   # 需要新值再显式回读（不要贴进聊天/记录）：
   # Invoke-RestMethod -Method Post -Uri http://127.0.0.1:8787/api/lan-token/reveal `
   #   -ContentType 'application/json' -Body '{"confirm":true}'
   ```

3. 如果开了防火墙规则且不需要 LAN：`.\scripts\lan-firewall.ps1 -Action remove -Port 8787`（管理员）。
4. 如果令牌来自**提交/公开泄漏**：按 1.4 恢复后，评估 git 历史清理（`git filter-repo` 属重写历史，
   需用户确认；优先「当作已泄露 → 轮换 + 评估影响」而不是先改历史）。

### 1.4 恢复

- 新令牌只落服务端文件，**更新所有使用方**（桌面端重启后自动重读；手机/PWA/ICS 订阅要重新拿令牌）；
- 若在严格模式：确认桌面端/脚本从 `%PROGRAMDATA%\arbiter\lan-token.txt` 读到新值后正常；
- 验证：`Invoke-RestMethod http://127.0.0.1:8787/api/health`、桌面端能打开、局域网设备用旧令牌被 401。

### 1.5 复盘与回滚

- 复盘：令牌是怎么出去的（日志/截图/提交/贴到公开仓库）？哪个环节该脱敏？
  如果是本机进程读取后外传 → 属于「同用户软边界」（`SECURITY.md` R4），考虑收紧
  ProgramData 副本方案（需评估交互脚本兼容性）。
- 回滚：令牌轮换**不可回滚**（旧值已失效）。若轮换导致某个消费方失效，改消费方配置，
  不要恢复旧令牌。审计文件层面无回滚需求。

---

## 2. 通知渠道密钥泄露

**症状**：ServerChan SendKey / Webhook URL / SMTP 密码 / bot token 出现在日志、截图、
公开仓库、聊天；或收到非自己触发的通知；或 `notify-channels.json` mtime 异常。

### 2.1 检测

```powershell
# 渠道清单（只返回摘要，不回显密钥）
Invoke-RestMethod http://127.0.0.1:8787/api/notify/channels | ConvertTo-Json -Depth 5

# 文件权限与 mtime（普通用户应读不到）
Get-Item '<数据目录>\notify-channels.json' | Select-Object FullName,Length,LastWriteTime
icacls '<数据目录>\notify-channels.json'   # 生产 data 需管理员身份

# 发送记录（谁触发、发到哪类渠道、成功与否；不含密钥）
Invoke-RestMethod 'http://127.0.0.1:8787/api/notify/deliveries' | ConvertTo-Json -Depth 5

# 近期通知/设置相关审计
Invoke-RestMethod 'http://127.0.0.1:8787/api/audit?kind=notify*&limit=100' | ConvertTo-Json -Depth 6
Invoke-RestMethod 'http://127.0.0.1:8787/api/audit?kind=settings*&limit=100' | ConvertTo-Json -Depth 6
```

> 渠道管理接口需要**桌面端身份**（capability + pin）；普通脚本调用会 403。排障请用桌面端，
> 或在管理员 PowerShell 里用 `arbiter` 侧的命令（不要让脚本假装桌面端）。

### 2.2 确认

- 是否是**测试实例误发**（见 §8 / 2026-12-02 事故）：检查是否有多余进程用生产数据目录启动；
- 渠道文件是否仍只有 SYSTEM/Admins 可读（T60）；是否被复制进备份/导出（导出 zip 不含渠道文件，
  备份快照也不含；若你在别处复制过就是泄漏）；
- 第三方平台侧（微信/Telegram）是否出现异常发送记录。

### 2.3 处置

1. **在第三方平台吊销旧密钥**（ServerChan 重置 SendKey、Telegram revoke token、
   SMTP 改密码），这是**唯一真正止损的动作**——本地删文件不能阻止已泄露的密钥；
2. 在桌面端「设置 → 通知 → 通知渠道」删除或重建渠道（写审计）；重建时用
   `tools\secret.ps1` 注入新密钥，文档/回执只记 `configured` + `hint`（末 4 位），不贴完整值；
3. 若怀疑本机被入侵：同 §7 处置；
4. 检查 `docs/NOTIFICATIONS.md` 的发送原则是否被违反（例如渠道被加到了不该加的事件）。

### 2.4 恢复

- 用新密钥发一条**测试通知**（桌面端渠道卡片「测试」按钮或渠道测试端点），确认收到；
- 确认 `/api/state` 与渠道列表仍然只显示 `configured` 摘要，不回显密钥；
- 确认日志中无新密钥（`Select-String` 扫最近日志）。

### 2.5 复盘与回滚

- 复盘：密钥怎么出去的？如果是测试实例误用生产渠道 → 强化 §8 的隔离检查。
- 回滚：不要回滚到旧密钥（已视为泄露）。渠道配置的历史可从备份恢复，但恢复后**必须立刻换新密钥**。

---

## 3. 异常进程 / 强杀（force-kill）事件

**症状**：任务进程被意外终止；审计出现 `task_force_killed` / `task_force_kill_failed`；
`/api/processes` 里有不认识的上报进程；桌面端出现强杀确认弹窗。

### 3.1 检测

```powershell
# 强杀相关审计（成功/失败/被覆盖/重复/密码失败）
Invoke-RestMethod 'http://127.0.0.1:8787/api/audit?kind=force_kill*&limit=100' | ConvertTo-Json -Depth 6
Invoke-RestMethod 'http://127.0.0.1:8787/api/audit?kind=preempt*&limit=100' | ConvertTo-Json -Depth 6

# 强杀功能当前状态（enabled/configured/锁定秒数）
Invoke-RestMethod http://127.0.0.1:8787/api/preempt/guard | ConvertTo-Json   # 需桌面身份

# 当前进程树上报（哪个任务、谁上报、进程树）
Invoke-RestMethod http://127.0.0.1:8787/api/processes | ConvertTo-Json -Depth 6

# 本机进程快照（只读）
Get-CimInstance Win32_Process | Where-Object { $_.ParentProcessId -eq 0 } |
  Select-Object ProcessId,Name,CreationDate | Sort-Object CreationDate -Descending | Select-Object -First 20
```

### 3.2 确认

- 强杀是否有**正当来源**：对应任务的 `preemptReason`、发起方任务（`byTaskId/byTitle`）、
  是否有用户确认（桌面端动作会带 actor=desktop）；
- 密码失败事件（`preempt_auth_failed`）是否来自陌生来源/多次锁定（`lockedSeconds`）；
- 被杀的进程树是否确实是目标任务的后代（T57 上报 + `reportToken` 校验）。

### 3.3 处置

1. 如果强杀**不是用户发起**：立即关闭强杀开关（桌面端设置 → 强制终止 → 关闭，需密码）；
   密码不可用/被改 → 按 §7 检查是否被入侵；
2. 撤销短时令牌：改强杀密码会自动撤销全部已签发令牌；紧急时也可改密码后关闭功能；
3. 若持续出现陌生上报：停止相关任务（`POST /api/tasks/{id}/release` 或桌面端），
   排查上报脚本（`wrap-task.ps1` 包装器，T57）是否被替换；
4. 不认识的系统进程**不要杀**：本项目只管理自己上报的进程树，杀别的进程会扩大事故。

### 3.4 恢复

- 被强杀的任务如果是自动重排队：确认它重新拿到租约并跑完（`/api/tasks/{id}`）；
- 标 `needsManual` 的任务（强杀部分失败）需要人工确认进程已退出后再重置/重跑；
- 检查是否留下孤儿进程（目标进程树里仍有存活 PID）→ 用任务快照里的 PID 列表逐个确认。

### 3.5 复盘与回滚

- 复盘：强杀开关为什么是开的？密码强度够不够？发起路径是否只有桌面端？
- 回滚：**不要**手工改任务状态回 `running`（状态机 CAS 会拒绝旧结果）；
  用官方重置/重跑接口（见 `docs/API-v1.md`）。强杀是不可逆的（进程已终止）。

---

## 4. 审计链 verify 失败

**症状**：`GET /api/audit/verify` 返回 `ok=false`（带 `badIndex`/`reason`）；
`arbiter audit verify -db <path>` 退出码 1；服务日志出现「审计链损坏」类 ERROR。

### 4.1 检测

```powershell
# 在线校验（只读；不泄露事件内容）
Invoke-RestMethod http://127.0.0.1:8787/api/audit/verify | ConvertTo-Json

# 离线校验（只读打开；生产 data 收紧后需管理员）
& '<工作目录>\bin\arbiter.exe' audit verify -db '<数据目录>\arbiter.db' -json

# 库完整性（只读；T84）
& '<工作目录>\bin\arbiter.exe' verify -db '<数据目录>\arbiter.db' -json

# 最近事件（人工核对坏点附近）
Invoke-RestMethod 'http://127.0.0.1:8787/api/audit?limit=500' |
  Select-Object -ExpandProperty items | Format-Table id,at,kind,actor
```

### 4.2 确认

- 是**真篡改**还是**误报**？常见非攻击原因：
  - 从旧备份恢复过库（事件退回快照时刻，链相对快照是自洽的，但**当前库的链可能接不上**）；
  - 手工用 sqlite 工具改过 events（例如清测试数据）；
  - 多写者/双开导致的事件覆盖（§7 的 T-07）；
  - 升级前老库补链中途失败（`audit_chain_backfilled` 标记存在但空哈希残留）。
- 取「第一个坏点」前后的事件，核对 `kind/actor/detail` 是否合理；对比 `data\backups` 里
  最近快照的链是否完整（在副本上校验，**不要**直接对生产库做写操作）。

### 4.3 处置（按严重度）

**A. 确认是恢复/迁移导致（低风险）**
- 保持现状、记录说明；`verify` 失败是事实，不要「修复哈希」让它变绿（那等于把证据洗白）。
- 如果需要可审计的干净起点：导出当前审计 + 记录「链在 X 时点因恢复旧备份断开」，
  新建库或从备份重建后再继续；由维护者决定，不要静默处理。

**B. 可疑篡改（高风险）**
1. **立刻停止写操作**（`Stop-Service TaskArbiterV2`），防止覆盖证据；
2. 整目录取证副本（管理员）：

   ```powershell
   $stamp = Get-Date -Format 'yyyyMMdd-HHmmss'
   $dst = Join-Path $env:TEMP "arbiter-incident-$stamp"
   New-Item -ItemType Directory -Path $dst | Out-Null
   Copy-Item '<数据目录>\arbiter.db*','<数据目录>\logs\*','<工作目录>\logs\*' $dst -Recurse
   Get-FileHash '<数据目录>\arbiter.db' -Algorithm SHA256 | Out-File (Join-Path $dst 'db.sha256.txt')
   ```

3. 检查是谁有写权限（是否 ACL 被回退成 Users 可写 → 见 §7）：

   ```powershell
   icacls '<数据目录>\arbiter.db'
   icacls '<数据目录>'
   ```

4. 按「可能本机已被入侵」处理：走 §7 + 评估是否重装/换机（用户决定）。

### 4.4 恢复

- 从**事件发生前**的可信备份恢复（`POST /api/restore` 或 `arbiter import`），恢复前先做
  `pre-restore` 快照；恢复会回退审计到快照时刻（已知语义，见 `BACKUP.md`）；
- 恢复后重跑 `audit verify` 确认快照当时的链完整；
- 把「断链区间」写进事件记录（避免以后又当成新事故）。

### 4.5 复盘与回滚

- 复盘：坏点是哪类事件？谁能写到库？ACL 是否失效？是否需要外部锚（`SECURITY.md` R2）？
- 回滚：恢复到旧库是唯一「回滚」；不要手工改哈希列。链的**设计边界**见
  `docs/AUDIT-LOG.md`：无签名/无外锚时，管理员级篡改无法检出。

---

## 5. 备份损坏 / 备份被篡改

**症状**：`/api/backups` 里某快照打不开、`verify` 报缺表/损坏；恢复失败；
备份目录出现陌生文件/mtime 异常；磁盘错误。

### 5.1 检测

```powershell
# 备份清单（含大小/时间；加密字段当前恒 false）
Invoke-RestMethod http://127.0.0.1:8787/api/backups | ConvertTo-Json -Depth 5

# 备份目录内容与权限（普通用户应读不到；生产需管理员）
Get-ChildItem '<数据目录>\backups' | Select-Object Name,Length,LastWriteTime
icacls '<数据目录>\backups'

# 对副本做只读校验（**不要**直接对生产备份写；复制到临时目录再 verify）
$tmp = Join-Path $env:TEMP ('arbiter-bk-' + (Get-Date -Format 'yyyyMMdd-HHmmss'))
New-Item -ItemType Directory $tmp | Out-Null
Copy-Item '<数据目录>\backups\<快照名>.db' $tmp
& '<工作目录>\bin\arbiter.exe' verify -db (Join-Path $tmp '<快照名>.db') -json

# 恢复相关审计
Invoke-RestMethod 'http://127.0.0.1:8787/api/audit?kind=backup*&limit=100' | ConvertTo-Json -Depth 6
```

### 5.2 确认

- `verify` 报什么：缺表（`missingTables`）/ `integrityCheck` 失败 / schema 版本异常；
- 快照是否被**截断**（大小明显小于同期）或**替换**（mtime 与文件名时间不符）；
- 是否最近发生过恢复（`backup_restored`）——恢复期间的快照是预期的；
- 磁盘：`Get-PhysicalDisk` / 事件查看器里是否有磁盘/坏道错误。

### 5.3 处置

1. **停止自动备份/恢复操作**（如果有自动恢复）：先确认源库健康；
2. 用 `/api/backups` + 文件 mtime 找**最近一个能通过 verify 的快照**；
3. 若所有备份都坏：评估导出 zip（`data\exports`）或外部副本；不要用坏文件覆盖主库；
4. 若怀疑被篡改（不是损坏）：按 §4 的取证流程处理（备份与审计同属证据链）；
5. 磁盘错误 → 先换盘/修盘，再继续。

### 5.4 恢复

- 用可信快照恢复：桌面端「设置 → 数据与历史 → 恢复」或 `POST /api/restore {"name":"..."}`
  （只能接受本功能生成的文件名，见 `BACKUP.md`）；恢复前系统会自动生成 `pre-restore` 快照；
- 恢复后：`arbiter verify` + `audit verify` + 抽查任务/租约数量；
- 修复自动备份：确认 `backupIntervalHours/backupRetention` 设置合理，观察下一次自动快照。

### 5.5 复盘与回滚

- 复盘：备份为什么坏（磁盘/并发/权限/人为）？保留份数与间隔是否足够？
  3-2-1（异地/离机）未落地是已知风险（`SECURITY.md` R3 的延伸）。
- 回滚：恢复本身可用 `pre-restore-*.db` 回退到恢复前状态（`BACKUP.md` 有语义说明）；
  **当前备份未加密**，拷贝/传输时注意介质安全（R3）。

---

## 6. 桌面 pin 不匹配（`desktop_identity_mismatch` / `desktop_image_untrusted`）

**症状**：桌面端功能报 403 `desktop_identity_mismatch`（pin 与 exe 不符）或
`desktop_image_untrusted`（安装目录可被非管理员写，服务 fail-closed）；刚升级/移动桌面端后出现。

### 6.1 检测

```powershell
# pin 文件（路径 + 哈希 + 更新时间）
Get-Content '%PROGRAMDATA%\arbiter\desktop-exe.json' -Raw

# 实际 exe 哈希与 pin 对比
$exe = '<安装目录>\arbiter.exe'
$pin = Get-Content '%PROGRAMDATA%\arbiter\desktop-exe.json' -Raw | ConvertFrom-Json
(Get-FileHash -LiteralPath $exe -Algorithm SHA256).Hash.ToLowerInvariant()
$pin.path; $pin.sha256

# 安装目录 ACL 验收（需要管理员；未收紧会 exit 12）
.\scripts\harden-install-acl.ps1 -Path '<安装目录>' -VerifyOnly

# 服务日志里的身份层告警
Select-String -Path '<工作目录>\logs\service.log' -Pattern 'desktop|身份|pin|ACL' |
  Select-Object -Last 30
```

### 6.2 确认

- `pin.path` 与当前 exe 路径是否一致（是否从旧路径启动/快捷方式没更新）；
- exe 哈希是否与 pin 不一致（升级后忘了重写 pin；或被替换）；
- `-VerifyOnly` 是否通过（安装目录 + 祖先链是否受信）；
- 是否服务刚重启过（capability 轮换不影响 pin；pin 只在部署流程重写）。

### 6.3 处置

**A. 刚升级/迁移（预期）**

```powershell
# 管理员：收紧安装目录 ACL → 校验 → 重写 pin（顺序不能反，fail-safe）
.\scripts\harden-install-acl.ps1 -Path '<安装目录>'
.\scripts\write-desktop-pin.ps1 -ExePath '<安装目录>\arbiter.exe'
Restart-Service TaskArbiterV2   # 服务按 mtime 重载 pin；重启也轮换 capability
```

- 桌面端重启后自动重读 `%PROGRAMDATA%\arbiter\desktop-cap.txt`；
- 若升级用了 `scripts\deploy.ps1`，该流程已内置以上步骤，不应出现此错误——出现说明部署被跳过或失败。

**B. 非预期不匹配（可疑）**
- 哈希变了但你**没升级** → 视为 exe 被替换（§7 处置）；
- `desktop_image_untrusted` → 安装目录 ACL 被放松（可能 T37/T60 未执行/被回退）：
  先按 §7 取证，再用提权部署收紧 ACL 并重写 pin；
- **不要**为了让桌面端可用而手工编辑 pin 或给 Users 写权限——那正是 fail-closed 要挡的。

### 6.4 恢复

- 重写 pin 后验证：桌面端「设置」能打开、`/api/processes` 等敏感接口 200、
  `/api/settings` 可读写（视档位）；普通脚本伪造桌面头仍应 403。

### 6.5 复盘与回滚

- 复盘：升级流程有没有漏掉「ACL → pin → 重启」顺序？快捷方式是否还指向旧路径？
- 回滚：pin 重写无历史（会被覆盖）；回滚 = 恢复旧 exe + 重新跑 ACL/pin 流程。
  旧 exe 备份（`*.bak-*`）只在部署脚本保留，注意其 ACL 同样要受控。

---

## 7. 服务被降级 / 服务二进制/部署链被替换

**症状**：`arbiter version` 与预期不符；exe 哈希/大小/mtime 异常；服务启动参数被改；
出现陌生计划任务/防火墙规则；`sc.exe qc` 的 PathName 指向非预期路径；ACL 校验失败。

### 7.1 检测

```powershell
# 服务配置与二进制
Get-CimInstance Win32_Service -Filter "Name='TaskArbiterV2'" |
  Select-Object State,StartName,PathName,StartMode,ProcessId
& '<工作目录>\bin\arbiter.exe' version
Get-Item '<工作目录>\bin\arbiter.exe' | Select-Object FullName,Length,LastWriteTime
(Get-FileHash '<工作目录>\bin\arbiter.exe' -Algorithm SHA256).Hash

# 与部署备份对比（部署脚本会留 *.bak-*；按实际目录看）
Get-ChildItem '<工作目录>\bin' -Filter 'arbiter.exe*' |
  Select-Object Name,Length,LastWriteTime

# ACL 复核（管理员；非 0 = 有违规）
.\scripts\harden-data-acl.ps1 -VerifyOnly
.\scripts\harden-install-acl.ps1 -Path '<安装目录>' -VerifyOnly

# 计划任务/防火墙/端口（看有没有多余项）
Get-ScheduledTask | Where-Object { $_.TaskName -match 'Arbiter|arbiter' } |
  Select-Object TaskName,State,TaskPath
Get-NetFirewallRule | Where-Object { $_.DisplayName -match 'arbiter' } |
  Select-Object DisplayName,Direction,Action,Enabled,Profile
Get-NetTCPConnection -State Listen | Where-Object { $_.LocalPort -in 8787,8788 } |
  Select-Object LocalAddress,LocalPort,OwningProcess

# 桌面端身份层是否 fail-closed
Select-String -Path '<工作目录>\logs\service.log' -Pattern 'pin|ACL|untrusted|身份' |
  Select-Object -Last 30
```

### 7.2 确认

- 哈希与发布记录/部署备份是否一致；`version` 是否落后（被回退/替换成旧版）；
- `PathName` 是否指向 `<工作目录>\bin\arbiter.exe`（不是临时目录/用户目录）；
- ACL 是否被回退为 Users 可写（T37/T60 被撤销）；
- 是否有非预期的计划任务（例如重建了 `ArbiterDeploy` 常驻提权任务——2026-12-02 已删除，不应存在）；
- 是否有陌生监听端口/防火墙规则。

### 7.3 处置（止损）

1. **停服务**（保留证据）：

   ```powershell
   Stop-Service TaskArbiterV2
   ```

2. 取证：复制 `bin\arbiter.exe`、`logs\service.log`、服务配置输出、哈希到临时目录；
   **不要**先覆盖可疑 exe（先复制再替换）；
3. 如果怀疑本机被入侵：按「主机失陷」处理——断网/轮换所有凭据（局域网令牌、强杀密码、
   通知渠道密钥、GitHub PAT 用 `scripts\setup-git-credentials.ps1` 重新生成）、
   检查启动项/计划任务/服务；
4. 若只是升级/部署失误（不是入侵）：重新走提权部署流程。

### 7.4 恢复

```powershell
# 用已验证的构建重新部署（会收紧 ACL、重写 pin、重启）
.\scripts\deploy.ps1

# 验证
Get-Service TaskArbiterV2 | Format-List Status
Invoke-RestMethod http://127.0.0.1:8787/api/health
& '<工作目录>\bin\arbiter.exe' version
.\scripts\harden-data-acl.ps1 -VerifyOnly     # 管理员，exit 0
.\scripts\security-baseline-check.ps1         # 只读基线自检
```

- 回滚到 v1（<60s）：`.\scripts\rollback-to-v1.ps1 -Confirm`（`docs/SERVICE.md`）；
- 回滚二进制：从 `bin\*.bak-*` 或 `dist\` 已验证产物恢复，然后重跑 ACL/pin；
- 恢复后确认 `logs\service.log` 有新启动段，审计可读，桌面端能连。

### 7.5 复盘与回滚

- 复盘：谁能写 `bin`/`scripts`（仓库根是否忘了 `-IncludeRepoRoot`，R8）？部署任务是否最小权限？
  是否需要代码签名（`CODE-SIGNING.md`）来区分「官方构建」？
- 回滚：服务版本回滚按 `deploy.ps1`/`rollback-to-v1.ps1`；数据**不回滚**（除非另有备份恢复需求，
  按 §5/§4 流程）。

---

## 8. 测试实例误发生产通知（2026-12-02 事故类型）

**症状**：用户收到非预期的微信/外部推送；日志显示测试事件被真实发送；通常是测试/A-B 对拍/
演练实例用了生产数据目录。

### 8.1 检测

```powershell
# 当前有哪些 arbiter 进程、命令行里有没有 serve/临时 workdir
Get-CimInstance Win32_Process -Filter "Name='arbiter.exe'" |
  Select-Object ProcessId,CommandLine

# 发送记录（测试实例也会写？——看服务侧 deliveries；重点看时间点与内容）
Invoke-RestMethod 'http://127.0.0.1:8787/api/notify/deliveries' | ConvertTo-Json -Depth 5

# 近期通知相关审计
Invoke-RestMethod 'http://127.0.0.1:8787/api/audit?kind=notify*&limit=100' | ConvertTo-Json -Depth 6

# 谁在用生产 data（普通用户读不到文件内容，但可看进程 cwd/命令行）
Get-CimInstance Win32_Process -Filter "ProcessId=<pid>" | Select-Object CommandLine,ParentProcessId
```

### 8.2 确认

- 是否有**额外**的 `arbiter.exe serve` 进程，且 `-workdir`/cwd 指向生产目录；
- 该进程环境里是否**没有** `ARBITER_NOTIFY_DISABLED=1`（环境变量只能从父进程/启动方式确认）；
- 触发事件是否来自测试（对拍会写测试任务/债务）。

### 8.3 处置

1. **立即终止测试实例**（只杀本会话/测试启动的进程，不碰生产服务；用 PID + 父进程链确认）；
2. 生产侧不需要处置（它没发错），但检查是否有测试写进生产库（有则按 §4/§5 取证评估）；
3. 若已发出：评估内容敏感度，必要时按 §2 轮换渠道密钥并告知用户；
4. 修正测试脚本：必须按 `docs/TESTING.md` 隔离（临时 `-workdir` + cwd +
   `ARBITER_NOTIFY_DISABLED=1` + 临时库/端口/PROGRAMDATA/LOCALAPPDATA）。

### 8.4 恢复

- 确认没有残留测试进程/临时库在引用生产路径；
- 在生产侧验证一次通知链路（桌面端渠道「测试」），确认生产发送仍正常且只由生产触发。

### 8.5 复盘与回滚

- 复盘：为什么隔离失效（漏传 workdir / cwd 不对 / 环境变量没继承）？
  `ab_compare.py` / `rehearse-shadow.ps1` 已内置隔离，新脚本是否照做（T-08）；
- 回滚：已发出的外部通知无法撤回；受影响数据（测试写入生产库）按备份恢复流程处理，
  恢复前先取证并记录。

---

## 9. 演练与回滚总表

| 场景 | 首要止损动作 | 恢复动作 | 可回滚? |
|---|---|---|---|
| 令牌泄露 | 关 LAN / 轮换令牌 | 更新消费方 | 否（旧令牌作废） |
| 渠道密钥泄露 | 第三方平台吊销密钥 | 重建渠道 + 测试发送 | 否（旧密钥作废） |
| 强杀滥用 | 关强杀开关（需密码） | 重跑/重置受影响任务 | 否（进程已终止） |
| 审计链坏 | 停写 + 取证 | 从可信备份恢复 | 恢复旧库可回，链证据不可「修」 |
| 备份损坏 | 停止自动恢复/备份 | 选可 verify 的快照恢复 | 是（pre-restore 快照） |
| pin 不匹配 | 不改 pin 先取证 | ACL→pin→重启 | 重写即可（旧 pin 被覆盖） |
| 服务被替换 | 停服务 + 取证 | 重新部署/回滚二进制 | 是（备份 exe / rollback 脚本） |
| 测试误发通知 | 终止测试实例 | 验证生产链路 | 外部通知不可撤回 |

**建议演练（谷时、用户在场或明确同意）**：
1. 在**临时目录**起一个隔离实例，验证 token rotate、审计 verify、备份恢复的完整流程；
2. 用 `scripts/rehearse-shadow.ps1` 跑影子演练（已内置通知隔离）；
3. 每季度至少复核一次本文命令是否仍可用（接口/脚本变更会失效）。
