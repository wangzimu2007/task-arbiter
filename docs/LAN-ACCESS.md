# 局域网接入与传输安全（T52）

> 默认仍然**只监听 127.0.0.1**。本文只描述「用户显式打开局域网」之后的暴露面、
> 三档传输方案（自签 TLS / Tailscale / 反向代理）、令牌与证书的运维步骤。
>
> 相关实现：`internal/apibase/access.go`（访问控制）、`internal/apibase/lan_token_meta.go`
> （令牌 TTL）、`cmd/arbiter/tls.go`（LAN TLS）、`scripts/new-self-signed-cert.ps1`
> （自签证书生成）。
>
> 最后更新：2026-12-02（T52）。改动后请同步 `docs/DESKTOP.md` 设置抽屉说明。

---

## 1. 默认边界（先读这一节）

| 项目 | 默认值 | 说明 |
|---|---|---|
| 监听地址 | `127.0.0.1`（回环） | 不配置任何东西时，局域网里**连不上**；也不开防火墙 |
| `settings.lanAccess` | `false` | 显式打开后才按 `0.0.0.0:<lanPort>` 监听 |
| 局域网令牌 | 首次需要时生成，存 `data\lan-token.txt` | 非本机请求必须带 `X-Arbiter-Token` |
| 严格模式 `localAuthRequired` | `false` | 打开后**本机**请求也要令牌（health 豁免） |
| AI 访问模式 `aiAccessMode` | `readonly` | 限制本机 AI 代理/脚本写业务数据（桌面端豁免） |
| LAN TLS | **关闭** | 不传 `-tls-cert/-tls-key` 时局域网是明文 HTTP（本机回环始终明文） |

**访问控制是四层叠加的**，任何一层不过都到不了业务 handler：

1. **Host / Origin**：Host 必须是回环字面量，或 `lanAccess=true` 时本机私网 IPv4；
   带 Origin 的请求必须与 `<scheme>://<Host>` 完全同源（TLS 下 scheme 可以是 https）。
2. **令牌**：非本机请求必须带 `X-Arbiter-Token`（常量时间比较，T52 起还有 TTL 过期判定）。
3. **桌面身份链**（T22/T52）：桌面标记 + capability + 进程镜像 pin；只读档下想「放宽」
   访问边界的操作（开 LAN / 提升 AI 写权限 / 关严格模式 / 切档位 / 轮换令牌）必须过这层。
4. **AI 访问模式**：`readonly` 只放行读请求 + 调度脚本白名单；`off` 只留 `/api/health`。
5. **handler 级闸门**：主机专属端点（备份/恢复/导出、进程树上报、令牌、档位切换、强杀）
   在 handler 里再判「仅本机」或「完整桌面身份」，与档位无关 —— 即使切到 `lan-write`、
   拿到令牌，局域网设备也调不到这些端点（见 §2.1 矩阵）。

---

## 2. 安全档位与 LAN 读写分离

档位表（`GET /api/security/presets`，`internal/api/security/presets.go`）：

| 档位 | aiAccessMode | 严格模式 | 局域网 | 风险 |
|---|---|---|---|---|
| `local-readonly`（默认推荐） | readonly | 否 | 否 | 只防改不防看 |
| `local-write` | readwrite | 否 | 否 | 本机 AI 可写业务数据 |
| `offline` | off | 是 | 否 | 本机也要令牌；代理全禁 |
| `lan-readonly` | readonly | 是 | 是 | 同网段凭令牌**只能读** |
| `lan-write` | readwrite | 是 | 是 | 同网段凭令牌**可写业务数据** |

**T52 改动：放宽档位必须过桌面身份闸。** 只读档下本机任意进程（被投毒的脚本/依赖、
AI 代理）不再能自己 POST `/api/security/preset` 切到 `lan-write`：

