# 通知提醒（T35）

任务仲裁的通知分三层，**互相独立、可单独关闭**：

| 层 | 载体 | 默认 | 开关 | 说明 |
|---|---|---|---|---|
| 应用内通知中心 | 顶栏铃铛 + 未读徽标 + 右侧面板 | 开 | 设置 → 通知 → 应用内通知中心 | 只落本机 `localStorage`，最多 100 条 |
| 系统 toast | Windows 通知（PowerShell 子进程 WinRT） | 关 | 设置 → 通知 → Windows 系统通知 | best-effort，失败只写日志 |
| 微信推送 | 用户自填 Server酱等兼容 URL | 关 | 设置 → 通知 → 微信推送 | **服务端读库代发**（`POST /api/notify/wechat`），桌面只转发；免打扰一律不发 |

原则：

- 通知**永远不阻塞主流程**：生成失败、发送失败都只影响通知本身。
- 应用内通知是「记录」；系统 toast / 微信是「打扰」，默认关，且只对**重要**事件触发。
- 前端不直接访问网络：微信推送走桌面绑定 `App.WechatPush` → 服务端代发端点
  （`POST /api/notify/wechat`）。**URL 只在服务端**：T36 起 `/api/state` 读回已脱敏，
  桌面端/前端都拿不到明文，避免跨域与密钥外泄。
- 不做真实前台/鼠标操作；系统 toast 只是本机通知中心 API，不模拟用户操作。

## 1. 通知类型表

通知入口分三类：`/api/state` 差异、`/api/audit` 审计事件、外部占用检测回调。

| 类型（kind） | 来源 | 触发条件 | 级别 | 外部通道（toast/微信） |
|---|---|---|---|---|
| `pending` | `/api/state` | 待批准任务**新增**（按任务 id 判断，数量不变但换了任务也会报） | warn | ✅ 重要 |
| `yield` | `/api/state` | 租约上出现新的 `yieldRequested`（同一请求按 id + 请求时间去重） | warn | ✅ 重要 |
| `taskDone` | `/api/state` | 任务状态 `running → done` | info | ❌ 只进列表（旧「任务结束轻提示」仍在，见设置 → 通知 → 任务提示） |
| `mode` | `/api/state` | `mode` reserved ↔ available 切换 | info | ❌ 只记不弹 |
| `foreign` | `GET /api/foreign-processes` 轮询 | 出现**未登记、未保护、未忽略**的新进程（首次检测只记名单不报历史） | warn | ✅ 重要 |
| `backup_created` | 审计 | 创建备份 | info | ❌ 只进列表 |
| `backup_restored` | 审计 | 恢复备份（详情含恢复前自动快照名） | warn | ✅ 重要 |
| `export_created` | 审计 | 导出全量数据 | info | ❌ 只进列表 |
| `security_preset_applied` | 审计 | 安全档位变更 | warn | ✅ 重要 |
| `task_approved` | 审计 | 任务被批准 | info | ❌ 只进列表 |
| `task_deleted` | 审计 | 任务被删除 | warn | ❌ 只进列表 |
| `task_priority_pinned` | 审计 | 优先级钉住/清除 | info | ❌ 静默（只进列表） |
| `settings_updated` | 审计 | 设置被修改（含通知设置本身） | info | ❌ 静默（只进列表） |
| `rule_notify` | 审计（T24 规则引擎 `notify` 动作） | 规则命中并执行 notify，正文来自 `action.message`（详情含 `ruleId`/`ruleName`） | info | ❌ 只进列表（规则默认不弹 toast/微信，避免每轮触发打扰；要外部通道把 kind 加进 `NOTIFY_IMPORTANT_KINDS`） |

「重要」= 待批准 / 让路请求 / 备份恢复 / 安全档位变更 / 外来自动化检测（需求里列的五类）。
只有重要类型才允许弹系统 toast 或发微信；`settings_updated`、`task_priority_pinned`、`mode` 是静默类型，
只进列表、不打扰。

审计事件里**未知 kind 不生成通知**（避免以后新增事件时突然刷屏）；要支持新类型，在
`dist/index.html` 的 `NOTIFY_AUDIT_KEYS` 里加一行映射 + 中英文案（`notify.test.js` 的 `AUDIT_CASES`/`ZH` 也要补一条，否则回归测试会漏）。

> T24 的 `rule_notify` 已接入（映射 + 中英文案 + 测试）；规则动作 `notify` 的语义见 `docs/API-v1.md` §10。

## 2. 轮询与去重

