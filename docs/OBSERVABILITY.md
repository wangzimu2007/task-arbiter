# 可观测性（T71 基础 + T70 运维级）

回答「跑的是哪个版本、活着多久、现在什么状态、有没有在出错」的四类事实。
T70 在 T71（`/api/metrics` JSON 快照、`arbiter status`、health）之上补齐：
**结构化日志（JSON 行 + requestId）**、**Prometheus `/metrics`**、
**health/ready 区分**、**外部自监控 watchdog**。

| 入口 | 用途 | 访问控制 | 适合谁 |
| --- | --- | --- | --- |
| `GET /api/health` | 探活 + 版本/commit/uptime（轻量，**liveness**） | 与其它端点同一套；**令牌豁免**（桌面端发现端口用） | 桌面端/脚本判活 |
| `GET /api/ready` | 就绪：DB 可读 / 写者锁在本进程 / 必要目录可写；非就绪 **503 + 原因码**（T70） | 与 `/api/state` 一致 | 守护脚本/自监控/负载均衡 |
| `GET /metrics` | Prometheus 文本格式（请求计数/时延直方图/租约/任务/备份/通知/探针/DB/goroutine/uptime/build）（T70） | **与 `/api/state` 完全一致**（非令牌豁免） | Prometheus/采集器 |
| `GET /api/metrics` | 构建信息 + 进程 + 关键计数器（JSON 一屏快照，T71） | **与 `/api/state` 完全一致** | 排障脚本/人 |
| `arbiter status -json` | 本地 CLI：版本/健康/DB 可读/单写者锁状态 | 本机命令，只读 | 排障第一步、CI/计划任务 |
| `-log-format json` / `ARBITER_LOG_FORMAT=json` | 结构化日志（每行一个 JSON 对象，带 requestId）（T70） | 无（日志落点不变） | 采集器（Loki/Promtail/ELK） |
| `scripts/watchdog.ps1 -Once` | 外部看护：health/ready 异常写日志、显式配置时发通知（T70） | 本机脚本；通知只在显式配置时 | 计划任务/无人值守 |

设计原则：

- **只读**：`/api/metrics`、`/metrics`、`/api/ready` 都不写库、不改状态、不触发通知
  （`/api/ready` 的唯一副作用是目录可写探测的临时文件，建完立即删除）；
- **不泄漏**：响应/指标标签只含版本/计数/大小/状态码这类低基数事实，
  **不含 token、渠道密钥、渠道 URL、本机绝对路径、错误原文、任务 id**
  （错误只以「状态/原因分类」出现）；
- **进程内计数**：计数器是本次进程启动以来的累计值，重启清零；需要长期/持久事实看
  审计事件（`GET /api/audit`）、备份目录与 `docs/AUDIT-LOG.md`。
- **默认行为不变**：结构化日志默认 `text`（旧日志 grep 习惯不受影响）；
  `/metrics`、`/api/ready` 是新增端点，既有响应字段一个没删。

---

## 1. 结构化日志（T70）

### 开关与落点

```powershell
# 临时/手工实例：显式开 JSON
arbiter serve -db data\arbiter.db -addr 127.0.0.1:8787 -log-format json

# 服务模式：环境变量（不用改服务命令行；服务继承系统环境变量）
[Environment]::SetEnvironmentVariable('ARBITER_LOG_FORMAT','json','Machine')
Restart-Service TaskArbiterV2     # 需要管理员
```

- 默认 **`text`**：标准库 `log` 的落点/前缀（`2026/12/02 21:00:00 …`）与文件轮转
  完全不变，现有 grep/脚本不受影响；
- `json`：每行一个 JSON 对象；**标准库 `log.Printf` 的旧行也会被桥接**成 JSON
  （`level=info`、`msg=原文`、多一个 `"legacy":true` 字段），保证同一个文件里
  **每一行都是合法 JSON**（`jq`/Promtail 能直接解析，不出现「半文本半 JSON」）；
- 落点与轮转不变：服务写 `logs/service.log`，按 `ARBITER_LOG_MAX_MB`（默认 10）
  × `ARBITER_LOG_KEEP`（默认 5）轮转（T61）；`-log-format` 只改内容格式，不改文件。

### 字段

