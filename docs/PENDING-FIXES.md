# 待修清单（非谷时每小时收集）

> 规则：**非谷时只收集、不修**。每小时轻检查一次，把发现追加到下面；
> 谷时开局先按这张单子批量修，修完标 ✅ 并写 commit / 验证方式。

## 收集格式

```
### YYYY-MM-DD HH:mm
- [ ] 严重度(P0/P1/P2) 位置（文件:行 或 接口）— 现象 — 证据（日志行/命令输出）
```

## 检查项（每次照做，1 分钟内）

1. `GET http://127.0.0.1:8787/api/state` → `mode` / `leases` / `expiredLeases`
2. `GET http://127.0.0.1:8788/api/state` → 观察实例是否还在（在就记一笔，不需要就停）
3. `D:\AI\task-arbiter\logs\wrap-<今天>.log` 尾部 20 行 → 有无 ERROR / 拒绝 / 延期 / fail-open
4. `E:\task-arbiter-v2\logs\service.log` → 有无「监听失败」「启动失败」
5. `E:\task-arbiter-v2\logs\shadow-writes.log` → 影子演练后是否还在增长（不该增长）
6. 进程：`arbiter.exe` 有几个、有没有僵尸；`TaskArbiterV2` 服务是否 Running
7. 磁盘：`E:` 剩余空间 < 5 GB 要记

## 发现

（暂无；12:00 前的检查从这里开始累积）

### 2026-12-01 09:1x（初始化）
- [x] P2 `logs/` 目录下临时文件未清理 — **13:06 已核实**：`auto-test.err` 已不存在；
  现存 9 个文件（`service.log` / `ab-summary.log` / `durations.csv` / `shadow-writes.log` /
  `desktop.log` / `parallel-*.log|csv` / `ab-20261130.log`，合计 < 20 KB）全是交付证据，
  **不删**。以后真有垃圾文件再单列。
- [x] P2 便携包早于当前源码（含 resources/buffer 修复）— **13:05 已重打**：
  `dist\arbiter-0.0.1-dev-cd6af8a-win64.zip`（6.5MB，含周视图前端）；解压即用冒烟通过
  （进程存活 / 窗口标题正确 / data+logs 自动建）。
- [x] P1 `go build` 已在 12:00 验证通过（build=0 vet=0，无签名错位）

### 2026-12-01 13:06（谷时整备）
- [x] 全量基线复跑：`go vet`=0、`go test -p 1 ./...` 6 包全绿、`ab_compare.py` 46 项 0 差异
- [x] `scripts\rollback-to-v1.ps1` 干跑 exit 0（认到 `D:\AI\task-arbiter`）
- [x] `scripts\cutover-to-v2.ps1` 干跑 exit 0（v1 pid=34564、mode=reserved、tasks=43、**leases=0**）
- [x] P2（环境）`netbird-ui.exe`「会话即将过期」提权对话框占前台导致鼠标送不进 webview
  —— **13:1x 已自行消失**，真机手势验证全部补完（move / resize / 横向换天 / 编辑面板 / 配色）。

### 2026-12-01 13:45（分支 B review 遗留，已核销）
- [x] P2 `cmd/desktop/frontend/dist/index.html` 旧 `render()`（约 406–430 行，提交 8e86838 引入，非分支 B）
  任务标题/原因/资源名/`data-*` 裸插值 `innerHTML` —— **13:45 已修**：script 1 提了全局 `escHtml()`，
  `render()` 里 10 处插值全部套上，script 2 的 `esc` 改为复用它（同一实现，不留两份）。
  验证：裸插值 0 处、`escHtml` 出现 12 次、两段 script 均过 `node --check`、起壳截图三张表正常渲染。

