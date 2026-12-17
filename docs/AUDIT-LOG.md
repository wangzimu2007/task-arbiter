# 审计日志（T33 / T51）

> 一句话：数据库里本来就有 `events` 表在记录关键操作；T33 把"只写不读"变成
> **可查的分页查询接口（`GET /api/audit`）+ 桌面端「历史 → 审计日志」页**，
> 并补齐了批准 / 删除 / 改设置三类缺失的事件。T51 再给每条事件加**防篡改哈希链**
> （`prev_hash`/`event_hash`，SHA-256），提供只读校验端点 `GET /api/audit/verify`
> 与离线命令 `arbiter audit verify`（详见第 8 节）。
>
> T33 本身**不改变数据库表结构**（`events` 原本是 `id / at / kind / data` 四列，
> `actor` 与 `detail` 存在 `data` 列的 JSON 里），老库直接可用；T51 在此基础上
> **只新增两列**，旧库由启动迁移一次性补链。

## 1. 事件从哪来（events 表）

- 表结构（T33 未改；T51 只追加两列，见第 8 节）：
  `events(id INTEGER PRIMARY KEY AUTOINCREMENT, at TEXT, kind TEXT, data TEXT, prev_hash TEXT, event_hash TEXT)`；
- `at` 是**本地墙上时间** `YYYY-MM-DDTHH:MM:SS`（与 `core.Time.Format` 一致）；
- `data` 是 JSON：`{"actor":"desktop","detail":"{\"id\":\"t1\",...}"}` ——
  `detail` 本身又是一段 JSON 字符串（便于事后解析旧值→新值）；
- **两类审计边界**：① 旁路事件（`RecordEvent`/`AppendEvent`，大多数业务审计）在关键操作成功后独立追加——**写失败只打日志，不影响业务结果**；② 事务内登记的审计（`UpdateWithAudit`：`lease_reaped_dead_holder` acquire 提前回收、`task_cleanup`）与主状态同一 SQLite 事务——审计插入失败会**整事务回滚并返回 500**（状态与审计一起回滚），不适用“只打日志”语义（见 §8.3）。**同名事件（`lease_reaped_dead_holder`/`task_cleanup`）按调用点区分**：acquire 提前回收/cleanup 走事务内；定时回收（60s tick）也可写同名 `lease_reaped_dead_holder`，走独立 `AppendEvent`。

`actor` 只有两个取值（本机标识，见第 5 节隐私说明）：

| actor | 谁 |
|---|---|
| `desktop` | 桌面端界面（请求带 `X-Arbiter-Client: desktop`，或桌面端 typed 绑定方法） |
| `api` | 其它本机 HTTP 客户端：AI 代理 / 脚本 / curl |

## 2. 事件类型表

