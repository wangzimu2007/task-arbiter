# 通知提醒（T35）

任务仲裁的通知分三层，**互相独立、可单独关闭**：

| 层 | 载体 | 默认 | 开关 | 说明 |
|---|---|---|---|---|
| 应用内通知中心 | 顶栏铃铛 + 未读徽标 + 右侧面板 | 开 | 设置 → 通知 → 应用内通知中心 | 只落本机 `localStorage`，最多 100 条 |
| 系统 toast | Windows 通知（PowerShell 子进程 WinRT） | 关 | 设置 → 通知 → Windows 系统通知 | best-effort，失败只写日志 |
| 外部通知渠道 | 11 种 provider（Server酱 / Webhook / SMTP / PushPlus / ntfy / Gotify / Bark / Telegram / 华为 Push / QQ 官方机器人 / WxPusher） | 无渠道 = 不发 | 设置 → 通知 → 通知渠道（T42 起） | **服务端持有密钥**，按渠道策略分发；详见下文「T42 多渠道框架」 |

> T36 的「微信推送」是外部渠道的一个特例：T42 起它成为 `serverchan` 渠道，
> **legacy `settings.notifyWechatURL` 保留兼容**（启动时自动迁移成渠道；没有渠道时仍按
> 旧路径发送）。

原则：

- 通知**永远不阻塞主流程**：生成失败、发送失败都只影响通知本身。
- 应用内通知是「记录」；系统 toast / 微信是「打扰」，默认关，且只对**重要**事件触发。
- 前端不直接访问网络：微信推送走桌面绑定 `App.WechatPush` → 服务端代发端点
  （`POST /api/notify/wechat`）。**URL 只在服务端**：T36 起 `/api/state` 读回已脱敏，
  桌面端/前端都拿不到明文，避免跨域与密钥外泄。
- 不做真实前台/鼠标操作；系统 toast 只是本机通知中心 API，不模拟用户操作。

## 0. 多渠道通知框架（T42）

> 本节是 T42 新增的「外部渠道」层；上面三层（应用内 / toast / 微信）的规则不变，
> 微信推送改为渠道框架里的 `serverchan` provider，并保留 legacy 配置兼容。

### 0.1 数据模型与存储

渠道定义（`internal/notify.Channel`）：

| 字段 | 说明 |
|---|---|
| `id` | 小写字母/数字开头，允许 `. _ -`，≤64；不填时自动生成 `ch-xxxxxxxx` |
| `type` | provider 类型，见 §0.2；也可直接写 webhook 预设名（`wecom` 等） |
| `name` | 显示名（≤64 字符） |
| `enabled` | 是否启用（关掉只影响分发，不影响保留配置） |
| `minSeverity` | 只接收 ≥ 该级别的通知：`info`（默认）/ `warn` / `critical` |
| `quietHours{from,to,muteAll}` | 渠道级免打扰（`HH:MM`，跨零点支持）；外部渠道在免打扰时段一律不发 |
| `config` | provider 配置（见 §0.2），**可能含密钥** |

存储位置：**`<数据目录>\notify-channels.json`**（服务端；数据目录已被 T37/T60 ACL 收紧）。
结构 `{"version":1,"channels":[...]}`，写入用「同目录临时文件 + fsync + rename」原子替换，
文件权限 0600（类 Unix 断言；Windows 由 DACL 保障——保存时还会按 T60 秘密文件基线
收紧一次）。并发读写由 `ChannelStore` 内部 mutex 串行化。

**T67 静态加密（重要）**：`config` 里「等同凭据」的键在**写盘前逐个封装**，读盘时解封：

| 类别 | 键 | 落盘形态 |
|---|---|---|
| 封装 | `url`、`token`、`bottoken`、`pass`、`key`、`appsecret`、`devicetoken`、`headers`、`topic` | `arbiter-secret:v1:dpapim:...`（Windows DPAPI **机器作用域**；非 Windows 为 `aesgcm` 兜底） |
| 保持明文 | `host`、`port`、`user`、`from`、`to`、`chatid`、`server`、`appid`、`method`、`tls`、`preset`、`body` | 原样（非秘密，便于排障与 Diff） |

含义与代价（详见 `docs/SECURITY.md` §10）：

- 拿到文件字节也解不出密钥（同机同身份进程仍可解，DPAPI 语义如此）；
- **换机器 / 重装系统 / 换 Windows 用户配置后，渠道密钥解不开** → 需要重新录入，
  或改用环境变量注入（优先级见 `docs/OPERATIONS.md` §10.2）；
- 升级后旧明文文件会**一次性自动迁移**（幂等，第二次启动不再改写文件）；迁移失败
  只记日志、下次写盘重试，**新写入绝不允许明文**；写盘时封装失败会拒绝保存（不会悄悄
  退回明文）。

**密钥只存在这个文件里**：`/api/state`、任何 API 响应、日志、审计 detail、发送记录都
只出现脱敏摘要（`id/type/name/enabled/minSeverity/quietHours/configured/hint`），
`hint` 形如 `sctapi.ftqq.com…CRET`（主机名 + 密钥末 4 位）或 `…abcd`。

### 0.2 内置 Provider（11 个）与配置字段

所有 `config` 键不区分大小写（统一转小写）；未知键会被拒绝（防把密钥填错位置）。

