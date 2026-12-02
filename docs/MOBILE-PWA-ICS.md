# 移动与外部生态（T25）：响应式 / PWA / ICS 只读订阅 / 自动排期建议

> 任务：T25「移动与外部生态」。本文是这三块功能的**事实来源**：契约、安全边界、
> 验证命令与已知限制。入口速查：ICS 契约见 `docs/API-v1.md` §12；桌面 UI 见
> `docs/DESKTOP.md` §16；测试命令见 `docs/TESTING.md`。

## 0. 一句话

> **安装限制**：当前 API 服务不托管静态 UI；PWA 安装只在 localhost / HTTPS（secure context）生效。手机安装需自托管 dist 并走 HTTPS 反向代理；局域网明文 HTTP 不能注册 SW/触发安装。


- **响应式 / PWA**：同一个 `dist/index.html` 在桌面 Wails 窗口可用（手机需 HTTPS 反代 + 自托管 dist）；浏览器（localhost/HTTPS）
  可把它「安装」到主屏幕，离线时能打开应用壳，但**任何 API 响应都不会进缓存**。
- **ICS 只读订阅**：`GET /api/ics?token=...` 输出 RFC 5545 日历（日程表 / 保留段 /
  运行中任务 / 排期建议），只读、限流、防枚举，可加进手机/系统日历。
- **自动排期建议**：`GET /api/schedule/suggestions` 基于 `logs/durations.csv` 实测耗时
  给出「预计耗时 + 置信度 + 样本数 + 建议时间窗」，**只返回建议，不自动排期**。

三块都不写库、不动真实用户日历/任务；所有计算是只读的。

---

## 1. 响应式 / PWA

### 1.1 文件清单（`cmd/desktop/frontend/dist/`）

| 文件 | 作用 |
|---|---|
| `manifest.webmanifest` | Web App Manifest：名称、`start_url`、`display: standalone`、主题/背景色、192/512/maskable 图标 |
| `sw.js` | Service worker：只做**应用壳**缓存与离线导航回退；`/api/**` 一律不拦截 |
| `icons/icon-192.png`、`icon-512.png` | 普通图标（由 `cmd/desktop/build/appicon.png` 生成） |
| `icons/icon-512-maskable.png` | Android maskable（内容收在中心 80%，四周纸色） |
| `icons/apple-touch-icon.png` | iOS 主屏幕图标（180×180，不透明） |
| `icons/favicon-64.png` | 浏览器标签页图标 |
| `index.html` | head 里链接 manifest/图标；末尾新增 T25 脚本块（安装入口、离线横幅、订阅地址、建议面板） |

`cmd/desktop/main.go` 的 `//go:embed all:frontend/dist` 会把上述文件一起打进桌面壳，
Wails 的资产服务（生产环境 `http://wails.localhost/`）能直接提供它们；同一个 dist 目录
也可由 HTTPS 静态服务托管给浏览器/手机；局域网明文 HTTP 不满足 secure context。

### 1.2 Service worker 缓存策略（安全红线）

`sw.js` 的 fetch 处理器只有四条规则，顺序很重要：

1. **非 GET、跨域请求**：直接 `return`，交给浏览器默认行为。
2. **`/api` 与 `/api/**`**：直接 `return`，**不调用 `respondWith`、不写 Cache Storage**。
   令牌、任务、课表、租约、耗时历史都是私有数据。
3. **任何带 `token` 查询参数的 URL**：同样直接 `return`（即使不是 `/api`，也不把令牌存进缓存）。
4. **导航请求**：在线走网络；`fetch` 失败（离线）时回退到缓存的 `index.html`。
   **静态资源**（png/webmanifest/svg/ico/css/woff2）：缓存优先 + 后台更新；不缓存脚本/其它 HTML。

安装时只预缓存 `SHELL_ASSETS`（`index.html`、manifest、图标）——列表里**没有**任何 API。
`activate` 时只清理自己 `arbiter-shell-` 前缀的旧版本缓存，`skipWaiting + clients.claim` 立即接管。

**不变量（写测试钉住）**：

- Cache Storage 里没有任何 `/api` 请求；
- 预缓存的响应体里不出现业务数据、令牌或测试注入的敏感串；
- `sw.js` 里没有 `localStorage`；
- 订阅地址（含令牌）只写进设置抽屉里的 `<input readonly>` 的 `value`，不写
  `localStorage`、不写 DOM 持久属性、不做外链自动打开。