- 主循环每 **5 秒**跑一次：
  - `GET /api/state`（与主界面 tick 并行）：刷新设置缓存 + 做状态差异；
  - `GET /api/audit?limit=20`：拉最近 20 条审计事件，按游标过滤出新的；
- 首次轮询只**建基线**（状态记为初始值、审计游标记为当前最新时间）——不会把历史任务/历史事件
  补报成一串通知；
- 去重键：状态类用 `state:<类型>:<任务/租约 id>`，审计类用 `audit:<event id>`，
  外部检测用 `state:foreign:<进程名>`；重复轮询、页面重载都不会重复提醒；
- 持久化键：`localStorage["arbiter.notify.v1"]` = `{items, lastEventAt, seenForeign}`；
  `items` 上限 100 条（新的在前，超出丢弃最旧）。`lastEventAt` 是审计游标，清空列表**不会**
  重置它，避免清空后把旧事件重新补报一遍。
- 外部检测的已见名单存 `seenForeign`，最多 200 个进程名。

## 3. 免打扰规则

设置字段（`POST /api/settings`，改完立即生效，不需要重启）：

| JSON 字段 | 默认 | 规则 |
|---|---|---|
| `notifyEnabled` | 开（缺省即开） | 应用内通知中心总开关；关掉后不再生成新通知，也不调 toast/微信 |
| `notifyToast` | 关 | 重要通知是否弹 Windows 系统 toast |
| `notifyWechatURL` | 空 | Server酱等推送 URL；只接受 `https://`，≤ 500 字符；空 = 不推送。**服务端内部字段**：API 读回脱敏为 `notifyWechatConfigured`/`notifyWechatHint` |
| `quietFrom` / `quietTo` | 空 | 免打扰起止（`HH:MM`，24 小时制）；都空 = 不启用；只填一端 = 400 |
| `quietMuteAll` | 关 | 免打扰时是否连**应用内轻提示**一起静音 |

判定逻辑（`internal/notify.InQuietHours`，前端 `notifyInQuietHours` 是同一套镜像）：

- 任一端为空或格式非法 → 不静音（宁可不静音，也不误把通知全关死）；
- 起止相同 → 视为未启用（想全天静音请直接关通知开关）；
- `start < end` → 同日区间 `[start, end)`；`start > end` → 跨零点区间
  `[start, 24:00) ∪ [00:00, end)`，例如 23:00–07:00；
- 端点左闭右开：23:00 起静音，07:00 整点恢复。

免打扰期间的行为：

- 系统 toast：**不发**；
- 微信推送：**一律不发**（即使 `quietMuteAll=false` 也不发；外网请求一次都不产生）；
- 应用内通知中心：**照常记录**，未读照常累计；
- 应用内轻提示（`showToast`，如「有新任务待批准」的那一下）：默认仍会提示；
  `quietMuteAll=true` 时一起静音。

> 说明：需求里 `QuietMuteAll` 的原文有「免打扰时连系统 toast/微信都停」的表述，而微信推送又
> 明确要求「免打扰时段一律不发」。本实现取严格读法：**免打扰一律停外部通道**（toast + 微信），
> `QuietMuteAll` 只额外控制应用内轻提示。这样两种描述都不冲突，且不会半夜把消息发到手机。

## 4. 系统 toast 实现与限制

实现：`cmd/desktop/notify.go` 的 `App.Notify(title, body)`：

1. 读当前设置（`/api/state` 的 `settings`，服务模式与本地库模式同一套）；
2. `notifyToast=false` → 直接返回中文错误「系统通知未开启（设置 → 通知）」（设置页测试按钮据此提示）；
3. 免打扰时段 → 记一行日志后静默跳过（返回 nil）；
4. 起一个**隐藏窗口**的 PowerShell 子进程（`-NoProfile -NonInteractive -ExecutionPolicy Bypass`），
   脚本逻辑：
   - 优先 WinRT：`Windows.UI.Notifications.ToastNotificationManager` +
     `ToastTemplateType::ToastText02`，AUMID 用 `Microsoft.Windows.PowerShell`；
   - WinRT 抛异常（非交互会话 / 通知策略关闭 / AUMID 未注册）→ `catch` 后退化为
     `System.Windows.Forms.NotifyIcon` 气泡（5 秒）；
5. 子进程超时 20 秒；**执行失败只写 `desktop.log`**，不返回错误、不弹错误框（通知是尽力而为）。

已知限制：

- 系统 toast 可能出现**无焦点弹窗**（Windows 右下角通知中心），不抢前台、不移动鼠标；
- 是否真的显示受 Windows「通知和操作」总开关、专注助手 / 勿扰、组策略、
  以及 PowerShell 是否被应用白名单/执行策略拦截影响——这些外部条件不在本应用控制范围内；
