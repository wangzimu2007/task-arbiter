# 安全基线（T68）

> 本项目是**单机调度器**：Windows 服务常驻 `127.0.0.1`，桌面端是本机唯一"高权"客户端，
> 可选局域网只读/可写共享。这份文档把「资产 → 信任边界 → 威胁 → 缓解 → 残余风险」写成
> 一份可核对的事实清单，并给出安全默认值与漏洞报告方式。
>
> 配套文档：
> - 事件响应：`docs/SECURITY-RUNBOOK.md`（疑似泄露/篡改/异常时按步骤处置）
> - 发版评审：`docs/SECURITY-REVIEW-CHECKLIST.md`（可勾选清单）
> - 服务账号：`docs/SERVICE-ACCOUNT.md`（当前 LocalSystem 的取舍与切换前置）
> - 代码签名：`docs/CODE-SIGNING.md`（当前未签名；签名/验证流程设计）
> - 单项细节：`docs/AUDIT-LOG.md`、`docs/BACKUP.md`、`docs/SINGLE-WRITER.md`、
>   `docs/NOTIFICATIONS.md`、`docs/TESTING.md`、`docs/API-v1.md`、`docs/DESKTOP.md`
>
> **维护规则**：任何改动如果新增了「谁能读写什么」「默认开关」「威胁缓解」，必须同步改本文；
> 只改代码不改本文视为文档缺陷。最后更新：2026-12-02（基于 main `6fe68fe`）。

---

## 1. 系统与运行形态

| 形态 | 进程 | 身份 | 入口 | 说明 |
|---|---|---|---|---|
| Windows 服务（生产） | `arbiter.exe service run -addr auto` | **LocalSystem**（SCM 默认，见 `docs/SERVICE-ACCOUNT.md`） | SCM 开机自启 + 恢复策略 | 监听 `127.0.0.1:8787`；`lanAccess=true` 时才绑 `0.0.0.0` |
| 桌面端 | `arbiter.exe`（Wails/WebView2） | 交互用户 | 安装到 `C:\Program Files\arbiter`（ACL 收紧） | 本机服务模式下走 HTTP；也可本地库模式（只读回退，T75-B 未实现） |
| CLI / 脚本 / MCP | `arbiter.exe`、PowerShell 脚本、`arbiter-mcp` | 交互用户/代理进程 | `127.0.0.1` HTTP（严格模式需令牌） | 受「AI 访问模式」限制，默认只读 |
| 局域网客户端 | 手机/其它电脑浏览器 | 同网段任意设备 | `http://<本机IP>:<端口>` + `X-Arbiter-Token` | 默认关闭；开防火墙端口是人工动作（`scripts/lan-firewall.ps1`） |

**部署位置推导**：数据目录由 `ARBITER_DATA_DIR` / `-db` / 工作目录推导，代码里不写死；
生产工作目录由部署脚本显式传入（服务以 LocalSystem 运行时 CWD 是 `System32`，见
`docs/SERVICE.md`）。本文用 `<工作目录>` / `<数据目录>` 表示，不写本机绝对路径。

**关键代码入口**：
- 访问控制四层闸门：`internal/apibase/access.go`（Host/Origin、令牌、AI 模式）
- 桌面 capability：`internal/apibase/capability.go`；进程身份 pin：`internal/apibase/desktop_identity.go`
- 安全档位：`internal/api/security/presets.go`
- 秘密文件 ACL：`internal/apibase/token_acl_windows.go`
- HTTP 加固：`cmd/arbiter/main.go`（超时/头上限）+ `internal/api/mutate.go`（1 MiB body 上限）
- 审计链：`internal/core/audit_chain.go` + `internal/store/audit_chain.go`
- 强杀：`internal/preempt/force.go` + `internal/api/tasks/guard.go` + `internal/apibase/guard.go`
- 单写者锁：`internal/store/lock.go`
- 通知渠道：`internal/notify/{store,channel,manager}.go`
- 备份：`internal/backup/backup.go` + `internal/store/backup.go`
- 日志轮转：`internal/logrotate/logrotate.go`；panic 兜底：`internal/safego/safego.go`

---

## 2. 资产清单

敏感度分级：**S3 = 出现即等同于控制权/隐私泄露**；**S2 = 泄露可推断业务或放大攻击**；
**S1 = 低敏感运行信息**。

### 2.1 数据与业务状态

| # | 资产 | 位置 | 内容 | 级别 |
|---|---|---|---|---|
| A1 | 调度数据库 | `<数据目录>\arbiter.db`（含 `-wal`/`-shm`） | 任务、租约、债务、课表/保留段、规则、设置、审计事件、签到记录 | **S3**（完整日程+行为画像） |
| A2 | 审计事件与哈希链 | 库内 `events` 表（T51） | 谁在何时做了什么 + `prev_hash/event_hash` | **S3**（完整性证据；含操作者） |
| A3 | 备份快照 | `<数据目录>\backups\*.db`、`pre-restore-*.db` | A1 的完整副本 | **S3**；**T50 起默认 ABK1 加密**（机器密钥；可显式关成明文；旧明文备份仍兼容）。明文临时件只落 `<数据目录>\.backup-tmp`（秘密 ACL，无 Users） |
| A4 | 全量导出 | `<数据目录>\exports\arbiter-export-*.zip` | 库快照 + 脱敏导出条目 | **S3** |
| A5 | 租约上报令牌 | 库内租约记录（`reportToken`） | 进程树上报的归属证明（T57/T22） | **S2** |
| A6 | 签到日志 | 库内 `signin_log` | 签到结果与失败原因 | S1（含账号侧行为） |

### 2.2 凭据与秘密

| # | 资产 | 位置 | 内容 | 级别 | 访问基线 |
|---|---|---|---|---|---|
| B1 | 局域网/严格模式令牌 | `<数据目录>\lan-token.txt`；机器级副本 `%PROGRAMDATA%\arbiter\lan-token.txt` | 64 hex 随机（32B），等同密码 | **S3** | 数据目录副本：SYSTEM/Admins F（**Users 不可读**，T60）；ProgramData 副本：SYSTEM/Admins F + **Users R**（交互程序/脚本要读） |
| B2 | 强杀密码哈希 | `<数据目录>\force-kill-auth.json` | PBKDF2-HMAC-SHA256（随机盐、200,000 次迭代），无明文 | **S3** | 同 B1 数据目录基线（`internal/apibase/guard.go:49`） |
| B3 | 通知渠道密钥 | `<数据目录>\notify-channels.json` | 8 类 provider 的 SendKey / Webhook URL / SMTP 密码 / bot token 等 | **S3** | SYSTEM/Admins F（Users 不可读）；**T67 起秘密字段再加 DPAPI 机器范围加密**（见 §10） |
| B4 | 桌面 capability | `%PROGRAMDATA%\arbiter\desktop-cap.txt`（回落 LOCALAPPDATA/数据目录） | 服务启动时随机生成、重启轮换，仅内存 + 文件 | **S3**（配合伪造头） | 共享位置：SYSTEM/Admins F + Users R；**软边界**，见 §7 |
| B5 | 桌面 exe pin | `%PROGRAMDATA%\arbiter\desktop-exe.json`（回落 LOCALAPPDATA） | 桌面端安装路径 + SHA-256 | S2 | 可由部署脚本写；pin 目标必须 ACL 收紧，否则服务 fail-closed |
| B6 | 服务地址发布 | `%PROGRAMDATA%\arbiter\service-addr.json`、`<数据目录>\addr.txt` | host:port | S1 | SYSTEM/Admins F + Users R |
| B7 | 服务账号 | SCM `TaskArbiterV2` | **LocalSystem**（机器最高权限） | **S3** | 见 `docs/SERVICE-ACCOUNT.md` |
| B8 | Git 凭据（开发/供应链） | `%LOCALAPPDATA%\arbiter\git-token.dpapi` | GitHub PAT，**DPAPI 当前用户作用域**加密 | **S3**（开发机） | 仅当前 Windows 用户可解；见 `docs/GIT-CREDENTIALS.md` |