### 1.3 安装入口与离线提示

- **安装按钮**：顶栏 `#pwaInstall` + 设置「关于与更新 → 安装与离线」里的
  `#pwaInstallBtn2`。默认 `hidden`，只有浏览器触发 `beforeinstallprompt` 才显示；
  点击走 `prompt()`，`appinstalled` 后隐藏。
  - Wails 桌面壳里通常**不会**触发 `beforeinstallprompt`（也不是 PWA 的安装场景），
    按钮保持隐藏属于预期。
  - `file://` 打开时没有 SW 与安装能力，脚本静默降级。
- **离线横幅**：`#offlineBanner`，由 `online` / `offline` 事件驱动；离线时提示
  「界面来自缓存，数据可能不是最新」。离线导航由 SW 回退到应用壳。
- **注册条件**：`"serviceWorker" in navigator && /^https?:$/.test(location.protocol)`；
  注册失败静默降级（在线功能不受影响）。

### 1.4 响应式断点

| 断点 | 关键变化 |
|---|---|
| `max-width: 900px` | header/main 内边距收紧；状态卡 2 列 |
| `max-width: 719px` | 状态卡 2 列、极小屏 1 列（479px）；表格在自己的 `.fold-body` 里横滚；日历保持 820px 网格但在 `.cal-scroll` 内横滚；设置抽屉全宽 + 分组导航横滚；按钮触控高度 ≥34px；输入框字号 16px（iOS 聚焦不缩放） |
| `max-width: 479px` | 状态卡 1 列、品牌压缩、通知面板全宽 |
| `prefers-reduced-motion` | 动画/过渡压缩到 0.01ms |

防溢出根因修复：`main`/`.cards` 都是 `display:grid`，默认轨道按 min-content 撑宽，
日历的 `min-width: 820px` 会把 390px 视口撑到 844px。修法：

```css
main, .cards { grid-template-columns: minmax(0, 1fr); }
main > *, .cards > * { min-width: 0; }
```

桌面端（1440×900）布局与尺寸不变，所有既有 UI 测试（15 套）与 18 个既有无感场景照旧通过。

### 1.5 验证

```powershell
node cmd\desktop\frontend\pwa.test.js
# 静态：manifest/图标/SW 接线/响应式断点/安全红线
# 端到端：本地起静态 HTTP 源 → headless Edge → SW 注册并接管、断网重载可用、
#         /api 与带 token 的请求不出现在 Cache Storage、缓存体无敏感内容
# 期望：pwa.test.js: 62 passed, 0 failed → RESULT=OK
```

无感场景（`node cmd\desktop\frontend\tools\run-scenarios.mjs --scenario t25-mobile`）在
390×844 视口断言：无整页横滚、抽屉全宽、安装按钮隐藏、离线横幅隐藏、建议面板两种
状态渲染、切天数会以 `days=3` 调服务端。

---

## 2. ICS 只读订阅

### 2.1 端点与鉴权

```
GET /api/ics?token=<64-hex 局域网令牌>
GET /api/ics?token=<token>&from=2026-12-01&to=2026-12-15&include=calendar,reserved,tasks
```

- 只允许 `GET` / `HEAD`（其它方法 405）。
- 令牌来源：`X-Arbiter-Token` 请求头（脚本可用）**或** `?token=` 查询参数（日历客户端
  不能加自定义请求头，这是唯一实用的方式）。路由与门禁在
  `internal/apibase.AccessMiddleware` 的 1.5 步。
- 门禁规则：
  - 非本机请求必须带正确令牌；严格模式（`localAuthRequired`）下本机也要；
  - 本机默认放行（与其它只读 API 一致）；
  - 提供了令牌但错误 → 403；**失败响应统一** `{"error":"unauthorized"}`（不区分
    「没带」与「带错」，也不带 `needs_token`/`hint`，避免给枚举者信号）；
  - 同一来源 IP 1 分钟内失败 >10 次 → **429 `{"error":"too_many_requests"}` +
    `Retry-After: 60`**；成功一次清空该来源计数；失败计数表有软上限（1024）防内存膨胀。
- **不受 AI 访问模式限制**：readonly/off 是限制本机 AI 代理写业务数据的；订阅是用户
  主动配置的只读出口，令牌仍是硬门禁。off 档下把手机日历一起断掉没有安全收益。