固定键三个，其余为上下文键（平铺在同一层）：

| 键 | 说明 |
| --- | --- |
| `ts` | 时间戳，RFC3339 带毫秒与时区（如 `2026-12-02T21:55:43.757+08:00`） |
| `level` | `debug` / `info` / `warn` / `error`（小写） |
| `msg` | 人类可读的短消息（稳定英文短语 + 中文原文，便于按 msg 过滤） |
| `requestId` | 一次 HTTP 请求的唯一 id（16 位 hex；跨该请求的日志与审计一致） |
| `taskId` / `leaseId` | 任务/租约 id（acquire/release/approve/delete/reset 等关键路径） |
| `method` / `path` / `status` / `durationMs` / `bytes` | 请求日志字段（`path` 是**路由模板**，不是具体路径） |
| `remote` | `loopback` / `lan`（只给来源类别，不记 IP） |
| `legacy` | `true` 表示这行来自旧 `log.Printf`（无级别信息，统一按 info 记） |

示例（真实实例输出）：

```json
{"ts":"2026-12-02T21:55:43.757+08:00","level":"info","msg":"task acquired","requestId":"live-req-acquire","taskId":"task-0f8188cb","leaseId":"lease-182d23f2"}
{"ts":"2026-12-02T21:55:43.757+08:00","level":"info","msg":"http request","requestId":"live-req-acquire","method":"POST","path":"/api/acquire","status":200,"durationMs":4.148,"bytes":564,"remote":"loopback"}
{"ts":"2026-12-02T21:55:43.200+08:00","level":"info","msg":"已取得库写锁：…（pid=67436）","legacy":true}
```

### request id

- 中间件最外层生成/沿用 `X-Request-Id`：调用方给了 1–64 位
  `[A-Za-z0-9][A-Za-z0-9._-]*` 就沿用，否则生成 16 位 hex（防日志注入）；
- **所有响应**（含 401/403/404/429/500）都回写 `X-Request-Id`；
- 同一请求内的日志自动带 `requestId`；**审计事件**（task_approved / task_deleted /
  task_reset / task_deps_updated 等）的 detail 也会带 `requestId`，
  排障时按同一个 id 一搜即可把「请求 → 日志 → 审计」串起来。

### 请求日志策略（不刷屏）

请求计数/时延**每个请求都记**（进 `/metrics`），但请求日志只记：

- 非 `GET/HEAD/OPTIONS` 的请求（有动作：POST 写操作）；或
- `status >= 400` 的请求（有错误）；
- 需要排障时用 `ARBITER_HTTP_LOG_ALL=1` 临时全记（连桌面端 1 次/秒的 `/api/state`
  轮询也记，仅排障用）。

> 为什么不一概全记：桌面端轮询 `/api/state` 1 次/秒 ≈ 8.6 万行/天，会把
> `service.log` 刷满并挤掉真正有用的行。

### 隐私红线

日志字段由调用方显式给，**不要**把 token、渠道 URL、密钥、请求体/响应体写进日志；
`/api/ics` 的 `?token=` 不进日志（只记 path，不记 query）；请求日志不记 IP。

---

## 2. `GET /api/metrics`（JSON，T71）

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

## 3. `GET /metrics`（Prometheus 文本，T70）

与 `/api/metrics`（JSON 快照）**并存**，职责不同：`/metrics` 给 Prometheus 采集器
做时序/直方图，`/api/metrics` 给人/脚本看一屏快照。两者数据源同一套读路径
（同一把业务锁读状态），口径一致。

- 方法：`GET` / `HEAD`（其它 405）；
- `Content-Type: text/plain; version=0.0.4; charset=utf-8`；
- 访问控制**与 `/api/state` 完全一致**：本机默认放行；局域网要令牌
  （`X-Arbiter-Token` 或 `?token=`，与其它端点一致）；`off` 档拒绝。
  **不是**令牌豁免端点（只有 `/api/health` 豁免）；
- 与 `/api/state` 共用同一套**令牌桶限流**（`rateLimitedPaths`，默认 1200 次/分钟、
  突发 200）：正常 15–60s 抓取远低于阈值；失控脚本高频轮询会拿到 429；
- 只读：不写库、不改状态、不触发通知。