| type | 说明 | config 键（`*`=必填） | 安全限制 |
|---|---|---|---|
| `webhook` | 通用 Webhook（可配 method/headers/body 模板） | `url*`、`method`(POST/GET)、`headers`（`Key: Value` 逐行）、`body`（模板）、`preset` | 仅 https；不跟随重定向 |
| `wecom` / `dingtalk` / `feishu` | 企业微信/钉钉/飞书群机器人（webhook 预设） | 同 `webhook`（默认模板已内置） | 同上；HTTP 200 但 `errcode!=0` 也算失败 |
| `slack` / `discord` | Slack / Discord Webhook（webhook 预设） | 同 `webhook` | 同上 |
| `serverchan` | Server酱（兼容旧 `notifyWechatURL`） | `url*`（形如 `https://sctapi.ftqq.com/<SendKey>.send`） | 仅 https |
| `smtp` | 邮件（STARTTLS / SSL） | `host*`、`port`(默认 587)、`user`、`pass`、`from`(默认=user)、`to*`（逗号/分号分隔）、`tls`(auto/starttls/ssl/none) | 8s 超时；只信任系统根证书 |
| `pushplus` | PushPlus | `token*`、`server`(默认官方地址，便于自建代理) | 仅 https |
| `qqbot` | QQ 官方机器人（Bot API v2） | `appid*`、`secret*`、`targettype`(group/user)、`targetid*`（群/用户 openid）、`tokenurl`、`apibase` | 仅 https；官方 Bot，非个人 QQ 协议 |
| `wxpusher` | WxPusher（个人微信，免费） | `apptoken*`、`uids*`（或 `topicids`）、`url`、`apiurl` | 仅 https；UID/Topic 二选一 |
| `ntfy` | ntfy（公共或自建） | `server*`、`topic*`、`token` | https；**http 仅允许 loopback/私网** |
| `gotify` | Gotify（自建常见） | `server*`、`token*` | https；**http 仅允许 loopback/私网** |
| `bark` | Bark（iOS） | `server`(默认 `https://api.day.app`)、`key*` | https；**http 仅允许 loopback/私网** |
| `telegram` | Telegram Bot | `botToken*`（存为 `bottoken`）、`chatId*`、`apiBase`(默认官方，可用镜像) | 仅 https |
| `huaweipush` | 华为 Push Kit（HarmonyOS NEXT；T44 骨架实现，**默认不启用**） | `appid`*（纯数字 AGC 应用 ID）、`appsecret`*、`devicetoken`*、`tokenurl`(默认官方)、`pushurl`(默认官方，含 `{appId}`) | 仅 https；未配置时不发任何请求；详见 §0.8 |

Webhook body 模板占位符：`{title}` `{body}` `{severity}` `{event}` `{time}`。
模板以 `{`/`[` 开头时按 JSON 处理（值会做 JSON 转义，正文里的引号/换行不会破坏请求体）；
纯文本模板按原样替换。`method=GET` 时占位符作为查询参数，不支持自定义 body。

**SSRF / 传输安全**（`internal/notify/http.go`）：

- 默认只允许 `https://`；`http://` 仅 ntfy/gotify/bark 且主机必须是 loopback / 私网
  （`localhost`、`127.0.0.0/8`、`::1`、10/8、172.16/12、192.168/16、链路本地）；
- URL 不允许带 `user:pass`（凭据只能走独立 token 字段）；
- 单次请求超时 8 秒、响应体最多读 64KB、**不跟随重定向**（防 token 被 302 带走）、
  不读取系统代理（避免 token 经本机不可信代理）；
- 错误文本只含「超时 / 网络失败 / HTTP 状态码 / 业务错误码」，**不拼接 URL、token 或
  响应正文**（响应会进 API、日志和发送记录）。

### 0.3 分发规则（`internal/notify.Manager`）

`Dispatch(msg, policy)` 按以下顺序判定：

1. `settings.notifyEnabled=false` → 全部跳过（`reason=notify_disabled`）；
2. 全局免打扰 `quietFrom/quietTo` 命中 → 全部跳过（`reason=quiet_hours`）；
3. 渠道筛选（不发时也记一条发送记录）：
   - `enabled=false` → `skipped_disabled`；
   - 消息级别 < 渠道 `minSeverity` → `skipped_severity`；
   - 渠道 `quietHours` 命中 → `skipped_quiet`；
   - 配置不合法（历史数据/手工改坏）→ `invalid_config`；
4. 去重：默认键 = `severity+title+body+event` 的 sha256 前 16 位，窗口 5 分钟；
   也可由调用方显式传 `dedupeKey`。窗口内重复 → `reason=duplicate`（不消耗限流额度）；
5. 全局限流：每分钟最多 **10 条成功投递**（滑动窗口；失败/跳过不计）；
6. 逐渠道发送（串行）：
   - 临时错误（超时 / 网络不可达 / 429 / 5xx）→ 指数退避最多 **3 次尝试**
     （200ms、400ms；等待可被请求 ctx 取消）；
   - 永久错误（其它 4xx / 3xx）→ 不重试，记 `failed`；
   - 401/403 或认证失败 → 记 `auth_failed`（凭据失败），**不自动禁用渠道**
     （自动禁用会让故障静默；用户可在渠道页看到记录后自行处理）；
7. 整次分发有总预算 `20s`（`DefaultDispatchTimeout`），超时的剩余渠道记 `rate_limited`。

发送记录：内存有界（最近 **100 条**），`GET /api/notify/deliveries?limit=` 读取；
字段 `{channelId,type,severity,status,attempts,lastError(脱敏),at}`。
**重要失败**（`severity >= warn` 且确实有 `failed/auth_failed`）会额外写一条
`rule_notify` 审计事件（`message` 形如「通知投递失败：渠道类型 webhook（服务端错误（HTTP 500））」），
复用 T35 桌面通知中心的数据源，不需要前端新增映射。

### 0.3.1 Server酱日配额（免费档 5 条）

- 仅 **错误/失败/待批准/每日摘要** 事件进 Server酱；普通完成类事件记
  `skipped_policy`，仍进本地通知中心；
- 每天最多 **5 条成功发送**；计数持久化到 `notify-channels.json.quota.json`，
  服务重启不清零；
- 测试消息也占额度；
- 第 6 条起记 `quota_exceeded`，不重试；
- 若配置了启用的 SMTP 渠道，配额满时自动用邮件兜底；没有 SMTP 则只保留本地记录；
- 手动兼容层 `POST /api/notify/wechat` 同样经过该配额。

