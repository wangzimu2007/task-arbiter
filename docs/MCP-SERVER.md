# task-arbiter MCP server（arbiter-mcp）

> 把 task-arbiter 的本地 HTTP API 包成一个 **stdio MCP server**，让 DSH（或任何 MCP 客户端）
> 在对话里直接查状态、建任务、拿租约、切安全档位。
> 实现：`cmd/arbiter-mcp/`（Go，零第三方依赖）；构建：`scripts/build-mcp.ps1`。

## 1. 用途

- **对话里操作调度**：不用切到桌面端，直接问「现在能不能跑任务」「帮我建个 30 分钟的出图任务」
  「把结果释放掉」。
- **权限不足可闭环**：写操作被当前安全档位拦下时，返回结构化 403；客户端可以把
  「要不要临时切到可写档」交给用户决定，而不是只报一句错误。
- **全量工具、不隐藏**：15 个工具全部暴露。档位只由后端拦截——隐藏工具会让模型误以为
  能力不存在，而真正该做的决定（要不要切档）应该在用户那一侧。

## 2. 架构

```
┌──────────────┐   stdio（JSON-RPC 2.0，一行一条）   ┌──────────────────┐
│ DSH / 其它    │ ─────────────────────────────────▶ │ arbiter-mcp.exe  │
│ MCP 客户端    │ ◀───────────────────────────────── │ （本仓库构建）    │
└──────────────┘        tools/list / tools/call      └────────┬─────────┘
                                                              │ HTTP（8s 超时）
                                                              ▼
                                               ┌──────────────────────────┐
                                               │ task-arbiter 服务         │
                                               │ 127.0.0.1:8787（或自动端口）│
                                               │ 访问中间件：Host → 令牌 →  │
                                               │ 档位 → 业务路由            │
                                               └────────────┬─────────────┘
                                                            ▼
                                                     SQLite（任务/租约/设置/审计 events）
```

- MCP 客户端只和 `arbiter-mcp.exe` 说 stdio；MCP server 只和本机 arbiter 服务说 HTTP。
- **不暴露新的网络入口**：MCP server 自己不开端口，arbiter 服务仍按原来的绑定策略监听。
- 服务地址不写死：`-url` > `ARBITER_URL` > 公布文件 > `data\addr.txt`（见 §6）。

## 3. 工具清单（全量 15 个）

读工具只读；写工具受当前档位限制。

| 工具 | 类型 | 对应 HTTP | 说明 |
|---|---|---|---|
| `arbiter_health` | 读 | `GET /api/health` | 探活：ok / pid / stateReadable / version；连接问题时先用它复检 |
| `arbiter_state` | 读 | `GET /api/state` | 全量状态快照（任务/租约/课表/保留段/资源账本 ledger/settings） |
| `arbiter_history` | 读 | `GET /api/history?limit=N` | 实测耗时历史（默认 200，上限 1000），用来估 durationMin |
| `arbiter_foreign_list` | 读 | `GET /api/foreign-processes` | 疑似未登记的外部自动化进程（只提示，不结束进程） |
| `arbiter_settings_get` | 读 | `GET /api/state` → `settings` | 服务没有独立 GET /api/settings，从 state 里提取 settings 子对象（**敏感字段已脱敏**：只回 `notifyWechatConfigured`/`notifyWechatHint`，不含 `notifyWechatURL` 原值，T36） |
| `arbiter_lan_info` | 读 | `GET /api/lan-info` | 局域网接入信息（`lanAccess/lanPort/urls/configured`）；**T36 起不含令牌明文**，只读不改 |
| `arbiter_presets_list` | 读 | `GET /api/security/presets` | 5 档预设 + 当前档位 + 风险说明 |
| `arbiter_tasks_create` | 写 | `POST /api/tasks` | 建任务（title + resources 必填） |
| `arbiter_acquire` | 写 | `POST /api/acquire` | 拿租约；409 是确定性拒绝，不要循环重试 |
| `arbiter_release` | 写 | `POST /api/release` | 释放租约（结束必放，比预估早跑完也要立刻放） |
| `arbiter_approve` | 写 | `POST /api/approve` | 批准待批准任务 |
| `arbiter_reset_task` | 写 | `POST /api/tasks/{id}/reset` | 把 `failed` 任务重置回队列（重新过批准规则、清失败痕迹）；只在用户明确要求重跑时调 |
| `arbiter_foreign_register` | 写 | `POST /api/foreign-processes/register` | 把正在跑的外部进程登记进登记表 |
| `arbiter_settings_set` | 写 | `POST /api/settings` | 改设置（只改传入字段；绑定类改动需重启） |
| `arbiter_preset_apply` | 写（预设） | `POST /api/security/preset` | 切安全档位；`name` 5 档之一 + `confirm` 必填 |

