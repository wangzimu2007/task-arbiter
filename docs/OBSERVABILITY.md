# 可观测性（T71）

一屏回答「跑的是哪个版本、活着多久、现在什么状态、有没有在出错」的四类事实：

| 入口 | 用途 | 访问控制 | 适合谁 |
| --- | --- | --- | --- |
| `GET /api/health` | 探活 + 版本/commit/uptime（轻量） | 与其它端点同一套；**令牌豁免**（桌面端发现端口用） | 桌面端/脚本判活 |
| `GET /api/metrics` | 构建信息 + 进程 + 关键计数器（一屏快照） | **与 `/api/state` 完全一致**（同一条 AccessMiddleware） | 排障脚本/监控抓取 |
| `arbiter status -json` | 本地 CLI：版本/健康/DB 可读/单写者锁状态 | 本机命令，只读 | 排障第一步、CI/计划任务 |

设计原则：

- **只读**：三个入口都不写库、不改状态、不触发通知；
- **不泄漏**：响应只含版本/计数/大小这类数字，**不含 token、渠道密钥、渠道 URL、
  本机绝对路径、错误原文**（错误只以「状态/原因分类」出现）；
- **进程内计数**：计数器是本次进程启动以来的累计值，重启清零；需要长期/持久事实看
  审计事件（`GET /api/audit`）、备份目录与 `docs/AUDIT-LOG.md`。

---

## 1. `GET /api/metrics`

新增端点（v1 没有；A/B 49 步对照不含它）。只读档（默认档）下 GET 天然放行。

### 响应

```json
{
  "ok": true,
  "build": {
    "version": "0.0.1-dev",
    "commit": "deadbee",
    "buildTime": "2026-12-02T21:00:00Z"
  },
  "process": {
    "pid": 12345,
    "startedAt": "2026-12-02T20:00:00+08:00",
    "uptimeSec": 3661
  },
  "stateReadable": true,
  "dbHealthy": true,
  "counters": {
    "tasks": {
      "total": 4,
      "byStatus": { "pending": 1, "approved": 1, "running": 0, "preempted": 0, "done": 1, "failed": 1 }
    },
    "leases": 2,
    "pending": 1,
    "expiredLeases": 0,
    "notify": {
      "sent": 12, "failed": 1, "skipped": 3,
      "byReason": { "skipped_quiet": 2, "notify_disabled": 1 }
    },
    "backup": { "ok": 5, "failed": 1 },
    "audit": { "status": "ok", "total": 42 },
    "dbBytes": 204800,
    "logBytes": 40960,
    "logFiles": 3,
    "goroutines": 41
  }
}
```

### 字段含义

| 字段 | 含义 | 来源 |
| --- | --- | --- |
| `build.version` | 版本号（ldflags 可覆盖；未注入时 = `core.Version`） | `internal/buildinfo` |
| `build.commit` | git 短 sha；**未注入时是 `unknown`**（不会编造/读工作区） | ldflags |
| `build.buildTime` | 构建时刻 RFC3339；未注入时 `unknown` | ldflags |
| `process.pid` | 进程号（对齐 `Get-Process`/任务管理器） | `os.Getpid()` |
| `process.startedAt` / `uptimeSec` | 实例启动时刻与已运行秒数（`api.New` 记录） | `apibase.Server.StartedAt` |
| `stateReadable` | 能否 `Store.Load()` 读出完整状态 | store |
| `dbHealthy` | `Store.Healthy()`（快速 ping/查询） | store |
| `counters.tasks.total` / `byStatus` | 任务总数与按状态计数；**缺省状态也报 0**（字段形状稳定，抓取端不用猜） | `internal/core.TaskStatus` |
| `counters.leases` | 当前租约数 | 状态库 |
| `counters.pending` | 待批准任务数（= `/api/state.pending` 长度） | 状态库 |
| `counters.expiredLeases` | 已过期仍占槽的租约数（`lease.expired=true`） | 状态库 |
| `counters.notify.*` | 通知投递计数，进程启动以来累计（口径见下） | `internal/notify.Stats` |
| `counters.backup.ok/failed` | 快照尝试成功/失败次数（手动+自动，进程启动以来） | `internal/backup.Stats` |
| `counters.audit.status` | 审计哈希链校验：`ok` / `broken` / `error`；`broken` 时带 `badIndex`+`reason`，`error` 时只表示「校验执行失败」（不含错误原文） | `Store.VerifyAuditChain()` |
| `counters.dbBytes` | SQLite 主文件大小（字节；`0` = 文件不存在/读不到） | `os.Stat` |
| `counters.logBytes` / `logFiles` | 数据目录 `logs/` 下**一层**普通文件的合计大小与个数（不含递归、不含备份） | `os.ReadDir` |
| `counters.goroutines` | `runtime.NumGoroutine()`（持续上涨通常意味着某循环在泄漏） | runtime |

