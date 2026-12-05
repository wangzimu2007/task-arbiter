# 手机端安全入口（/m + /api/mobile/*）

> 状态：手机端 MVP（A1 配对/会话 + A2 只读/审批 facade）。
> 相关代码：`internal/api/mobile_auth.go`（A1）、`internal/api/mobile_api.go`（A2）、
> `internal/api/mobileui/index.html`（手机页）、`internal/api/routes.go`（路由登记）。
> 本文是这块功能的事实来源：配置、启用步骤、配对流程、接口契约与安全边界。

## 0. 一句话

> 手机通过 **Tailscale Serve 的 tailnet HTTPS 地址**打开 `/m`，手输电脑端签发的一次性
> 配对码，换一个 **HttpOnly + Secure + SameSite=Strict**、路径限定 `/api/mobile` 的
> 24 小时最小权限会话；只能**只读状态/日程**和**批准 pending 任务**，不能改设置、
> 不能签发授权、不能强杀进程。

服务默认仍只监听 `127.0.0.1`，**不新增 0.0.0.0 监听、不创建 Funnel、不向公网暴露**。
手机入口由 Tailscale Serve 在 tailnet 内反代（TLS 由 Tailscale 终止）。

---

## 1. 组件与访问链

```
手机浏览器 (tailnet)
   │  HTTPS  https://<主机>.<tailnet>.ts.net/m   （Tailscale Serve 终止 TLS）
   ▼
tailscaled (127.0.0.1:443 → 反代到 127.0.0.1:8787)
   ▼
arbiter API 服务（只监听 127.0.0.1:8787）
   ├─ apibase.AccessMiddleware：/m 与 /api/mobile/* 整段交给「移动 lane」
   │    └─ Host 白名单（ARBITER_MOBILE_HOSTS + 本机回环）
   │    └─ Origin 同源校验（tailnet 必须 https）
   │    └─ 移动会话 cookie 校验（cookie 是唯一凭证）
   │    └─ 写接口额外要求 X-Arbiter-Mobile: 1（CSRF 双保险）
   └─ 其余路径保持原桌面/局域网语义（Host/令牌/AI 访问模式/桌面身份），
      手机经 Serve 访问它们会因 Host 不是回环而被 421 拦掉。
```

移动安全状态（配对码、会话、失败计数）**全部只在进程内存**：服务重启即失效，需要重新配对。

---

## 2. 配置：`ARBITER_MOBILE_HOSTS`

移动 lane 只接受两类 Host：

1. 本机回环（`127.0.0.1` / `localhost` / `::1`）——桌面端调用配对接口、本机测试用；
2. `ARBITER_MOBILE_HOSTS` 里配置的 tailnet 主机名——真实手机经 Serve 进来的 Host。

| 项 | 说明 |
|---|---|
| 变量名 | `ARBITER_MOBILE_HOSTS` |
| 取值 | 逗号分隔的主机名列表，例如 `host.tailnet.ts.net` |
| 写法 | 裸主机名或带 scheme 的 URL 都行（`https://x.ts.net` / `x.ts.net`）；端口不参与判断（Serve 固定 443 终止 TLS） |
| 缺省 | **未设置 = 只允许本机回环**。手机经 Serve 访问会得到 `421 {"error":"bad_host"}` |
| 匹配口径 | 与浏览器请求的 **Host 头**比对（去端口、小写、去尾部点），必须与 MagicDNS 主机名一致 |

设置方式（机器级环境变量 + 重启服务；**本任务不执行重启/部署**，由运维在窗口内操作）：

```powershell
# 以管理员身份设置机器级环境变量（值换成 tailscale serve status 里显示的 HTTPS 主机名）
[Environment]::SetEnvironmentVariable('ARBITER_MOBILE_HOSTS', '<主机>.<tailnet>.ts.net', 'Machine')

# 让服务进程读到新环境变量：重启 arbiter 服务（按部署方式执行；不要在开发/生产高峰期做）
# Restart-Service <服务名>      # 示例，实际名称以安装方式为准
```

多个入口（例如换过主机名）：`ARBITER_MOBILE_HOSTS=a.ts.net,b.ts.net`。