- 放宽（开 LAN / 提升 AI 写权限 / 关严格模式）→ 403 `desktop_capability_required`
  （带桌面标记但 cap 不对）或 403 `desktop_identity_mismatch`（cap 对但进程镜像不是
  部署 pin 的桌面端）；
- **关 LAN 但 AI 模式同时变宽也算放宽**（T52 复审 P0 修复）：旧实现在「关 LAN」分支
  提前 `return false`，跳过了 AI 访问模式判定，`lan-readonly`（readonly+严格模式+LAN）
  下本机进程带令牌切 `local-write` 会 200 落库 `readwrite` + 免令牌 —— 只读档形同虚设。
  现在 `lan-readonly → local-write` 同样要求桌面身份；`lan-write → local-write`
  （只关 LAN + 严格模式、AI 模式不变宽）仍算净收紧，不要求桌面身份；
- 收紧 / 同档重复应用 → 不要求桌面身份（否则只读档连降档都要桌面端，运维没法救急）；
- `POST /api/settings` 里出现 `lanAccess` / `localAuthRequired` / `aiAccessMode`
  **且方向是放宽**时同样要求桌面身份；前端整份回传但值没变不算放宽。

### 2.1 局域网端点权限矩阵（`lan-readonly`）

| 端点 | lan-readonly | lan-write | 说明 |
|---|---|---|---|
| `GET /api/state`、`/api/tasks` 等读 | ✅ 200 | ✅ 200 | 只读档的本意 |
| `POST /api/tasks`、`/api/acquire`、`/api/release`、`/api/renew` 等调度白名单 | ✅ 200 | ✅ 200 | 租约/任务队列不算业务数据写 |
| `POST /api/settings`、`/api/calendar`、`/api/registry`、`/api/approve` | ❌ 403 `read_only` | ✅ 200 | 业务写（`settings` 的**放宽方向**仍 403，见 §2） |
| `POST /api/debts*`、`/api/rules*`、`/api/timetable/import`、`/api/protected*`、`/api/foreign-processes/*` | ❌ 403 `read_only` | ✅ 200（业务校验错另算） | 业务数据写；强杀/主机控制仍只允许桌面端 |
| `POST /api/security/preset` | ❌ 403 `unauthorized`（非本机） | ❌ 403 | 档位只允许本机桌面端 |
| `POST /api/preempt/force-kill`、`/api/processes` | ❌ 403 `read_only` | ❌ 403 `unauthorized` | 主机破坏性操作只允许本机桌面端 |
| `POST /api/backup`、`/api/restore`、`/api/export` | ❌ 403 `read_only` | ❌ 403 `unauthorized` | 备份写主机磁盘、恢复覆盖本机整库、导出全量数据出主机（T52 复审补闸） |
| `POST /api/lan-token/rotate`、`/api/lan-token/reveal` | ❌ 403 `read_only` | ❌ 403 | 凭据只允许本机桌面端 |
| `GET /api/preempt/guard`、`POST /api/preempt/guard/*`、`/api/preempt/auth` | ❌ 403 `unauthorized`（读请求先过只读闸，再由 handler 拒绝） | ❌ 403 `unauthorized` | 强杀开关/密码只允许本机桌面端 |
| `GET/POST /api/notify/*`（渠道/投递/发送） | ❌ 403 `unauthorized`（读请求同上） | ❌ 403 `unauthorized` | 通知渠道带 webhook 凭据，桌面端专属（读也拦） |
| `GET /api/lan-info` | ❌ 403 `unauthorized` | ❌ 403 `unauthorized` | 主机信息不向局域网广播 |

矩阵由 `internal/api/lan_matrix_test.go` 固化（两档 × 放行/拦截两张表），改端点请同步。
**每条「拦截」断言都同时断言库未变**（设置 + 任务/租约/债务/保护名单/登记表/课表/规则
的数据级指纹），防止「先写一半再 403」。