响应里**不含**：库路径、日志路径、渠道配置、LAN 令牌、Server酱 key、通知 URL。
`stateReadable=false` 时只多一个 `stateError:"读取状态失败"`，不带错误原文（原文可能含
本机绝对路径，见 `internal/apibase/redact_paths.go` 的同类约定）。

### 计数口径

**通知**（`internal/notify/stats.go`）：

| 键 | 触发点 |
| --- | --- |
| `sent` | 投递成功（`DeliverySent`） |
| `failed` | `failed` / `auth_failed` / `invalid_config`（真实发送失败或配置非法） |
| `skipped` | 渠道级跳过：`skipped_disabled` / `skipped_severity` / `skipped_quiet` / `rate_limited` |
| `byReason` | 渠道级跳过的状态码 + **整体跳过**原因：`notify_disabled` / `quiet_hours` / `duplicate` / `no_channels` / `channels_unavailable` |

口径差异要记住：`byReason` 里的整体跳过原因**不**计入 `skipped`（一条通知因为总开关
没发和「某渠道因免打扰没发」不是一回事）。测试见
`internal/notify/stats_test.go`。

**备份**（`internal/backup/stats.go`）：

- `ok` = `backup.Manager.Snapshot` 成功次数（自动备份与手动备份都走它）；
- `failed` = 快照尝试失败次数（备份目录不可写、快照 SQL 失败等）；
- 恢复/导出次数不在这里（看审计 `backup_restored` / `export_created`）；
- 失败原因与时间：`GET /api/state.backupAuto.lastError`、审计 `backup_auto_failed`。

**审计 verify**：每次抓 `/api/metrics` 都会跑一次哈希链校验（读全部审计行算 hash）。
审计行量大时（`/api/audit` 最大 500/页、保留策略见 `docs/AUDIT-LOG.md`）耗时仍在
毫秒~几十毫秒量级；如果发现它拖慢抓取，把抓取频率降到 60s 一次即可（不建议做成
「上次结果缓存」，排障时要的就是「现在是否完整」）。

### 抓取方式

```powershell
# 本机 PowerShell（默认只读档即可读）
Invoke-RestMethod http://127.0.0.1:8787/api/metrics | ConvertTo-Json -Depth 6

# 只看计数（脚本判断用）
$m = Invoke-RestMethod http://127.0.0.1:8787/api/metrics
"tasks=$($m.counters.tasks.total) leases=$($m.counters.leases) notifyFailed=$($m.counters.notify.failed)"
```

```bash
# Linux/CI（本机或带令牌的局域网）
curl -s http://127.0.0.1:8787/api/metrics
```

- 服务端口不写死：脚本用 `arbiter addr` 读 `data/addr.txt`，或读
  `%PROGRAMDATA%\arbiter\service-addr.json`；CLI 的 `status` 自动找这些线索。
- 局域网访问需要 `?token=<LAN令牌>` 或 `X-Arbiter-Token`（与 `/api/state` 一致；
  令牌来源见 `docs/MOBILE-PWA-ICS.md`）。