### 0.4 API（全部要求桌面身份 + capability）

本地库模式（桌面壳内嵌 `api.Server`）经 `HandleJSON` 进程内调用，自动带桌面 capability；
服务模式是真实 HTTP，桌面壳从 `%PROGRAMDATA%\arbiter\desktop-cap.txt` 读 capability。
普通本机脚本/AI 代理调用一律 403（`desktop_capability_required` / `read_only`）。

| 端点 | 方法 | 说明 |
|---|---|---|
| `/api/notify/channels` | GET | `{"channels":[脱敏摘要...],"types":[支持的 type...]}` |
| `/api/notify/channels` | POST | 新建：`{id?,type,name,enabled,minSeverity,quietHours,config}`；返回 `{"channel":摘要}` |
| `/api/notify/channels/{id}` | PUT / POST | 更新：字段缺省=保持原值；`config` 出现时按键合并（空值删除该键） |
| `/api/notify/channels/{id}` | DELETE | 删除；`{"ok":true}`，不存在 404 |
| `/api/notify/channels/{id}/test` | POST | 发一条测试消息（不受开关/级别/免打扰影响；配置不合法 400，发送失败 502） |
| `/api/notify/deliveries` | GET | `?limit=1..100`（默认 50），新的在前 |
| `/api/notify/send` | POST | `{severity,title,body,event?,dedupeKey?}` → 分发；返回 `{ok,sent,failed,skipped,reason?,deliveries}` |

`/api/state` 新增只读字段 `notifyChannels`（脱敏摘要数组；没有渠道时为空数组）。

审计事件（detail **只含** `id/type/name`，绝不含配置）：

| kind | 触发 |
|---|---|
| `notify_channel_created` | 新建渠道 |
| `notify_channel_updated` | 更新渠道 |
| `notify_channel_deleted` | 删除渠道 |
| `notify_channel_tested` | 发起测试发送（即使失败也记） |
| `notify_channel_migrated` | legacy 微信 URL 一次性迁移（actor=`arbiter`） |

### 0.5 legacy 微信 URL 迁移

- 服务启动（`cmd/arbiter` 的 serve/service、桌面壳本地库模式）时执行一次：
  若 `settings.notifyWechatURL` 非空 **且渠道文件不存在** → 创建
  `id=serverchan-legacy`、`type=serverchan`、`name=微信（Server酱）`、`minSeverity=info`、
  `enabled=true` 的渠道，并写 `notify_channel_migrated` 审计；
- **幂等**：渠道文件一旦存在（哪怕 channels 是空数组）就不再迁移；
- legacy 字段保留（兼容旧桌面端读取/写入），读回仍走 T36 脱敏；
- `POST /api/notify/wechat` 保持可用：有已启用的 `serverchan` 渠道就走渠道框架
  （受渠道免打扰/最低级别限制），没有渠道时回退 legacy URL（T36 行为不变）。
  每分钟 6 条限流与「仅本机 + 桌面身份」门禁保持不变。
- 已知限制（T43 UI 之前）：迁移后如果用户在「设置 → 通知」里改 legacy 微信 URL，
  已存在的渠道不会自动同步；请以渠道管理为准（T43 已提供渠道 UI）。
  删除 `serverchan-legacy` 渠道后，因渠道文件仍存在，不会再次自动迁移。

### 0.6 与桌面 toast / 通知中心的关系

| 通道 | 谁决定 | 密钥/网络 | 失败处理 |
|---|---|---|---|
| 应用内通知中心 | 前端按事件表规则记录 | 无网络 | 不失败 |
| Windows toast | 桌面壳 `App.Notify`（现有规则） | 无网络 | 只写日志 |
| 外部渠道 | 服务端 `Manager.Dispatch` | 服务端持有密钥 | 重试/记录/重要失败进通知中心 |

渠道分发**不会**触发 Windows toast；toast 仍由桌面前端按既有规则调用。
反过来，渠道失败产生的 `rule_notify` 事件会出现在应用内通知中心（列表级）。

### 0.7 桌面端渠道 UI（T43）

入口：`设置 → 通知 → 通知渠道`（同一卡片里还有「发送记录」折叠区）。
旧「微信推送」卡片保留，并在卡片里注明「已迁移到上方的通知渠道」。

- 列表每行显示：类型图标 / 名称 / 类型名 / 配置是否完整 / 最低级别 / 免打扰时段 /
  启用状态 / 最近一次发送结果（来自 `/api/notify/deliveries`）；
- **启用开关即时保存**（`App.SaveNotifyChannel({id,enabled})`，无需点保存）；
- **添加渠道**：弹窗先在 11 种类型里选一个（webhook / Server酱 / SMTP / PushPlus /
  ntfy / Gotify / Bark / Telegram / 华为 Push Kit），再按类型渲染字段表单；必填项在客户端先校验
  （URL 必须是 https，ntfy/gotify/bark 允许本机/私网 http；SMTP 端口 1–65535；
  填了用户名必须填密码；华为 appId 必须是纯数字；免打扰两端必须同时填或同时空）；
  选中「华为 Push Kit（鸿蒙）」时顶部显示琥珀色适用性提示（仅纯血鸿蒙设备适用；
  HarmonyOS 4 建议用微信/邮件/webhook 渠道）；
  webhook 类型可选预设（企业微信 / 钉钉 / 飞书 / Slack / Discord），选中后自动填
  正文模板与 `Content-Type` 请求头，也允许自定义；
- **密钥字段一律 `type=password` 且不回显**：列表/摘要只有 `configured` 与 `hint`
  （如 `sctapi.ftqq.com…abcd`）。编辑时**所有配置字段留空 = 保持原值**（服务端
  `PUT` 的 `config` 按键合并语义），所以前端永远不需要、也拿不到配置原值；
- **编辑**：类型创建后锁定（换类型请删除重建），名称 / 级别 / 免打扰 / 启用可改，
  配置字段填了才覆盖；
