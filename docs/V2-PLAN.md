# task-arbiter v2 规划（开源桌面应用）

> 2026-11-30 16:10 · 目标：从「本机自用工具」升级为「可公开发布的开源软件」

## 一、结论先说

| 项 | 建议 |
|---|---|
| **语言** | **Go**（核心 + 桌面壳） |
| **桌面壳** | **Wails v2**（系统 WebView，单文件，原生窗口/托盘） |
| **前端** | Svelte 或原生 HTML/CSS（沿用现有暗色视觉） |
| **存储** | SQLite（WAL）+ 迁移脚本 |
| **许可** | Apache-2.0（有专利授权，比 MIT 更适合工具类；介意可直接改成 MIT） |
| **仓库** | 独立仓库 `task-arbiter`，v1 的 Python 版留作 `legacy/` 分支 |
| **交付** | 单 exe（约 15–25MB）+ 可选安装包 + GitHub Releases + 自动更新 |

**备选**：如果"体积和性能"优先级高于"开发速度与贡献者友好"，选 **Rust + Tauri 2**（约 8–15MB）。两者差距在 2–3 倍体积、毫秒级启动差异，不是数量级差异。

## 二、为什么是 Go

| 方案 | 体积（估） | 常驻内存 | 启动 | 跨平台 | 开发速度 | 贡献者门槛 |
|---|---|---|---|---|---|---|
| **Go + Wails** | 15–25MB | 20–40MB | <300ms | ★★★★★ 交叉编译最省事 | ★★★★ | ★★★★★ |
| Rust + Tauri | 8–15MB | 15–30MB | <200ms | ★★★ 需各平台 CI | ★★★ | ★★★ |
| C# / Avalonia | 60–80MB | 60–100MB | ~500ms | ★★★★ | ★★★★ | ★★★ |
| Electron | 150MB+ | 150–300MB | 1–2s | ★★★★★ | ★★★★★ | ★★★★ |
| Python + Qt | 80–150MB | 80–150MB | 1–2s | ★★★ 打包/杀软麻烦 | ★★★★★ | ★★★★ |

选 Go 的实际理由：

1. **单二进制 + 无运行时依赖**：用户下载就能跑，不用装 Python/.NET/Node
2. **常驻成本低**：这是个 24 小时挂着的守护进程 + 托盘，Electron 的 200MB 内存不可接受
3. **交叉编译**：`GOOS/GOARCH` 直接出 Linux/macOS 产物；SQLite 用纯 Go 驱动（modernc.org/sqlite），不需要 cgo
4. **开源友好**：Go 的贡献门槛低，单文件即可编译，CI 简单
5. **并发模型适合调度器**：goroutine + channel 天然贴合租约/定时/探针采样

**不选 Electron 的硬理由**：常驻内存 150–300MB，与"开机就跑"的定位冲突。
**不选 Python 的硬理由**：PyInstaller 打包 80–150MB、启动 1–2s、杀软误报，分发体验最差——而现在最大的短板恰恰是分发。

## 三、产品形态：一套核心，两个入口

```
┌─────────────────────────────────────────┐
│  arbiter-core（Go 库 + 本地服务）         │
│  时间窗 / 租约 / 令牌 / 优先级 / 策略      │
└──────────────┬──────────────────────────┘
               │ HTTP + WebSocket（本地回环）
     ┌─────────┴─────────┐
     ▼                   ▼
┌──────────────┐   ┌──────────────────┐
│ 桌面 App      │   │ DSH 插件（MCP）    │
│ Wails 窗口+托盘│   │ 只做协议桥接       │
└──────────────┘   └──────────────────┘
```

- **独立版**：双击即用，托盘常驻，开机自启
- **DSH 插件**：同一个二进制以 `arbiter serve --headless` 跑，插件是薄薄一层 MCP 适配（manifest + 工具定义），**不重复实现逻辑**

这样"保留两套"不是维护两份代码，而是**一份核心 + 两个壳**。

## 四、架构分层

