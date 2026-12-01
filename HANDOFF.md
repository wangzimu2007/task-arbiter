# HANDOFF · task-arbiter v2

> **项目入口**。新会话/新模型接手先读本文，再按需读：
> `PROGRESS.md`（按时间的事实日志）、`docs/V2-COMPLETE-REPORT.md`（验收报告）、
> `docs/PENDING-FIXES.md`（待修清单）、`docs/DEV-WORKFLOW.md`（开发流程）、
> `docs/DESKTOP.md`（桌面壳细节与踩坑）。最后更新：2026-12-01 19:48。

## 一句话状态

**v2 已于 2026-12-01 15:18 正式切换**，8787 跑 Go v2（`0.0.1-dev`）；课表周视图 / 原生取色器 /
指针 ALT+TAB 异常修复均真机验证过；NSIS 安装包已产出并被用户实装验收；
切换后首夜（18:00–）完成模块化批次 1/3、便携包重打；
**19:31 批次 2 也已完成并部署（与 SPEC「不做批次2」存在口径偏差，待用户确认）**。
**planctl 当前 done 9 / blocked 2，无 ready 任务**（T8 等中午，T10 条件未满足）。

## 现在跑着什么

| 组件 | 状态 |
|---|---|
| 8787 生产 | `TaskArbiterV2` 服务 Running/Automatic，监听 pid 22188；`GET /api/health` → `version=0.0.1-dev` |
| v1 Python | 已停（2026-12-01 15:18）；`state.json` 全程只读 |
| 桌面壳源码 | `cmd\desktop\`，产物 `cmd\desktop\build\bin\arbiter.exe`（可重建） |
| 服务二进制 | `bin\arbiter.exe`（被服务占用，**不能重建**，要换得先停服务） |
| 安装版 | `C:\Program Files\wangzimu2007\arbiter`（0.0.1，未签名）；数据落 `%LOCALAPPDATA%\arbiter`，是**独立空库** |
| 8788 演练实例 | 当前**无监听**（`rehearse-wrap` 干跑会 exit 1，非回归） |

## 常用命令

```powershell
# 状态
curl http://127.0.0.1:8787/api/health      # → version 0.0.1-dev
curl http://127.0.0.1:8787/api/state       # mode / tasks / leases / registry
Get-Service TaskArbiterV2                   # Running/Automatic

# 门禁（改代码后；生产库只读，测试用副本）
go build ./... ; go vet ./...
go test -p 1 -count=1 ./...
python scripts\ab_compare.py                # 46 项，差异 0
node cmd\desktop\frontend\calmath.test.js   # 68 条断言

# 打包（zip 在 dist\，安装包在 cmd\desktop\build\bin\）
.\scripts\package.ps1 -Nsis

# 回滚（<60s）
.\scripts\rollback-to-v1.ps1 -Confirm
```

## 今晚做了什么（2026-12-01 夜间 18:00–，切换后首夜）

按 `D:\AI\overnight-dev\plan.json`（11 任务，窗口 18:00–09:00）推进，逐条证据见 `PROGRESS.md` 夜间节：

| 任务 | 结果 |
|---|---|
| T1 基线 | HEAD `9e574f5`；vet=0、6 包 ok、AB 46/0、calmath 60/0 |
| T2 便携包 | `E:\task-arbiter-v2\dist\arbiter-0.0.1-dev-703591d-win64.zip` 6,850,580 B，18:01 冒烟通过 |
| T3 取色器 | WebView2 in-window Chromium 弹窗（失焦即关、只有 RGB 无 hex）；`#123456` 真机落库 |
| T4 指针异常 | 真机复现 ALT+TAB 拖拽粘住 → 修复（700ms+hasFocus）→ 回归通过；合并 `233824d`；calmath 60→68 |
| T5 模块化批次 1 | `cmd/desktop` 依赖 `arbiterAPI` 五方法，`internal/` 零改动；合并 `59ec288` |
| T6 模块化批次 3 | 新增 `scripts/ArbiterTools.psm1/.psd1`，两个脚本保留兼容 shim，8 调用方零改动；合并 `846e1c2` |
| T11 NSIS | 安装包 8,628,151 B / FileVersion 0.0.1 / 未签名；用户实装验收通过 |
| T7 文档 | 本节入口 + 验收报告 §1.2 / §4、PENDING-FIXES、交接卡同步 |