- **删除**：二次确认后 `DELETE`，密钥随渠道文件一起删除；
- **发送测试**：每行「发送测试」→ `POST .../test`，成功显示渠道名，失败显示服务端
  脱敏原因；若绑定层把 5xx 收敛成「服务端错误」，前端会回读发送记录补出真实原因；
- **发送记录**：折叠区显示最近 20 条（时间 / 渠道 / severity / 状态 / 尝试次数 /
  错误摘要），支持刷新，空态有说明；
- **legacy 提示**：列表（或 `/api/state.notifyChannels`）里出现
  `serverchan-legacy` 时，卡片顶部提示「已从旧版微信设置迁移，可在下方编辑/删除」；
- **空态**：无渠道时显示「还没有通知渠道，添加一个」，并说明「本机通知中心 /
  Windows Toast 始终可用」；
- 所有文案 `t()` 中英双语（`notifyCh.*`，约 120 条），样式只用主题 token，深色主题可读。

> 契约说明：`GET /api/notify/channels` 只返回脱敏摘要（不含 config），这是 T42 的
> 安全设计；因此编辑弹窗不会预填任何配置值，只提供「留空 = 保持原值」语义。
> 清空渠道免打扰时，UI 会发送 `quietHours:{from:"",to:"",muteAll:true}`——
> 服务端把「全零对象」视为保持原值，必须用非零的 `muteAll` 才能表达「清空」；
> `muteAll` 对渠道外发没有影响（外部渠道进入免打扰时段一律不发）。

### 0.7.1 QQ 官方机器人（`qqbot`）

使用 QQ 开放平台官方 Bot API v2，不使用个人 QQ / OneBot 等非官方协议。

配置：

- `appid`：QQ 开放平台机器人 AppID；
- `secret`：ClientSecret；
- `targettype`：`group`（群）或 `user`（C2C）；
- `targetid`：目标群 `group_openid` 或用户 `openid`；
- 可选 `tokenurl` / `apibase` 仅用于自建/测试，生产默认官方地址。

发送流程：

1. `POST https://bots.qq.com/app/getAppAccessToken`，body `{appId, clientSecret}`；
2. 取 `access_token`，后续 `Authorization: QQBot <token>`；
3. `POST /v2/groups/<group_openid>/messages` 或 `/v2/users/<openid>/messages`，body `{content,msg_type:0}`。

限制：

- 需要 QQ 开放平台机器人应用、群/C2C 场景权限和审核；
- 主动消息受平台频率/日限额（以开放平台当前文档为准）；
- 机器人必须已在目标群或被用户添加；
- 失败按 401/403（凭据/权限）、4xx（永久）、5xx/超时（临时）分类。

### 0.7.2 WxPusher（`wxpusher`，免费个人微信）

- 官方标准推送：`POST https://wxpusher.zjiecode.com/api/send/message`；
- `appToken` 放 JSON body，不使用 Authorization；
- 目标用 `uids`（用户 UID）或 `topicIds`（主题），至少一个；
- 成功业务码 `1000`；
- 免费，单 UID 每天接收上限约 2000 条；发送 QPS 不要超过 1；
- 需要 WxPusher 后台创建应用、拿 appToken，并让用户关注取得 UID。

### 0.8 华为 Push Kit（`huaweipush`，T44，默认不启用）

> 骨架实现：按官方 REST 流程「OAuth2 换 access_token → 发 notification + data 消息」落地。
> 只做发送骨架与配置/安全边界，**不自动创建渠道、不自动启用**；未配置时不发起任何网络请求。

#### 适用条件

- 仅 **HarmonyOS NEXT（纯血鸿蒙）** 设备：设备侧需集成 Push Kit SDK 并取得 push token；
- **HarmonyOS 4 及以下不适用**（没有这套设备 token 体系），请改用微信（Server酱 /
  PushPlus）、邮件（SMTP）、webhook（企业微信 / 钉钉 / 飞书等）渠道。

#### 申请步骤（获取凭据）

1. 注册华为开发者账号，在 AppGallery Connect（AGC）创建应用，并为应用开通 Push Kit 服务；
2. AGC →「项目设置 / 应用信息」拿到 **appId**（纯数字应用 ID）；
3. AGC →「Push Kit → 服务端密钥（应用密钥）」创建 **appSecret**（OAuth2 client secret）；
4. 鸿蒙应用集成 Push Kit SDK，在设备上调用 `getToken` 取得 **deviceToken**（设备/应用级
   push token），填进本机渠道配置；
5. 设置 → 通知 → 通知渠道 →「添加渠道 → 华为 Push Kit（鸿蒙）」，填三项后保存，
   **再手动打开启用开关**（新建 huaweipush 时该开关默认关，必须由用户显式勾选）。

#### 配置字段（`config`，键名统一小写；未知键会被拒绝）

| 键 | 必填 | 说明 |
|---|---|---|
| `appid` | ✅ | AGC 应用 ID，**纯数字**（非数字直接校验失败） |
| `appsecret` | ✅ | 应用密钥（secret，保存后不回显） |
| `devicetoken` | ✅ | HarmonyOS 设备/应用 push token（secret，保存后不回显） |
| `tokenurl` |  | OAuth2 token 地址，默认 `https://oauth-login.cloud.huawei.com/oauth2/v3/token`（实现细节/测试注入点） |
| `pushurl` |  | 发消息地址，默认 `https://push-api.cloud.huawei.com/v1/{appId}/messages:send`（`{appId}` 发送前替换） |

#### 发送流程（`internal/notify/huaweipush.go`）

1. `POST tokenurl`，`Content-Type: application/x-www-form-urlencoded`，form：
   `grant_type=client_credentials&client_id=<appId>&client_secret=<appSecret>`；
   取 `access_token` 后**缓存到过期前**（`expires_in` 留 1 分钟提前量；包级缓存、并发安全；
   渠道配置里不落盘 access_token）；