| kind | 何时写 | detail 内容（JSON） | 写入位置 |
|---|---|---|---|
| `security_preset_applied` | 应用安全档位预设后 | `{"preset","from":{aiAccessMode,localAuthRequired,lanAccess},"to":{...},"confirm","source"}` | `internal/api/security/presets.go` |
| `backup_created` | 手动备份成功后 | `{"name","size","encrypted"}`（`encrypted` 为 T50 实际落盘真值） | `internal/api/admin/backup.go` |
| `backup_auto_created` | 自动备份真的拍了一份快照后（T59；未到间隔的检查不写） | `{"name","size","retention","encrypted"}` | `internal/apibase/backup_auto.go` |
| `backup_auto_failed` | 自动备份检查/拍摄失败后（T59；含读取设置失败） | `{"at","error"}`（error 为截断摘要 ≤300 字符；本机绝对路径已脱敏为 `<path>`） | 同上 |
| `backup_restored` | 一键恢复成功后（恢复前已自动备份） | `{"name","preRestoreBackup"}` | 同上 |
| `export_created` | 全量导出 zip 成功后 | `{"name","size","encrypted"}`（`encrypted` 为 T50 实际落盘真值） | 同上 |
| `http_panic_recovered` | HTTP handler/中间件 panic 被 recover 兜底后（T76；响应 500 `internal_error`，进程不退） | `{"method","path","panic","stack"}`（只记 path，**不记 query**，避免 `/api/ics?token=` 的令牌进审计；stack 为单行摘要） | `internal/api/recover.go` |
| `task_priority_pinned` | 钉住 / 清除任务优先级（含钉住为空串=清除） | `{"id","from","pinned"}` | `internal/api/tasks/priority.go` |
| `task_approved` | 批准 pending 任务成功后 | `{"id","title","from":"pending","to":"approved"}` | `internal/api/tasks/approve.go` |
| `task_reset` | failed 任务被人工重置回队列（T63；重新过批准规则、清失败痕迹） | `{"id","title","from":"failed","to":"<approved\|pending>","attempts","failureReason"}` | `internal/api/tasks/reset.go` |
| `task_orphaned` | 租约释放后仍 running 的孤儿任务被标 failed；或旧 manual-engine 记录（空 LeaseID）已无活跃租约被自动清理（R1-09） | `{"taskId","leaseId","reason"}`（旧 manual 清理时 leaseId 为空，reason 为 `LegacyManualHolderReason`） | `cmd/arbiter/main.go`、`internal/core/orphan.go` |
| `task_cleanup` | 批量清理未运行/已停任务（仅 approved/failed/expired/preempted，无 active lease；S1 保护有效批准/待重试/近期恢复/被依赖/未知时间；S2 与删除同一 SQLite 事务，失败整事务回滚）— **仅此调用点（事务内，`UpdateWithAudit`）** | `{"status","dryRun":false,"count","ids":[]}` | `internal/api/tasks/cleanup.go` |
| `lease_reaped_dead_holder` | 未到期但 holder 已死的租约被提前回收：**acquire 前**随主状态同事务（`UpdateWithAudit`，失败回滚 500）；**60s tick** 独立 `AppendEvent`（失败只记日志）— 同名按调用点区分 | `{"taskId","leaseId","title","holderPid","expiresAt","reason"}` | `internal/api/tasks/reap.go`、`internal/api/tasks/mutate.go`、`cmd/arbiter/main.go` |
| `lease_release_by_dead_holder` | 过期且 holder 已死的租约由普通调用方释放 | `{"action","taskId","leaseId","holderPid","callerPid","result":"allowed_dead_holder"}` | `internal/api/tasks/holder_guard.go` |
| `task_deleted` | 删除任务成功后（HTTP 端点与桌面端 typed 方法都会写） | `{"id","title","from":"<原状态>","to":"deleted"}` | `internal/api/tasks/mutate.go`、`internal/api/mutations.go` |
| `task_yield_requested` | 高优先级任务首次在租约上登记让路请求（T21） | `{"taskId","title","by","byTitle","graceSec","deadline"}` | `internal/api/tasks/mutate.go` |
| `task_yield_timeout` | 让路宽限期已过、持有者仍未让路（阶段 1 不杀进程，转人工；T21） | `{"taskId","title","by","byTitle","at","detail"}` | `internal/api/tasks/mutate.go`（acquire 顺手 sweep）、`cmd/arbiter/main.go`（ticker） |
| `task_preempted` | 任务到安全点让路、进入 preempted 并留中断快照（T21） | `{"taskId","title","leaseId","by","preemptCount","requeueAt"}` | `internal/api/tasks/mutate.go` |
| `task_requeued` | preempted 冷却到期，自动重新排队（T21） | `{"taskId","title","at","preemptCount","detail"}` | `internal/api/tasks/mutate.go`、`cmd/arbiter/main.go` |
| `task_resumed` | 人工 resume：preempted 任务回排队；或清除 running 任务的 needsManual（T21） | `{"taskId","title","at"}`；clear-manual 分支额外带 `"mode":"clear_manual"` | `internal/api/tasks/mutate.go` |
| `task_preempt_needs_manual` | 连续让路超限 / 让路超时，停止自动重排队、等人工（T21） | `{"taskId","title","reason","at"}` | `internal/api/tasks/mutate.go`、`cmd/arbiter/main.go` |
| `task_force_killed` | P-1 请求方显式确认后，宽限期过后强制终止了持有者进程树并释放租约（T22） | `{"taskId","title","leaseId","by","byTitle","actor","killedCount","failedCount","preemptCount"}` | `internal/api/tasks/processes.go`（`POST /api/preempt/force-kill`） |
| `task_force_kill_failed` | 强制终止部分/全部失败：任务标 needsManual、保留租约，不假装成功（T22） | `{"taskId","title","by","byTitle","actor","killedCount","failedCount","needsManual","detail"}` | 同上 |
| `task_force_kill_superseded` | 强杀执行期间任务已完成/释放/进入下一轮：结果不能覆盖终态，只留审计、不改任务状态（T22 review P1-1 修复） | `{"taskId","title","leaseId","status","reason","killedCount","failedCount"}` | 同上 |
| `task_force_kill_duplicate` | 重复强杀请求命中已落库的结果（幂等：不重复终止/不重复迁移状态，仅留痕）（T22 review P1-1 修复） | `{"taskId","title","leaseId","status","alreadyApplied","reason"}` | 同上 |
| `force_kill_guard_enabled` | 密码验证通过、强制终止总开关被打开（T22 加固第一轮） | `{"enabled":true}` | `internal/api/tasks/guard.go`（`POST /api/preempt/guard/enable`） |
| `force_kill_guard_first_enabled` | **首次**设置强制终止密码并启用（T22 复审 B：首启抢注可发现性；detail 只记来源 IP/actor，不含密码） | `{"firstTime":true,"source":"<来源 IP>"}` | 同上（`POST /api/preempt/guard/enable`，仅在尚未配置密码时） |
| `force_kill_guard_disabled` | 密码验证通过、强制终止总开关被关闭（T22 加固第一轮） | `{"enabled":false}` | 同上（`.../disable`） |
| `force_kill_password_changed` | 强制终止密码被修改；改完即撤销全部已签发短时令牌（T22 加固第一轮） | `{"passwordChanged":true}` | 同上（`.../password`） |
| `preempt_auth_failed` | 强制终止密码校验失败（含 enable/disable/password/auth 四种入口；T22 加固第一轮） | `{"action":"enable|disable|password|auth","source":"<来源 IP>","lockedSeconds":0}` | 同上 |
| `settings_updated` | 保存设置且**字段真的发生变化**时（值没变不写） | 普通字段：`{"changes":[{"field","from","to"}...],"source"}`；**敏感字段**：`{"field","secret":true,"changed":true}`（不写 from/to，T36） | `internal/api/admin/settings.go` |
| `task_retry_scheduled` | 任务声明了重试策略、release 失败后自动重排（T24） | `{"taskId","title","attempts","at"}` | `internal/api/tasks/mutate.go` |
| `task_failed` | 重试次数用尽，任务转 `failed` 放弃（T24） | `{"taskId","title","attempts","at"}` | 同上 |
| `task_dep_failed` | 依赖任务失败，后继任务被级联标记 `failed`（T24） | `{"id","title","reason"}` | 同上 |
| `task_deps_updated` | 修改任务依赖关系成功后（T24） | `{"id","title","dependsOn"}` | `internal/api/tasks/deps.go` |
| `rule_saved` | 新增/更新规则成功后（T24） | `{"id","name","enabled","created"}` | `internal/api/rules/handlers.go` |
| `rule_deleted` | 删除规则成功后（T24） | `{"id","name"}` | 同上 |
| `rule_toggled` | 启停规则且状态真的变化时（T24） | `{"id","name","enabled"}` | 同上 |
| `rule_fired` | 规则命中并执行动作（所有动作都记一条，T24） | `{"ruleId","ruleName","action","at","detail"}` | `internal/ruleengine/engine.go`（由 API 层写入） |
| `rule_notify` | 规则 `notify` 动作的通知正文（T35 通知中心的数据源之一，T24） | `{"message","at","ruleId","ruleName"}` | `internal/ruleengine/actions.go` |
| `rule_paused` / `rule_resumed` | 规则 `pause_rules` / `resume_rules` 动作（T24） | `{"ruleIds":[...],"all":bool,"ruleId","ruleName"}` | 同上 |
| `rules_run` | 手动/脚本调用 `POST /api/rules/run` 推进一轮（T24） | `{"fired","changed"}` | `internal/api/rules/handlers.go` |
| `audit_chain_backfilled` | 启动时把无哈希的历史事件补链后（T51，一次性迁移；actor=`system`） | `{"count","firstId","lastId"}` | `internal/store/audit_chain.go` |
| `service_stopping` | 服务**优雅停止**开始、写审计这一刻（T53）：不再接受新租约之前先留痕 | `{"reason":"service_stop","at","stateReadable","runningTasks","activeLeases","preemptedTasks"}`（只记计数与时间，不含路径/密钥） | `internal/apibase/shutdown.go`（由 `cmd/arbiter` 停止路径调用） |
| `clock_jump` | 60s 过期清理 tick 检测到**系统墙钟跳变**（T74：NTP 校时/手工改时间/虚拟化回滚；Windows 真实睡眠两个时钟同步前进，**不算**跳变） | `{"at","deltaSec","direction":"forward\|backward\|unknown","reset","leaseDeadlinesRebased"}`；`deltaSec` 为墙钟相对单调时钟多走的秒数（正=向前），`reset`=单调读数回退（此时 delta 不可信、未平移租约），`leaseDeadlinesRebased`=本次是否已把租约截止时间按真实流逝时间平移 | `cmd/arbiter/main.go`（`expiryTickWithJump` → `writeClockJumpEvent`） |