> **凭据输出约定（2026-12-09）**：UI/API/文档/回执只回 `configured` + `hint`（末 4 位），
> 不教复制/粘贴完整值；仅按需一次性 reveal（30 秒隐藏），完整值不进入日志/审计/仓库。
>
> `backup-key.bin` 是 T50 备份加密的**机器主密钥**（32 字节随机，首次加密备份时惰性
> 创建，ACL 按秘密文件基线收紧、Users 不可读）；存在它就能解密本机的机器密钥模式备份。
> **T67 起文件内容改为 DPAPI 机器作用域封装文本**（`arbiter-secret:v1:dpapim:...`），
> 旧 32 字节裸密钥仍可读并会就地迁移 —— 因此机器密钥模式 = **本机恢复**；
> 跨机/长期离线必须用口令加密导出（见 §10.3、`docs/BACKUP.md` §3.5）。
> 加密默认开，见 §7 R3。
>
> **部署状态（2026-12-02 20:3x 实测，重要）**：T60「读权限收紧」的代码与脚本已合并
> （提交 `9bd5362` / `07599d6`），但**生产数据目录尚未执行** `scripts/harden-data-acl.ps1`：
> 实测生产 `data` / `data\backups` / `arbiter.db(-wal/-shm)` / `lan-token.txt` /
> `notify-channels.json` **仍对 `BUILTIN\Users` 可读**（T37 基线）。因此
> `scripts\security-baseline-check.ps1` 在当前生产会报 4 项 FAIL —— 这是**待执行的加固**，
> 不是文档笔误。执行需管理员，且按纪律**不由本任务在生产上执行**；上线前必须完成并
> `check-data-acl.ps1` exit 0。

### 2.3 产物与日志

| # | 资产 | 位置 | 说明 | 级别 |
|---|---|---|---|---|
| C1 | 服务/桌面日志 | `<工作目录>\logs\service.log`、`desktop.log`；`<数据目录>\logs\` | 启停、错误、请求摘要 | S2（可能含任务标题/路径） |
| C2 | 影子写日志 | `logs\shadow-writes.log`（`ARBITER_LOG_DIR` 可改） | 影子模式的写请求，**T78 已脱敏**（密码/密钥/令牌 → `[REDACTED]`） | S2 |
| C3 | 服务二进制 | `<工作目录>\bin\arbiter.exe` | 以 LocalSystem 运行 → 替换它等于拿 SYSTEM | **S3**（完整性） |
| C4 | 桌面端/安装包 | `C:\Program Files\arbiter\arbiter.exe`、`dist\*.zip`、NSIS 安装包 | **未做代码签名**（T65） | S2（分发完整性） |

---

## 3. 身份与访问链（五层 + 档位）

请求要穿过五层，任意一层拒绝即 4xx（除 `/api/health` 只豁免令牌，仍过 Host/Origin）：

| 层 | 规则 | 实现 | 关键测试 |
|---|---|---|---|
| L0 Host/Origin | `Host` 必须是回环字面量（`lanAccess=true` 时额外允许本机私有 IPv4）；带 `Origin` 必须同源。挡浏览器 CSRF 与 DNS rebinding | `internal/apibase/access.go` | `TestHostValidation`、`TestOriginValidation` |
| L1 令牌 | 非本机请求必须 `X-Arbiter-Token`；严格模式（`localAuthRequired`）下本机也要。`/api/health` 豁免；`/api/ics` 允许 `?token=`（日历客户端不能加头，带限流） | `internal/apibase/access.go` | `TestAccessLANRequiresToken`、`TestStrictModeRequiresTokenForLoopback`、`TestICSQueryTokenRejected`、`TestICSQueryTokenDoesNotUnlockOtherPaths` |
| L2 AI 访问模式 | `readwrite` / **`readonly`（默认）** / `off`。限制**本机 AI 代理/脚本**写什么；桌面端豁免 | `internal/apibase/access.go`（`readonlyPostPaths`） | `TestAccessLoopbackNeedsNoToken`、`TestForbiddenAccessOffHint` |
| L3 桌面 capability | 声称 `X-Arbiter-Client: desktop` 的敏感操作必须带 `X-Arbiter-Desktop-Cap`（服务启动随机、重启轮换、恒定时间比较） | `internal/apibase/capability.go` | `TestDesktopClaimRequiresCapabilityEverywhere`、`TestDesktopCapability` |
| L4 桌面进程身份 | capability 之上再校验「调用方进程镜像 = pin 路径」且「每次同句柄重哈希 = pin 哈希」；pin 目标可被非管理员写 → 全部桌面请求 403 `desktop_image_untrusted`（fail-closed） | `internal/apibase/desktop_identity.go` | `TestDesktopIdentityFailClosed`、`TestDesktopIdentityRehashesEveryCheck`、`TestDesktopIdentityWritableTargetRejected`、`TestDesktopIdentityMiddlewareAndNoLeak` |

**安全档位**（`internal/api/security/presets.go`）把三个开关打包成 5 档：

| 档位 | aiAccessMode | localAuthRequired | lanAccess | 默认/确认 |
|---|---|---|---|---|
| `local-readonly` 本机只读（推荐） | readonly | false | false | **推荐默认** |
| `local-write` 本机可写 | readwrite | false | false | 无 |
| `offline` 离线最严 | off | true | false | 需 `confirm=true` |
| `lan-readonly` 局域网只读 | readonly | true | true | 需 `confirm` |
| `lan-write` 局域网可写 | readwrite | true | true | 需 `confirm` |
| `custom` | 任意组合 | — | — | 显示态，不可应用 |

切档写审计 `security_preset_applied`（含旧值→新值/来源/是否确认）；`lanAccess` 变化需重启。
**只读/off 档不拦切档接口**（逃生口）：`/api/security/preset(s)` 豁免 AI 模式，但本机限制与
令牌闸门照旧。

---

## 4. 信任边界

```
        外部渠道（出站，第三方）                 局域网（默认关闭）
   ServerChan / Webhook / SMTP / Bark /     同网段任意设备（需令牌 + 人工开防火墙）
   Telegram / ntfy / Gotify / PushPlus               │
            ▲                                        │ 令牌
            │ HTTPS 出站                             ▼