2. `POST pushurl`，Header `Authorization: Bearer <access_token>`，JSON 消息体：
   - `message.token: [deviceToken]`（目标设备）
   - `message.notification.title / body`（沿用 `MaxTitleLen`/`MaxBodyLen` 截断）
   - `message.data`：JSON **字符串**，只含 `severity / event / time`（避免正文重复挤占 data 配额）
   - `message.android.notification.importance`：severity → `LOW / NORMAL / HIGH`
3. 响应 `code != "80000000"` → 失败（错误只带业务码，不带 msg）；HTTP 非 2xx 按
   4xx/5xx/401/403 统一分类（永久 / 临时 / 凭据错误，见 §0.3）。

#### 默认禁用语义（「可选启用」）

- provider 注册后**不会自动创建渠道**，也不改任何现有渠道；
- 未配置（`appid` / `appsecret` / `devicetoken` 任一为空）时 `Validate` / `Send` 直接返回
  「华为 Push Kit 未配置：需要 appId/appSecret/deviceToken（AppGallery Connect 创建应用并启用 Push Kit）」，
  **不发起任何网络请求**；
- 用户显式打开启用开关、且配置完整后才会真正发送；`enabled=false` 时只记 `skipped_disabled`；
- 「显式开启」在两层都兜住：UI 新建该类型时启用开关默认关；API `POST /api/notify/channels`
  未传 `enabled` 时 huaweipush 也默认关（其它渠道类型的历史默认仍为开）。

#### 测试方法

- **无真实凭据**时只验证「未配置」路径：新建渠道返回 400 + 未配置中文原因；渠道列表显示
  「配置不完整」；分发只记 `skipped_disabled`（默认禁用）；
- 单元测试全部用 httptest 假 token/push 端点（TLS）：未配置不请求、token 缓存/过期重取、
  token/push 4xx/5xx、超时、响应体超限、错误脱敏；**测试不连接、也不会向华为真实服务器发请求**；
- 真发需要真实 AGC 应用 + 真机 deviceToken；本仓库测试与验收**不做**这一步。

#### 限制与安全

- 只发 notification + data 消息，不支持 VoIP / 实况窗 / 角标等高级形态；
- 8s 超时、响应体最多 64KB、不跟随重定向、tokenURL/pushURL 只允许 https；
- appSecret / deviceToken 只存在数据目录的 `notify-channels.json`；access_token 只在进程内存；
  三者都不进 `/api/state`、日志、审计、发送记录；渠道摘要 `hint` 只给 `appId <数字>` 供核对；
- 错误文本不含密钥/URL/响应正文，只含 HTTP 状态码或华为业务码；
- token 失效 / 应用卸载 / 设备 token 过期：发送会失败并记 `failed`，但**不自动禁用渠道**
  （自动禁用会让故障静默；请按发送记录里的业务码处理，必要时重新获取 deviceToken）；
- 华为侧有单应用推送频率限制；本地分发层还有每分钟 10 条 + 5 分钟去重（见 §0.3）。

#### 排障（常见错误码，以华为官方文档为准）

错误文本里会带华为业务码，按码查官方「Push Kit 错误码」表；常见方向：

| 业务码 | 含义（方向） | 处理 |
|---|---|---|
| `80000000` | 成功 | — |
| `80100000` | 部分 token 非法、其余成功 | 检查 deviceToken 是否属于该 appId |
| `80200001` | 认证失败 | 检查 appId / appSecret，确认 secret 未被重置 |
| `80200002` / `80200003` | 无权限 / token 失效 | 确认应用已开通 Push Kit；重试（渠道会自动重取 token） |
| `80300007` 等 8030xxxx | 目标 token 非法 / 已失效 | 重新在设备侧获取 deviceToken（不同应用的 token 不通用） |
| `80300008` | 消息体过大 / 格式错误 | 缩短正文，确认走的是本渠道（自动构造消息体） |

## 1. 通知类型表

通知入口分三类：`/api/state` 差异、`/api/audit` 审计事件、外部占用检测回调。

| 类型（kind） | 来源 | 触发条件 | 级别 | 外部通道（toast/微信） |
|---|---|---|---|---|
| `pending` | `/api/state` | 待批准任务**新增**（按任务 id 判断，数量不变但换了任务也会报） | warn | ✅ 重要 |
| `yield` | `/api/state` | 租约上出现新的 `yieldRequested`（同一请求按 id + 请求时间去重） | warn | ✅ 重要 |
| `taskDone` | `/api/state` | 任务状态 `running → done` | info | ❌ 只进列表（旧「任务结束轻提示」仍在，见设置 → 通知 → 任务提示） |
| `mode` | `/api/state` | `mode` reserved ↔ available 切换 | info | ❌ 只记不弹 |
| `foreign` | `GET /api/foreign-processes` 轮询 | 出现 **notifyEligible=true** 的新候选（F1-S1：`role=automation`+`confidence=high`+`match=name` 且未登记/未保护/未忽略；游戏/模拟器/安装器/辅助/低置信/未知不进通知；首次只记合格名单不报历史；通知只用显示名） | warn | ✅ 重要 |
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
> **F1-S1 说明**：`foreign` 的“重要”仅由高置信 automation 候选触发（`notifyEligible` 服务端计算，桌面在名单检查/写入前严格校验）；旧桌面 + 新服务仍可能按旧规则弹出，需更新桌面；游戏/模拟器/安装器/辅助/低置信/未知只在面板列出，不伪造登记/保护/忽略标志。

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

- 打开 <https://sct.ftqq.com> 用微信扫码登录获取 SendKey；**不要把完整值贴进聊天/卡/文档**，
  用 `tools\secret.ps1 -Set -Name serverchan-sendkey -FromClipboard` 存入本机保险箱；