补充说明：

- `task_approved` / `task_deleted` / `settings_updated` 是 T33 补齐的；其余 kind 在
  T19 / T20 / T32 里已有，T33 未重复添加。
- `service_stopping` 是 T53 优雅停止事件：在服务开始拒绝新租约之前写入，detail 带停止
  时刻的运行中任务/活跃租约/让路中断任务计数，用来区分「正常停止」与「崩溃」。
  停止过程**不释放租约、不杀进程、不改任务状态**（重启后按既有过期规则处理）。
- `task_yield_*` / `task_preempted` / `task_requeued` / `task_resumed` /
  `task_preempt_needs_manual` 是 T21（抢占阶段 1）新增的让路状态机事件；
  由 `internal/preempt` 产生、API 与 ticker 写入，actor 分别是请求方（`api`/`desktop`）
  或定时器（`arbiter`）。
- `task_force_killed` / `task_force_kill_failed` 是 T22（抢占阶段 2）的强制终止事件：
  只在 P-1 请求方显式确认后由 `POST /api/preempt/force-kill` 写入；被拒绝的强杀
  （保护名单、归属不明、宽限未过等）**不写事件**，与「失败操作不留痕」的既有约定一致。
- `task_force_kill_superseded` / `task_force_kill_duplicate` 是 T22 review P1-1 修复后
  新增的两条：前者表示强杀执行期间任务已经结束/释放/进入下一轮，强杀结果被丢弃
  （任务终态不改写，但仍能从审计查到实际终止了几个进程）；后者表示重复请求命中
  已落库结果（幂等，只留痕）。两条都由 `internal/api/tasks/processes.go` 写入。
