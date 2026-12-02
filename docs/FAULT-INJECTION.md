# 故障注入演练（T73）

目的：把「服务被杀 / 库被截断 / 备份目录写不进去 / 通知渠道全挂 / 端口被占」这些真实
故障**故意制造一遍**，验证三件事：

1. **失败是明确的**（fail-closed 或明确报错），不是静默降级；
2. **失败是可观测的**（审计事件 + `/api/state` + `/api/metrics` 计数 + 日志）；
3. **失败是可恢复的**（重启后库可读、单写者锁能接管、verify 通过）。

可重复脚本：`scripts/fault-injection.ps1`（全部场景，见 §2）。

---

## 1. 安全边界（每次演练都遵守）

| 项 | 做法 |
| --- | --- |
| 库/数据目录 | 每个场景独立的 `%TEMP%\arbiter-fi-<场景>-<随机>` 临时目录 + 临时库 |
| 进程 | 只启动临时实例（`arbiter serve`），结束 `Stop-Process -Force`，脚本按可执行文件路径兜底清理 |
| 端口 | 每个场景 `TcpListener(127.0.0.1:0)` 现取空闲端口；`-addr auto` 从 8788 起（**绝不碰生产 8787**） |
| 机器级文件 | `PROGRAMDATA` / `LOCALAPPDATA` 也指到临时目录 —— 令牌副本、desktop capability、`service-addr.json` 都不会覆盖生产服务的机器级文件 |
| 通知 | 默认 `ARBITER_NOTIFY_DISABLED=1`（生产渠道文件读不到、也不会发出去）；唯一例外见 §2 S4-B |
| 探针 | 所有实例带 `-probe fake`：不枚举真实 GPU/前台进程，结果与机器硬件无关 |
| 生产库/服务 | 全程不读写、不重启、不停止 |

> 为什么必须隔离 `PROGRAMDATA`：`arbiter serve` 启动时会写
> `%PROGRAMDATA%\arbiter\{lan-token.txt,desktop-cap.txt,service-addr.json}`。临时实例若
> 不隔离，会覆盖生产服务公布的地址、轮换桌面 capability，影响正在用的桌面端。

---

## 2. 场景 / 预期 / 实测

运行命令（本机实测，2026-12-02；可执行文件为当次构建的临时二进制）：

```powershell
$env:ARBITER_V2_EXE = '<临时构建的 arbiter.exe>'
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\fault-injection.ps1 -AllowNotifyProbe
# 退出码 0 = 全部符合预期
```

| # | 场景 | 注入方式 | 预期 | 实测（2026-12-02） |
| --- | --- | --- | --- | --- |
| S1 | 写库中途 kill -9 | 后台 Job 持续 `POST /api/tasks`，1 秒后 `Stop-Process -Force`；同一临时库重启 | 重启成功（单写者锁接管）、`health.stateReadable=true`、`state` 可读、`arbiter verify` 退出码 0（无半写） | 全部符合：重启成功；`stateReadable=true`；`verify` 退出码 **0**（`tables=13/13 integrity=ok`） |
| S2 | 库文件损坏/截断 | 把有效临时库截断到一半（`SetLength(len/2)`） | `arbiter verify` 非 0；服务启动 **fail-closed**（明确报错退出，不假装 Running） | `verify` 退出码 **1**（有失败原因）；服务进程自行退出、退出码 **1**、stderr 有明确日志 |
| S3 | 备份目录不可写 | 把 `<数据目录>\backups` 做成**普通文件**（等价「目录不可写」，无需管理员改 ACL） | 备份失败可观测：审计 `backup_auto_failed` + `state.backupAuto.lastRunOK=false` + 通知路径被触发；服务不崩、其它接口照常 | 启动仍成功；`backupAuto.lastRunOK=false`；审计 **1 条** `backup_auto_failed`；通知被调用并按 kill-switch 跳过（`notify_disabled=1`）；手动备份返回 **500**；`/api/health` 仍 ok |
| S4-A | 通知子系统不可用（kill-switch） | `ARBITER_NOTIFY_DISABLED=1` + 触发通知（备份失败 critical） | 业务不受影响：任务创建/状态读取照常；通知被记录为跳过 | 业务写 **200**；`notify.byReason.notify_disabled>=1`；health/state 正常 |
| S4-B | 通知渠道真实不可达 | **仅此实例**关闭 kill-switch，临时数据目录里自建一个指向 `https://127.0.0.1:1` 的死端点 webhook 渠道，触发 backup_failed 通知 | 投递失败被计数、业务不受影响、服务不崩 | `notify.failed>=1`；失败后任务创建仍 **200**；health 仍 ok |
| S5-A | 端口被占（显式 `-addr`） | 先 `TcpListener` 占住一个端口，再让服务绑同一个端口 | 明确报错、退出码非 0（fail-closed） | 进程自行退出、退出码 **1**、stderr 有「监听失败」类日志 |
| S5-B | 端口被占（`-addr auto`） | 同上占住一个端口，服务用 `-addr auto` | 自动换到其它候选端口（8788 起），服务可用；公布的真实地址可读 | 公布 `http://127.0.0.1:8788`（≠ 被占端口），health 就绪 |