```
cmd/arbiter/            入口（serve / ui / status / doctor）
internal/core/          纯逻辑，无 OS 调用，可单测
  window/               上课/保留/签到/学期周次
  lease/                租约、过期、宽限、续租
  debt/                 恢复令牌、传递链
  policy/               准入、优先级、让路、fail-open/closed
  registry/             任务登记
internal/store/         SQLite + 迁移 + 事件日志
internal/adapters/      平台相关（接口 + 各平台实现）
  probe/                nvidia-smi / Windows GPU 计数器 / rocm-smi / powermetrics
  proc/                 PID 存活、进程列表、受保护进程
  scheduler/            Windows Task Scheduler / systemd timer / launchd
  ui/                   Wails 绑定
web/                    前端（Svelte 或原生）
plugin-dsh/             MCP 适配层
docs/                   API v1 契约、部署、贡献指南
```

**关键原则**：`internal/core` 里不允许出现 `runtime.GOOS` 判断和 shell 调用；所有平台差异走 `adapters` 接口。这样 Linux/macOS 版只需要实现适配器。

## 五、数据模型（SQLite）

| 表 | 用途 |
|---|---|
| `settings` | 键值：timezone、term_start、headroom、gating_enabled |
| `calendar_events` | 上课/保留段（含 weeks 位图） |
| `signin_windows` / `signin_log` | 签到窗口与完成记录 |
| `registry` | 任务登记（资源、时长、优先级、预批准、kind） |
| `tasks` / `leases` | 任务与租约（含 holder_pid、expired、overrun） |
| `debts` | 恢复令牌（holder、chain、snapshot） |
| `events` | 审计流（谁在什么时候拿了什么、被谁让路、为什么被拒） |
| `schema_migrations` | 版本 |

从 `state.json` 一键导入，保留旧数据。

## 六、兼容策略（不能把现有 13 条任务弄坏）

1. **API 路径完全不变**：`/api/state`、`/api/tasks`、`/api/acquire`、`/api/release`、`/api/renew`、`/api/debts*`、`/api/signin*`、`/api/reserved*`、`/api/registry`、`/api/yield`
2. 新增 `/api/v1/*` 别名，未来破坏性变更走 v2
3. `wrap-task.ps1` 保持可用（它只认这些端点）
4. 提供 `arbiter doctor` 自查命令（端口/探针/任务计划/权限）
5. 迁移步骤：v1 停 → 导入 state.json → v2 起 → 跑一轮 DryRun 对比

## 七、里程碑

| 阶段 | 内容 | 预估 | 产出 |
|---|---|---|---|
| **P0** | 仓库骨架、API v1 文档、数据模型、适配器接口、CI | 3–5 天 | 能编译的空壳 + 文档 |
| **P1** | core 移植（窗口/租约/令牌/策略）+ SQLite + 单测 | 1.5–2 周 | `arbiter serve` 与 v1 行为对齐 |
| **P2** | Wails 壳：托盘、主窗口（时间表/任务/租约/延期/设置/日志）、首配向导 | 1.5–2 周 | 可日常使用的桌面版 |
| **P3** | 打包（exe/安装包）、自动更新、GitHub Actions 矩阵构建 | 1 周 | 可发布的 Release |
| **P4** | MCP 插件、Linux/macOS 适配器、文档站 | 1–2 周 | 双入口 + 跨平台 |

**总计 6–8 周**（一个人、业余时间）。P1 是关键路径。

## 八、边界与不承诺

- **核心不假设学期**：课表（calendar）为空时，时间判定只看保留段，功能完全正常。课表只是"自动生成可用时段"的一种可选输入
- **跨平台是"调度核心跨平台 + Windows 优先的自动化适配"**。BGI/M7A/MuMu 的自动化在 Linux/macOS 上没有等价物，不要承诺"全平台都能管游戏"
- Windows 的 Task Scheduler 集成、MuMu adb、BGI 焦点守护，是 v2 的**一等公民**；Linux 只做 systemd timer + 通用脚本包装
- 不内置任何破解/绕过；签到类只做"按时间放行"，不碰验证码
- 隐私：纯本地，无遥测（开源项目这点很关键，README 要写死）

## 九、已拍板（2026-11-30 16:20）

| # | 决定 |
|---|---|
| 1 | 仓库 `task-arbiter`，许可证 **Apache-2.0** |
| 2 | 语言 **Go**，桌面壳 **Wails v2**，前端 **Svelte** |
| 3 | v1 Python 版**保留** `legacy/` 分支 |
| 4 | 分发：**便携 zip + 安装包都做** |
| 5 | 接受 **P1 期间冻结 v1** |