- `force_kill_guard_first_enabled` 是 T22 复审 B 新增：服务首次被设置强杀密码时单独留痕，
  用户若没做过这个操作，说明本机有其它程序调过接口（配合桌面端身份层封闭首启抢注）。
- `force_kill_guard_enabled` / `force_kill_guard_disabled` / `force_kill_password_changed` /
  `preempt_auth_failed` 是 T22 加固第一轮（2026-12-02）新增的强制终止开关/密码事件
  （`internal/api/tasks/guard.go`）。**detail 里绝不出现密码、密码哈希、短时令牌或
  capability**：只记动作、来源 IP、锁定剩余秒数。失败的操作通常不写事件，但这四条是
  例外（安全配置变更/认证失败本身就要留痕，便于事后解释「谁在什么时候试图打开强杀」）。

- T24 的 `task_retry_scheduled` / `task_failed` / `task_dep_failed` 由任务队列 DAG
  在 release 失败时产生，actor=`arbiter`；`rule_*` 由规则引擎/规则域写入，
  actor 是调用方（`api`/`desktop`）或引擎推进点（`arbiter`）。
- `settings_updated` 的 `changes` 用反射逐字段比较（以后新增设置字段自动覆盖），
  `from`/`to` 保留原始类型，指针字段未设置时是 `null`。
- **敏感字段（T36 起）**：`notifyWechatURL` 这类密钥字段**只记「变了」**，形状是
  `{"field":"notifyWechatURL","secret":true,"changed":true}`，**不写 from/to**
  —— events 会进 `GET /api/audit` 与导出 zip，写原值等于把 Server酱 key 泄漏到审计里。
  敏感字段清单在 `internal/core.SensitiveSettingFields`（加新字段时同步登记）。
- **历史事件防御性脱敏**：T36 之前的 `settings_updated` 事件里可能已存着 from/to 原值。
  `GET /api/audit` 与导出 zip 的 `events.json` 在读出时按字段名清洗成 `[REDACTED]`
  （实现：`core.RedactAuditDetail`）；库里旧记录本身不删不改（审计不可篡改性）。
- 失败的操作**不写事件**（例如重复批准返回 409、删除不存在的任务返回 404 都不留痕）。

## 3. 查询接口：`GET /api/audit`

只读端点；`GET` / `HEAD` 之外的请求返回 `405 {"error":"method_not_allowed"}`。
只读档（默认档）下 GET 天然放行 —— 访问控制中间件只拦写请求，本端点没有写变体。

### 参数（query）

| 参数 | 默认 | 合法值 | 说明 |
|---|---|---|---|
| `limit` | 50 | 1–500 | 每页条数 |
| `offset` | 0 | ≥ 0 | 跳过条数（`(page-1)*limit`） |
| `kind` | 空=不限 | 任意 kind | **精确匹配**；以 `*` 结尾时是**前缀匹配**（如 `backup*`） |
| `actor` | 空=不限 | `desktop` / `api` / … | 精确匹配 `data` JSON 里的 actor |
| `since` | 空=不限 | RFC3339 | 例如 `2026-12-02T00:00:00+08:00`；按本地墙上时间比较（含边界） |

参数非法一律 `400 {"error":"invalid_param","detail":"..."}`，**不会静默夹取**
（否则客户端会以为分页/过滤生效了）。`limit=0`、`limit=501`、`offset=-1`、
`since=2026-12-02` 都按 400 处理。

### 响应

按 `id` 倒序（新的在前）：

```json
{
  "items": [
    {
      "id": 8,
      "at": "2026-12-02T00:45:00",
      "kind": "task_approved",
      "actor": "desktop",
      "detail": "{\"id\":\"t1\",\"title\":\"高数作业\",\"from\":\"pending\",\"to\":\"approved\"}"
    }
  ],
  "total": 8,
  "limit": 50,
  "offset": 0
}
```