- 令牌等同密码：不写日志、不进响应头、不进任何持久缓存。

### 2.2 时间区间与内容过滤

| 参数 | 说明 | 默认 |
|---|---|---|
| `from` | 区间起点：RFC3339（`2026-12-01T00:00:00+08:00`）、`YYYY-MM-DD`、`YYYY/MM/DD`；纯日期按服务器本地时区 0 点 | 现在 |
| `to` | 区间终点：同上 | `from + days` |
| `days` | 覆盖天数 1..366（`to` 缺省时生效） | 14 |
| `include` | 逗号分隔：`calendar`（日程表 free 块）/`reserved`（保留段 busy 块）/`tasks`（运行中租约 + 排期建议） | 三者全要 |

校验失败返回 400 `{"error":"invalid_param","detail":"..."}`；区间跨度 >366 天同样 400。
输出事件按开始时间排序（同时间按 UID），同一输入多次请求字节稳定。

### 2.3 事件映射（只读）

| 来源 | 条件 | SUMMARY | STATUS | TRANSP | CATEGORIES |
|---|---|---|---|---|---|
| 日程表块（`Policy=free`） | 命中 `days` + `weeks`，显示真实起止（不含前后缓冲） | `label`，空则「日程表」 | CONFIRMED | TRANSPARENT（可用时间） | `课表`（数据类别，API 输出保留该词） |
| 保留段（`Policy=busy`） | 同上 | `label`，空则「保留」 | CONFIRMED | OPAQUE | `保留段` |
| 运行中租约 | `[startedAt, expiresAt)` 与区间相交 | `运行中：<title>` | CONFIRMED | OPAQUE | `运行中` |
| 排期建议 | 有样本的任务，每个任务只放第一个建议窗 | `建议：<title>` | **TENTATIVE** | TRANSPARENT | `排期建议` |

- 事件数上限：排期建议最多 50 条（`icsMaxTaskEvents`），避免订阅里塞几百条 TENTATIVE。
- UID 稳定：`block-<id>-<YYYYMMDD>@task-arbiter`、`lease-<id>@task-arbiter`、
  `suggest-<taskId>-<n>@task-arbiter`；订阅端据此去重/更新。
- 事件与区间重叠时按区间裁剪，完全不重叠的丢弃。

### 2.4 RFC 5545 细节（`internal/ics`）