**「lan-write」的准确语义**：拿到令牌的局域网设备可以改**业务数据**（任务/课表/设置/
登记表/债务/规则/保护名单），但拿不到主机控制权（不能切档位、不能强杀进程、不能上报
进程树、不能备份/恢复/导出、不能读/换令牌、不能读 `/api/lan-info`、不能改通知渠道）。
令牌泄露仍然等于「业务数据写权限泄露」，所以别把令牌发给不可信设备。

### 2.2 `/api/lan-info` 的桌面端专属字段（T52）

`GET /api/lan-info` 只允许本机。响应默认只有 `lanAccess/lanPort/configured/urls`（T36 起
不含令牌明文）；**已认证桌面端**（桌面标记 + 正确 capability）额外拿到两块：

```jsonc
{
  "lanAccess": true,
  "lanPort": 8787,
  "configured": true,
  "urls": ["https://192.168.1.44:8787"],
  "tls": { "enabled": true, "fingerprintSha256": "<叶证书 DER 的 SHA-256，小写 hex>" },
  "lanTokenStatus": {
    "configured": true,
    "rotatedAt": "2026-12-02T20:38:53",
    "expiresAt": "",          // 空 = 永不过期（默认）
    "expired": false
  }
}
```

手机/PWA 首次信任自签证书时，用桌面端设置抽屉里的 `tls.fingerprintSha256` 与手机上
「查看证书 → SHA-256 指纹」**逐字比对**。指纹不一致说明连到了别的设备/中间人。

---

## 3. 三档传输方案（按推荐顺序）

### 3.1 自签 TLS + 指纹核对（局域网内首选，零外部依赖）

适用：同一 Wi-Fi/网段，手机、平板、PWA 直接访问；不想装 VPN、不想有公网依赖。

原理：`arbiter serve/service` 在**LAN 通配监听**上开 HTTPS，本机回环**仍是 HTTP**；
证书是自签的，客户端第一次连会提示「证书不受信任」，用户核对指纹后手动信任。

```powershell
# 1) 生成自签证书（默认写到 <仓库>\data\tls，ACL 自动收紧；私钥不进仓库）
powershell -NoProfile -ExecutionPolicy Bypass -File scripts\new-self-signed-cert.ps1
# 输出里有：证书路径、私钥路径、有效期、SAN IP、叶证书 SHA-256 指纹

# 2) 临时验证实例（不要直接动生产服务）
$tmp = Join-Path $env:TEMP ('arbiter-tls-' + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory $tmp, (Join-Path $tmp 'data') | Out-Null
$env:ARBITER_NOTIFY_DISABLED = '1'
$env:ARBITER_DATA_DIR = Join-Path $tmp 'data'
.\bin\arbiter.exe serve -probe fake -db (Join-Path $tmp 'arbiter.db') `
    -addr 0.0.0.0:28899 `
    -tls-cert .\data\tls\lan-cert.pem -tls-key .\data\tls\lan-key.pem

# 3) 本机验证（HTTPS 与回环 HTTP 都应能通；明文打到 TLS 端口会被拒）
curl.exe -k https://127.0.0.1:28899/api/health
# 日志会打印「本机回退 127.0.0.1:8788 走 HTTP」，桌面端/脚本连这条

# 4) 装成服务（把 TLS 参数写进服务命令行；需管理员）
.\bin\arbiter.exe service install -addr auto -tls-cert <证书绝对路径> -tls-key <私钥绝对路径> -start
```

注意：

- `-tls-cert` 与 `-tls-key` **要么都给、要么都不给**；只给一个/文件损坏会拒绝启动
  （绝不静默降级成 HTTP）。证书过期只打警告，不拦启动。
- 换证书要**重启服务**；轮换后客户端需重新信任（指纹变了）。
- TLS 只保护「传输链路」。自签证书**不能**替你确认「对端就是这台机器」——必须靠
  指纹核对；不核对就信任等于把中间人风险交给运气。
- 证书私钥 ACL 由脚本收紧到 `SYSTEM(F) + Administrators(F) + 当前用户(R)`；服务以
  LocalSystem 跑时能读，普通交互用户读不到。