> 排障：手机打开页面报 `bad_host` 时，先核对「地址栏主机名 == ARBITER_MOBILE_HOSTS 里的值」，
> 再确认服务进程确实读到了环境变量（改环境变量后必须重启服务才生效）。

---

## 3. Tailscale Serve 启用步骤（文档化，不在本任务自动执行）

前置条件：

1. 电脑与手机都安装 Tailscale，并登录**同一 tailnet**；
2. tailnet 已启用 **HTTPS Certificates**（Tailscale 管理后台 → DNS 页 → 开启 HTTPS
   Certificates；这是一次性设置，Tailscale 才能为该主机签发受信证书）；
3. arbiter 服务在本机 `127.0.0.1:8787`（或实际端口）可访问；`/api/health` 正常。

在**电脑**上执行（PowerShell / 终端；均需根据本机安装位置确认）：

```powershell
# 1) 确认本机在 tailnet 里的身份与名字
tailscale status
tailscale ip -4

# 2) 把 tailnet 的 HTTPS 443 反代到本机 arbiter 的 HTTP 端口（后台常驻）
#    Tailscale 版本较新时用这条（目标带 scheme）：
tailscale serve --bg http://127.0.0.1:8787

#    老版本 CLI 等价写法：
#    tailscale serve https / http://127.0.0.1:8787

# 3) 查看生效的 Serve 规则（会显示 https://<主机>.<tailnet>.ts.net/）
tailscale serve status

# 4) HTTPS 自检（/m 应 200；移动 state 未配对应 401）
#    注意：/api/health 仍走桌面 Host 白名单，经 tailnet Host 会 421，这是预期行为。
curl.exe https://<主机>.<tailnet>.ts.net/m
curl.exe https://<主机>.<tailnet>.ts.net/api/mobile/state
```

在**手机**上执行：

1. 打开 Tailscale App，确认已连接同一 tailnet；
2. 浏览器访问 `https://<主机>.<tailnet>.ts.net/m`（**必须用 Serve 的 HTTPS 地址**：
   `Secure` cookie 只在 HTTPS 下生效；明文 HTTP 局域网地址不能完成配对）；
3. 页面显示「连接这台电脑」，输入电脑端签发的配对码。

停用 / 回滚：

```powershell
tailscale serve reset      # 清掉本机所有 Serve 规则（会影响其它已配置的 Serve 入口，先 tailscale serve status 确认）
```

注意事项：

- **不要**执行 `tailscale funnel ...`：Funnel 会把服务暴露到公网，违反本功能的安全边界；
- **不要**把 arbiter 改成 `-addr 0.0.0.0:<端口>` 来绕过 Serve；
- Serve 反代后请求来源都是 `127.0.0.1`：服务端**不把 loopback 当授权**，凭证只有移动会话 cookie；
- 主机名变更（重装 Tailscale/换机）后，`ARBITER_MOBILE_HOSTS` 与手机书签要一起更新，旧会话
  仍有效直到过期/撤销，但新 Host 不在白名单会 421。

---

## 4. 配对流程

### 4.1 电脑端签发一次性配对码

桌面 Wails 端「手机配对」入口（D1）调用：

```http
POST /api/mobile/pairing
X-Arbiter-Client: desktop
X-Arbiter-Desktop-Cap: <桌面 capability>
```

成功响应（`200`）：

```json
{
  "ok": true,
  "code": "<64 hex，仅此一次出现>",
  "expiresAt": "2026-12-05T12:05:00",
  "ttlSeconds": 300,
  "scopes": ["read", "approve"]
}
```

- 只允许**桌面身份链**（回环 + 桌面标记 + capability + 进程镜像 pin）签发；
- 码是 256-bit `crypto/rand`、TTL 5 分钟、一次性、服务端只存 SHA-256；
- 未使用配对码上限 8 个（超了 429）。

### 4.2 手机配对

手机页 `/m` 输入配对码后调用：

```http
POST /api/mobile/pair
Content-Type: application/json

{"code": "<配对码>"}
```

成功响应 `200` 并下发 cookie：

```text
Set-Cookie: arbiter_mobile=<256-bit token>; Path=/api/mobile; Expires=...;
            HttpOnly; Secure; SameSite=Strict; Max-Age=86400
```