### 指标表

命名规范：全部 `arbiter_` 前缀；计数器以 `_total` 结尾；时长以 `_seconds` 结尾；
标签只放低基数维度（method / 路由模板 / status / result / reason / probe）。

| 指标 | 类型 | 标签 | 含义 / 来源 |
| --- | --- | --- | --- |
| `arbiter_http_requests_total` | counter | `method`,`path`,`status` | HTTP 请求总数。`path` 是**路由模板**（如 `/api/tasks/{id}/reset`），未命中任何路由记 `unmatched`（防高基数） |
| `arbiter_http_request_duration_seconds` | histogram | `method`,`path` | 请求时延（秒）。桶：1ms/2.5ms/5ms/10ms/25ms/50ms/100ms/250ms/500ms/1s/2.5s/5s/10s |
| `arbiter_http_requests_in_flight` | gauge | — | 抓取时在途请求数 |
| `arbiter_tasks` | gauge | `status` | 任务数。六个状态都给（缺省 0）：pending/approved/running/preempted/done/failed |
| `arbiter_leases` | gauge | — | 当前租约数 |
| `arbiter_pending_approvals` | gauge | — | 待批准任务数 |
| `arbiter_expired_leases` | gauge | — | 已过期但仍在占槽的租约数 |
| `arbiter_notify_sent_total` | counter | — | 通知投递成功次数（进程启动以来） |
| `arbiter_notify_failed_total` | counter | — | 通知投递失败次数 |
| `arbiter_notify_skipped_total` | counter | — | 通知被渠道级跳过的次数 |
| `arbiter_notify_skip_reason_total` | gauge | `reason` | 跳过分类（含整体跳过：`notify_disabled`/`quiet_hours`/`duplicate`…；口径见 §2 计数口径） |
| `arbiter_backup_snapshots_total` | gauge | `result`=`ok`/`failed` | 备份快照尝试次数 |
| `arbiter_audit_chain_ok` | gauge | — | 审计哈希链完整：1=完整，0=损坏/校验失败 |
| `arbiter_audit_events` | gauge | — | 审计事件行数（校验时读到） |
| `arbiter_db_size_bytes` | gauge | — | SQLite 主文件大小（0=不存在/读不到） |
| `arbiter_log_size_bytes` | gauge | — | `logs/` 下一层普通文件合计大小 |
| `arbiter_log_files` | gauge | — | `logs/` 下一层普通文件个数 |
| `arbiter_probe_up` | gauge | `probe`=`cpu`/`ram`/`vram` | 探针可用性（1/0），与准入 fail-closed 判定同一事实来源 |
| `arbiter_goroutines` | gauge | — | 当前 goroutine 数（持续单调上涨疑似泄漏） |
| `arbiter_uptime_seconds` | gauge | — | 进程运行秒数 |
| `arbiter_start_time_seconds` | gauge | — | 进程启动时刻（Unix 秒；重启检测用） |
| `arbiter_state_readable` | gauge | — | 能否完整读出状态库（1/0） |
| `arbiter_build_info` | gauge | `version`,`commit`,`build_time`,`go_version` | 恒 1；版本/commit 在标签里（与 `/api/metrics.build` 同源） |

注意：

- `/metrics` 每次抓取会跑一次审计哈希链校验（与 `/api/metrics` 相同），
  审计行量大时耗时仍在毫秒级；抓取间隔建议 **15–60 秒**，不要做 1 秒级高频抓取；
- 不泄漏：标签/值里没有 token、渠道密钥/URL、本机绝对路径、任务 id/租约 id
  （id 会高基数，只在日志/审计里出现）；
- 兼容承诺：指标**只增不改**——已有指标名/标签语义变更要走版本说明；
  新增指标直接追加（抓取端多一个 series 无害）。

### 抓取

```powershell
# 本机（默认只读档即可读）
Invoke-WebRequest http://127.0.0.1:8787/metrics -UseBasicParsing | Select-Object -ExpandProperty Content |
  Select-String '^arbiter_(http_requests_total|tasks|leases|build_info)'
```

```bash
curl -s http://127.0.0.1:8787/metrics | grep '^arbiter_'
```