- 首次调用 PowerShell 有 1–3 秒启动开销；连续多条通知会串行发送（每轮最多 3 条重要通知）；
- 通知内容按纯文本处理：标题截 120 字符、正文截 400 字符（只截塞进命令行的部分，
  应用内列表里的内容不截断）；单引号按 PowerShell 规则翻倍转义，不含任何注入面。

## 5. 微信推送配置（Server酱，T36 起服务端代发）

- 打开 <https://sct.ftqq.com> 用微信扫码登录，在「SendKey」页面复制密钥；
- 推送地址形如 `https://sctapi.ftqq.com/<SendKey>.send`，填进
  **设置 → 通知 → 微信推送（可选）→ 推送 URL**，点「保存推送地址」；
- **读回脱敏**：保存后输入框清空，状态行显示「已配置（主机…key 末 4 位）；读回不回显」；
  要更换地址直接输入新值再保存；要清除必须点「清除推送地址…」并二次确认
  （提交 `{"notifyWechatClear":true}`，只传空串不会清除）。
- 点「发送测试推送」验证（等价 `App.WechatPush` → 服务端 `POST /api/notify/wechat`）。
  服务端读取 DB 里的真实 URL，只把该通知的标题与正文 POST 出去，请求体为 JSON：
  `{"title": "...", "desp": "..."}`（Server酱 v3 协议）；
- 超时 8 秒；HTTP 非 2xx / 网络失败 → 前端**只提示一次**（不重试、不阻塞主流程）；
  推送地址未配置 / 免打扰时段 → 返回 `{"ok":false,"skipped":true,"reason":"..."}`，不算错误；
  每分钟最多 6 条（服务端滑动窗口限流），超过返回 429；
- 只有「重要」通知才推送；推送内容包含任务标题与通知正文，**URL 只存在本机库里**，
  不经过本应用的任何第三方中转；端点仅本机 + 桌面身份（`X-Arbiter-Client: desktop`）。
- **远程模式不支持微信推送（T36 口径）**：`POST /api/notify/wechat` 仅本机（loopback）。
  桌面端用 `ARBITER_REMOTE_BASE` 连另一台机器的服务时，设置页会提示
  「远程模式不支持微信推送，请在本机桌面端配置/发送」；远程发送/配置能力另开任务，不在本轮。
- **限流**：单实例滑动窗口每分钟最多 6 条**成功发送**；未配置 / 免打扰 / 通知总开关关闭
  不烧额度，发送失败也不记账（可立即重试）。
- **混版本注意**：旧桌面端（读 `/api/state` 的 `notifyWechatURL`）在服务端升级后微信推送
  会变成 skipped —— 桌面端需随服务一起升级（此期间 toast 不受影响）；旧桌面端保存设置
  不会清掉已配置 URL（服务端把空串当保持），新桌面端 + 旧服务时清除标志会被忽略。
- **服务端链路**：前端/桌面都不读 URL。`App.WechatPush` → `POST /api/notify/wechat`
  → 服务端读 DB 里的真实 URL → 8 秒超时 POST `{title,desp}`。响应/日志均不含 URL。

## 6. 设置字段与入口

`core.Settings` 新增字段（全部带 `omitempty`，默认设置下 `/api/state` 响应字节不变）：

```go
NotifyEnabled   *bool   `json:"notifyEnabled,omitempty"`   // nil = 默认开（三态）
NotifyToast     bool    `json:"notifyToast,omitempty"`
NotifyWechatURL string  `json:"notifyWechatURL,omitempty"`
QuietFrom       string  `json:"quietFrom,omitempty"`
QuietTo         string  `json:"quietTo,omitempty"`
QuietMuteAll    bool    `json:"quietMuteAll,omitempty"`
```

`POST /api/settings` 校验（`internal/api/admin/settings.go`）：

- `notifyWechatURL`：非空必须 `https://` + 有主机名 + ≤ 500 字符；**只传空串不再等于清除**（旧桌面端兼容），清除要传 `notifyWechatClear:true`；
- `quietFrom` / `quietTo`：必须同时为空或同时为合法 `HH:MM`；格式错误/只填一端 → 400 `invalid_param`；
- 改通知设置不需要重启（响应 `restartRequired=false`）；
- 设置变更会写一条 `settings_updated` 审计事件（`settingsDiff` 反射自动覆盖新字段）。

前端：