- 码大小写不敏感，可带空格/短横线（手输容错），但错码不会被"纠正"；
- 错码/过期/已使用统一 `403 {"error":"invalid_code"}`，不给枚举 oracle；
- 配对失败按「全局 / Host / 配对码哈希」三个桶限流（2 分钟窗口），超限 `429`。

### 4.3 手机使用

页面自动调用 `GET /api/mobile/state`，随后：

- **待批准任务**卡片：每条 `批准（60 分钟）` 按钮 → `POST /api/mobile/approve`；
- **日程与保留段**：只读展示（当前可用/保留时段、保留段列表、课程块折叠区）；
- 每 20 秒静默刷新一次（页面在前台时才请求）；
- 会话 24 小时过期；过期后页面自动回到配对界面。

### 4.4 撤销

桌面端调用（同上桌面身份链）：

```http
POST /api/mobile/revoke
Content-Type: application/json

{"sessionId": "ms-xxxxxxxx"}   # 不传 sessionId / 空 body = 撤销全部移动会话
```

撤销**立即**生效（会话从内存删除，下一次请求 401）；服务重启也会让所有会话失效。

---

## 5. 接口契约（移动 facade）

所有接口都要求有效的移动会话 cookie（`Path=/api/mobile`、HttpOnly，JS 读不到）。
写接口（非 GET/HEAD/OPTIONS）还要求 **`X-Arbiter-Mobile: 1`**（lane 统一强制）。

| 方法 | 路径 | scope | 说明 |
|---|---|---|---|
| GET | `/api/mobile/state` | `read` | pending / 活跃 leases / calendar 只读摘要 + 服务器时间/mode/session 摘要 |
| GET | `/api/mobile/calendar` | `read` | 只读日程/保留段投影（同 state.calendar） |
| POST | `/api/mobile/approve` | `approve` | 只批准 **pending** 任务；body `{"taskId": "...", "ttlMin": 5..240?}` |
| POST | `/api/mobile/pairing` | 桌面身份 | 签发一次性配对码（见 §4.1） |
| POST | `/api/mobile/pair` | 一次性码 | 码换会话 cookie（见 §4.2） |
| POST | `/api/mobile/revoke` | 桌面身份 | 撤销移动会话（见 §4.4） |

### 5.1 `GET /api/mobile/state` 返回形状

```json
{
  "now": "2026-12-05T12:00:00",
  "mode": "available | reserved",
  "currentWeek": 14,
  "termStart": "2026-09-01",
  "session": {"id": "ms-xxxx", "expiresAt": "2026-12-06T12:00:00", "scopes": ["read","approve"]},
  "pending": [
    {"id": "t-1", "title": "出图", "kind": "gpu", "priority": "P0", "manual": false,
     "durationMin": 10, "resources": {"gpu": 1}, "createdAt": "2026-12-05T11:55:00"}
  ],
  "pendingTotal": 1,
  "leases": [
    {"id": "lease-1", "taskId": "t-2", "title": "运行中任务", "resources": {"gpu": 1},
     "startedAt": "2026-12-05T11:50:00", "expiresAt": "2026-12-05T12:50:00", "expired": false}
  ],
  "leaseTotal": 1,
  "calendar": {
    "now": "2026-12-05T12:00:00",
    "mode": "reserved",
    "currentWeek": 14,
    "termStart": "2026-09-01",
    "currentAway": null,
    "currentReserved": {"title": "保留：游戏时间", "start": "...", "end": "..."},
    "calendar": [{"id":"c1","title":"课程：数学","days":[1,3,5],"start":"08:00","end":"09:30"}],
    "reserved": [{"id":"r1","title":"保留：游戏时间","days":[1,2,3,4,5,6,7],"start":"09:00","end":"24:00","enabled":true}],
    "calendarTruncated": false,
    "reservedTruncated": false
  }
}
```

**白名单硬约束**：响应由显式投影结构体组装，**绝不**整包返回 `core.State`。以下内容
一个字段都不会出现：`settings`（含微信推送 URL 等秘密）、`notifyChannels`、`devices`、
`registry`、`protected`、`debts`、`signinWindows`、`policy`、`rules`、`dag`、任务/租约的
进程与上报令牌字段。列表有上限（pending/leases 各 50、calendar/reserved 各 200），
超出只截断列表、总数仍准确。