- 推送地址形如 `https://sctapi.ftqq.com/<SendKey>.send`，由 secret 注入
  **设置 → 通知 → 微信推送（可选）**；界面只显示 `configured` + `hint`（末 4 位），不回显完整值；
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
- 通知渠道管理也在 `设置 → 通知 → 通知渠道`（T43）：列表/启停/新增/编辑/删除/测试/
  发送记录/legacy 提示/空态，细节见 §0.7；
- 底部「保存」也会带上通知字段（`window.__notifyFormBody`），两处不会互相覆盖；
- 顶栏铃铛：未读徽标（>99 显示 `99+`）；面板支持「全部已读」「清空」、Esc/点遮罩关闭；
- 所有文案走 `t()`，`notify.*` / `settings.notify*` / `settings.quiet*` 中英双语；
- 样式只用主题 CSS token（`--card` / `--ink` / `--muted` / `--line` / `--accent` / `--warn-*`），深色主题自动适配。

## 7. 权限与隐私

- 所有数据都在本机：通知列表在 `localStorage`，设置与渠道配置在本地数据目录；
- 渠道密钥（webhook URL / token / SMTP 密码等）**加密后**落盘（T67：Windows DPAPI
  机器作用域，见 §0.1）；文件被拷走也解不出明文；DPAPI 的边界是「同机同身份可解、
  换机不可恢复」，详见 `docs/SECURITY.md` §10；
- 应用**不会**自动联网：唯一的外网请求是用户显式配置的推送渠道；系统 toast 是本地 API；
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
| 渠道显示「配置不完整」且以前是好的 | T67 之后可能是**密钥解封失败**：换机器/重装系统/换 Windows 用户配置，或 `notify-channels.json` 被改坏。日志搜 `无法解封`；处理：重新录入该渠道密钥（或删除渠道重建），也可用环境变量注入密钥应急（`docs/OPERATIONS.md` §10.2） |
| 保存渠道时报「拒绝明文落盘」 | 当前平台的密钥封装不可用（DPAPI 调用失败/非 Windows keyfile 目录不可写）。这是**失败关闭**：宁可不保存也不写明文。检查服务运行身份与 `%LOCALAPPDATA%` 可写性，或改用环境变量注入 |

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

# T43 渠道 UI：纯函数（类型/字段/校验/payload 语义）+ 源码/i18n/主题断言
node cmd\desktop\frontend\notifych.test.js

# 无感 GUI 场景（headless Edge + stub Wails 桥，不真弹系统通知、不真发微信）
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\ui-headless-test.ps1 -Scenario t35

# T43 渠道 UI 场景：列表/启停参数/测试调用/新增 smtp 必填/编辑留空/发送记录/空态
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\ui-headless-test.ps1 -Scenario t43
```

T42 多渠道框架的测试入口：

```powershell
# 9 个 provider（TLS 假服务：正常发送/5xx/4xx/401/超时/错误脱敏/业务错误码）+ SMTP 假服务
go test ./internal/notify -run "Provider|Webhook|SMTP|Endpoint|Classify|HTTP"

# T44 华为 Push Kit：未配置不请求 / token 缓存与过期重取 / 4xx5xx / 超时 / 响应体超限 / 脱敏
go test ./internal/notify -run "HuaweiPush"

# 分发：级别过滤/渠道免打扰/全局免打扰/总开关/去重窗口/限流/重试分类/发送记录有界
go test ./internal/notify -run "Dispatch|TestChannel|Store|Migration|Channel"

# API：CRUD/权限 403/state 脱敏/审计 detail/legacy 迁移/wechat 兼容/分发失败进通知中心
#      + T44 华为 Push Kit 的 state/审计脱敏与默认禁用
go test ./internal/api -run "NotifyChannels|NotifyChannel|NotifySend|NotifyWechat|HuaweiPush"