- 计划任务/监控每 **60 秒**抓一次即可（与资源趋势采样同频）；抓 `ok`/`counters.*`
  做阈值告警，不要抓 `build.*` 做变化检测（版本只在升级时变）。

---

## 2. `GET /api/health`（T71 扩展）

原字段不变，只增三个：

```json
{ "ok": true, "pid": 12345, "stateReadable": true,
  "version": "0.0.1-dev", "commit": "unknown", "uptimeSec": 3661 }
```

- `version` 改为**构建注入版本**（未注入时与 `core.Version` 相同，老客户端不受影响）；
- `commit` 未注入时是 `unknown`；
- `uptimeSec` 是实例运行秒数。

`/api/health` 仍是**令牌豁免**端点（桌面端发现端口、脚本判活依赖它），所以只放
「判活必需」的低敏字段；完整计数器走 `/api/metrics`。

---

## 3. `arbiter status`（CLI）

```powershell
arbiter status                # 人类可读
arbiter status -json          # 排障脚本/监控用（stdout 是纯 JSON）
arbiter status -addr 127.0.0.1:8790 -db data\arbiter.db
```

报告内容：

| 段 | 字段 | 说明 |
| --- | --- | --- |
| `build` | version/commit/buildTime | **本地二进制**的构建信息（服务不可达也能看到） |
| `endpoint`/`reachable`/`error` | | 实际探测地址与连接结果 |
| `health`/`metrics` | 原样转发 | 服务可达时的两个端点响应（metrics 失败不影响 health 结论） |
| `db` | path/exists/readable/sizeBytes | 用 `store.OpenReadOnly` + `Load()` 探测（不创建文件、不加锁） |
| `writerLock` | path/held/holderPid/holderVersion | 单写者锁探测：抢不到 = 被持有（附持有者）；抢到立刻释放 = 空闲 |

退出码：`0` = 服务可达且 health.ok；`1` = 不可达/health 不正常（**报告仍会输出**，
先看 `build` 与 `error`）；`2` = 参数错误（flag 包）。

典型排障顺序：

```powershell
arbiter status            # 1) 版本对不对、服务在不在、库可不可读、锁被谁占着
arbiter status -json | ConvertFrom-Json | Select-Object -ExpandProperty counters   # 2) 看计数
Get-Content data\logs\service.log -Tail 50                                         # 3) 看服务日志
```

---

## 4. 版本/commit 注入（ldflags）

`internal/buildinfo` 的 `Version/Commit/BuildTime` 是**字符串变量**，release 构建注入：

```powershell
$env:COMMIT = (git rev-parse --short HEAD)
$env:BUILD_TIME = (Get-Date).ToUniversalTime().ToString('yyyy-MM-ddTHH:mm:ssZ')
go build -ldflags ("-X github.com/wangzimu2007/task-arbiter/internal/buildinfo.Version={0} " +
                   "-X github.com/wangzimu2007/task-arbiter/internal/buildinfo.Commit={1} " +
                   "-X github.com/wangzimu2007/task-arbiter/internal/buildinfo.BuildTime={2}") `
    -o bin\arbiter.exe .\cmd\arbiter