### 2026-12-01 13:30（非谷时轻检查）
- [ ] P2 `D:\AI\task-arbiter\wrap-task.ps1`（日志）+ `logs\wrap-20261201.log:93-108` — 12:16:44–45
  `M7A-Relic`/`ZZZ-Stop`/`MuMu-Close` 连续 fail-open，37 秒后 12:17:22 重试成功；日志只写任务名、
  不记 `-BaseUrl`，无法判断是 v1 真空窗还是演练实例（8790）没起 — 证据：三条 WARN 后均跟
  `DryRun：跳过目标脚本`；重试拿到的 `task-52024b27`/`task-1e1186cf`/`task-91bc29aa` 不在
  `GET 8787/api/state` 的 43 条 tasks 里（同分钟真实任务 `task-0445fbac` 在列，来自 12:26:54）；
  `wrap-task.ps1:39` 默认 8787，但 `:52` 的日志行不含地址。影响：本次三条都是 DryRun、无实际占用；
  若空窗落在真任务上会无租约占用保留时段。
  观察（非待修）：8788 影子服务仍在（`TaskArbiterV2` Running，`shadow-writes.log` 12:16:34 后零增长），
  E: 剩 52.3 GB，服务日志无「监听失败」。

### 2026-12-01 14:30（非谷时轻检查）
- [ ] P2 `D:\AI\task-arbiter\logs\deferred-resume-20261201.log` — 每 15 分钟的延期续跑
  **自 13:35:38 起无任何记录**（静默 55 分钟）；同日 11:05–13:35 稳定每 15 分钟一次，
  昨日 15:48–23:50 无 >20 分钟缺口 — 证据：日志末条 13:35:38；`logs\deferred-resume-last.json`
  mtime 停在 11-30 15:49；Task Scheduler 服务 Running、uptime 270h 无重启、无锁文件、
  `deferred\` 队列为空；`Get-ScheduledTask` / `schtasks` / 注册表在沙箱内均被拒，**无法区分是
  「被禁用 / 重复窗口已结束 / 空闲条件不满足」**，谷时请用管理员会话查 `Arbiter-Deferred-Resume`
  的 State 与 LastRunTime。影响：当前队列为空、尚未受实际影响；若任务确实停了，今后被拒的任务
  会静默不续跑（无告警）。
  观察（非待修）：`mode=available` 是 13:50 起「实用英语」away（allowAutomation=true→available，
  见 `docs/API-v1.md:248`）而非保留段失效；8787/8788 `leases=0/expired=0/pending=0`，
  8788 影子存活且 `shadow-writes.log` 仍 999B、`service.log` 无「监听失败」，wrapper 12:27 后无新申请。

### 2026-12-01 14:00（谷时收工，转非谷时）— 18:3x 已全部核销

- [x] P2 `dist\arbiter-0.0.1-dev-cd6af8a-win64.zip` — 便携包停在 `cd6af8a`（构建 13:05:50），
  落后当前 HEAD 9 个提交，缺 16 色配色（`f7b2fcb` 13:15）、`escHtml` 修复（`7896a4e`）、
  指针兜底回退（`0c02b35` 13:44）、重叠标黄 — **18:01 已重打并冒烟（T2）**：
  `dist\arbiter-0.0.1-dev-703591d-win64.zip` 6,850,580 B（18:01:09）、HEAD=`703591d`；
  解压即跑：进程存活 / 窗口标题 `任务仲裁 · task-arbiter` / `data`+`logs` 自动建；
  审计 `git status` 仅 `.overnight/`、`.tmp-gui/`、`.tmp-task.txt` 未跟踪，无源码改动；
  证据 `.overnight/T2-evidence.md`、`PROGRESS.md` 夜间节。
- [x] P2 `cmd\desktop\frontend\dist\index.html` — 指针兜底只剩 `pointercancel`；ALT+TAB、远端桌面抢鼠标、
  窗口失焦时 `drag` 可能粘住（块跟手、松手不落库）— **18:2x 已真机复现并修复（T4）**：
  复现坐实（切回后不按键移动块仍跟手、松手库不变）；修法 `blur` 仅 `drag` 非空 + 700ms +
  `document.hasFocus()` 才 abort、`pointermove` 里 `e.buttons===0` 收尾、`pointercancel` 保留；
  回归：正常拖拽 3 次落库一致、572ms 抢前台期间慢拖 6.5s 仍落库；`calmath.test.js` 断言 60→68；
  合并 `233824d`，详见 `docs/DESKTOP.md` §9.10。**未测**：远端桌面（ToDesk/RustDesk）抢鼠标路径。
- [x] **U1 原生取色器真机验证**（原记为验证任务非缺陷）— **18:0x 已核销（T3）**：
  形态 = WebView2 in-window Chromium 弹窗（独立顶层窗 350×377、失焦即关、只有 RGB 无 hex）；
  实选 `RGB=18/52/86` → 库内周一 `高等代数 10:40-12:15 color='#123456'`，周四同名块 `color=None`
  未牵连，全库仅 1 块有色；截图 `docs/screenshot-desktop-colorpicker.png`（311,580 B，3840×2160）。
  仍未支持：直接输入 hex（弹窗无输入框）。

### 2026-12-01 18:35（通宵收尾：切换后首夜新发现）

来源：T3/T4/T6/T11 与首夜复核；均为「记下不当天修」或超出该任务可改文件范围。核销时保留本条并改 `[x]`。

- [ ] P1 `internal/adapters/probes_windows.go:122`（nvidia-smi）、`:180`（tasklist）— 桌面壳 `tick()`
  每 5 秒拉这两个控制台子进程，父进程是 GUI、子进程不隐藏 → **每次都弹窗并抢前台 477–582ms**
  （25 秒内 5 个 episode，t≈2.8/8.1/13.1/18.1/23.0s）— 证据：`docs/DESKTOP.md` §9.10 实测表；
  影响所有 GUI 自动化（拖拽/打字每隔几秒被打断），T4 的「700ms 延迟」就是为绕它。
  修法：`exec.CommandContext` 加 `SysProcAttr: &syscall.SysProcAttr{HideWindow: true}`
  （或 `CREATE_NO_WINDOW`）；改后需回归拖拽与 `StateSnapshot` 进程探测。**T4 不可改 internal/**。
- [ ] P2 `scripts\rehearse-wrap.ps1` — 干跑 exit 1 的原因是 **8788 演练实例没起**（当前 8788 无监听）；
  T6 复核改前基线同样 exit 1 → 非回归 — 证据：T6 ledger「已知 NIT」；本夜 `Get-NetTCPConnection -LocalPort 8788` 计数 0。
  下一步：起 8788 演练实例后跑一次，把「需 8788」写进脚本头注释/`docs/DEV-WORKFLOW.md`。
- [ ] P2 `scripts\check-bom.ps1:17` — `Get-ChildItem -Filter '*.ps1'` 只扫 `.ps1`，**不覆盖**今晚新增的
  `scripts\ArbiterTools.psm1/.psd1`（两者实际带 BOM，本次 check-bom 输出 OK 并不代表查过它们）
  — 证据：脚本第 17 行 + 本夜字节复核（两文件首字节均为 `EF BB BF`）。
  建议扩成 `*.ps1,*.psm1,*.psd1`（保持输出兼容），并补一条自测。
- [ ] P2 `cmd\desktop\build\bin\arbiter.exe` — 可执行文件**自身无版本资源**
  （`(Get-Item).VersionInfo.FileVersion` 为空），`FileVersion=0.0.1` 只存在于安装包；
  用户实装后看 exe 属性「详细信息」看不到版本 — 证据：本夜复核输出 + NSIS 安装包
  `FileDescription=arbiter Installer / FileVersion=0.0.1`。修法：Wails 构建加 versioninfo
  （`build/windows` 资源模板 / `wails.json`），或至少在分发说明里注明。
- [ ] P2 安装版默认是**自己的空库** — 安装版数据落 `%LOCALAPPDATA%\arbiter\data\arbiter.db`，
  看不到 8787 生产库（44→46 任务、16 块课表），用户打开会误以为「数据没了」— 证据：
  `PROGRESS.md` 17:5x 段、T11 实装验收。当前规避：`set ARBITER_DB=E:\task-arbiter-v2\data\arbiter.db`
  （只读查看场景）；产品侧可加「连接现有库」设置或启动提示。
