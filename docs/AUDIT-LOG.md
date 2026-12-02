# 审计日志（T33）

> 一句话：数据库里本来就有 `events` 表在记录关键操作；T33 把"只写不读"变成
> **可查的分页查询接口（`GET /api/audit`）+ 桌面端「历史 → 审计日志」页**，
> 并补齐了批准 / 删除 / 改设置三类缺失的事件。
>
> 本功能**不改变数据库表结构**（`events` 表仍是 `id / at / kind / data` 四列，
> `actor` 与 `detail` 存在 `data` 列的 JSON 里），老库直接可用，不需要迁移。

## 1. 事件从哪来（events 表）

- 表结构（早已存在，T33 未改）：
  `events(id INTEGER PRIMARY KEY AUTOINCREMENT, at TEXT, kind TEXT, data TEXT)`；
- `at` 是**本地墙上时间** `YYYY-MM-DDTHH:MM:SS`（与 `core.Time.Format` 一致）；
- `data` 是 JSON：`{"actor":"desktop","detail":"{\"id\":\"t1\",...}"}` ——
  `detail` 本身又是一段 JSON 字符串（便于事后解析旧值→新值）；
- 写入点只在关键操作成功后（旁路记录）：**写事件失败只打日志，绝不影响业务结果**
  （不会因为审计写不进去把 200 变成 500）。

`actor` 只有两个取值（本机标识，见第 5 节隐私说明）：

| actor | 谁 |
|---|---|
| `desktop` | 桌面端界面（请求带 `X-Arbiter-Client: desktop`，或桌面端 typed 绑定方法） |
| `api` | 其它本机 HTTP 客户端：AI 代理 / 脚本 / curl |

## 2. 事件类型表

| kind | 何时写 | detail 内容（JSON） | 写入位置 |
|---|---|---|---|
| `security_preset_applied` | 应用安全档位预设后 | `{"preset","from":{aiAccessMode,localAuthRequired,lanAccess},"to":{...},"confirm","source"}` | `internal/api/security/presets.go` |
| `backup_created` | 手动备份成功后 | `{"name","size"}` | `internal/api/admin/backup.go` |
| `backup_restored` | 一键恢复成功后（恢复前已自动备份） | `{"name","preRestoreBackup"}` | 同上 |
| `export_created` | 全量导出 zip 成功后 | `{"name","size"}` | 同上 |
| `http_panic_recovered` | HTTP handler/中间件 panic 被 recover 兜底后（T76；响应 500 `internal_error`，进程不退） | `{"method","path","panic","stack"}`（只记 path，**不记 query**，避免 `/api/ics?token=` 的令牌进审计；stack 为单行摘要） | `internal/api/recover.go` |
| `task_priority_pinned` | 钉住 / 清除任务优先级（含钉住为空串=清除） | `{"id","from","pinned"}` | `internal/api/tasks/priority.go` |
| `task_approved` | 批准 pending 任务成功后 | `{"id","title","from":"pending","to":"approved"}` | `internal/api/tasks/approve.go` |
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

补充说明：

- `task_approved` / `task_deleted` / `settings_updated` 是 T33 补齐的；其余 kind 在
  T19 / T20 / T32 里已有，T33 未重复添加。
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

## 7. 实现与测试

| 层 | 位置 |
|---|---|
| 存储查询（分页/过滤/排序/total） | `internal/store/store.go`（`Events`）、`internal/store/audit_test.go` |
| HTTP 端点 | `internal/api/admin/audit.go` + `admin/admin.go` 注册；`internal/api/audit_test.go` |
| 事件补写 | `internal/api/tasks/audit.go`、`approve.go`、`mutate.go`、`mutations.go`、`admin/settings.go`；`internal/api/audit_events_test.go` |
| 桌面绑定 | `cmd/desktop/main.go`（`GetAuditLog`）、`cmd/desktop/audit_binding_test.go` |
| 前端 | `cmd/desktop/frontend/dist/index.html`（tabs / 表格 / 过滤 / 分页 + `audit.*` i18n）；`audit.test.js` |
| 无感回归 | `cmd/desktop/frontend/tools/scenarios.mjs` 的 `t33-audit` 场景（headless Edge） |