- **转义**：`\` → `\\`、`;` → `\;`、`,` → `\,`、换行 → 字面量 `\n`；回车与其它控制字符丢弃。
- **折行**：每行 ≤75 octets，续行以单个空格开头；按 rune 边界折，不切半个 UTF-8 字符
  （中文标题必须无损还原）。
- **时区**：所有 `DTSTART/DTEND` 一律输出 UTC（`YYYYMMDDTHHMMSSZ`），不需要 VTIMEZONE；
  本地时区换算由 `time.Time` 完成。`X-WR-TIMEZONE` 只是给订阅端的可读提示
  （优先 `settings.timezone`，空则 `time.Local`，再退化成 `UTC±N`）。
- **跨天**：`22:00–次日 01:00` 这类块由 `core.Block.SpanOn` 归一化后输出，DTEND 落在次日。
- **非法事件跳过**：UID 为空、时间为零、`End <= Start` 的事件不输出（宁可少一条，不生成坏日历）。
- 空 state 也输出合法空日历（订阅端显示「暂无日程」而不是报错）。
- 日历头：`VERSION:2.0` / `PRODID` / `CALSCALE:GREGORIAN` / `METHOD:PUBLISH` /
  `X-WR-CALNAME` / `REFRESH-INTERVAL;VALUE=DURATION:PT1H` / `X-PUBLISHED-TTL:PT1H`。
- 响应头：`Content-Type: text/calendar; charset=utf-8`、
  `Content-Disposition: attachment; filename="task-arbiter.ics"`、
  `Cache-Control: no-store, max-age=0`、`Pragma: no-cache`、`X-Content-Type-Options: nosniff`、
  `X-Robots-Tag: noindex, nofollow`（令牌 URL 不该被缓存/收录）。

### 2.5 订阅方法

1. 桌面端「设置 → 访问与安全」打开「局域网访问」，重启服务；在同一面板能看到
   「日历订阅（ICS）」卡片里的地址（含令牌）。
2. 手机与电脑同一局域网、防火墙放行服务端口（`scripts\lan-firewall.ps1 -Action add -Port <端口>`）。
3. 手机/系统日历添加「订阅日历/通过 URL 添加日历」，粘贴地址即可；拉取频率建议 1 小时
   （客户端实际刷新频率由客户端决定）。
4. 只想看某段时间：把 `from`/`to` 或 `days` 拼进地址；只看任务：
   `?include=tasks`。

排障：
- 403：检查地址里的 `token` 是否被聊天软件截断/改写；换行/空格会导致 URL 编码错。
- 429：同一 IP 短时间错误次数过多，等 1 分钟。
- 手机打不开：确认服务端口 `-addr auto` 且 `lanAccess=true`、防火墙放行、手机与电脑同网段。

### 2.6 验证

```powershell
go test -count=1 ./internal/ics ./internal/apibase ./internal/api
```

覆盖：转义（含双重转义）、75 octets 折行 + UTF-8 边界、UTC 换算、跨天、非法事件跳过、
未知 STATUS 不输出、空日历合法；query token 放行/拒绝、严格模式、query 令牌不能解锁
其它路径、429 限流与窗口过期、成功清计数、失败计数表裁剪；端点 200/400/405/HEAD、
`include` 过滤、区间裁剪、LAN 无令牌 403 且不泄露日历内容、运行中/建议事件。
前端 `pwa.test.js` 端到端额外验证带 token 的 ICS 请求不进 Cache Storage。

---

## 3. 自动排期建议

### 3.1 端点

```
GET /api/schedule/suggestions?days=7&hourFrom=08:00&hourTo=23:00&maxWindows=2
```

| 参数 | 说明 | 默认 |
|---|---|---|
| `days` | 覆盖天数 1..60 | 7 |
| `hourFrom` / `hourTo` | 每天工作时间（`HH:MM`，允许 `24:00`；必须 from<to） | 08:00–23:00 |
| `maxWindows` | 每个任务最多几个建议窗 1..5 | 2 |

响应：

```json
{
  "ok": true,
  "generatedAt": "2026-12-02T10:00:00+08:00",
  "horizonStart": "...", "horizonEnd": "...",
  "dayStart": "08:00", "dayEnd": "23:00",
  "source": "logs/durations.csv",
  "total": 2, "insufficient": 1, "unscheduled": 0,
  "items": [
    {
      "taskId": "Daily-All", "title": "Daily-All", "kind": "registry",
      "samples": 8, "estimateMin": 84, "medianMin": 69.5, "maxMin": 69.5,
      "confidence": "high", "insufficient": false,
      "windows": [{"start": "2026-12-02T12:00:00+08:00", "end": "2026-12-02T13:24:00+08:00"}]
    },
    {
      "taskId": "New-Task", "title": "New-Task", "kind": "registry",
      "samples": 0, "estimateMin": 0, "medianMin": 0, "maxMin": 0,
      "confidence": "insufficient", "insufficient": true,
      "reasonCode": "no_samples", "windows": []
    }
  ]
}
```

### 3.2 算法（可解释）

1. **候选** = 已启用的任务登记表项（`kind=registry`）+ 队列里 `pending/approved` 的任务
   （`kind=queue`）；同一标题去重（登记表优先）；正在持有租约/正在跑的不再建议。
2. **预计耗时** `estimateMin = max(1, ceil(历史最长 × 1.2))`，与
   `GET /api/duration-stats` 的 `suggestedMin`、`scripts\calibrate-durations.ps1` 同一算法。
   同时带出 `medianMin` / `maxMin` / `samples`。
3. **置信度只由样本数决定**：`>=5 high`、`3–4 medium`、`1–2 low`、`0 insufficient`。
   没有任何样本时 `insufficient=true`、`reasonCode=no_samples`、不给时间窗（不用计划值
   冒充实测值）。
4. **空闲判定**：5 分钟步进扫时间轴；同时满足「工作时段内 + `Timetable.PolicyAt==free` +
   不在启用的保留段 + 没有被租约占着」才算可用；连续可用区间合并成空闲窗。
5. **分配**：候选按调用方给好的顺序（API 层沿用登记表/队列顺序）贪心取窗，建议窗互相
   不重叠；每个任务最多 `maxWindows` 个；有样本但塞不下时 `reasonCode=no_free_window`，
   计入 `unscheduled`。

### 3.3 只读保证

- handler 只 `Store.Load()`，从不 `Save`；`internal/schedule.Build` 对传入 state 不做任何修改
  （单测用 JSON 字节前后比较钉住）。
- 响应里的 `windows` 是**建议**，不是排期承诺；任何客户端都不应据此自动建任务。
- 前端面板只读调用（`GetScheduleSuggestions`），有「刷新」按钮 + 3/7/14 天切换，
  切换只重新计算，不提交设置。

### 3.4 UI

- 主面板新增可折叠的「排期建议（N）」卡片（`#foldSuggest`，默认展开）：
  每条显示标题、来源（登记表/任务队列）、置信度徽标、预计耗时/中位/最长/样本数、
  建议时间窗（跨天会补结束日期）、样本不足/无空闲窗的明确原因。