### 5.2 `POST /api/mobile/approve`

请求（JSON-only，未知字段拒绝）：

```json
{"taskId": "t-1", "ttlMin": 60}
```

- `taskId` 必填（≤128 字符）；`ttlMin` 可选，范围 **5..240**，缺省 **60**（与桌面
  `/api/approve` 同一口径：手机不能批出更长的授权窗口）；
- 内部调用任务域现有 `ApproveTaskAsTTL`，**只在任务确实 pending 时**改成 approved；
  非 pending → `409 {"error":"bad_state"}`，不存在 → `404 {"error":"task_not_found"}`；
- 成功响应只回白名单摘要：

```json
{"ok": true, "taskId": "t-1", "status": "approved", "ttlMin": 60,
 "approvedAt": "...", "task": {"id": "...", "title": "...", "kind": "...", "..." : "..."}}
```

- 审计写**两条互补事件**（actor 均为 `mobile`）：
  - `task_approved`：任务域事实（`pending → approved`，含 id/title），由任务域写；
  - `mobile_approve`：移动安全事件，含 `id/title/from/to/ttlMin/sessionId/requestId`；
  - 审计**不含** cookie/token/配对码明文。

### 5.3 错误码速查

| HTTP | `error` | 含义 / 处理 |
|---|---|---|
| 401 | `unauthorized` | 没有/过期/被撤销的移动会话；重新配对 |
| 403 | `bad_origin` | Origin 与 Host 不同源；直接用 Serve 地址打开页面 |
| 403 | `csrf_header_required` | 写接口缺 `X-Arbiter-Mobile: 1`；用本页按钮/刷新页面 |
| 403 | `mobile_scope_denied` | 会话没有该 scope（正常会话应同时有 read/approve） |
| 403 | `invalid_code` | 配对码错/过期/已用；重新签发 |
| 409 | `bad_state` | 任务已不是 pending（刚被处理）；刷新 |
| 421 | `bad_host` | Host 不在 `ARBITER_MOBILE_HOSTS`；核对配置并重启服务 |
| 429 | `too_many_requests` / `too_many_pairing_codes` | 限流；等窗口过去 |
| 415 | `json_required` | 写接口只收 JSON |
| 400 | `invalid_param` | taskId 为空/过长、ttlMin 越界、JSON 非法 |

---

## 6. 安全边界

### 6.1 凭证与授权

- **cookie 是唯一凭证**：不信任 loopback 来源（Serve 反代后所有请求来源都是反代进程）、
  不信任 `Tailscale-User-Login` 等身份头、不信任 `X-Forwarded-*`（可伪造）；
- 会话 token 256-bit、服务端只存 SHA-256、比较用 `subtle.ConstantTimeCompare`；
- 会话 scope 固定只有 `read` / `approve`：**没有** grant 签发、设置修改、强杀、
  删除、任务创建等能力；
- cookie 属性：`HttpOnly` + `Secure` + `SameSite=Strict` + `Path=/api/mobile`：
  JS 读不到、明文 HTTP 不会发送、其它路径请求不会携带；
- 一次性：配对码消费即删除；会话撤销/过期立即失效，没有宽限期；服务重启全失效。

### 6.2 CSRF / Host / Origin

- 写接口三层：`SameSite=Strict` + Origin 必须与 Host 同源（tailnet 必须是 `https`）+
  自定义头 `X-Arbiter-Mobile: 1`；写接口只收 `application/json`；
- `/api/mobile/pair` 按契约豁免自定义头（手机第一次请求还没有会话），靠 **JSON-only +
  Host/Origin 同源 + 失败限流**防 CSRF；
- `Origin` 为 `null`（`file://` / sandbox iframe）一律拒绝；
- `/m` 页面 CSP：`default-src 'self'; script-src 'self' 'unsafe-inline'; connect-src 'self';
  frame-ancestors 'none'`，不引入任何第三方脚本/样式/字体/CDN。

### 6.3 不能做的事（移动端）