### 3.2 Tailscale（跨网/异地首选，最小暴露面）

适用：不在同一网段（手机用流量、出差），或不想在路由器上开端口。

做法概要（不在本仓库自动化，属于网络层）：

1. 主机与手机都装 Tailscale 并登录同一 tailnet；
2. 主机上 `tailscale ip -4` 拿到 `100.x.y.z`；
3. 仍可只监听回环 + `tailscale serve` 反代，或按需开 LAN（`lanAccess=true`）；
4. 访问 `http://100.x.y.z:<端口>`（tailnet 内 `100.64.0.0/10` 地址，**不是**本机私网
   IPv4，所以 `/api/lan-info` 不会把它列为 LAN URL —— 按 Tailscale 自己的地址访问）。

要点：Tailscale 自带 WireGuard 加密与设备身份，**不需要**再配自签 TLS；把
`lanAccess` 保持关闭、用 `tailscale serve`/`tailscale funnel`（funnel 会暴露公网，
非必要别用）更稳。保护名单里 Tailscale 不会被自动化关闭。

### 3.3 反向代理（已有域名/证书/Docker 的场景）

适用：已有 Caddy/Nginx/Traefik，或想用受信任证书（Let's Encrypt/公司 CA）。

做法概要：

1. arbiter 保持默认**只监听 127.0.0.1**（或 `lanAccess=true` 但只让反代来源访问）；
2. 反代配置 `proxy_pass http://127.0.0.1:8787;`，并在反代上终止 TLS；
3. 反代需要转发 `Host`（arbiter 的 Host 白名单会拒绝陌生主机名）——
   要么把反代映射到 `127.0.0.1:<端口>` 且 `proxy_set_header Host 127.0.0.1:<端口>`，
   要么在反代侧用 `https://arbiter.内网域名` 并接受 Host 校验（当前实现只认回环/
   私网 IP，**不认任意域名**；需要域名访问时建议在反代上把 `Host` 改写成
   `127.0.0.1:<端口>`）；
4. 非本机请求仍需 `X-Arbiter-Token`（反代不替你鉴权；不要把令牌塞进 URL 日志）。

风险：反代后 `RemoteAddr` 变成反代进程的本机地址，arbiter 会把它当**本机请求**
（如果反代与 arbiter 同机）。这意味着「局域网读写分离/严格模式」在反代方案里
会按本机口径判定 —— 务必在反代上自己做访问控制（basic auth/mTLS/仅内网），
并且不要让反代把公网请求带进 127.0.0.1。

---

## 4. 令牌轮换与有效期（T52）

```http
POST /api/lan-token/rotate
X-Arbiter-Client: desktop
X-Arbiter-Desktop-Cap: <capability>
Content-Type: application/json

{"ttl":"720h"}        // 可选；也接受 {"ttlSeconds":2592000}；不传/0 = 永不过期
```

- **必须本机 + 完整桌面身份**（桌面标记 + capability + 进程镜像 pin）。只读档下的
  本机普通进程不能轮换，也不能把局域网设备踢下线。
- 响应 `{"ok":true,"rotatedAt":"…","expiresAt":""}`（`expiresAt` 空 = 永不过期）；
  **不返回令牌值**，要值走 `POST /api/lan-token/reveal`（桌面端显式确认）。
- 旧令牌在响应返回前就已失效（桌面端自己那份 `%PROGRAMDATA%` 副本要**重启桌面端**
  才更新；MCP server 也要重启）。
- 审计：每次成功轮换写一条 `lan_token_rotated`（只记时间/TTL/来源，不记令牌值）。
- **默认不过期**：不传 `ttl` 的轮换与加 TTL 之前行为完全一致。
- **过期后果**：所有局域网请求 403 `unauthorized`（与错令牌同口径，不泄露「过期」）。
  恢复路径：本机桌面端调 `rotate`（严格模式下这条请求豁免令牌闸门，否则会自锁死），
  然后重启桌面端读取新副本。