Prometheus 抓取配置示例（本机服务；局域网要带令牌，令牌不写进 scrape 文件明文时
用 `authorization`/文件挂载，见 `docs/MOBILE-PWA-ICS.md`）：

```yaml
scrape_configs:
  - job_name: arbiter
    scrape_interval: 30s
    static_configs:
      - targets: ["127.0.0.1:8787"]
```

---

## 4. health 与 ready（T70：liveness vs readiness）

两个端点回答两个不同问题，**不要混用**：

| 端点 | 回答的问题 | 非正常时 | 典型使用方 |
| --- | --- | --- | --- |
| `GET /api/health` | 进程活着吗？HTTP 还服务吗？ | 连接失败/超时（服务已死）；只要进程在就 200 | 桌面端发现端口、脚本判活、看门狗判「死了没」 |
| `GET /api/ready` | 这个实例现在能正常干活吗？ | **503 + 原因码**（进程活着但没准备好） | 守护脚本、自监控、发布/重启流程 |

### `GET /api/health`（T71 字段，语义未变）

```json
{ "ok": true, "pid": 12345, "stateReadable": true,
  "version": "0.0.1-dev", "commit": "unknown", "uptimeSec": 3661 }
```

- `version` 是**构建注入版本**（未注入时与 `core.Version` 相同，老客户端不受影响）；
- `commit` 未注入时是 `unknown`；`uptimeSec` 是实例运行秒数；
- `/api/health` 是**令牌豁免**端点（桌面端发现端口、脚本判活依赖它），所以只放
  「判活必需」的低敏字段；完整计数器走 `/api/metrics`、`/metrics`。

### `GET /api/ready`（T70 新增）

就绪 = 下列**检查全过**。任何一项不过 → `503`，`reasons` 给机器可读原因码
（响应里**不含**绝对路径/错误原文）。

```json
{
  "ok": true, "ready": true,
  "checks": {
    "db": {"ok": true, "healthy": true, "readable": true},
    "writerLock": {"ok": true, "required": true, "role": "writer", "heldByUs": true, "pid": 67584},
    "dirs": {"data": {"ok": true}, "logs": {"ok": true}}
  },
  "reasons": []
}
```

未就绪示例（`503`）：

```json
{
  "ok": false, "ready": false,
  "checks": {
    "db": {"ok": true, "healthy": true, "readable": true},
    "writerLock": {"ok": false, "required": true, "role": "writer", "heldByUs": false},
    "dirs": {"data": {"ok": true}, "logs": {"ok": false}}
  },
  "reasons": ["writer_lock_not_held", "log_dir_not_writable"]
}
```

检查项与原因码：

| 检查 | 通过条件 | 失败原因码 | 说明 |
| --- | --- | --- | --- |
| DB | `Store.Healthy()` 通过 **且** 能完整 `Load()` 出状态 | `db_healthy_failed` / `state_unreadable`（store 为 nil 时 `db_unavailable`） | 只「能连上」不算就绪，要能读出完整状态 |
| 写者锁 | 写者实例：`<db>.lock` 诊断元数据的 PID = 本进程；只读实例：不要求锁（`required=false`,`role=readonly`） | `writer_lock_not_held` | 锁的裁决永远由操作系统句柄保证（见 `docs/SINGLE-WRITER.md`）；这里只确认「本进程该持有的锁没丢」——丢了说明单写者状态可疑，按未就绪 fail-closed |
| 数据目录 | 库文件所在目录可写（建临时文件→删） | `data_dir_not_writable` | 备份/快照/导入都写这个盘 |
| 日志目录 | `<数据目录>/logs` 可写（建临时文件→删） | `log_dir_not_writable` | 日志/趋势 CSV/耗时 CSV 都写这里 |

语义要点：

- **只读实例（桌面默认只读回退）不算未就绪**：不要求写者锁，响应里
  `writerLock.role=readonly`、`required=false`；
- 目录可写探测每次会建一个 `.arbiter-ready-*` 临时文件并立即删除（防止
  「权限位看着对、实际写不进去」；Windows ACL 下权限位不可靠）；
- 访问控制与 `/api/state` 一致（非令牌豁免）：本机监控默认可用，局域网要令牌；
- 就绪失败的请求日志级别是 `error`（`msg="http request" status=503`），
  方便从日志侧同样触发告警。