┌───────────┼───────────────── 本机（单用户为主）────────────────────────────┐
│           │                                                                │
│  ┌────────┴────────┐         ┌──────────────────────────┐                  │
│  │ arbiter 服务     │◄────────│ 桌面端（Program Files，   │                  │
│  │ LocalSystem(S3)  │  HTTP   │ ACL 收紧 + pin + cap）    │                  │
│  └───┬────┬────┬────┘         └──────────────────────────┘                  │
│      │    │    │                                                           │
│      │    │    └── 写/读 ──► <数据目录>（SYSTEM/Admins 全权；Users 仅能进目录）│
│      │    └─────── 读 ─────► %PROGRAMDATA%\arbiter（token/cap/pin，Users R） │
│      │                                                                     │
│  ┌───┴──────────────────┐   ┌───────────────────────────────┐              │
│  │ 同用户进程/脚本/MCP/  │   │ 浏览器内的任意网页            │              │
│  │ 其它本机用户进程      │   │ （Host/Origin 校验挡 CSRF）    │              │
│  └──────────────────────┘   └───────────────────────────────┘              │
└────────────────────────────────────────────────────────────────────────────┘
```

| 边界 | 谁在这边 | 能做什么 | 不该假设 |
|---|---|---|---|
| 本机 loopback | 本机任意进程（含同用户恶意程序） | 默认免令牌调 API（只读档限制写） | **不能**把「loopback」当身份 |
| 同用户进程 | 脚本、MCP、其它会话 | 读 `%PROGRAMDATA%\arbiter` 的 token/cap；读 `data\logs`、`exports`；读不到 `arbiter.db`/渠道文件（T60） | 同用户程序**仍可**读到 capability → 见 R4 |
| 本机其它用户 | 多用户机器上的其他账号 | 默认几乎无权限（secret 文件无 Users ACE）；可见 ProgramData 共享副本（有意） | 多用户机器请评估 `docs/SERVICE-ACCOUNT.md` |
| 局域网 | 同网段设备 | 仅当 `lanAccess=true` + 有效令牌 + 防火墙放行 | 「只读 ≠ 防外泄」：可读全量数据 |
| 外部渠道 | 第三方推送服务 | 收到通知正文（可能含任务标题/路径） | 密钥只存服务端文件；第三方留存不由我们控制 |
| 服务账号 | LocalSystem | 机器上几乎一切（读全部数据、杀任意用户进程） | 见 `docs/SERVICE-ACCOUNT.md` 的降权方案 |
| 管理员/开发者 | 提权用户 | 改 ACL、重写 pin、直接改库（可重算审计链） | **管理员是信任根**，不是防护对象 |

---

## 5. 威胁模型

### 5.1 方法与 STRIDE 映射

按 STRIDE 分类整理，共 **12 条**（9 条为 T68 指定必列项 + 3 条运行/分发补充）。
每条给出：攻击场景 → 现有缓解（任务/文件/测试）→ **残余风险**（不假装解决）。

| ID | STRIDE | 威胁 |
|---|---|---|
| T-01 | Spoofing / Elevation | 未授权 API 访问（伪造 Host/Origin/desktop 头、无令牌局域网） |
| T-02 | Information Disclosure | 令牌/capability/强杀密码哈希泄露 |
| T-03 | Information Disclosure | 通知渠道密钥泄露 |
| T-04 | Tampering / Repudiation | 审计事件篡改 |
| T-05 | Information Disclosure / Tampering | 备份被窃取、篡改或恢复旧快照掩盖篡改 |
| T-06 | Elevation / DoS | 强杀能力被滥用 |
| T-07 | Tampering | 单写者锁被绕过（双写覆盖丢数据） |
| T-08 | Information Disclosure | **测试实例误发生产通知**（2026-12-02 真实事故） |
| T-09 | Supply Chain | 依赖/CI/构建产物被投毒 |
| T-10 | Elevation | 服务二进制/部署链被替换（拿 SYSTEM） |
| T-11 | Information Disclosure | 日志/影子日志泄密 |
| T-12 | DoS | 资源耗尽/panic 让服务不可用 |

### 5.2 逐条威胁

#### T-01 未授权 API 访问

**场景**
a) 恶意网页对 `127.0.0.1:8787` 发跨站请求（CSRF），或 DNS rebinding 把域名解析到回环；
b) 同网段设备在 `lanAccess=true` 时直接调 API；
c) 本机普通进程伪造 `X-Arbiter-Client: desktop` 绕过只读档，进而调 `/api/processes`、
`/api/settings`、强杀管理；
d) 拿到 capability 文件后仍伪造桌面端。

**现有缓解**
- a → Host/Origin 双校验（只认回环字面量/同源，`access.go`），测试 `TestHostValidation`/`TestOriginValidation`；
- b → 非本机必须令牌；无令牌 401 + `needs_token` 提示；ICS 查询令牌只放行 `/api/ics`
  （`TestICSQueryTokenDoesNotUnlockOtherPaths`），失败限流（1 分钟 10 次 → 429）；
- c → L3 capability（服务启动随机 32B、重启轮换、恒定时间比较）+ L4 进程身份 pin
  （路径 + 每次同句柄重哈希）。`TestDesktopClaimRequiresCapabilityEverywhere`、
  `TestDesktopIdentityFailClosed`；
- d → pin 目标 ACL 必须收紧（`scripts/harden-install-acl.ps1`），服务端自检目标可写则
  全部桌面请求 403 `desktop_image_untrusted`（部署 fail-closed）；
  `TestDesktopIdentityWritableTargetRejected`、`TestDesktopIdentityACLCheckErrorFailsClosed`。

**残余风险**
- default 档（`localAuthRequired=false`）下**本机任意进程**都能调 API；挡攻击者的是
  「只读档默认」而不是认证。任何本机代码（包括跑在用户会话里的正常软件）都算已授权本机；
- capability 是**软边界**：同用户进程能读 `%PROGRAMDATA%\arbiter\desktop-cap.txt`；
  真正的主边界是安装目录 ACL（T22 第五轮结论，见 `README`/`DESKTOP` 与 `desktop_identity.go` 头注释）；
- 局域网模式的安全完全依赖令牌保密与网段可信（见 T-02、R6）。

#### T-02 令牌/秘密泄露（lan-token / capability / 强杀哈希）

**场景**：日志或错误信息打印令牌；备份/导出把秘密带出去；同机其他用户读数据目录；
数据目录 ACL 被误改回 Users 可读；严格模式令牌副本被同用户程序读取。
**现有缓解**
- 令牌只落文件、**绝不进日志/响应/审计 detail**（`access.go` 注释 + `notify`/`guard` 同类约束）；
  令牌文件创建与加载时都收紧 ACL（`TestLANTokenCreationHardensACL`、`TestLANTokenLoadHardensACL`）；
- **T60 读权限收紧**：数据目录 secret 文件只保留 SYSTEM F + Administrators F，
  普通用户连读都不行；交互程序需要令牌时读 `%PROGRAMDATA%\arbiter\lan-token.txt`
  机器级副本（SYSTEM/Admins F + Users R，`TestLANTokenSharedCopyACL`、`TestProgramDataTokenCopy`）；
- 轮换：`POST /api/token/rotate`（桌面能力/严格模式约束，`TestRotateLANToken`）；
  capability 服务重启即轮换；改强杀密码/关闭开关撤销全部短时令牌（`TestPreemptTokenLifecycle`）；
- 强杀密码只存 PBKDF2 哈希（200k 次），明文/哈希不进日志与 state（`guard.go`）。
**残余风险**
- `%PROGRAMDATA%` 令牌副本对**所有本机用户可读**：这是「交互程序要读」的设计代价，
  多用户机器等于把局域网令牌给了每个本地用户；
- ICS 用 `?token=` 会进浏览器历史/代理日志（仅 `/api/ics` 一个端点，已限流，但仍是暴露面）；
- 强杀密码哈希文件若被管理员级读取，可离线爆破（200k 迭代只把成本抬高，不免疫弱密码）。

#### T-03 通知渠道密钥泄露

**场景**：`/api/state` 回显渠道 config；日志/审计/错误体打印密钥；前端/桌面端拿到明文后
被 XSS/调试工具读走；导出 zip 带出渠道文件。
**现有缓解**
- 渠道配置独立存 `data/notify-channels.json`（T42），与服务端状态分离；对外只给
  `notify.ChannelSummary`（id/type/name/enabled/minSeverity/configured/hint，`internal/notify/channel.go`）；
- T36 起 `/api/state` 读回已脱敏（微信 URL 等），桌面/前端拿不到明文；T78 影子日志
  递归脱敏（`core.IsSensitivePayloadKey`、`core.RedactQueryString`，`internal/api/shadow.go`）；
- 文件 ACL 由 T60 收紧（Users 不可读）；
- 发送只在服务端（桌面端走 `POST /api/notify/wechat` 服务端代发），前端不直连第三方。
**残余风险**
- 密钥是**可逆存储**（JSON 明文，仅靠 ACL）：管理员/服务账号可读；备份/导出会带出
  `notify-channels.json`（导出条目里是该文件的**脱敏副本**？以 `BACKUP.md` 为准——当前
  导出 zip 含 `arbiter.db` 等 4 项，**不含**渠道文件；备份快照是整库，不含渠道文件）；
- 第三方服务本身的安全、留存、二次泄露不由我们控制。

#### T-04 审计事件篡改

**场景**：改/删 `events` 行，掩盖越权、强杀、切档、恢复操作；删链尾；整链重算。
**现有缓解（T51）**
- 每条事件 `eventHash = SHA-256(canonicalJSON{id,at,kind,actor,detail,prevHash})`，
  `prevHash` 串成链（算法唯一定义在 `internal/core/audit_chain.go`）；
- 只读校验：`GET /api/audit/verify`（返回第一个坏节点下标，不泄露内容）+
  离线 `arbiter audit verify -db <path>`（只读打开，不建表/不迁移/不写库；`cmd/arbiter/audit_cmd.go`）；
- **补链闸门**：一次性补链后落 `audit_chain_backfilled` 标记；此后发现空哈希一律判
  「链损坏」、**不自动重盖章**（防「篡改+清哈希+重启」洗白，`internal/store/audit_chain.go`）；
- 测试：`internal/core/audit_chain_test.go`、`internal/store/audit_chain_test.go`、
  `cmd/arbiter/audit_cmd_test.go`。
**残余风险（如实）**
- **没有签名、没有外部锚**：有库写权限的管理员可以按新内容把整条链从头重算，verify 会报 ok；
- **删链尾/删光事件**检不出（无后继可对拍、无「链存在」锚）；
- **恢复旧备份**会把事件带回快照时刻，verify 只校验快照当时的链；「先改库再恢复旧快照」
  无法与「正常回滚」区分；
- 详见 `docs/AUDIT-LOG.md` §「检不出」。

#### T-05 备份窃取/篡改

**场景**：`data\backups\*.db` 是整库副本（含任务/审计/课表），被同机用户拷走；
备份被替换成旧版本后恢复，回滚掉审计证据；备份在传输/存放时被改。
**现有缓解**
- T60：`data\backups` 与敏感文件同级（SYSTEM F + Administrators F，**无 Users**），
  T37 目录基线为 SYSTEM/Admins 全权（`scripts/harden-data-acl.ps1`、`check-data-acl.ps1`）；
- 恢复语义：先自动 `pre-restore-*.db`、ATTACH 事务覆盖、失败整体回滚、名字白名单
  （只接受本功能生成的文件名，不接受任意路径）见 `docs/BACKUP.md`；
- 恢复/备份动作写审计（`backup_restored` 等）；
- **T50 备份加密（默认开）**：快照/导出默认 ABK1（AES-256-GCM）加密，机器密钥放
  `data\backup-key.bin`（秘密 ACL，Users 不可读）；跨机用口令加密导出；旧明文备份仍可
  恢复。明文临时件只落 `data\.backup-tmp`（秘密 ACL，无 Users），不落 `exports`。
**残余风险**
- **加密可被显式关闭 / 机器密钥可丢失**：`backupEncrypted=false` 时备份回到明文；
  机器密钥模式备份换机/密钥删除后不可恢复（口令导出是跨机方案）；关闭加密后的最终
  导出物落 `data\exports`（Users 可读，T60 排查材料基线）——属显式降级，见 `docs/BACKUP.md`；
- 备份与主库同盘同目录树：磁盘故障/勒索软件一锅端（3-2-1 未落地，见计划 T67）；
- 恢复会回退审计事件（见 T-04 残余）；备份文件本身没有签名，无法判断「是不是我做的备份」。

#### T-06 强杀能力滥用

**场景**：恶意/误操作调用强杀终止任务进程树（可能杀掉用户正在用的程序）；
本机进程伪装桌面端解锁强杀；密码暴力枚举；重复/并发强杀把任务状态覆盖坏。
**现有缓解（T22 阶段2）**
- **功能默认关**：必须桌面端 + capability + 设置密码并启用（`GET /api/preempt/guard` 默认
  `enabled=false`），密码 PBKDF2 200k + 随机盐；
- 端点强制「本机 + desktop 标记 + capability」（`RequireDesktopCapability`）；
- 密码错误按来源限流（连续 5 次锁 60 秒 → 429 `preempt_locked`，`TestForceKillPasswordRateLimit`）；
- 强杀要短时令牌（`/api/preempt/auth`，默认 5 分钟，`TestPreemptTokenLifecycle`）；
- 状态迁移 CAS：执行期间任务若已完成/释放/进入下一轮，结果作废只写审计
  （`ApplyForceKill`，`internal/preempt/force.go`）；
- 审计：`task_force_killed` / `force_kill_*` / `preempt_auth_failed` 等，**不含密码/令牌**。
**残余风险**
- 强杀是**设计能力**：管理员/桌面用户本就能杀进程，这层只是「防误触+防代理乱来」；
- 强杀目标进程树由上报信息决定（T57），上报被伪造可能误杀（有 `reportToken` + `holderPid`
  后代校验，但仍是尽力而为）；
- 密码文件被管理员读取后离线爆破；用户设弱密码时 200k 迭代挡不住字典。

#### T-07 单写者绕过

**场景**：两个进程同时以写方式打开同一个 `arbiter.db`，各自全量读改写 → 后写者静默
覆盖前写者（丢任务/丢审计）；桌面本地库可写模式与服务同时写。
**现有缓解（T75-A）**
- 启动先抢 `<dbPath>.lock`：Windows 用 `CreateFileW` + `FILE_SHARE_READ` 内核级排他，
  Unix `flock`；拿不到就**拒绝启动**（不降级无锁写）；崩溃由 OS 自动释放，无删锁竞态
  （`internal/store/lock.go` + `lockproc_*.go`）；
- `busy_timeout(5000)` 让短写冲突先等待；`docs/SINGLE-WRITER.md` 有排障说明；
- 测试：`internal/store/lock_test.go`。
**残余风险**
- 锁是「协作约定」：任何绕过 `store.Open` 直接开库的程序（老的 `-db` 只读查看、第三方
  sqlite 工具、恢复脚本）都可能破坏假设；
- **网络盘/SMB 不保证排他**（打开语义取决于服务器）；Unix `flock` 是 advisory；
- **桌面本地库可写回退（T75-B）未实现**：桌面只读回退目前没有接锁，见 `docs/SINGLE-WRITER.md` §7。

#### T-08 测试实例误发生产通知（2026-12-02 真实事故）

**场景**：对拍/演练实例用相对 `data` 目录启动，`dataDir` 回落到生产数据目录 → 读到生产
`notify-channels.json` → 把测试事件推到用户真实微信。
**现有缓解（事故后强制）**
- 环境级 kill-switch：`ARBITER_NOTIFY_DISABLED=1` 时 `Manager.Dispatch` 直接返回
  `notify_disabled`，**不对外发送**（`internal/notify/manager.go`，测试 `manager_env_test.go`）；
- `scripts/ab_compare.py` / `scripts/rehearse-shadow.ps1` 强制 `-workdir` 临时目录 + 进程
  cwd 临时目录 + `ARBITER_NOTIFY_DISABLED=1`；数据库/端口/PROGRAMDATA/LOCALAPPDATA 全部临时化；
- `docs/TESTING.md` §「测试实例隔离（2026-12-02 事故后强制）」列为红线，新增脚本必须照做；
- 事故根因与修复见提交 `0d64969`（对拍 serve 未传 workdir）。
**残余风险**
- kill-switch 依赖**环境变量传对**：新写脚本若忘了设、又恰好 cwd 在生产目录，仍可能复现；
- 现有门禁靠 review + 文档约束，没有「检测到生产渠道文件被测试进程打开就拒绝」的运行时护栏。

#### T-09 依赖与供应链

**场景**：Go 依赖被投毒/有已知漏洞；CI action 被劫持；构建产物被替换；密钥误入仓库。
**现有缓解**
- CI（`.github/workflows/ci.yml`）：`go build/vet/test -race` + 覆盖率门槛（≥50%）+
  fuzz 冒烟；**security job**：`gosec -severity high -confidence high` + `govulncheck`；
  **secret-scan job**：gitleaks（`fetch-depth: 0`）；
- `go.sum` 锁依赖哈希；仓库 `permissions: contents: read`（最小权限）；
- 依赖版本由 `go.mod` 固定；发布前跑 `check-bom`/`check-hardcodes` 门禁；
- 敏感凭据（GitHub PAT）用 DPAPI 加密存放、不进仓库（`docs/GIT-CREDENTIALS.md`）。
**残余风险**
- **没有 SBOM、没有产物签名**（T65）：无法向用户证明「这个 exe 是我们构建的」；
- GitHub Actions 用 tag（`v4`/`v5`）引用而非 commit SHA，理论上有 tag 被移动的风险；
- `gosec` 只报 high/high，中低危不进门禁；`govulncheck` 覆盖 Go 依赖不覆盖 NSIS/Node 工具链；
- 本机有 `git push` 长期凭据（DPAPI），开发机被控即可推送恶意提交（依赖 review 兜底）。

#### T-10 服务二进制/部署链被替换（提权到 SYSTEM）

**场景**：`bin\arbiter.exe` 可被普通用户改写 → 服务以 LocalSystem 重启执行 → 拿 SYSTEM；
部署脚本/计划任务可被改写 → 提权执行任意代码；桌面端 exe 被替换后仍被 pin 信任。
**现有缓解**
- T37/T60：`bin`、`logs`、数据目录收紧为 SYSTEM/Admins 全权 + Users RX（或更严），
  `check-data-acl.ps1` 可复核（`scripts/harden-data-acl.ps1`）；
- 桌面端安装到 `C:\Program Files\arbiter`，部署时 `harden-install-acl.ps1` 收紧安装目录
  并显式校验（owner 受信、断继承、无非受信写 ACE），成功后才写 pin（fail-safe 顺序）；
- 服务端加载 pin 后自检目标 exe 是否可被非管理员写，可写 → 全部桌面请求 403；
- `ArbiterDeploy` 常驻提权计划任务已删除（2026-12-02），部署回退为「任务缺失时 UAC 静默 RunAs」；
- NSIS 安装器 `REQUEST_EXECUTION_LEVEL admin`，装到 Program Files。
**残余风险**
- **管理员可在任意时刻替换**：这是信任根，不是防护对象；
- 开发期**仓库根/scripts 仍可写**（`harden-data-acl.ps1 -IncludeRepoRoot` 默认关）：
  上线硬前提是管理员执行 `-IncludeRepoRoot` 且 `check-data-acl.ps1 exit 0`；未收紧前
  「脚本/可执行可被本机用户改写」是已知 P0 残余；
- 无代码签名 → 无法验证发布物来源（T-09/T65）。

#### T-11 日志/影子日志泄密

**场景**：日志里出现密码、渠道密钥、令牌、本机路径、任务标题；影子日志原样记录写请求体。
**现有缓解**
- T78：影子日志对 JSON body 递归脱敏敏感字段（密码/密钥/token）→ `[REDACTED]`；非 JSON
  body 只记长度+SHA-256；query 敏感参数替换值（`internal/api/shadow.go` + `internal/core/redact.go`）；
- T36：`/api/state` 与审计详情的路径/密钥脱敏（`internal/apibase/redact_paths.go`、`core.Redact`）；
- T61：日志按大小轮转（默认 10 MiB × 5 份），避免无限增长与磁盘打满（`internal/logrotate/logrotate.go`）。
**残余风险**
- 脱敏按**字段名/已知模式**匹配，业务文案里手写进去的敏感值仍可能漏网；
- 日志目录对交互用户可读（`data\logs`、`logs` 基线 Users RX，便于排查），任务标题等业务内容
  会进入日志 → S2 级暴露；
- 服务日志 `logs\service.log` 与桌面日志各自单写者约定，并发写同一文件不在保护范围。

#### T-12 资源耗尽 / panic 让服务不可用

**场景**：恶意/异常请求超大 body、慢速发送、超长 header 打满连接；后台协程 panic 带走
整个服务（LocalSystem 常驻，崩溃=机器级调度中断）；日志写满磁盘导致 SQLite/备份失败。
**现有缓解**
- T79 HTTP 加固：`ReadHeaderTimeout 5s`、`ReadTimeout 15s`、`IdleTimeout 60s`、
  `MaxHeaderBytes 64 KiB`（`cmd/arbiter/main.go`，`cmd/arbiter/http_hardening_test.go`）；
- T77 参数校验：写请求 body 上限 1 MiB（`internal/api/mutate.go` `MaxBodyBytes`，
  `bodylimit_test.go`）；渠道管理接口另有 256 KiB/64 KiB 上限；
- T76 panic 兜底：`safego.Go/Do/Recover` 记录 panic 值+堆栈摘要（2 KiB 截断）后恢复，
  后台循环单轮 panic 不影响下一轮（`internal/safego/safego.go`，`safego_test.go`、
  `cmd/arbiter/panic_guard_test.go`）；
- T61 日志轮转；SCM 恢复策略（崩溃 60/120 秒后自动拉起，见 `docs/SERVICE.md`）。
**残余风险**
- 没有请求级并发限制/全局限流（除 ICS 失败限流）：本机恶意进程可刷爆 CPU；
- panic 兜底后循环继续，但**状态一致性**依赖业务自己保证，兜底不等于事务安全；
- 磁盘满/权限坏仍可能让写库失败（日志会刷 ERROR，但不会自动降级为只读告警）。

---

## 6. 安全默认值清单

> 原则：**默认最严、能力默认关、加能力必须人确认**。下表是代码默认值（`core.Settings` 零值 +
> 启动逻辑），生产**显式覆盖**的项单独标出。

| # | 默认值 | 代码/文档依据 | 修改方式 | 风险提示 |
|---|---|---|---|---|
| D1 | `lanAccess=false`：只绑 `127.0.0.1` | `cmd/arbiter/main.go` + `docs/API-v1.md` | 切 `lan-readonly`/`lan-write` 档位（需 confirm）或改设置 | 开 LAN = 同网段凭令牌可读/可写 |
| D2 | AI 访问模式默认 **readonly**（空串归一为 readonly） | `internal/apibase/access.go` + `internal/api/security/presets.go`（`normAIMode`） | 切 `local-write` 或显式 `aiAccessMode=readwrite` | 代理能改任务/课表/设置 |
| D3 | `localAuthRequired=false`：本机免令牌 | `access.go` | 切 `offline`/`lan-*` 档（含严格模式） | 本机任何进程都能调 API（只读档限制写） |
| D4 | 外部通知**无渠道 = 不发**；系统 toast 默认关 | `docs/NOTIFICATIONS.md`、`internal/notify/manager.go` | 设置 → 通知渠道（需手动加） | 渠道密钥落在数据目录 |
| D5 | 强杀功能**默认关**，需设密码后手动启用 | `internal/api/tasks/guard.go` + `internal/apibase/guard.go` | 桌面端设密码启用（写审计） | 启用后可终止任务进程树 |
| D6 | 桌面 capability 服务启动随机、**重启轮换** | `internal/apibase/capability.go` | 无需配置 | 桌面端需重启后重读 |
| D7 | 桌面 pin 校验**每次重哈希**，pin 目标可写则 fail-closed | `internal/apibase/desktop_identity.go` | 部署脚本写 pin | 部署漏收紧 ACL → 桌面端 403 |
| D8 | 隐藏文件 ACL：数据目录 secret **Users 不可读** | `internal/apibase/token_acl_windows.go`（T60） | 改 ACL 需管理员（T37/T60 脚本） | 收紧后普通用户读不到库/渠道文件 |
| D9 | 备份/导出默认**加密**（T50），可显式关成明文 | `internal/backup/crypto.go`、`keyfile.go`、`backup.go`（`Encrypted` 真值） | 设置 `backupEncrypted=false`（显式降级）；跨机用口令加密 | 关掉加密或密钥丢失 = 拿到文件即可读/不可恢复 |
| D10 | 日志轮转：10 MiB × 5 份 | `internal/logrotate/logrotate.go` | 环境变量可调（服务/桌面共用一套） | 早期日志会被删 |
| D11 | 审计链：追加写 + 只读校验，**不自动修复** | `internal/store/audit_chain.go` | 无 | 链坏只能人工处置（见 RUNBOOK） |
| D12 | HTTP：5s/15s/60s/64 KiB 超时与头上限；body 1 MiB | `cmd/arbiter/main.go`、`internal/api/mutate.go` | 改代码（有测试锁定） | 极端慢客户端仍占连接 |
| D13 | 桌面端安装到 Program Files + ACL 收紧（T22） | `cmd/desktop/build/windows/installer/project.nsi` + `scripts/harden-install-acl.ps1` | 提权部署 | 升级必须走提权部署 |
| D14 | 仓库根/scripts 默认**不**收紧（开发期可写） | `scripts/harden-data-acl.ps1`（`-IncludeRepoRoot` 默认关） | 上线前管理员执行 `-IncludeRepoRoot` | **未收紧 = 上线硬前提未满足** |

**生产当前偏离默认的项（必须知道）**：
- `aiAccessMode=readwrite` 是**生产显式设置**（历史部署遗留，HANDOFF 有记录），默认已改为
  readonly；建议评估是否回到 `local-readonly`（切档写审计）。
- 生产前端 `localAuthRequired=false`、`lanAccess=false`，与推荐档 `local-readonly` 一致。

---

## 7. 残余风险总表（如实，不当作已解决）

| # | 残余风险 | 影响 | 为什么不现在解决 | 追踪 |
|---|---|---|---|---|
| R1 | **没有代码签名证书**：exe/zip/installer 均未签名，SmartScreen 显示"未知发布者"，无法证明产物来源 | 分发完整性只能靠 hash/渠道；用户可能被警告劝退 | 需购买证书（用户决策，T65 只交付流程与校验脚本） | `docs/CODE-SIGNING.md` |
| R2 | **审计链无签名、无外部锚**；有库写权限者可整链重算；删链尾/删光/旧备份恢复不可检出 | 审计只能防"顺手改一行"，防不住管理员级篡改 | 需要库外锚点（另一台机器/只追加日志），未实现 | `docs/AUDIT-LOG.md` §检不出 |
| R3 | **备份加密的残余边界**：用户可显式关闭加密；机器密钥丢失=机器模式备份不可恢复；加密只覆盖备份/导出，主库 `arbiter.db` 仍是明文（靠 T60 ACL 保护） | 关闭后拿到备份=拿到全库；密钥丢失无法恢复；主库被拷走仍可读 | 主库全盘加密需 OS/磁盘级方案（未做）；跨机恢复靠口令导出的使用习惯 | `docs/BACKUP.md` §3.5/§8 |
| R4 | **capability / ProgramData 令牌副本是同用户可读的软边界** | 同用户恶意进程可冒充桌面端（capability）或拿局域网令牌 | 无更强本机身份原语（Windows 上同用户进程本就互相可见）；主边界是安装目录 ACL | `desktop_identity.go` 头注释 |
| R5 | **默认本机免令牌**（D3），安全靠只读档 | 本机任意进程可调 API；只读档仍可读全量数据 | 单机单用户产品定位；严格模式是可选档 | `docs/API-v1.md` |
| R6 | **局域网"只读 ≠ 防外泄"**；令牌泄露=全量数据泄露；同网段可信是前提 | 手机/其它电脑可读全部数据 | 产品功能；已在档位风险文案与文档中明示 | `docs/MOBILE-PWA-ICS.md`、`docs/API-v1.md` |
| R7 | **桌面本地库可写回退（T75-B）未实现** | 桌面无服务时只能只读回退，写路径缺口 | 单独任务排期 | `docs/SINGLE-WRITER.md` §7 |
| R8 | **仓库根/scripts 开发期可写**（D14） | 提权部署/计划任务执行仓库脚本 = 本机提权 | 开发机需要写；上线前须收紧 | `scripts/harden-data-acl.ps1` |
| R9 | **服务以 LocalSystem 运行**（机器最高权限） | 服务被替换/被利用即 SYSTEM；无最小权限 | 切换专用服务账号需 ACL/DPAPI/强杀语义改造 + 演练 | `docs/SERVICE-ACCOUNT.md` |
| R10 | **单写者锁的边界**：网络盘/SMB 不保证排他；绕过 store 直接开库不受保护 | 双写仍可能丢数据 | OS 语义限制；文档已声明 | `docs/SINGLE-WRITER.md` §7 |
| R11 | **测试通知护栏靠环境变量 + review**，无运行时"检测到生产渠道就拒绝" | 新脚本忘设 `ARBITER_NOTIFY_DISABLED` 可能复发误发 | 需要进程级隔离机制（未设计） | `docs/TESTING.md` |
| R12 | **无 SBOM、Actions 用 tag 引用、本机有长期 git 凭据** | 供应链攻击面 | 依赖治理是持续工作；凭据有 DPAPI+review 兜底 | `.github/workflows/ci.yml`、`docs/GIT-CREDENTIALS.md` |
| R13 | **强杀密码可被管理员离线爆破**；强杀目标进程树依赖上报 | 弱密码=可被解密后滥用；上报伪造=误杀 | PBKDF2 200k 已抬高成本；强杀本身是设计能力 | `internal/apibase/guard.go` |
| R14 | **日志含业务数据**（任务标题、路径）且对交互用户可读 | 本机隐私暴露 | 排查需要可读；业务数据脱敏会降低可诊断性 | T36 脱敏只覆盖已知秘密字段 |
| R15 | **通知正文会发到第三方**（任务标题等） | 第三方服务留存/泄露 | 通知功能本身；渠道默认关 | `docs/NOTIFICATIONS.md` |
| R16 | **T60 读权限收紧在生产尚未执行**（2026-12-02 实测：data/backups/secret 仍 Users 可读） | 本机任意用户可读库/令牌/渠道密钥；基线脚本 FAIL | 需管理员执行 `harden-data-acl.ps1`；本任务不碰生产 | `scripts/security-baseline-check.ps1` 输出 |
| R17 | **T67 静态加密的边界**：DPAPI 机器作用域 = **同机任何身份可解**，换机/重装/换系统用户配置**不可恢复**；非 Windows 兜底 keyfile 与密文同机（读得到 keyfile 的进程可解） | 同机管理员/同身份进程仍可解出明文；换机后渠道密钥需重录、机器密钥模式备份需改口令模式 | 这是 DPAPI 的本来语义：服务以 SYSTEM 写、桌面以用户读必须都能解；机器绑定正是要的威胁模型（挡离线读/整盘拷贝） | 本文件 §10 |
| R18 | **主库 `arbiter.db` 仍是明文**；legacy `settings.notifyWechatURL`（内含 Server酱 key）仍存在 SQLite 列里 | 拷走库文件可读到旧微信推送 URL | T67 只覆盖文件级凭据；主库全盘加密需 OS/磁盘级方案；该字段 API 已脱敏、迁移到渠道后不再使用 | 本文件 §10.4 |

---

## 8. 漏洞报告方式与范围声明

### 8.1 报告渠道

- **首选**：仓库托管平台（GitHub）的 **Private vulnerability reporting / Security Advisory**
  （私有安全公告），不要开公开 issue；
- 备选：直接联系仓库维护者（提交记录里的作者）私下说明；**不要**把可复现的利用细节贴进
  公开 issue/讨论区/聊天群；
- 报告内容请包含：受影响的 commit/版本、运行形态（服务/桌面/局域网/CI）、复现步骤、
  影响判断（能读到什么/能改什么）、是否是本机低权/同用户/管理员前提。

### 8.2 范围

**在范围内**
- 本仓库代码与脚本：`cmd/`、`internal/`、`scripts/`、`web/`、安装/部署链路；
- 身份与访问控制绕过：Host/Origin、令牌、严格模式、AI 档位、capability、桌面 pin、档位接口；
- 秘密处理：token/渠道密钥/强杀密码/审计链/日志脱敏/备份；
- 单写者、panics、参数校验、HTTP 加固；
- 依赖漏洞（能给出受影响入口与影响）。

**不在范围内 / 已知且接受**
- §7 残余风险表列出的项（无签名、无外锚、备份明文等）：**已知设计边界**，不是新漏洞，
  但欢迎指出「这比文档描述的更严重」的具体证据；
- 需要「管理员/本机已提权/物理接触/恶意系统软件」才能利用的问题（信任根假设）；
- 用户自己的网络/防火墙/账号配置错误（如把令牌贴到公开仓库、把 LAN 端口暴露到公网）；
- 第三方通知服务（ServerChan/Telegram 等）自身问题、Windows/WebView2/Go/SQLite 自身漏洞
  （请报给上游；我们负责升级）；
- 社会工程学、DoS 到本机崩溃（本机单用户产品，崩溃=自损）。

### 8.3 处理与披露

- 维护者会确认收到并给出初步判断（尽力而为，个人项目无 SLA）；
- 修复后发布说明中致谢（除非报告者要求匿名）；
- 在修复可用前，请勿公开披露细节；双方协商披露时间。**无漏洞赏金**。

---

## 9. 安全基线检查与 CI 接入

### 9.1 本机只读自检

```powershell
# 只读：不改任何 ACL/文件/服务；输出 PASS/WARN/FAIL
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\security-baseline-check.ps1