- 工作时段优先取「设置 → 日程表 → 显示时段」的偏好（与日历画布一致），未回填时用默认
  08:00–23:00；天数下拉 3/7/14 天。
- 支持中英文（i18n key 均成对，zh 全部含中文、en 不含中文）。

### 3.5 验证

```powershell
go test -count=1 ./internal/schedule ./internal/api
node cmd\desktop\frontend\schedule.test.js
# 期望：schedule.test.js: 45 passed, 0 failed → RESULT=OK
```

Go 覆盖：无样本/坏统计值按样本不足、置信度阈值（0/1/2/3/4/5/99）、预计耗时边界
（0/0.17/0.84/10/69.5/100/负数/NaN/Inf）、保留段（timetable 与仅在 `Reserved` 两种）、
停用保留段不挡、租约占用、free 课表可建议、`DefaultPolicy=busy` 无空闲窗、多任务不重叠、
`maxWindows` 夹取、工作时段太短、候选启停/队列/去重/正在跑排除、只读不修改 state、
同一输入确定性、参数归一化。前端覆盖纯函数（置信度映射、ISO 字段、时间窗文案、订阅地址
拼接）与面板接线/i18n 成对。

---

## 4. 已知限制

| 限制 | 说明 |
|---|---|
| Wails 窗口里没有安装横幅 | `beforeinstallprompt` 只在浏览器出现；桌面壳本身已是安装形态。仅 localhost/HTTPS 可安装；手机需 HTTPS 反代；当前服务不托管静态 UI |
| 手机访问需要局域网 + 令牌 | 服务默认只绑 127.0.0.1；打开 `lanAccess` 并重启、防火墙放行后才能从手机打开/订阅 |
| ICS 订阅端刷新频率不可控 | `REFRESH-INTERVAL` 只是建议，Google/Apple 会自己决定 |
| ICS 不支持写回/OAuth | 只读订阅是设计边界；要改日程请用桌面端 |
| 排期建议不是排期 | 只给建议窗，不创建/修改任务；实际执行仍由调度脚本 + 用户决定 |
| 任务名匹配 | 实测耗时按任务标题（大小写/首尾空格不敏感）匹配登记名；改名会让历史样本对不上 |
| 时间窗精度 | 5 分钟步进 + 贪心分配；相邻任务之间没有额外的切换缓冲（保留段缓冲仍生效） |

## 5. 范围缺口记录（T25 write_scope）

T25 的 `write_scope` 是 `cmd/desktop/`、`internal/`；本文件与
`docs/API-v1.md` / `docs/ARCHITECTURE.md` / `docs/DESKTOP.md` / `docs/TESTING.md`
的同步**超出该范围**。按任务要求「需要 docs/ 时先记录范围缺口，不要跳过必要文档」，
此处显式记录：这 5 个 docs 文件是功能交付的必要契约文档，已更新但仍属 write_scope 缺口，
合并时请 reviewer 一并确认。

## 6. 验证命令汇总

```powershell
cd <worktree>
go build ./...
go vet ./...
go test -p 1 -count=1 ./internal/ics ./internal/schedule ./internal/apibase ./internal/api ./cmd/desktop
node cmd\desktop\frontend\pwa.test.js
node cmd\desktop\frontend\schedule.test.js
node cmd\desktop\frontend\tools\run-scenarios.mjs --scenario t25-mobile
node cmd\desktop\frontend\tools\run-scenarios.mjs --scenario t25-ics
```