移动会话访问以下桌面端点**不会**被授权，经 Serve（tailnet Host）会先被桌面侧 Host 白名单
以 `421 bad_host` 拦掉：`/api/approval/grants*`（授权签发）、`/api/settings`（设置写）、
`/api/preempt/force-kill`（强杀）、`/api/approve`（桌面 capability 审批）、`/api/state`
（全量状态）等。移动 cookie 只对 `/api/mobile/*` 有效，且审批只走独立 facade。

### 6.4 限流与审计

- 配对失败限流：2 分钟窗口内全局 10 次 / Host 维度 5 次 / 配对码哈希维度 5 次；
  被限流时不区分码真假（统一 429），防「用限流状态试探码是否存在」；
- 配对码签发有未使用上限（8 个），会话有活跃上限（16 个，满时回收最旧）；
- 审计事件：`mobile_pairing_issued` / `mobile_paired` / `mobile_pair_failed` /
  `mobile_approve` / `mobile_revoked`，actor 只用 `desktop` / `mobile`；
- 审计只记事实（时间、scope、任务 id/title、会话 id），**绝不写** token/配对码明文。

### 6.5 暴露面

- 服务仍只监听 `127.0.0.1`；手机入口完全依赖 Tailscale Serve 的 tailnet 内反代；
- **不创建 Funnel、不监听 0.0.0.0**；
- 风险残余：手机丢失 = 最多 24 小时只读+审批能力，用桌面端「撤销」立即止损；本机被
  恶意进程读取 cookie 属于本机已失守，`HttpOnly` + `Path` 只缩小暴露面。

---

## 7. 排障

| 现象 | 排查 |
|---|---|
| 手机打开 `/m` 返回 421 `bad_host` | `ARBITER_MOBILE_HOSTS` 未配/配错/服务未重启；核对 `tailscale serve status` 的主机名 |
| 手机打开 `/m` 返回 403 `bad_origin` | 从别的站点跳转/重写；直接地址栏打开 Serve 的 https 地址 |
| 配对一直 `invalid_code` | 码过期（5 分钟）或已用；重新签发；手输注意别漏字符 |
| 配对 `429` | 失败次数过多；等 2 分钟，或重新签发后再试 |
| 配对成功但页面又回配对界面 | 手机拒绝了 Secure cookie（必须 HTTPS）；确认用的是 Serve 的 `https://` 地址 |
| 会话突然 401 | 服务重启（内存会话失效）或桌面端撤销；重新配对 |
| 审批 `409 bad_state` | 任务刚被桌面端/其它设备处理；刷新列表 |
| `tailscale serve status` 无规则 | Serve 未启用或被 reset；按 §3 重新执行 |

---

## 8. 测试与验证

```powershell
cd <worktree>

# 格式 + 编译
gofmt -l internal/api/mobile_api.go internal/api/mobile_test.go
go build ./internal/api ./internal/apibase

# 移动 facade + A1 配对/会话全量
go test ./internal/api -run 'TestMobile' -count=1

# 包级回归（移动 lane 改动会触及访问矩阵）
go test -p 1 ./internal/api ./internal/apibase -count=1

# 全量门禁（以 Lead/Verifier 的最终口径为准）
go build ./cmd/... ./internal/...
go test -p 1 ./cmd/... ./internal/... -count=1
```

测试覆盖（`internal/api/mobile_test.go`）：state 白名单（含 settings/notify/devices 等
禁止字段的原始 JSON 断言）、calendar 只读、approve pending 成功 + `mobile_approve`
审计、approve 非 pending/不存在/参数错误拒绝、scope 缺失 403、无/伪造会话 401、
缺 CSRF 头 403、表单 content-type 415、撤销/过期沿用 A1 测试、移动凭证不能访问
grants/settings/force-kill/桌面 approve（421/403）、路径穿越不返回 200、
`/m` 页面含配对入口且无 Wails/无第三方资源/无外部 URL。

---

## 9. 已知限制（本阶段）

- 不做**日程编辑**（第二阶段；移动端只有只读投影与大按钮审批）；
- 二维码配对后续再做（当前手输 64 hex，支持空格/短横线容错）；
- 移动端不能自己撤销会话（只能等过期或由桌面端撤销）；
- pending/leases/calendar 列表最多各展示 50/50/200 条（总数仍准确）；
- 不做系统通知/推送（页面前台轮询 20 秒）。
