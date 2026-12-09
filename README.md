# task-arbiter

**本地任务调度与资源仲裁器** —— 让定时自动化任务排队使用你的电脑，而不是互相抢资源。

A local resource arbiter for scheduled automation on Windows: time windows, leases, and VRAM/RAM admission.

> 状态：**v2 已在功能上对齐 v1**（37 步 A/B 对拍全一致），桌面版可构建分发；
> v1（Python）仍是生产线，跑着 13 条计划任务。切换方案见 `docs/SWITCHOVER-PLAN.md`。

---

## 它解决什么问题

你有一堆定时任务：游戏日常自动化、批量出图、跑模型、备份、清理。它们会撞车：

- 两个都要前台窗口，一个把另一个的鼠标抢走了
- 一个在跑模型占满显存，另一个直接 OOM
- 你正在用电脑，某个后台任务突然弹窗、抢焦点

task-arbiter 的做法是给这些任务**发租约**：

```
任务声明"我要前台 60 分钟 + 8GB 显存"
   ↓
arbiter 看时间表（上课 / 保留 / 签到窗口）和资源账本（真可用显存、内存、算力）
   ↓
批了就发租约，跑完必须归还；不批就说清原因
```

核心特性：

| 能力 | 说明 |
|---|---|
| **时间窗** | 上课时段自动放行、保留时段需要批准、签到窗口只留给签到 |
| **资源账本** | 真可用 = 总量 − 已用 − 借出未还（不是账面空闲） |
| **租约** | TTL + 宽限 + 续租；进程还活着就不抢它的槽位 |
| **恢复令牌** | 关掉的引擎要"还回来"，令牌记录谁借了什么 |
| **手动优先** | 你亲自点的任务永远放行，还能要求后台任务让路 |
| **优先级让路** | P0/P1 可以插队 P3，但不硬杀 |
| **失败不丢任务** | 被拒/超时的任务写延期记录，可用窗口自动补跑 |

## 为什么又一个调度器

Windows 任务计划程序只管"到点启动"，不管"能不能现在启动"。而这个问题的本质是**资源竞争**，不是时间。

## 文档

- [API v1 契约](docs/API-v1.md) —— 客户端行为、错误码、状态机
- [时间块重叠裁决规则](docs/TIMETABLE-POLICY.md) —— priority / 窄块 / busy / 晚开始的显式规则
- [v2 规划](docs/V2-PLAN.md) —— 架构、技术选型、里程碑

## 开发状态

| 版本 | 语言 | 状态 |
|---|---|---|
| v1 | Python + 原生 HTML | 已在本机稳定运行，作为行为参考 |
| v2 | Go + Wails + Svelte + SQLite | 开发中 |

v2 的目标：

- 单文件可执行，零运行时依赖
- 桌面托盘应用，纯后台静默（无控制台窗口）
- 跨平台核心（Windows 优先，Linux/macOS 后续）
- 兼容 v1 的全部 HTTP API，现有任务无需改动

## 技术栈

Go 1.27 · Wails v2 · 静态 HTML（无 npm 构建）· SQLite（纯 Go 驱动，无 cgo）· Apache-2.0

## v2 现在能跑到什么程度

| 能力 | 状态 | 怎么验证 |
|---|---|---|
| v1 HTTP API 全量 | ✅ | `python scripts/ab_compare.py` → 37 步、差异 0 |
| 数据迁移 | ✅ | `scripts/migrate.ps1`（预览/备份/数量验收/自动回滚） |
| 桌面应用 | ✅ | `wails build -s`；`cmd/desktop/build/bin/arbiter.exe` |
| 托盘 + 关窗不退出 | ✅ | 托盘菜单「显示窗口/退出」；WM_CLOSE 后进程仍在 |
| 桌面写操作 | ✅ | 批准 / 释放 / 删除（`cmd/desktop/app_test.go` 覆盖） |
| 便携包 | ✅ | `scripts/package.ps1` → `dist/arbiter-<ver>-win64.zip` |
| 并行观察 | ✅ | `scripts/sample-parallel.ps1` + `scripts/parallel-report.ps1` |

测试：**72 个 Go 测试函数**（core / store / api / adapters / desktop）。

常用命令：

```powershell
go test ./...                                   # 全部测试
go build -o bin/arbiter.exe ./cmd/arbiter        # 命令行版
wails build -s                                   # 桌面版（在 cmd/desktop 下）
.\scripts\migrate.ps1 -From <v1 state.json>      # 迁移预览（加 -Apply 才写）
.\scripts\package.ps1                            # 打便携 zip
```

## 通知 relay（2026-12-09）

其它域只拿「发一条通知」的权限，渠道 AppToken/UID 永不离开 arbiter：

```text
POST http://127.0.0.1:8787/api/notify/relay
Header: X-Arbiter-Notify-Token: <域 token>
Body:   {"title":"...","body":"...","severity":"warn","event":"..."}
返回:   {"ok":true,"status":"sent"} 或 {"ok":false,"status":"failed","reason":"..."}
```

- 独立鉴权，不复用桌面 capability/局域网令牌；只监听 loopback（服务默认绑定 127.0.0.1）
- token 只存 SHA-256 于 `%PROGRAMDATA%\arbiter`（ACL 收紧），明文只在创建时返回一次
- 每 token 默认 30 次/分钟、200 次/天；超限 429；无效/吊销 401；请求不合法 400；投递失败 502
- 同 token 同 event 5 分钟去重；失败原因脱敏
- CLI：`arbiter notify-token create|list|revoke ...`
- 调用方示例：`D:\tools\daily-checkin\tools\notify.py`
## 设计文档

- `docs/ARCHITECTURE.md` —— 分层、数据流、时间块模型、v1 兼容四原则
- `docs/SWITCHOVER-PLAN.md` —— 切换四阶段与回滚
- `docs/OPERATIONS.md` —— 日常检查、故障码表、备份恢复
- `docs/V2-PLAN.md` —— 完整移植计划

## 已知限制

| 限制 | 说明 | 影响 |
|---|---|---|
| 只有 Windows x64 | Wails + WebView2；核心包是跨平台的，外壳不是 | 其他平台暂不可用 |
| 静态 HTML 前端 | 没有 npm 构建链（`wails build -s` 秒出），代价是没有热更新/组件化 | 改 UI 直接改 `frontend/dist/index.html` |
| 托盘图标可能被折叠 | Windows 默认把新应用收进溢出区 | 看不到颜色，但菜单可用 |
| 安装包未生成 | `wails build -nsis` 需要 `makensis`；缺失时只打 warning 且**退出码 0** | 目前只提供便携 zip |
| 并行观察的口径 | v2 用的是导入时的 state 快照；v1 之后新建的任务不会同步进来 | `tasks/leases/debts` 数量在 v1 有活动后会**预期性不一致**，这时看 `mode / calendar / reserved / week` 才有效 |
| 桌面版只读为主 | 写操作只有批准/释放/删除；改课表、改保留段仍需命令行或 API | 后续补 |
| 无自动更新 | 换版本要手动替换 exe | 后续补 |

## 许可证

[Apache-2.0](LICENSE) © 2026 wangzimu2007