## 十、Svelte vs 原生 HTML/CSS（已选 Svelte）

| 维度 | 原生 HTML/CSS | Svelte |
|---|---|---|
| 构建链 | 零构建，改完刷新 | 需要 Node + Vite（Wails 模板自带） |
| 打包体积 | 最小 | 编译后几乎为 0 运行时，**差 <20KB，可忽略** |
| 状态更新 | 手写 DOM，或整页重绘 | 细粒度响应式，只更新变化的节点 |
| 多面板维护 | 一个文件会膨胀（现在 1500 行 index.html 已到极限） | 每个面板一个组件文件 |
| 时间轴/表格 | 手写渲染循环 | 组件 + 响应式，改起来快 |
| 贡献者 | 谁都会 | 比 React 简单，但比原生少人熟 |
| 风险 | 越写越难改 | 多一条构建链 |

**建议 Svelte**：v2 会有 8–10 个面板（时间表/任务/租约/令牌/延期/签到/保护名单/设置/日志/诊断），加上实时刷新的时间轴，现在这个单文件页面已经到维护极限了。Svelte 编译后没有运行时开销，对"运行效率"这个目标没有让步。

## 十一、静默运行规则（v2 必须遵守）

> 教训：v1 的 `Arbiter-Health` 用 `powershell.exe -WindowStyle Hidden`，每 3 分钟仍会闪一个黑框——PowerShell 是控制台程序，窗口先出现再隐藏。用户明确要求"纯后台静默"。

| 规则 | 做法 |
|---|---|
| 主程序无控制台 | 编译加 `-ldflags="-H windowsgui"` |
| 启动即托盘 | 默认不弹主窗口，托盘图标常驻；首次运行除外 |
| 子进程不闪窗 | Go 里用 `syscall.SysProcAttr{HideWindow: true, CreationFlags: CREATE_NO_WINDOW}` |
| 计划任务 | 一律 `wscript.exe + .vbs` 包装，**不用** `powershell -WindowStyle Hidden` |
| 日志 | 程序自己写文件，不依赖控制台重定向 |
| 安装/更新 | 用静默参数，不弹黑框 |
| 探针调用 | `nvidia-smi` 等外部命令全部隐藏窗口 |


## 十二、后续功能 backlog

| 功能 | 说明 | 优先级 |
|---|---|---|
| **时间块编辑器** | 周一到周日全时段可编辑，每块标"保留/可用"；见第十三节 | **P0（v2 核心）** |
| **课表导入** | 粘贴文本 / ICS / CSV / JSON；agent 可代为转换 | P1 |
| **课表导入向导** | 从粘贴文本 / 截图 / Excel 解析课程，一键生成 calendar 事件 | P1 |
| **延期任务面板** | 列出 deferred 记录，一键重跑或丢弃 | P2 |
| **周报** | 每周统计：任务成功率、被拒次数、让路次数、平均等待 | P2 |
## 十三、时间块模型（v2 核心，取代 calendar + reserved 两套）

> 2026-11-30 用户拍板：周一到周日全时段可编辑，每块标"保留 / 可用"两档；未配置时段默认**可用**。

### 13.1 数据模型

```go
type Policy string
const (
    PolicyBusy Policy = "busy" // 保留：留给用户用电脑，自动化需批准
    PolicyFree Policy = "free" // 可用：自动化可自由使用
)

type Block struct {
    ID     string
    Days   []int   // 1=周一 … 7=周日
    Start  string  // "14:00"
    End    string  // "16:00"，支持 "24:00"
    Policy Policy  // busy / free
    Weeks  string  // "1-16" / "单周" / "双周" / 空=每周
    Label  string  // "高等数学" / "个人时间"
    Buffer int     // 前后缓冲（分钟），0 = 不加
    Source string  // manual / semester / import / compat
}

type Timetable struct {
    Blocks       []Block
    DefaultPolicy Policy // 未覆盖时段，默认 free
    TermStart    string  // 可选；只有用 weeks 时才需要
}
```

### 13.2 判定

```
找到覆盖当前时刻的块 → 用它的 Policy
找不到 → DefaultPolicy（默认 free）
```