- `total` 是**过滤后**的总条数（不受 `limit`/`offset` 影响），分页器用它算总页数；
- 空库 / 过滤无命中：`items: []`、`total: 0`，不是 404；
- `actor` / `detail` 为空时字段省略（`omitempty`），前端按空串处理。

### curl 示例

```powershell
# 最近 20 条
curl.exe -s "http://127.0.0.1:8787/api/audit?limit=20"

# 备份相关（前缀）+ 只看桌面端
curl.exe -s "http://127.0.0.1:8787/api/audit?kind=backup*&actor=desktop"

# 今天 0 点以后、第 2 页
curl.exe -s "http://127.0.0.1:8787/api/audit?since=2026-12-02T00:00:00%2B08:00&limit=50&offset=50"
```

桌面端绑定：`App.GetAuditLog(limit, offset, kind, actor, since)`（返回 JSON 字符串，
服务模式与本地库模式自动适配）。

## 4. 桌面端用法：历史 → 「审计日志」tab

「历史」区域现在分两个 tab（默认「使用统计」，原有内容与刷新逻辑不变）：

1. **使用统计**：实测耗时聚合 + 最近记录 + 留存设置（T31 原有内容）；
2. **审计日志**：
   - 表格列：**时间 / 类型 / 操作者 / 详情**；
   - 类型列本地化显示（备份、恢复、安全档位、优先级、审批、删除、设置、导出），
     未认识的新 kind 原样显示，方便发现新事件；
   - 操作者显示为「桌面端 / 本机 API」；
   - 详情把 `detail` JSON 拍成一行可读文本，例如
     `id=t1 · title=高数作业 · pending→approved`、
     `historyRetentionDays: 0→30 · source=desktop`；
   - 过滤：
     - **类型**下拉 → 传 `kind`（备份用 `backup*`，恢复用 `backup_restored`，
       安全档位 / 优先级 / 审批 / 删除 / 设置各传精确 kind）；
     - **操作者**输入（api / desktop，350ms 防抖）→ 传 `actor`；
     - **关键字**输入 → **只过滤当前页**（前端过滤，不发请求；匹配操作者
       （含「桌面端 / 本机 API」本地化名）、kind、本地化类型名、detail）；
     - **时间**下拉（今天 / 近 7 天 / 全部）→ 换算成 `since` 传服务端；
   - 分页：上一页 / 下一页 + 「第 X / Y 页」，每页固定 50 条；
   - 空态（「还没有审计事件」/「当前页没有匹配的审计事件」）、错误态
     （「审计日志读取失败：…」）、加载态（「加载中…」）都有独立文案；
   - 顶部「刷新」按当前 tab 生效（审计页刷新审计，统计页刷新统计）；
   - 全部文案走 `t()`，`audit.*` 中英两份字典；深色主题用主题 token，自动可读。

## 5. 保留策略

- **events 表跟随数据库数据保留**，本功能不额外清理、不设 TTL；
- 数据库本身的清理/回滚走 T32 备份机制：
  - 恢复某份备份会把 `events` 一起带回快照时刻（恢复动作自身的事件在恢复后追加，
    所以"最近一条 = `backup_restored`"是正常现象）；
  - 全量导出 zip 的 `events.json` 带**最近 1000 条**审计事件（新的在前）；
- 事件量很小（只在关键操作时写一条，不按请求/任务逐条记录），所以**没有为 events
  建额外索引**，分页与过滤直接用 SQL（`kind` / `at` 列 + `json_extract` 读 actor）。

## 6. 隐私说明

- `actor` **只是本机标识**（`desktop` / `api`），不是账号体系；**不记录** IP、
  主机名、用户名、令牌或任何可跨机器识别个人的信息；
- `detail` 里可能出现的内容都属于本机业务数据：任务 id/标题、备份文件名、
  设置字段的旧值→新值、安全档位的访问三元组；
- events 数据只存在本机 SQLite 里，**不联网、不上传**；导出 zip 是用户主动操作，
  文件由用户自己选择保存位置；
- 局域网访问开启时，审计查询同样受访问控制保护（`GET /api/audit` 需要合法令牌 /
  本机来源，与其它 GET 一致）。

### 6.1 影子日志的脱敏（T78）

影子模式（`serve -shadow`）的 `logs/shadow-writes.log` **不是** events 表的一部分，
但它同样是"落盘日志"，所以有独立的脱敏规则（与审计 detail 的 `RedactAuditDetail`
同一套思路，实现在 `internal/core/redact.go`）：

- body 只对 JSON 做**字段级**脱敏：`password` / `token` / `secret` / `config` /
  `sendkey` / `appsecret` / `devicetoken` / `notifyWechatURL` 等键的值替换成
  `[REDACTED]`；**非 JSON body 不记原文**，只记长度与 SHA-256 摘要；