写工具的请求体只透传 schema 里声明的字段，模型幻觉出来的多余字段不会写进请求。

### 只读档仍放行的写接口（重要）

后端 `readonly` 档的定位是「限制代理写业务数据」，但**调度脚本必需的那几条接口照旧放行**
（`internal/apibase/access.go` 的 `readonlyPostPaths`）：`POST /api/tasks`、`/api/tasks/delete`、
`/api/yield`、`/api/acquire`、`/api/release`、`/api/renew`。

因此只读档下：

- `arbiter_tasks_create`、`arbiter_acquire`、`arbiter_release` **可以成功**（这是既有调度语义，不是 bug）；
- `arbiter_approve`、`arbiter_reset_task`、`arbiter_settings_set`、`arbiter_foreign_register`
  会 **403 read_only**；
- `arbiter_preset_apply` 不受档位限制（它是逃生口）。

## 4. 安全模型

### 4.1 不自动切档

MCP server **启动时不读也不改设置**，运行期也不会为了完成任务自行升档。
`arbiter_preset_apply` 只是普通工具，工具描述里写死约束：

> 必须在用户本轮明确要求时才调用，不得自行升档；用户拒绝就停止，不要换个档位再试。

### 4.2 结构化 403

被档位拦截时，后端返回可执行的下一步（`internal/apibase/access.go`）：

| 场景 | HTTP | 响应体 |
|---|---|---|
| 只读档拦写 | 403 | `{"error":"read_only","hint":"当前为只读档，写操作被拦截","suggested_preset":"local-write","can_switch":true}` |
| AI 访问关闭 | 403 | `{"error":"access_off","hint":"AI 访问已关闭","suggested_preset":"local-readonly","can_switch":true}` |
| 令牌缺失/错误 | 403 | `{"error":"unauthorized","hint":"需要令牌（严格模式或局域网）","needs_token":true}` |

MCP server **原样透传**非 2xx 响应体（不改写文案），并把工具结果标记为 `isError: true`，
这样客户端/模型能看到 `hint` 与 `suggested_preset`。

**T52 起（重要）：放宽档位必须过桌面身份闸。** `arbiter_preset_apply` 调
`POST /api/security/preset` 时，「放宽」方向（开 LAN / 提升 AI 写权限 / 关严格模式）
会被服务端要求桌面 capability + 进程镜像 pin；MCP server 不发送桌面标记（§4.4），
所以这类调用会得到 403 `desktop_capability_required` 或 403 `desktop_identity_mismatch`。
**这是有意的**：只读档等于「AI 不能自己给自己升权」。MCP 只能：

- 调「收紧/降档」方向（服务端不要求桌面身份），例如把 readwrite 收回 readonly；
- 把 403 交给用户，让用户在**桌面端设置抽屉**里点一次档位（桌面端身份天然通过）；
- 不要把 `desktop_capability_required` 当成「重试就能过」的错误——重试再多次也不会变。


### 4.3 数据进入模型上下文

所有工具返回值都会进入模型上下文；如果模型在云端，这些任务/课表/设置/进程信息等于离开本机。
工具描述里对每条工具都写了这条警示。

- `arbiter_state` 数据量大（任务、租约、课表、设置），只在需要决策时调；
- `arbiter_settings_get` 只取 `settings` 子对象，不把整份 state 推进上下文；
  **敏感字段已脱敏（T36）**：`notifyWechatURL` 不返回，只有 `notifyWechatConfigured`
  与 `notifyWechatHint`（主机 + key 末 4 位）—— 读回值不能用于回填或 diff。
  MCP 侧还会**防御性剥离** settings 里的 `notifyWechatURL`/`wechatURL`：部署滞后（旧服务
  仍回原值）时也保证密钥不进入模型上下文。