# 指定数据目录/端口/服务名（部署机）
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\security-baseline-check.ps1 `
  -DataDir <数据目录> -Port 8787 -ServiceName TaskArbiterV2
```

它检查：服务账号、监听地址（是否只绑回环）、数据目录/秘密文件 ACL（委托
`check-data-acl.ps1`，非管理员时降级 WARN）、令牌与渠道文件权限、日志/备份目录、
Windows Defender 状态、当前安全档位、产物签名状态。
退出码：`0` 无 FAIL；`1` 至少一项 FAIL。**它不替代** `check-data-acl.ps1` 的强校验
（后者需要管理员）。

> 2026-12-02 20:3x 实测（生产 pid 55176）：**PASS 7 / WARN 4 / FAIL 4**，exit 1。
> 4 项 FAIL 全部是 T60 读权限收紧未在生产执行（data ACL、lan-token、notify-channels、
> backups 对 Users 可读）；WARN 为强杀未配置（默认关，正常）、档位 local-write
> （生产显式 readwrite）、服务/桌面未签名（T65）。执行 `harden-data-acl.ps1` 后应回到
> 「无 FAIL」；在此之前不要把本项写成已通过。

### 9.2 CI 接入（说明，未强行改 CI）

当前 `.github/workflows/ci.yml` 是 quality / security / secret-scan 三个 job。基线脚本是
**本机环境检查**（依赖已安装的服务/ACL），不适合作 CI 必过门禁；建议在发布流水线
（打包后、发布前）以一个可选步骤运行，或者在发布评审单里附上本机输出：