排障口诀：**health 通、ready 不通 = 进程活着但库/锁/目录有问题**——
先看 `reasons`，再按 `docs/SINGLE-WRITER.md`、`docs/BACKUP.md` 处理对应项；
两者都不通 = 服务根本没在跑（看进程/端口/服务状态）。

---

## 5. `arbiter status`（CLI）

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

## 6. 版本/commit 注入（ldflags）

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

## 7. 告警建议

阈值是起点，不是契约；先按本机实际分布调一轮。

### JSON 快照（`/api/metrics`）口径

| 指标 | 建议阈值 | 含义/动作 |
| --- | --- | --- |
| `/api/health` 连续 3 次不可达 | 立即告警 | 服务挂了/端口换了：`arbiter status` 看是进程没了还是库坏了 |
| `/api/ready` 连续 2 次 503 | 立即告警（critical） | 进程活着但库/锁/目录坏了：看 `reasons`（`db_healthy_failed`/`state_unreadable`/`writer_lock_not_held`/`data_dir_not_writable`/`log_dir_not_writable`） |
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

### Prometheus（`/metrics`）PromQL 起点

```yaml
groups:
  - name: arbiter
    rules:
      - alert: ArbiterDown
        expr: up{job="arbiter"} == 0
        for: 2m
        labels: {severity: critical}
        annotations: {summary: "arbiter 不可达（/metrics 抓不到）"}
      - alert: ArbiterNotReady
        expr: increase(arbiter_http_requests_total{path="/api/ready",status="503"}[5m]) > 0
        for: 1m
        labels: {severity: critical}
        annotations: {summary: "arbiter 就绪探针返回 503（看 /api/ready.reasons）"}
      - alert: ArbiterAuditChainBroken
        expr: arbiter_audit_chain_ok == 0
        for: 1m
        labels: {severity: critical}
      - alert: ArbiterBackupFailing
        expr: increase(arbiter_backup_snapshots_total{result="failed"}[1h]) > 0
        labels: {severity: warning}
      - alert: ArbiterNotifyFailing
        expr: increase(arbiter_notify_failed_total[1h]) > 0
        labels: {severity: warning}
      - alert: ArbiterProbeDown
        expr: arbiter_probe_up == 0
        for: 5m
        labels: {severity: warning}
        annotations: {summary: "探针不可用，相关准入会 fail-closed"}
      - alert: ArbiterGoroutineLeak
        expr: deriv(arbiter_goroutines[1h]) > 0.02
        for: 30m
        labels: {severity: warning}
      - alert: ArbiterRestarted
        expr: changes(arbiter_start_time_seconds[15m]) > 0
        labels: {severity: info}
      - alert: ArbiterRequestLatencyHigh
        # P95 近似：99% 的请求在 1s 内才继续观察；桶边界见 §3
        expr: histogram_quantile(0.95, sum(rate(arbiter_http_request_duration_seconds_bucket[5m])) by (le)) > 1
        for: 10m
        labels: {severity: warning}
```

标签说明：`arbiter_http_requests_total{path=...}` 的 `path` 是路由模板（如
`/api/acquire`、`/api/tasks/{id}/reset`、`unmatched`）。按接口聚合时不要用
`path=~"/api/.*"` 之外的正则去枚举 id（本来就没有 id 标签）。

`arbiter status` 适合排障脚本/CI 冒烟：退出码 0/1 可直接判断，JSON 里带
`build`、`db`、`writerLock`，不用自己拼 curl。

---

## 8. 自监控 watchdog（T70）

`scripts/watchdog.ps1` 是**服务外部**的看护：查 `/api/health` 与 `/api/ready`，
异常写本地日志；只有在**显式配置**了 `-NotifyCommand` 时才执行外部通知命令。
脚本**不会**自动创建计划任务，也不修改任何服务配置。

为什么需要它：服务进程挂掉时它自己没法告警；而「活着但降级」（DB 不可读/探针
不可用/备份失败）由服务内 T58 事件通知覆盖，watchdog 主要负责「死了/未就绪」
这两个外部才能看到的事实。

### 参数