运行结果汇总（实测原样）：

```
[OK] S1 kill 后库 verify 通过（实际退出码 0）
[OK] S2 失败退出码非 0（实际 1）
[OK] S3 审计有 backup_auto_failed 事件（1 条）
[OK] S3 通知被触发并记录跳过原因（notify_disabled=1）
[OK] S4-B 通知投递失败被计数（notify.failed >=1）
[OK] S5 -addr auto 公布了实际端口（http://127.0.0.1:8788）
[PASS] 故障注入演练通过：5 个场景行为全部符合预期
```

### 预期行为的边界说明

- **S2 的服务行为是 fail-closed**：库打不开/校验失败时 `serve` 直接退出（`log.Fatalf`），
  不会「先 Running 再报错」。要让服务带着坏库起来只读服务是不可能的——SQLite 打不开就
  没有「只读提示」这个中间态（v2 没有这种降级模式，也不打算加：宁可不起，也不能在库
  不可信时继续发租约）。
- **S1 的「无半写」判据**是 `verify` 通过 + 重启后 `state` 可读。SQLite WAL 在进程被强杀
  后由下一次打开自动恢复；如果 WAL 里有未提交事务，会整段回滚（不会出现半条记录）。
- **S4 的真实投递失败**只在 S4-B 里制造，且渠道文件在临时数据目录里；生产
  `notify-channels.json` 从头到尾没被读过。
- S3 用「路径是普通文件」模拟目录不可写，是因为 Windows 上给目录加只读 ACL 需要管理员，
  而演练不应提权。对应用来说两者等价：创建目录/写文件都会失败。

---

## 3. 恢复步骤（演练后 / 真实故障后）

| 场景 | 恢复动作 |
| --- | --- |
| S1 kill 后重启失败（锁被占） | `arbiter status` 看 `writerLock.holderPid`；确认没有残留进程后重启。锁由 OS 句柄保证，持有者一死自动释放，残留锁文件不阻塞 |
| S2 库损坏 | 用备份恢复：`POST /api/restore {"name":"arbiter-....db"}`（见 `docs/BACKUP.md`）；恢复前有 `pre-restore-*.db` 兜底；恢复后 `arbiter verify` 必须 0 再继续接租约 |
| S3 备份失败 | 修目录权限/磁盘空间；看 `state.backupAuto.lastError` 与审计 `backup_auto_failed`；修好后等下一轮自动备份或 `POST /api/backup` 立即补拍 |
| S4 通知失败 | 修渠道配置（token 过期/地址不可达）；`GET /api/notify/deliveries` 看最近失败；业务本身无需处理 |
| S5 端口被占 | `netstat -ano`/`Get-NetTCPConnection -LocalPort <port>` 找占用者；改用 `-addr auto` 或换显式端口重启 |

---

## 4. 回归建议

- 改动「启动路径 / 库锁 / 备份 / 通知 / 监听地址」相关代码后，跑一次
  `scripts\fault-injection.ps1`（约 1 分钟，全部临时实例）；
- CI 可只跑 `-compileonly` 之外的 Go 层等价测试：
  `go test -count=1 ./internal/store ./internal/backup ./internal/notify ./cmd/arbiter`
  （锁被占、库损坏、通知不可达、端口占用在 Go 单测里已有覆盖，脚本是端到端复验）；
- 演练记录按次追加到本文件 §2 表格的「实测」列（同一天多次跑不必重复，除非行为变化）。