```powershell
# 发布前（在目标机/构建机上，管理员 PowerShell）
powershell -NoProfile -ExecutionPolicy Bypass -File scripts\security-baseline-check.ps1
powershell -NoProfile -ExecutionPolicy Bypass -File scripts\check-data-acl.ps1
powershell -NoProfile -ExecutionPolicy Bypass -File scripts\check-bom.ps1
powershell -NoProfile -ExecutionPolicy Bypass -File scripts\check-hardcodes.ps1
```

> 门禁：`security-baseline-check.ps1` 出现 FAIL 时**不建议发布**；WARN 需在评审单里写明
> 是否接受（例如未签名 = 已知 WARN）。

发版前人工评审用 `docs/SECURITY-REVIEW-CHECKLIST.md`（可勾选，逐项关联命令/测试）。

---

## 10. 静态凭据加密（T67：DPAPI 机器作用域 / 非 Windows AES-GCM 兜底）

> 一句话：**ACL 只做外层**；「等同凭据」的字段/文件再加一层与机器绑定的加密，
> 拿到文件字节也解不出明文。代价：**换机器 / 重装系统 / 换 Windows 用户配置后，
> 本机加密的东西解不开**（跨机恢复走口令模式或重录）。

### 10.1 实现与平台差异

代码：`internal/secretfile`（`seal.go` 格式与分派 + `seal_windows.go` + `seal_other.go`）。