- `arbiter_lan_info` **不再返回令牌明文（T36）**：只给 `configured`（令牌是否已生成）。
  MCP 也**不提供** reveal 工具 —— 令牌不该进入模型上下文；确需令牌时由用户在本机
  桌面端显式回读（`POST /api/lan-token/reveal`，body `{"confirm":true}`）。

### 4.4 不伪装成桌面端

MCP server **不发送** `X-Arbiter-Client: desktop` 头。桌面端豁免 AI 访问模式；MCP 若带这个头
就等于绕过档位限制。因此普通工具一律受当前档位约束（见 §3 的只读白名单例外）。

### 4.5 严格模式 / 局域网令牌

- 启动时读**一次**令牌：`-token-file <path>` 优先，否则 `%PROGRAMDATA%\arbiter\lan-token.txt`；
  有就当 `X-Arbiter-Token` 带上，没有就不带（默认档位不需要令牌）。
- 文件不存在 = 非严格模式，不算错误；默认路径的内容必须是 64 位 hex，否则忽略并告警。
- 令牌轮换后需要重启 MCP server 才生效。
- 令牌不进日志；`-debug` 只打印「令牌已加载/未使用」，不打印内容。

### 4.6 其它

- 请求超时 8 秒；MCP server 自身不开监听端口。
- 不 import `internal/apibase`：避免为读几个路径把 `store → sqlite` 拖进这个小工具。
- `arbiter_acquire` 的 409（`not approved` / `reserved_now` / `resource_busy`…）是确定性拒绝，
  等多久都不会变——不要循环重试。

## 5. 权限不足闭环（DSH 里的标准流程）

```
模型调写工具
   │
   ├── 2xx ────────────────────────────────▶ 正常完成
   │
   └── 403（read_only / access_off，带 hint + suggested_preset + can_switch）
          │
          ├─ 客户端把 403 交给用户：弹审批「当前为只读档，是否切到 local-write 并重试？」
          │
          ├─ 用户拒绝 ──▶ 停止，不换档位重试
          │
          └─ 用户允许 ──▶ 模型调 arbiter_preset_apply {name: <suggested_preset>, confirm: true}
                              │
                              ├── T52 起「放宽」方向被 403 desktop_capability_required
                              │     ──▶ 提示用户在桌面端设置抽屉切档；MCP 不重试、不换档位
                              ├── 失败（如 confirm_required / 非本机）──▶ 报告用户，停止
                              └── 成功 ──▶ 重试原写操作「一次」
                                              ├── 2xx ──▶ 完成
                                              └── 仍 403 ──▶ 报告用户，不要再自动升档
```

约束（工具描述与本文档共同锁定）：

1. `arbiter_preset_apply` **只能**在用户本轮明确要求/批准后调用；
2. 一次拒绝就停，不试其它档位；一次重试就够，不循环；
3. 升档后建议提醒用户「用完切回去」（切回用同一工具，`suggested_preset` 会给出方向）。

## 6. 构建与运行

```powershell
# 构建（产物在仓库 bin\ 下，不进版本库）
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\build-mcp.ps1
# 等价于：
go build -o bin\arbiter-mcp.exe .\cmd\arbiter-mcp
```

运行参数：

| 参数 | 说明 |
|---|---|
| `-url <base>` | arbiter 服务基址，如 `http://127.0.0.1:8787`；缺省按下方顺序发现 |
| `-token-file <path>` | 令牌文件路径；缺省读 `%PROGRAMDATA%\arbiter\lan-token.txt`（存在才带） |
| `-debug` | 把协议/请求日志打到 stderr（stdout 只跑 JSON-RPC） |

服务地址发现顺序（命中即返回）：

1. `-url` 参数；
2. `ARBITER_URL` 环境变量；
3. `%PROGRAMDATA%\arbiter\service-addr.json`（服务以 LocalSystem 跑时的主路径，需通过健康复核）；
4. `%LOCALAPPDATA%\arbiter\service-addr.json`（需通过健康复核）；
5. `data\addr.txt`（exe 同目录优先，其次当前工作目录；用户显式配置，不复核）。

都没找到时：MCP server 仍能启动、`tools/list` 正常；工具调用返回错误文本，提示去启动服务或用
`-url` 指定，并提示可用 `arbiter_health` 复检（服务起来后本进程会自动重新发现，不用重启）。