```

注意：

- `-X` 只对「未初始化或初始化为**常量字符串表达式**」的变量生效。`buildinfo.Version`
  默认值是 `core.Version`（常量），满足条件；如果有人把它改成函数调用（例如运行时读
  git），注入会**静默失效**。防回归：`cmd/arbiter/buildinfo_ldflags_test.go` 真的带
  `-ldflags` 构建一次二进制，再跑 `status -json` 断言注入值。
- 未注入时：`version` 回落 `0.0.1-dev`，`commit`/`buildTime` 显示 `unknown`。
- `arbiter version` 打印的版本号同样来自 `buildinfo`（`scripts/package.ps1` 的包名
  解析兼容）。
- 单测里想临时改注入值：直接改 `buildinfo.Version/Commit` 变量（见
  `internal/api/metrics_overview_test.go`），测完恢复。

---

## 5. 告警建议

阈值是起点，不是契约；先按本机实际分布调一轮。

| 指标 | 建议阈值 | 含义/动作 |
| --- | --- | --- |
| `/api/health` 连续 3 次不可达 | 立即告警 | 服务挂了/端口换了：`arbiter status` 看是进程没了还是库坏了 |
| `dbHealthy=false` 或 `stateReadable=false` | 立即告警（critical） | 库读不出来：对照 `docs/BACKUP.md` 走恢复流程，别再让它继续接租约 |
| `counters.audit.status != ok` | 立即告警（critical） | 审计链被篡改/损坏：保留现场，查 `GET /api/audit/verify` 的 `badIndex` |
| `counters.backup.failed` 在 1 小时内增长 | 告警（warn） | 备份在失败（常见：盘满/目录权限/路径变成文件）；先看 `state.backupAuto.lastError` |
| `counters.notify.failed` 持续增长 | 告警（warn，1 小时窗口） | 渠道不可达/密钥过期；业务不受影响但你会收不到告警 |
| `counters.notify.byReason.notify_disabled > 0` 且**不是测试实例** | 告警（warn） | 生产服务不该设置 `ARBITER_NOTIFY_DISABLED`；设置了就是误配 |
| `counters.tasks.byStatus.pending` 长期 > 0 | 提醒 | 有任务在等批准（保留时段）；无人批准会一直堆 |
| `counters.expiredLeases > 0` 持续 > 10 分钟 | 告警（warn） | 过期租约没被清理/持有进程仍活着（overrun）；看 `docs/OPERATIONS.md` |
| `counters.goroutines` 1 小时单调上涨 > 50 | 告警（warn） | 疑似 goroutine 泄漏（后台循环没退出）；抓一份 `/api/metrics` 与日志 |
| `counters.dbBytes` / `counters.logBytes` 快速增长 | 提醒 | 磁盘将满；日志轮转见 `docs/OPERATIONS.md`，库增长看历史保留设置 |
| `uptimeSec` 变小（低于上次抓取） | 提醒 | 服务重启过；看 `service.log` 是否崩溃重启 |

`arbiter status` 适合排障脚本/CI 冒烟：退出码 0/1 可直接判断，JSON 里带
`build`、`db`、`writerLock`，不用自己拼 curl。

---

## 6. 测试

```powershell
# Go：buildinfo / notify 计数 / backup 计数 / API 字段与脱敏 / CLI 状态命令
go test -count=1 ./internal/buildinfo ./internal/notify ./internal/backup ./internal/api ./cmd/arbiter

# 只跑 ldflags 注入构建测试（会真的 go build 一次）
go test -count=1 -run TestBuildInfoLdflagsInjection ./cmd/arbiter

# 手工冒烟（临时实例，不碰生产）
$env:ARBITER_V2_EXE = '<构建出的 arbiter.exe>'
& $env:ARBITER_V2_EXE status -json
```

覆盖点：

- `internal/api/metrics_overview_test.go`：字段形状/计数取值/uptime/注入值透出/只读档放行/
  POST 405/**不泄漏敏感内容**（响应里断言不含库路径、token、secret 等）；
- `internal/notify/stats_test.go`：成功/失败/跳过按状态与整体原因计数、快照深拷贝、
  不可达渠道计入 failed；
- `internal/backup/stats_test.go`：快照成功/失败计数；
- `cmd/arbiter/status_cmd_test.go`：可达/不可达/锁被持有/人类可读输出/地址归一化；
- `cmd/arbiter/buildinfo_ldflags_test.go`：`-ldflags` 真构建 + 注入值断言。

相关文档：`docs/METRICS.md`（资源趋势历史曲线）、`docs/AUDIT-LOG.md`（审计事件）、
`docs/SINGLE-WRITER.md`（单写者锁）、`docs/BACKUP.md`（备份/恢复）。