| 平台 | 算法 | 包裹标识 | 作用域 | 换机可解？ |
|---|---|---|---|---|
| Windows（生产） | DPAPI `CryptProtectData`：`CRYPTPROTECT_LOCAL_MACHINE` + 固定应用熵 + `CRYPTPROTECT_UI_FORBIDDEN` | `dpapim` | **机器**：同机任何身份（SYSTEM 服务 / 交互用户 / 管理员）都能解 | **否**（DPAPI 主密钥在系统里，重装/换机即丢） |
| 非 Windows（开发/CI 兜底） | AES-256-GCM + 本机 32 字节 keyfile（用户缓存目录，0600；可用 `ARBITER_SECRET_FALLBACK_KEY_FILE` 覆盖） | `aesgcm` | 本机当前用户：读得到 keyfile 的进程都能解 | 否；但把 keyfile 一起拷走**可以**解（已知短板，只用于开发/CI） |

包裹格式（单个值，可直接作为 JSON 字符串字段）：

```
arbiter-secret:v1:<alg>:<base64url(payload)>
```

- payload 是平台算法自己的二进制（DPAPI 输出 / `nonce||AES-GCM 密文`），外层再套一个
  固定内层帧标记（`0x01`）以支持空值并识别「算法对但内容不是本程序封的」；