- 通知设置组在 `设置 → 通知`；开关/时间改动**立即保存**（与「外部占用检测」勾选即保存一致）；
- 底部「保存」也会带上通知字段（`window.__notifyFormBody`），两处不会互相覆盖；
- 顶栏铃铛：未读徽标（>99 显示 `99+`）；面板支持「全部已读」「清空」、Esc/点遮罩关闭；
- 所有文案走 `t()`，`notify.*` / `settings.notify*` / `settings.quiet*` 中英双语；
- 样式只用主题 CSS token（`--card` / `--ink` / `--muted` / `--line` / `--accent` / `--warn-*`），深色主题自动适配。

## 7. 权限与隐私

- 所有数据都在本机：通知列表在 `localStorage`，设置与推送 URL 在本地 SQLite；
- 应用**不会**自动联网：唯一的外网请求是用户显式配置的微信推送 URL；系统 toast 是本地 API；
- 微信推送内容包含通知标题与正文（如任务标题、备份名），请只填写你信任的推送服务；
- 日志（`logs/desktop.log`）只记录「何时跳过了免打扰 / 发送失败原因 / 标题前 80 字符」，
  不记录推送 URL 与令牌；
- 旧令牌、访问控制等敏感配置与通知无关，通知不会读取或展示它们。

## 8. 故障排查

| 现象 | 排查 |
|---|---|
| 铃铛没有未读徽标 | 设置 → 通知 → 应用内通知中心是否开启；点「全部已读」后徽标会消失是预期行为 |
| 系统 toast 不弹 | 先点「发送测试通知」：提示「系统通知未开启」→ 打开开关；提示成功但没看到 → 检查 Windows 通知总开关 / 专注助手 / 应用通知权限；企业策略可能完全禁用 toast |
| 测试按钮报「系统通知未开启」 | `notifyToast` 默认关，先打开开关（开关改动会立即保存） |
| 微信测试提示「未推送：未配置…」 | 推送 URL 为空，填 `https://sctapi.ftqq.com/<key>.send` 后先「保存推送地址」 |
| 微信测试报 HTTP 4xx/5xx | 检查 SendKey 是否有效、地址是否 https、Server酱当日额度 |
| 微信测试超时 | 8 秒超时；检查网络/代理；本应用不会重试 |
| 免打扰时段收不到微信 | 预期行为：免打扰一律不发；应用内列表仍会记录 |
| 通知列表被清空/重装后消失 | 列表只在本机 `localStorage`，不随备份/导出迁移；属预期 |
| 改了设置但界面没变 | 通知设置组开关应即时保存；若保存失败，消息行会显示服务端错误详情 |

相关日志：`%LOCALAPPDATA%\arbiter\logs\desktop.log`（或 exe 同目录 `logs\desktop.log`），
搜 `toast` / `免打扰` / `通知设置`。

## 9. 测试入口

```powershell
# 纯函数（Go）：免打扰 / URL 校验
go test ./internal/notify

# 桌面绑定：toast 命令构造、开关短路；微信推送为**真 api.Server + 假 TLS 推送服务**
# 的集成测试（断言服务端真的 POST 出去，不是 fakeAPI 注入原始 settings）
go test ./cmd/desktop -run "Notify|Wechat|Toast|Quiet"

# 服务端代发端点：真 POST / 跳过 / 免打扰 / 非桌面 403 / 每分钟限流
go test ./internal/api -run "NotifyWechat"

# 设置字段校验 + 审计事件（服务端）
go test ./internal/api -run "NotifySettings"

# 前端纯函数 + 源码/i18n/主题断言（不启动浏览器）
node cmd\desktop\frontend\notify.test.js

# 无感 GUI 场景（headless Edge + stub Wails 桥，不真弹系统通知、不真发微信）
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\ui-headless-test.ps1 -Scenario t35
```

单测里的 toast 子进程与 HTTP 客户端都是注入点（`toastRun` / `api.Server.WechatHTTPClient` /
`notifyNow`），测试不启动 PowerShell、不联网、不刷屏。

## 10. 已知限制 / 未做

- 微信推送端点 `POST /api/notify/wechat` **只由桌面端发起**（本机 + 桌面身份头）；
  服务端不会自己主动定时通知。门禁当前是软边界（头可伪造），T22 capability 加固合并后
  应升级为真 capability；
- 应用内列表只在本机 `localStorage`，不随「备份与恢复 / 导出」迁移；
- 系统 toast 在非交互会话（如纯服务/计划任务）里通常无法显示，退化为日志；
- 外部占用检测首次刷新只建名单，不补报历史进程（避免一开机刷一串）；
- 通知中心是 5 秒轮询，事件发生到提醒最多约 5 秒延迟。