- query 里的 `token=` / `key=` / `secret=` 等参数值替换成 `[REDACTED]`，其余参数保留；
- 因此 `/api/preempt/guard/enable` 的密码、`/api/notify/channels` 的渠道密钥、
  `/api/ics?token=` 的订阅令牌都不会出现在影子日志里。

完整规则与字段清单见 [SHADOW-MODE.md](SHADOW-MODE.md) 第 3 节；
端到端断言在 `internal/api/shadow_test.go`。

## 7. 实现与测试

| 层 | 位置 |
|---|---|
| 存储查询（分页/过滤/排序/total） | `internal/store/store.go`（`Events`）、`internal/store/audit_test.go` |
| HTTP 端点 | `internal/api/admin/audit.go` + `admin/admin.go` 注册；`internal/api/audit_test.go` |
| 事件补写 | `internal/api/tasks/audit.go`、`approve.go`、`mutate.go`、`mutations.go`、`admin/settings.go`；`internal/api/audit_events_test.go` |
| 桌面绑定 | `cmd/desktop/main.go`（`GetAuditLog`）、`cmd/desktop/audit_binding_test.go` |
| 前端 | `cmd/desktop/frontend/dist/index.html`（tabs / 表格 / 过滤 / 分页 + `audit.*` i18n）；`audit.test.js` |
| 无感回归 | `cmd/desktop/frontend/tools/scenarios.mjs` 的 `t33-audit` 场景（headless Edge） |
| 哈希链（T51） | `internal/core/audit_chain.go`、`internal/store/audit_chain.go`、`internal/api/admin/audit_verify.go`、`cmd/arbiter/audit_cmd.go`；详见第 8.8 节 |

## 8. 防篡改哈希链（T51）

> 一句话：每条审计事件多带两个哈希（`prev_hash` / `event_hash`），
> `eventHash = SHA-256(canonical JSON)`，`prev_hash` 接上一条的 `eventHash`；
> 改一条 / 删中间一条都会在后继链接上留下断点。旧事件由启动迁移一次性补链；
> 校验本身**只读、不修复**。

### 8.1 表结构变化（只增不改）

`events` 表在 T51 之后是六列：

```sql
events(
  id         INTEGER PRIMARY KEY AUTOINCREMENT,  -- v1 原有：进哈希
  at         TEXT,                               -- v1 原有：进哈希
  kind       TEXT,                               -- v1 原有：进哈希
  data       TEXT,                               -- v1 原有：{"actor","detail"} JSON；解出的语义字段进哈希
  prev_hash  TEXT NOT NULL DEFAULT '',           -- T51 新增：上一条的 event_hash（创世为空串）
  event_hash TEXT NOT NULL DEFAULT ''            -- T51 新增：本条哈希（小写 hex，64 字符）
);
```

- 前四列的名字/顺序/语义完全不变；`/api/audit`、导出 zip 的 `events.json`、备份快照
  与 v1 契约都不受影响（`Event` 的 JSON 只是多了可省略的 `prevHash`/`eventHash`）。
- 两列用 `ALTER TABLE ... ADD COLUMN ... DEFAULT ''` 补齐，**不重建表**（避免丢历史数据）。
- 补链/校验实现在 `internal/store/audit_chain.go`；算法/字段/编码只在
  `internal/core/audit_chain.go` 定义一处，存储层、HTTP 端点、离线命令共用，禁止复制。

### 8.2 算法与 canonical JSON

```
eventHash = SHA-256( canonicalJSON{ id, at, kind, actor, detail, prevHash } )
prevHash  = 上一条事件的 eventHash；链首（创世）为空串 ""
```

canonical JSON 规则（与 `core.AuditCanonicalPayload` 逐字节一致）：

- 字段顺序固定：`id, at, kind, actor, detail, prevHash`（结构体声明顺序；
  **重排 = 换链**，所有历史事件都会验不过，属破坏性变更，必须同步升格式版本）；
- `encoding/json` 紧凑输出：无空格/换行、UTF-8；字符串按 JSON 标准转义
  （`<`、`>`、`&` 固定转成 `\u003c`/`\u003e`/`\u0026`，不依赖调用方）；
- `id` 是整数；`at` 是本地墙上时间 `YYYY-MM-DDTHH:MM:SS`；
- `actor`/`detail` 是 `data` 列 JSON **解码后的字符串**，不是 `data` 原始字节
  —— 两段字段相同、字节不同的 JSON 会得到同一个哈希（规范化确定性来自这里）；
- `eventHash` 本身**不进哈希**；`id` 进哈希，所以改写 id / 删中间事件都会破坏后继链接；
- 输出小写十六进制（64 字符）。

### 8.3 审计写入路径与共享哈希链