- 为什么用 DPAPI 而不是直接调 CNG（BCrypt）：DPAPI 本身就是建立在 CNG 之上的
  「机器/用户主密钥 + 密钥派生 + 完整性」封装，直接调 BCrypt 需要自己管主密钥
  （放哪、怎么保护、换用户怎么办），反而更容易做错；机器作用域正好匹配
  「服务以 SYSTEM 写、桌面以用户读」的部署形态；
- 解封按算法分派：**平台/算法不匹配 → 明确失败**（`ErrUnsupportedAlgorithm`），
  不会静默返回空值或乱码；密文被篡改/换机 → `ErrOpenFailed`；结构/版本不对 →
  `ErrEnvelopeCorrupt`；
- 错误文本**不含明文、也不含密文原文**（只有渠道 id / 字段名这类定位信息）。

### 10.2 覆盖范围（逐项：包了什么、没包什么、为什么）

| 资产 | 处理 | 理由 / 边界 |
|---|---|---|
| B3 通知渠道密钥（`notify-channels.json`） | **逐字段封装** | 秘密键：`url` / `token` / `bottoken` / `pass` / `key` / `appsecret` / `devicetoken` / `headers` / `topic`；非秘密键（`host`/`port`/`user`/`chatid`/`server`/`appid`/…）保持明文可读，便于排障与 Diff。读时解封、写时封装、旧明文一次性迁移。 |
| 备份机器密钥（`backup-key.bin`） | **整文件封装** | 它就是「机器模式备份的钥匙」：只靠 ACL 的话，读得到数据目录的身份拿走它就能解开全部机器模式备份。封装后机器密钥模式 = **本机恢复**；口令模式不经过机器密钥，**完全不受影响**。 |
| B1 局域网令牌（`lan-token.txt` + `%PROGRAMDATA%` 副本） | **不封装** | 令牌必须交给外部消费方读明文（MCP / 桌面端 / 老脚本；ProgramData 副本要给 `BUILTIN\Users` 读）。封装后没有可用通道交付明文，只会变成「要么不可用、要么再存一份明文」。边界由 ACL 承担（B1）。 |
| B2 强杀密码（`force-kill-auth.json`） | **不封装** | 落盘只有 PBKDF2-HMAC-SHA256(随机盐, 200,000 迭代) 哈希，本来不可逆；DPAPI 不会提高抗离线爆破强度（迭代次数才是），反而增加验证路径的失败面。 |
| B8 Git 凭据（`git-token.dpapi`） | 保持 | T67 之前就是 DPAPI **当前用户**作用域，不变。 |
| 审计 / 日志 / `/api/state` / API 响应 | 不变（已有脱敏） | T67 只保证「文件里没有明文」，不改出口；`/api/state` 仍只回 `ChannelSummary` 脱敏摘要。 |