## 7. DSH 注册（stdio MCP bundle）

DSH 通过 `@deepseek-ai/dsh-mcp-client` 接 MCP；stdio 传输用 `transport: stdio` + `command` +
可选 `args`/`env`/`cwd`。做法是一个**配置型 bundle**（不需要 Host/Client 入口文件）：

### 7.1 目录内容

在一个工作区目录（例：`dsh-bundles/arbiter-mcp/`）放两个文件：

`package.json`

```json
{
  "name": "@local/arbiter-mcp",
  "version": "1.0.0",
  "private": true,
  "type": "module",
  "files": ["cordis.patch.yml"],
  "dsh": { "bundle": { "patch": "./cordis.patch.yml" } }
}
```

`cordis.patch.yml`

```yaml
- insert:
    - id: arbiter-mcp
      name: '@deepseek-ai/dsh-mcp-client'
      config:
        serverName: arbiter
        transport: stdio
        command: '<仓库根>\bin\arbiter-mcp.exe'
        args: []
        env: {}
        failOnStartupError: true
```

- `serverName: arbiter` 决定工具在 DSH 里的前缀（工具名见 §3；不同 DSH 版本可能加
  `mcp__arbiter__` 前缀）。
- `command` 用 `arbiter-mcp.exe` 的**绝对路径**（工作区路径按本机实际情况填），或把
  `bin\` 加进 PATH 后只写 `arbiter-mcp.exe`。
- 需要显式指定服务地址/令牌时用 `args`/`env`，例如
  `args: ['-url', 'http://127.0.0.1:8787']` 或 `env: { ARBITER_URL: 'http://127.0.0.1:8787' }`。

### 7.2 安装

- 有 `plugin_manager` 工具时：`install_bundle`，`target` 填**bundle 目录的绝对路径**；
- 没有时：把目录交给用户，在 **Plugins → Add plugin** 里选这个本地目录；
- 装完在 **Plugins** 里确认本行，然后**新开一个会话**验证（`mcp__arbiter__arbiter_health` 能调通）。

### 7.3 其它 MCP 客户端（通用片段）

不是 DSH 的客户端一般认 `mcpServers` 配置，按本机实际路径填：

```json
{
  "mcpServers": {
    "arbiter": {
      "command": "<仓库根>\\bin\\arbiter-mcp.exe",
      "args": [],
      "env": {}
    }
  }
}
```

> DSH 的准确写法以上面 §7.1 的 bundle patch 为准；其它客户端按各自文档的 `mcpServers` 格式调整。

## 8. 故障排查

| 现象 | 处理 |
|---|---|
| 工具报「未发现 task-arbiter 服务」 | 先启动服务（`arbiter serve` / Windows 服务），或用 `-url` / `ARBITER_URL` 指定 |
| 工具报「无法连接 …」 | 用 `arbiter_health` 复检；确认端口与服务进程；确认没有防火墙/代理改动 |
| 403 `unauthorized` + `needs_token:true` | 严格模式/局域网档：确认 `%PROGRAMDATA%\arbiter\lan-token.txt` 存在且是 64 位 hex，重启 MCP server |
| 403 `read_only` / `access_off` | 走 §5 闭环，由用户批准后 `arbiter_preset_apply` |
| DSH 里看不到工具 | 检查 bundle 是否 `applied`、`command` 路径是否正确、`-debug` 看 stderr |

## 9. 测试

- Go 单元测试：`go test ./cmd/arbiter-mcp/`
  - 协议：initialize / 通知不响应 / ping / tools.list / tools.call / -32601 / -32602 / -32700；
  - 工具：15 个工具名与顺序、描述含 3 条安全约束、schema 完整性、参数校验；
  - 客户端：令牌头、**不发**桌面头、非 2xx 原样透传、settings 提取、连接失败文案；
  - 发现：公布文件优先级、健康复核跳过陈旧地址、addr.txt 兜底、令牌读取。
- 后端 403 结构化字段：`go test ./internal/apibase/`（`access_hints_test.go`）。
- 真机冒烟：临时实例 + 临时库 + 随机端口，验证「403 → preset_apply → 重试成功 → 审计事件」。