# 桌面绑定：List/Save(新建+更新)/Delete/Test/ListDeliveries 的路由转发
go test ./cmd/desktop -run "NotifyChannel"
```

单测里的渠道 HTTP 客户端是注入点（`api.Server.NotifyHTTPClient` / `notify.Manager` 构造参数），
测试只连本地 httptest 假服务，不联网、不发真实通知。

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
- T42 已知限制：发送记录在内存里（服务重启即清空）；去重/限流是单实例内存态
  （多实例部署不共享）；SMTP 只发纯文本（无 HTML/附件）；401/403 只记录不自动禁用渠道
  （需用户手动处理）。渠道管理 UI 由 T43 补齐（见 §0.7），但**编辑弹窗不回填配置值**
  （后端只返回脱敏摘要，这是安全设计）；改配置=重新填写该字段，留空=保持原值。
- T44 已知限制：华为 Push Kit 只做发送骨架（notification + data 消息），不覆盖 VoIP /
  实况窗 / 角标等高级形态；真机联调需要真实 AGC 应用与 deviceToken，本仓库只做假服务单测；
  错误码文本以华为官方文档为准，排障表只给方向（§0.8）。

## 11. T58：业务事件自动通知（2026-12）

> T42 之前渠道框架只有「渠道 CRUD + 手动测试发送」，真实业务事件（任务待批准、失败、
> 让路、备份失败、服务降级）没有任何调用点。T58 把事件接进同一个分发器，并保持
> **永不阻塞主流程**。实现：`internal/apibase/notify_events.go`。

### 11.1 事件目录（severity / 去重键 / 触发点）

| 事件 | severity | 去重键 | 触发点 |
|---|---|---|---|
| `task_pending` | warn | `task_pending:<taskId>` | 保留时段新建任务进入待批准（`POST /api/tasks`） |
| `task_failed` | warn | `task_failed:<taskId>` | `release result=failed` 且重试用尽（最终失败；重试排期不打扰） |
| `task_dep_failed` | warn | `task_dep_failed:<taskId>` | 依赖任务失败被级联放弃 |
| `task_yield_requested` | warn | `task_yield_requested:<taskId>` | 高优先级任务 acquire 时在持有者租约上登记让路请求 |
| `task_yield_timeout` | critical | `task_yield_timeout:<taskId>` | 宽限期已过仍未让路（请求路径 sweep 或 60s tick） |
| `task_preempted` | warn | `task_preempted:<taskId>` | 持有者到安全点让路（`release result=yielded` / `POST /api/yield`） |
| `task_preempt_needs_manual` | critical | `task_preempt_needs_manual:<taskId>` | 连续让路超限 / 让路超时，停止自动重排队 |
| `lease_expired` | warn | `lease_expired:<leaseId>` | 60s tick 首次把租约标记过期（仍占槽等宽限期）；宽限期结束后仍可能保留（holder/root 活或未知转 overrun）；**只进应用内，不推手机** |
| `lease_overrun` | warn | `lease_overrun:<leaseId>` | 宽限期已过、尚未确认相关进程均已退出（holder/root 活或未知，按占用保留；不杀停）；可外发 |
| `backup_failed` | critical | `backup_failed:<动作>` | 自动备份 / 手动备份 / 恢复 / 导出失败 |
| `service_degraded` | critical | `service_degraded:<信号>` | 探针不可用（`gpu_probe`/`ram_probe`）或库不可读（`state_db`），**状态迁移时发一次** |
| `service_recovered` | info | `service_recovered:<信号>` | 上述信号恢复正常 |

去重键的 `<id>` 是业务实体 id（任务/租约）或信号名/动作名：同一次故障反复触发
（例如请求重试、60s tick 重复看到同一状态）在去重窗口（默认 5 分钟）内只发一次。
服务健康类事件进一步做了**状态迁移**判断：持续降级不会每轮 tick 都通知，恢复时补一条 info。

### 11.2 分发语义

- **异步、不阻塞主流程**：业务路径只调用 `Server.NotifyEvent(...)`，生产默认
  `safego.Go` + `notify.DefaultDispatchTimeout`（20s）后台发送；读设置失败、provider
  超时/报错都只写日志与 `rule_notify` 事件，业务响应不变；
- **全局开关 / 免打扰**：每次分发现读 `settings.notifyEnabled`、`quietFrom/quietTo`
  （与 `POST /api/notify/send` 同一套策略）；
- **渠道级策略**：`enabled` / `minSeverity` / 渠道免打扰全部沿用 `notify.Manager.Dispatch`；
- **投递失败进桌面通知中心**：severity ≥ warn 且至少一个渠道失败时写 `rule_notify`
  事件（详情只含渠道类型 + 脱敏错误文本），桌面端通知中心按既有数据源展示；
- **备份失败正文路径脱敏**：`backup_failed` 的通知正文、`/api/state.backupAuto.lastError`
  与 `backup_auto_failed` 审计 detail 里的本机绝对路径（`C:\…` / `E:\…` / `\\server\…`）
  统一替换成 `<path>` —— LAN 只读档也能读到 state，不能把主机目录结构带出去；
- 发送记录（`GET /api/notify/deliveries`）现在带 `event` 字段，可直接看出「发的是哪类事件」。

### 11.3 怎么关 / 怎么调

| 想要 | 做法 |
|---|---|
| 全部外部通知都关 | 设置 `notifyEnabled=false`（或删光所有渠道） |
| 只关某个时段 | 设置 `quietFrom/quietTo`（如 `23:00`–`07:00`） |
| 只收重要事件 | 渠道 `minSeverity=critical`（低于该级别的事件会留下 `skipped_severity` 发送记录） |
| 单独关某类渠道 | 渠道 `enabled=false`（保留配置） |
| 只想关「自动备份」相关事件 | `backupIntervalHours=0`（不再产生自动备份失败事件；手动备份失败仍会通知） |
| 只想少收某个任务的重复提醒 | 去重键已按任务/租约 id 分组；要彻底静音就关对应渠道 |

### 11.4 测试

```powershell
# 事件分发：pending / 最终失败 / 依赖失败 / 让路请求 / 让路超时 / preempted /
#           需人工 / 备份失败 / 服务降级/恢复 / 租约过期+overrun
#           + 去重 / 全局免打扰 / 总开关 / 渠道 minSeverity / 异步不阻塞 /
#             provider 故障不影响业务 / 投递失败写 rule_notify
go test ./internal/api -run "NotifyEvent"

# 60s 循环接线：租约过期 / overrun / 服务降级确实经 srv 投递
go test ./cmd/arbiter -run "ExpiryTickNotifies"