**上课不等于可用**：导入课表时块默认 `free`，但用户可以逐块改成 `busy`。系统不假设"上课就一定没人用电脑"。

### 13.3 兼容层（旧脚本零改动）

| 旧 API | 映射 |
|---|---|
| `POST /api/calendar` | 建/改一个 `Policy=free, Source=semester` 的块 |
| `POST /api/reserved` | 建/改一个 `Policy=busy, Source=manual` 的块 |
| `GET /api/state` 的 `mode` | 由块判定得出，字段名不变 |

新接口：`GET/POST /api/timetable`、`/api/timetable/import`、`/api/timetable/export`。

### 13.4 编辑器

| 功能 | 说明 |
|---|---|
| 周网格 | 7 列 × 时间轴 |
| 配色 | **可用 = 绿**（`#30A46C`，自动化能跑）／ **保留 = 红**（`#E5484D`，自动化不能跑） |
| 画块 | 拖选时段 → 选策略 → 填标题 |
| 单块编辑 | 改时间 / 策略 / 周次 / 标题，或删除 |
| 刷子 | 拖过一片直接涂成同策略 |
| 默认策略 | 顶部开关：未配置时段 = 可用 / 保留 |

**无障碍要求**：红绿是最常见的色盲混淆组合，所以不能只靠颜色区分——
- 保留块加 **45° 斜纹**底纹
- 每块左上角带文字/图标标记（`自` = 可用 / `人` = 保留）
- 悬停显示完整文案："保留（自动化需批准）" / "可用（自动化可直接运行）"
- 提供"高对比/色盲友好"主题（红换蓝紫，绿换青）

### 13.5 导入导出

| 方向 | 支持 |
|---|---|
| 导入 | 粘贴文本（"周一 08:00-09:40 高数"）、ICS、CSV、JSON |
| Agent 转换 | 任意格式由 agent 转成 JSON，再 `arbiter timetable import -f x.json` |
| 导出 | JSON、ICS（可导进手机日历）、`arbiter timetable export` 写固定路径给 agent 读 |

### 13.6 工期影响

新增 3–4 天（模型 + 编辑器 + 导入解析），原"学期管理"模块并入本节。总工期 14–15 天。
## 十四、UX 调研（动界面前的强制步骤）

> 2026-11-30 用户要求：面向大众的细节，参考成熟软件的做法，不要自己拍脑袋。

**谁做**：独立的调研子代理，不占主开发线。
**产出**：`docs/UX-RESEARCH.md` —— 每个结论必须带**来源链接 + 具体做法 + 为什么适合我们 + 什么不要照抄**。

### 必查的五类

| 类别 | 参考对象 | 要回答的问题 |
|---|---|---|
| **周时间网格** | Google Calendar 周视图、Fantastical、Notion Calendar、Clockify、Home Assistant 日程、Windows 任务计划程序 | 拖选/改块的手势怎么做？重叠块怎么显示？缩放粒度？ |
| **任务队列 UI** | GitHub Actions、Jenkins、Cronicle、Node-RED、Airflow | 一堆定时任务怎么排布？失败/等待/运行中怎么区分？ |
| **无障碍与配色** | WCAG 2.2、Okabe-Ito 色盲安全色板、Material/Radix 语义色 | 红绿之外的表意手段？对比度阈值？深浅主题怎么切？ |
| **托盘常驻应用** | VS Code、Discord、Slack、Dropbox、uTorrent | 静默启动、托盘菜单结构、通知频率、如何做到"不打扰" |
| **首次运行** | 同类工具（Batterybar、Rainmeter、AutoHotkey 工具） | 最少要问用户几个问题？空状态怎么引导？ |

### 输出格式

```markdown
## <主题>
- 结论：<一句话可执行的设计决定>
- 参考：<软件名> — <链接>
- 做法：<具体交互/布局/数值>
- 适配：<我们的场景下怎么落地>
- 不照抄：<它哪里不适合我们>
```

### 硬性要求

- **每条结论必须有链接**，不接受"一般来说"
- 对比度必须给数值（正文 4.5:1，大字 3:1）
- 涉及交互的，要说明键盘可达性（Tab/方向键/快捷键）
- 中英双语界面：文案长度差异（中文短、英文长 30~50%），布局要留余量