| 参数 | 默认 | 说明 |
| --- | --- | --- |
| `-Once` | 关 | 只检查一次并退出（计划任务/测试用）；退出码见下 |
| `-IntervalSec` | 180 | 周期模式间隔秒数（<10 按 10 处理） |
| `-Url` | 自动 | 服务地址；空 = 用 `ArbiterTools` 解析（`ARBITER_URL` → 公布地址 → `data/addr.txt` → 端口扫描） |
| `-TimeoutSec` | 5 | 单次 HTTP 超时 |
| `-LogPath` | `<日志目录>\watchdog.log` | 本地日志（按 `ARBITER_LOG_MAX_MB`/`ARBITER_LOG_KEEP` 轮转） |
| `-NotifyCommand` | 空 | 异常/恢复时执行的命令（exe/ps1/任意可执行）；**空 = 不通知** |
| `-NotifyArgs` | 空 | 传给通知命令的额外参数数组 |
| `-NotifyCooldownSec` | 1800 | 同一异常状态重复通知的最小间隔（状态变化立即通知） |
| `-DryRun` | 关 | 只检查，不写日志、不通知 |

### 用法

```powershell
# 手工检查（有异常时退出码 1，可直接被脚本/CI 使用）
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\watchdog.ps1 -Once

# 显式配置通知（把「已有渠道」的发送命令填进来；脚本不读服务的数据目录/凭据）
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\watchdog.ps1 -Once `
  -NotifyCommand 'C:\path\to\your-notify.ps1'

# 周期模式（前台排障用；无人值守走计划任务 + -Once）
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\watchdog.ps1 -IntervalSec 180 `
  -NotifyCommand 'C:\path\to\your-notify.ps1'
```

通知命令通过**环境变量**拿上下文（避免命令行转义问题）：

| 环境变量 | 值 |
| --- | --- |
| `ARBITER_ALERT_STATUS` | `down` / `not_ready` / `recovered` |
| `ARBITER_ALERT_URL` | 被检查的服务地址 |
| `ARBITER_ALERT_DETAIL` | 人话摘要（不含 token/绝对路径） |
| `ARBITER_ALERT_AT` | UTC RFC3339 时间 |

示例：一个最小的通知包装脚本（把告警交给已有的邮件/微信/ntfy 脚本）：

```powershell
# your-notify.ps1（示例，放你自己的工具目录）
$msg = "[$env:ARBITER_ALERT_STATUS] $env:ARBITER_ALERT_URL`n$env:ARBITER_ALERT_DETAIL"
& 'C:\path\to\已有通知脚本.ps1' -Message $msg
```

### 计划任务（可选，手工创建）

本任务**不自动创建**计划任务。建议每 3 分钟跑一次 `-Once`（与 OPERATIONS 的
限流估算一致；单次进程短命，靠 `-Once` 的退出码/日志判断结果）：

1. 任务动作：`wscript.exe <一个启动 VBS>`，VBS 里隐藏启动
   `powershell.exe -NoProfile -ExecutionPolicy Bypass -File "<repo>\scripts\watchdog.ps1" -Once -NotifyCommand "<你的通知脚本>"`；
   **不要**用 `-WindowStyle Hidden`（仍会创建控制台并可能抢前台，AGENTS §6）；
2. 触发器：每 3 分钟，重复间隔 3 分钟；
3. 「不管用户是否登录都运行」按运维需要选；通知脚本若是当前用户的（含用户级密钥），
   选「只在用户登录时运行」。

### 行为细节

- 每轮写一行本地日志：`status=healthy|not_ready|down url=... detail`；
- 状态去重：连续同一异常按 `-NotifyCooldownSec` 节流；**状态变化立即通知**
  （down→not_ready、异常→healthy 的恢复都会发一次 `recovered`）；
- 状态/上次通知时间存 `<日志目录>\watchdog.state.json`（删掉它 = 下一轮重新通知）；
- 看护脚本自身失败（地址解析不到、通知命令异常）只写日志，不抛出/不阻塞计划任务；
- 退出码：`0` 健康；`1` 异常（DOWN/NOT_READY）；`2` 配置错误（如
  `-NotifyCommand` 指向不存在的文件）。

### 已知边界

- 服务**不可达**时只能靠外部通知命令（这也是必须显式配置 `-NotifyCommand` 的原因）；
  服务内部通知渠道会在服务自身可用时负责「降级事件」（T58）；
- 看护进程与服务的地址解析依赖 `scripts\ArbiterTools.psd1`（`ARBITER_URL` 可覆盖）；
  多实例/临时实例请显式传 `-Url`；
- 脚本不检查证书/令牌：生产建议只对本机回环地址做看护（默认就是）。

---

## 9. 测试

```powershell
# Go：buildinfo / notify 计数 / backup 计数 / API 字段与脱敏 / CLI 状态命令
go test -count=1 ./internal/buildinfo ./internal/notify ./internal/backup ./internal/api ./cmd/arbiter