- 元数据存 `data\lan-token-meta.json`（`rotatedAt/expiresAt`，**不含令牌值**），与
  `lan-token.txt` 同样按秘密文件收紧 ACL（SYSTEM/Administrators + 当前进程用户 R）。

---

## 5. 凭据文件与 ACL 基线

| 文件 | 位置 | ACL | 说明 |
|---|---|---|---|
| 局域网令牌 | `data\lan-token.txt` | SYSTEM(F)/Admins(F)/当前进程用户(R)，无继承 | **不含 BUILTIN\Users**（T60） |
| 令牌元数据 | `data\lan-token-meta.json` | 同上 | 轮换/过期时间 |
| 令牌共享副本 | `%PROGRAMDATA%\arbiter\lan-token.txt` | SYSTEM(F)/Admins(F)/Users(R) | 服务跑 LocalSystem 时交互用户唯一可读位置 |
| 桌面 capability | `%PROGRAMDATA%\arbiter\desktop-cap.txt` | 同上 | 服务重启即轮换 |
| TLS 私钥 | `data\tls\lan-key.pem` | SYSTEM(F)/Admins(F)/当前用户(R) | 由 `new-self-signed-cert.ps1` 收紧 |
| TLS 证书 | `data\tls\lan-cert.pem` | 同上 | 公开信息，收紧只是省事 |

检查/修复：

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File scripts\check-data-acl.ps1   # 只读检查
powershell -NoProfile -ExecutionPolicy Bypass -File scripts\harden-data-acl.ps1  # 提权修复
```

---

## 6. 排障速查

| 现象 | 先看 |
|---|---|
| 手机连不上（开 LAN 后） | 服务日志「监听 0.0.0.0:<端口>」；`-addr` 是否显式绑了 127.0.0.1；防火墙 `scripts\lan-firewall.ps1 -Action add -Port <端口>` |
| 401/403 `unauthorized` | 令牌是否带对/是否已过期（`/api/lan-info` 桌面端看 `lanTokenStatus`）；是否开了严格模式 |
| 403 `bad_host` | 用域名访问但 Host 不在白名单；改用 IP 或反代改写 Host |
| 403 `bad_origin` | 浏览器跨源/协议不匹配（HTTP 页面调 HTTPS、或反代 scheme 不一致） |
| 403 `desktop_capability_required` / `desktop_identity_mismatch` | 该操作要桌面端：cap 文件是否可读、部署 pin 是否生成（`scripts\write-desktop-pin.ps1`）、是否被安全软件拦 |
| HTTPS 证书告警 | 手机没信任自签证书：核对指纹后手动信任；或改用 Tailscale/反代受信任证书 |
| 桌面端连不上（开 TLS 后） | 桌面端仍连**本机回环 HTTP**（日志里的「本机监听 127.0.0.1:… 走 HTTP」）；`service-addr.json` 公布的是回环地址 |

---

## 7. 明确不做 / 残余风险

- **不做公网暴露自动化**：`lan-firewall.ps1` 只管本网段；公网请走 Tailscale/反代并自行
  加鉴权。
- **不做客户端证书（mTLS）**：令牌 + 可选 TLS 已覆盖个人局域网；mTLS 需要给每台设备
  发证书，运维成本高，不在本轮范围。
- **自签证书需要人工信任**：不核对指纹就点「继续」等于接受中间人风险。
- **lan-write 仍凭令牌控制**：令牌泄露 = 业务数据写权限泄露；主机控制权类端点始终只允许
  本机桌面端。
- **TLS 只覆盖 LAN 监听**：本机回环保持 HTTP（桌面端/脚本零改动），所以「本机明文」是
  有意的，不是遗漏。
- **过期令牌不会自动续期**：需要桌面端手动轮换（默认不过期，避免无谓的运维负担）。