# 路径脱敏（state / 通知正文 / 审计 detail 三处出口）
go test ./internal/apibase -run "RedactLocalPaths"
go test ./internal/api -run "BackupAutoFailureRedacts"
```

测试全部用本地 TLS 假 provider（`api.Server.NotifyHTTPClient` 注入），不联网、不发真实通知。

### 11.5 已知限制

- 去重/限流是**单实例内存态**，服务重启即清空（与 T42 发送记录一致）；
- 异步投递加上 provider 超时，事件到渠道最多可能晚几秒（默认预算 20s，不影响业务响应）；
- 「服务降级」只覆盖既有可观测事实（探针 `VramOK/RamOK` 与 `Store.Healthy()`），
  不新增主动探测；信号不进入 `service_degraded` 的降级不会通知。

---

## 通知审计与去重（P0，2026-12-03）

### 持久化记录

服务把通知投递事实以 JSONL 追加到 `<数据目录>/logs/notify-deliveries.jsonl`：

```text
at, source(wechat_compat/notify_send), title, bodyHash, bodyLen,
channel, status(sent/skipped/failed/rate_limited/deduped), errorCode,
callerPid, callerProcess, taskId, ruleId, latencyMs
```

- 正文**不落明文**，只存 title + sha256(title+body) + 长度；
- 单文件超过 2MB 轮转为 `.1`（只保留一代）；
- `/api/notify/deliveries` 在原有 `deliveries` 之外新增 `records`（持久化历史，新→旧）；
- 审计事件：`notify_sent` / `notify_failed` / `notify_deduped` / `notify_skipped`，
  detail 含 source/status/title/callerPid/callerProcess/channel，不含正文与密钥。

### 去重

- `/api/notify/wechat` 对 `title+body` 做 60s 内容去重：窗口内重复请求返回
  `{"ok":false,"skipped":true,"reason":"重复通知，已折叠"}`，不真实发送；
- 失败不占去重窗口（允许重试）；成功发送才记录窗口；
- 原有每分钟 6 条硬限保持不变。

### 调用方归属

- `/api/notify/wechat`、`/api/notify/send`、`/api/settings` 写审计时带
  `callerPid` + `callerProcess`（`HolderPIDLookup` 反查 PID，进程名用镜像路径 basename）；
- `/api/backup`、`/api/restore`、`/api/export` 的审计 detail 同样补调用方字段；
- 拿不到进程名时只写 PID，不阻塞业务。

### 排障示例

```powershell
# 最近 20 条通知记录（需桌面身份；脚本里可加 X-Arbiter-Client: mcp + 只读放行不适用于此端点）
curl http://127.0.0.1:8787/api/notify/deliveries?limit=20
```

看到 `source=wechat_compat` + `callerPid` 就能定位是哪个进程发的；`deduped` 表示被折叠。

## 通知历史/来源静音/关联（P1/P2，2026-12-03）

- 设置页「通知」新增「静音规则/自动化通知」开关（`notifyMutedSources:["rule"]`）；
  手动发送 `notify_send` 与测试 `test` 不受影响。
- `POST /api/notify/send` 支持可选 `source`、`taskId`、`ruleId`；来源命中静音时返回
  200 skipped（`muted_source`），不投递。
- 规则/自动事件统一以 `source=rule` 记录；持久化记录带 `taskId/ruleId`。
- 桌面端「通知渠道 → 发送记录」升级为持久化历史：时间/来源/状态/标题/调用方/错误，
  支持按来源、状态过滤；不再是仅内存 20 条。
- `/api/notify/deliveries` 响应：`deliveries`（渠道内存记录）+ `records`（持久化历史）。

## 渠道健康 / 重试 / 死信（P1，2026-12-03）

- 单渠道重试保留：最多 3 次、指数退避（200/400ms）+ 小幅确定性抖动；4xx/鉴权失败不重试。
- 最终失败（重试耗尽或永久错误）的 Delivery 带 `deadLetter:true`，供 UI/排障识别；
  不会无限重试、不阻塞主流程。
- `GET /api/notify/deliveries` 新增 `health` 汇总：每渠道最近状态/时间/延迟、连续失败数、
  成功/失败计数；只读内存投递记录，**不主动发测试消息**。
- 桌面端通知渠道卡片在列表上方显示「渠道健康」一行（连续失败/延迟），发送记录显示
  dead-letter 标记。

## 通知闭环 A/B/C（2026-12-03）

### A. 渠道连续失败告警
- 每渠道连续真实失败（failed / auth_failed / invalid_config）达到 3 次 → 应用内事件
  `notify_channel_failing`；恢复成功发 `notify_channel_recovered`；
- 同渠道 30 分钟内不重复；skipped/rate_limited 不计数；
- 告警**只写应用内 rule_notify 事件**（可选 toast），绝不通过出问题的外部渠道发送，
  避免失败循环；`/api/notify/deliveries.health` 继续给连续失败/延迟。

### B. 任务失败通知与结构化关联
- `NotifyEvent` 增加 `taskId/ruleId`；任务类通知（待批准/最终失败/依赖失败/让路/租约）自动带
  结构化 ID；规则来源任务从 `origin=rule:<id>` 解析 ruleId；
- 普通任务 `release result=failed`（未启用重试）保持 v1 `status=done`，但任务新增只增字段
  `lastResult`、`reportedFailure`，并发 `task_reported_failed` 通知（带 taskId/result）；
  手机/外部渠道会收到“任务结果失败：<任务标题>”（正文说明“上报的结果为 failed”，避免误解为 arbiter 上报失败），通知记录可按 taskId 查；
- retry 耗尽仍走 `task_failed`（failed 状态），并补 taskId/ruleId；
- 通知正文不落明文，记录只有标题/hash/长度。

### C. 发起方反馈接口
- `GET /api/tasks/{id}/notify-feedback?limit=1..100`（仅本机 loopback；只读，不要求桌面身份）：
  返回 `task`（status/failureReason/reportedFailure/lastResult/origin/ruleId）、
  `notifications`（按 taskId 过滤的持久化记录，最多 limit 条）、
  `summary`（count/statuses/lastAt）；未知任务 404，非法 limit 400；
- MCP 工具 `arbiter_task_feedback` 可查询同一端点；
- 自动化发起方拿到 taskId 后即可查询「任务是否失败、通知发没发、失败原因」，不需要读桌面。

## 12. 通知策略补充（2026-12-14）

- **critical 穿透免打扰**：全局/渠道免打扰只静音 `warn/info`；`critical` 仍外发。
- **失败类只外发 critical**：`task_failed` / `task_reported_failed` / `task_dep_failed` / `lease_expired` 的外部渠道下限为 critical；`lease_expired` 只进应用内，`lease_overrun` 可外发；其它 `warn` 只进应用内/发送记录。
- **同类失败 24h 聚合**：`task_reported_failed` 以「标题 + result」为键，24 小时内只外发一次；应用内/审计仍保留。
- **失败正文**：补充退出码与运行记录文件名（不含完整路径）；标题为「任务结果失败：<标题>」。

- **摘要可靠性**：只有至少一个渠道发送成功才裁剪日志/写已消费状态；无渠道、发送失败或通知关闭/免打扰时保留待重试。摘要事件忽略渠道 `minSeverity`（仍尊重总开关/免打扰）。

- 待批准仍有桌面 legacy `wechat_compat` 与 server 事件双源（#1182/#1183 实测）；属桌面兼容层，需单独收口。