- 独立追加（旁路）的事件走 `store.AppendEvent(kind, actor, detail, at)`；`InsertEvent` 保留为兼容别名，语义完全相同（不存在「走旧名就不进链」的旁路）。
- 事务内登记的事件（`UpdateWithAudit`）在同一 SQLite 事务里调用 `appendEventTx`，与旁路写入**共用同一条哈希链/同一 `auditMu`**；失败语义见下。
- 实现：`auditMu` 把「读上一条 eventHash → 插入占位行 → 回填本条哈希」串行化。
  id 由 AUTOINCREMENT 生成又是哈希输入，所以在同一事务里先插入拿 id、再回填哈希；
  commit 之后对外可见的每一行都是完整的链节点。并发 append 不会分叉（有回归测试）。
- 旁路事件经 `AppendEvent` 独立事务写入：写失败只打日志、不影响业务结果（不把 200 变成 500）；
  事务内事件由 `UpdateWithAudit` 在同一事务里调用 `appendEventTx`（同一哈希链/算法）：
  事件插入失败 → 主状态与事件一起回滚、返回 500；已提交 4xx 的登记事件随状态一起提交。
  两种路径都持有 `auditMu`，不会分叉链。

### 8.4 校验：HTTP 端点

`GET /api/audit/verify`（只读，只接受 GET/HEAD；访问控制与 `/api/audit` 一致：
只读档下天然放行，**不需要桌面身份/capability**）。

| 情况 | 响应 |
|---|---|
| 链完整 | `200 {"ok":true,"total":N}` |
| 链被破坏 | `200 {"ok":false,"badIndex":i,"reason":"中文原因"}` |
| 读库失败 | `500 {"error":"io_error","detail":"..."}` |

`badIndex` 是**链序下标**（0 起、按 id 升序）的第一条坏节点。`ok=false` 是校验结论
而不是请求错误，所以仍返回 200；CLI 侧用退出码表达失败。

`reason` 是稳定可 grep 的中文原因，已知取值：`eventHash 不匹配（事件内容被篡改）`、
`prevHash 不匹配（中间事件被删除或替换）`、`empty_hash_after_backfill：…`
（一次性初始化后事件哈希被清空/链被替换）、`事件缺少 eventHash（历史事件尚未补链）`。

响应**不含事件内容与哈希原值**：verify 只回答「链是否完整、第一条坏在哪」；
读审计内容走 `/api/audit`（那条路径做 T36 脱敏），避免开第二条读取旁路。

```powershell
curl.exe -s http://127.0.0.1:8787/api/audit/verify
```

### 8.5 校验：离线命令

```powershell
arbiter audit verify -db <path> [-json]
```

- SQLite `mode=ro` 只读打开；库旁边没有 `-wal` 时再加 `immutable=1`，
  **不建表、不补列、不补链、不写任何文件**（跑完目标目录零新增文件，有测试钉住）；
- 路径不存在 → 退出码 1，且不会顺手创建空库；
- 不是 SQLite / 缺 `events` 表 → 退出码 1；
- 未迁移旧库（缺 `prev_hash`/`event_hash` 列）→ 退出码 1 并提示先用服务/桌面端
  正常打开一次完成迁移 —— **verify 不自行补链**；
- 链完整 → 0；链被破坏 → 1；用法错误 → 2；
- `-json` 输出 `{"ok":true,"total":N}` 或 `{"ok":false,"badIndex":i,"reason":"..."}`
  （读库失败时是 `{"ok":false,"error":"..."}`）。

典型用途是校验**备份文件 / 导出快照**（服务已停、库在别的目录）。

### 8.6 旧库迁移语义

- 迁移在 `store.Open` 里做（服务 / 桌面端 / import 都会经过）：先用
  `PRAGMA table_info` 判断缺哪列，再 `ALTER TABLE` 补列（幂等）。
- **一次性补链闸门（T51 复审 P1 修复）**：本库第一次被带 T51 的代码打开时，按
  **id 升序** 给 `event_hash` 为空的历史事件补链（链从创世空串开始）；补完写一条
  `audit_chain_backfilled` 事件（actor=`system`，detail `{"count","firstId","lastId"}`，
  本身也进链，是「这批历史事件是补出来的」的唯一证据），**最后**在 `meta` 表写下
  `audit_chain.initializedAt`。闸门落下后：正常 Open **零写入**；若再发现
  `event_hash` 为空的行，一律判**链损坏** —— 只打 ERROR 日志、不补链、不拒绝启动
  （服务可用性优先），并让 verify 报 `ok=false` +
  `reason="empty_hash_after_backfill"`。
  顺序刻意如此：先补链再落闸门，补链中途崩溃下次还能继续；反过来会留下
  「闸门已开 + 空哈希」的永久损坏态。本闸门落地前补过链的库没有 meta 标志，
  以 `audit_chain_backfilled` 事件为兼容证据，并在下次 Open 补写标志。