### 10.3 迁移、轮换与回滚

**自动迁移（幂等）**

- `notify-channels.json`：加载时发现秘密键还是旧明文 → 逐字段封装后**原子写回**（临时文件
  → fsync → rename）；迁移后再次启动**不会重复封装**（文件字节不变，单测钉住）。
  迁移判定用「磁盘视图」而不是内存视图（内存里已是明文，拿它判定会每次启动都重封）。
- `backup-key.bin`：读到恰好 32 字节裸密钥 → 先封装并**自检解封一致**，再原子替换；
  任一步失败保留原文件继续使用（下次再试），绝不留下「解不开的半成品」。
  裸密钥识别**不做 trim**（32B 随机密钥首尾可能是空格/换行，trim 会把密钥改坏）。
- **迁移不保留明文备份文件**（`.bak` / `.plaintext` 之类副本等于没加密，且容易被忘记
  删除）：安全性靠「先自检解封一致、再原子替换」保证；需要回滚时用升级前对**整个
  数据目录**的备份，而不是在数据目录里留一份明文密钥。

**轮换（更新密钥）**

- 管理 API 更新渠道时按「读旧配置 → 合并 → 写盘」走，写盘统一重新封装；旧值不会
  以明文或旧密文残留在文件里（整份渠道文件原子重写）。审计只写 id/type/name。
- 强杀密码轮换沿用 PBKDF2 新盐 + 撤销已发令牌（T22），与 T67 无关。
- 备份机器密钥**没有轮换入口**（替换 = 旧机器模式备份全部作废），见 `docs/BACKUP.md` §3.5.3。

**回滚到 T67 之前的二进制**

- 旧二进制读不懂封装值是**预期行为**：渠道会被判「配置不完整」（发送停止），
  `backup-key.bin` 会报密钥损坏。迁移本身不可逆（文件已被封装）。
- 回滚窗口内的正确做法：
  1. 保留升级前的数据目录整份备份（升级前必做）；
  2. 必须回滚时，用**环境变量注入**渠道密钥（旧版已支持 env > 文件，见
     `docs/OPERATIONS.md` §10.2），**不要**用旧版 UI 改密钥（它可能把不可读的封装值
     当成新值写回）；
  3. 机器模式备份改用口令模式（旧版可读口令备份）；
  4. 确认不再回滚后，再在新版里重新录入渠道密钥（或让自动迁移重新封装）。

### 10.4 残余风险（如实）

| # | 风险 | 说明 / 为什么现在不解决 |
|---|---|---|
| D1 | **同机、同身份进程仍可解** | DPAPI 机器作用域的设计语义：服务（SYSTEM）写、桌面（用户）读都必须能解。它挡的是「拷走文件 / 其它机器 / 离线读 / 备份被拿走」，不挡在线同机进程（那需要 OS 级隔离或进程凭据，超出本任务）。 |
| D2 | **换机 / 重装 / 换 Windows 用户配置不可恢复** | 机器绑定正是要实现的性质。渠道密钥需重录或用环境变量；机器模式备份只能靠口令模式重做。文档（NOTIFICATIONS/BACKUP）已写明。 |
| D3 | **主库 `arbiter.db` 仍是明文**（含 legacy `settings.notifyWechatURL`） | 见 R3/R18：T67 覆盖文件级凭据；主库全盘加密需 OS/磁盘级方案。legacy URL 在 API 已脱敏、ACL 已收紧，且迁移到渠道后不再使用，属于待废弃字段。 |
| D4 | **管理员可绕过** | 管理员可换二进制/注入进程/直接调 DPAPI。静态加密防的是离线读取与旁路拷贝，不是在线管理员。 |
| D5 | **非 Windows 兜底弱于 DPAPI** | keyfile 与数据同机；能读 keyfile 即可解。只用于开发/CI，生产形态只有 Windows（服务/桌面端）。 |