## 明早先看什么

1. **P1 待修第一条**：桌面壳每 5 秒拉 `nvidia-smi`/`tasklist` 弹控制台并抢前台 477–582ms
   （`internal/adapters/probes_windows.go:122/:180`，修法 `HideWindow`）——这也是课表拖拽被打断的根因。
2. **`PROGRESS.md` 夜间节「未验证」V1–V4**：合并后还没统一重跑一轮全量闸门（T9 终验负责）：
   `go build` / `go vet` / `go test -p 1 ./...` / `ab_compare` 46/0 / calmath 68。
3. **当日生产状态**：`/api/state` 看 `mode` / `leases`（15:18 切换时 44 任务/0 租约，18:3x 已 46 任务/1 租约，
   数字会变，别拿旧数当基线）。
4. **下一块大活**：模块化**批次 2**（`internal/api` 按领域拆子包，风险最高，必须独占总线），
   见 `docs/PLAN-MODULARIZATION.md`；CI 入库需 token `workflow` scope。
5. **待修全清单**：`docs/PENDING-FIXES.md` 2026-12-01 18:35 段（5 条新增）+ 历史未决项。

## 回滚命令（随时可用）

```powershell
cd E:\task-arbiter-v2
.\scripts\rollback-to-v1.ps1 -Confirm   # 卸服务 → 拉起 Python v1 → 校验 /api/state（<60s）
```

- 切换前快照：`D:\AI\task-arbiter\data\state.json.bak-20261201-151841`（31,834 B）
- v1 的 `state.json` 全程只读，回滚不涉及数据恢复。

## 纪律与坑（接手必读）

- **生产库只读/副本**：`E:\task-arbiter-v2\data\arbiter.db` 不要直接跑测试；用 `ARBITER_DB` 指 scratch 库。
- **备份 SQLite 必须连 `-wal`/`-shm`**，或先 `PRAGMA wal_checkpoint(TRUNCATE)`（只拷 `.db` 会得到假备份，见 DESKTOP §6）。
- **改前端 `index.html` 后必须真机回归一次拖拽**：`node --check` / 纯函数测试发现不了监听器互相打架（DESKTOP §9.8 / §9.10）。
- **GUI/占用资源的任务先过 task-arbiter 租约**：保留段（09:00–24:00）内前台任务会被拦成待批准。
- **仓库可能有其它会话并发改**：commit 用显式路径，别 `git add -A`；worker 不 commit，由 lead 合并。
- 桌面壳自己的 5 秒轮询会抢前台（见上），做 GUI 自动化时别把它当成自己的问题。

## 交接卡索引

最新：`.handoff/20261201-1948-overnight-no-ready-task.md`（19:48 无任务收口 + 批次2 口径偏差）。
前一张：`.handoff/20261201-1837-overnight-summary.md`（今晚汇总）。
历史：`20261201-1805-overnight-t3-inprogress.md`、`20261201-1658-nsis-ready.md`、
`20261201-1400-wrapup.md`、`20261201-1312-branchB-verified.md`、`20261201-1240-v2-cutover-ready.md`。

## 19:48 tick（无 ready 任务）

- `planctl status`：done 9 / blocked 2 / doing 0；`planctl next` exit 2。
- T8 等 12:00–14:00；T10 条件未满足，保持 blocked。
- 生产只读核对：health pid=22188 version=0.0.1-dev；state mode=reserved tasks=47 leases=0。
- 本 tick 未改项目代码、未重启服务、未 cutover/rollback。
- **偏差待确认**：SPEC 写「不做模块化批次2」，PROGRESS/STATUS 记录用户后续要求并已在 19:31
  完成部署（HEAD `b7fad8f`）。不要自行回滚或改计划，先问用户口径。
- 工作区未跟踪：`.overnight/`、两个 tray 图标；本 tick 未提交它们。