# T70：结构化日志 / Prometheus 文本 / request id / ready
go test -count=1 ./internal/obslog ./internal/prom ./internal/api

# 只跑 ldflags 注入构建测试（会真的 go build 一次）
go test -count=1 -run TestBuildInfoLdflagsInjection ./cmd/arbiter

# 手工冒烟（临时实例，不碰生产；cwd 用临时目录、禁通知）
$env:ARBITER_V2_EXE = '<构建出的 arbiter.exe>'
$env:ARBITER_NOTIFY_DISABLED = '1'
$tmp = Join-Path $env:TEMP ('arbiter-obs-' + [guid]::NewGuid().ToString('N').Substring(0,6))
New-Item -ItemType Directory $tmp | Out-Null
Push-Location $tmp
& $env:ARBITER_V2_EXE serve -addr 127.0.0.1:18793 -db (Join-Path $tmp 'data\arbiter.db') -probe fake -log-format json
# 另开窗口：Invoke-RestMethod http://127.0.0.1:18793/api/metrics；curl /metrics；/api/ready
& $env:ARBITER_V2_EXE status -json
Pop-Location
```

覆盖点：

- `internal/api/metrics_overview_test.go`：字段形状/计数取值/uptime/注入值透出/只读档放行/
  POST 405/**不泄漏敏感内容**（响应里断言不含库路径、token、secret 等）；
- `internal/api/observability_test.go`（T70）：`/metrics` 逐行可解析/必需指标族齐全/
  path 用路由模板与 `unmatched` 归一/不泄漏令牌与路径/`off` 档与 `/api/state` 一致；
  request id 生成/沿用/非法替换/缺失不破坏旧行为；
  **同一请求日志与审计事件带同一 `requestId`**（approve 链路端到端）；
  `/api/ready` 写者锁在/不在（200/503 + 原因码）、只读实例、日志目录不可写、DB 关闭、405；
- `internal/obslog/obslog_test.go`（T70）：JSON 行固定字段 ts/level/msg + 上下文字段、
  旧 `log.Printf` 桥接成合法 JSON（`legacy:true`）、text 模式保留旧输出、
  request id 字符集/长度校验、flag/env 优先级；
- `internal/prom/prom_test.go`（T70）：计数器/直方图渲染（累计桶/+Inf/sum/count）、
  标签转义、非法指标名报错、负值/NaN 归一、输出顺序稳定；
- `internal/notify/stats_test.go`：成功/失败/跳过按状态与整体原因计数、快照深拷贝、
  不可达渠道计入 failed；
- `internal/backup/stats_test.go`：快照成功/失败计数；
- `cmd/arbiter/status_cmd_test.go`：可达/不可达/锁被持有/人类可读输出/地址归一化；
- `cmd/arbiter/buildinfo_ldflags_test.go`：`-ldflags` 真构建 + 注入值断言；
- `scripts/watchdog.ps1`：无自动测试脚本；手工验证用
  `-Once -Url <临时实例> -LogPath <临时日志> -NotifyCommand <桩脚本>`，
  覆盖 healthy/down/not_ready/恢复通知/冷却去重（本文档 §8 的用法即验证步骤）。

相关文档：`docs/METRICS.md`（资源趋势历史曲线）、`docs/AUDIT-LOG.md`（审计事件）、
`docs/SINGLE-WRITER.md`（单写者锁，ready 的写者锁检查）、`docs/BACKUP.md`（备份/恢复）、
`docs/OPERATIONS.md`（限流/日志轮转/日常运维）。