- **链的可信起点从补链那一刻开始**：补链前的历史只能保证「补链后不再被悄悄改动」，
  不能证明补链前的内容没被改过。
- **不存在「清空哈希 → 重启自动重新盖章」的自我修复路径**：一次性初始化后，
  空哈希只可能是被清空 / 链被替换，verify 会报 `empty_hash_after_backfill`；
  store 回归测试直接复现「旧库补链后改 detail + 清空后缀哈希 + 重启」并断言
  verify 失败、事件行不被改写。
- 已有哈希的行一律不动（信任既有链，是否正确交给 verify）；迁移只在 `Open`
  （可写打开）时发生；`arbiter audit verify` / `OpenReadOnly` 永远不迁移、不修复。

### 8.7 能检出 / 检不出（边界）

**能检出**（verify 报 `ok=false` + `badIndex`）：

- 改任意一条事件的 `detail` / `at` / `kind` / `actor`（data 里的字段）或 `id`；
- 删中间事件、删创世事件（后继的 `prevHash` 对不上）；
- 交换两条事件的内容/顺序（链序被破坏）；
- **一次性初始化后清空事件哈希**（`event_hash=''`）：报
  `empty_hash_after_backfill`，且重启**不会**重新盖章（T51 复审 P1 回归测试）。

**检不出**（哈希链不是签名，没有密钥）：

- **删链尾事件**：没有后继可对拍，剩余前缀仍然自洽；
- **删光全部事件**：`total=0` 时没有任何「链存在」的锚，verify 会报
  `ok=true total=0` —— **需要人工警惕**：生产库出现空审计链本身就该当异常信号，
  应结合外部锚/条数记录（见下）判断，不要让 `ok=true` 掩盖「事件被整体清空」；
- **有数据库写权限的管理员**：可以按新内容把整条链从头重算（包括补链标记事件），
  让 verify 报 ok。这是哈希链的固有边界，不是实现缺陷；
- **恢复旧备份**：events 随数据库一起回到快照时刻，verify 校验的是**快照当时**的链。
  如果担心「先改库、再恢复旧快照掩盖篡改」，同样需要外部锚。

要跨越这条边界必须引入**库外锚**：定期把最新 `event_hash`（连同条数/时间）导出到
库外（另一台机器、只追加文件、外部日志系统、或打印留存），事后拿锚点与库内哈希
比对，才能发现「整链重算」和「删链尾」。本任务只交付链与校验，**不实现外部锚**。

### 8.8 实现与测试

| 层 | 位置 |
|---|---|
| 算法/字段/canonical JSON | `internal/core/audit_chain.go`、`internal/core/audit_chain_test.go` |
| 补链/追加/校验/只读打开 | `internal/store/audit_chain.go`、`internal/store/audit_chain_test.go` |
| HTTP 校验端点 | `internal/api/admin/audit_verify.go` + `admin/admin.go` 注册；`internal/api/audit_verify_test.go` |
| 离线命令 | `cmd/arbiter/audit_cmd.go`；`cmd/arbiter/audit_cmd_test.go` |
| 兼容入口 | `store.InsertEvent` 是 `AppendEvent` 的别名（T33/T36 调用点零改动） |

测试覆盖：canonical JSON 固定形状与哈希黄金值、连续 append 后逐条验证、
改 detail/at/kind、删中间/创世、交换两条、删链尾的已知边界、旧库迁移与二次打开幂等、
**一次性闸门回归（补链后清空后缀哈希再重启 → verify 必须失败、不得重新盖章）**、
8 并发 append 链不断、只读 opens（不存在路径/坏库/未迁移旧库/正常库）不新建文件、
写者在线时只读可见、HTTP 端点 ok/badIndex/405/只读档/HEAD。

---

## 库外锚（T71，已实现）

哈希链检不出「删链尾 / 删光全部事件 / 有写权限者整链重算」；用 `arbiter audit anchor`
定期把链头导出到库外即可发现这三类篡改：

```powershell
# 链不完整时拒绝写锚；只读打开 DB，不重启服务
arbiter audit anchor -db E:\task-arbiter-v2\data\arbiter.db -out E:\arbiter-anchors\audit-anchor.jsonl
```

- 输出 JSONL：`anchoredAt / total / lastId / lastHash / lastAt / initialized`；
- 每次追加一行（0600），保留历史；建议放在独立磁盘/备份目录，并异地保留；
- 核对：把锚里的 `lastHash` 与 `arbiter audit verify` 当前链的 `lastHash`/条数对比；
  若库被删尾/清空/整链重算，锚与库会对不上；
- 建议调度：每日一次（与自动备份同窗口），失败就告警（锚文件写不进去 = 审计保护降级）。

本文件前面「外部锚」段落描述的设计已由该命令落实；服务端无需新增 endpoint。
