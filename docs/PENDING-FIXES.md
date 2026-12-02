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

- [x] P1 `internal/adapters/probes_windows.go:122`（nvidia-smi）、`:180`（tasklist）— 桌面壳 `tick()`
  每 5 秒拉这两个控制台子进程，父进程是 GUI、子进程不隐藏 → **每次都弹窗并抢前台 477–582ms**
  （25 秒内 5 个 episode，t≈2.8/8.1/13.1/18.1/23.0s）— 证据：`docs/DESKTOP.md` §9.10 实测表；
  影响所有 GUI 自动化（拖拽/打字每隔几秒被打断），T4 的「700ms 延迟」就是为绕它。
  修法：`exec.CommandContext` 加 `SysProcAttr: &syscall.SysProcAttr{HideWindow: true}`
  （或 `CREATE_NO_WINDOW`）；改后需回归拖拽与 `StateSnapshot` 进程探测。**T4 不可改 internal/**。
  **19:0x 已修（FIX1，19:04 复跑）**：抽 `runHidden(ctx, name, args...)` helper 给两处共用，
  `SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}`（SW_HIDE + 子进程根本不分配控制台），
  避免漏改。`go vet`/`go test ./internal/adapters` 仍绿。
  **真机 A/B 证据**（同一脚本：起重建后的壳 22s，每 50ms 采样 `GetForegroundWindow` + 窗口类）：
  - 改前（临时去掉隐藏重建的对照 exe）：**17 次前台切换 / 48 个 `ConsoleWindowClass` 采样**，严格 5 秒周期
    （tasklist t≈0.46、5.18；nvidia-smi t≈10.29、15.29、20.33；tasklist 紧随其后 10.41、15.42、20.39；
    每次约 0.5s，与前次 477–582ms 一致）；
  - 改后（`cmd/desktop/build/bin/arbiter.exe`，`ARBITER_DB`=生产库的临时副本）：22s / 348 采样内**只有启动时
    2 次切换**（DeepSeek Harness → 壳窗口），`ConsoleWindowClass` 采样 **0 次**；conhost+cmd 进程数无周期波动。
  前端 700ms `blur` 延迟保留（真实失焦仍需要），已同步 `docs/DESKTOP.md` §9.10 的「遗留」段。
- [ ] P2 `scripts\rehearse-wrap.ps1` — 干跑 exit 1 的原因是 **8788 演练实例没起**（当前 8788 无监听）；
  T6 复核改前基线同样 exit 1 → 非回归 — 证据：T6 ledger「已知 NIT」；本夜 `Get-NetTCPConnection -LocalPort 8788` 计数 0。
  下一步：起 8788 演练实例后跑一次，把「需 8788」写进脚本头注释/`docs/DEV-WORKFLOW.md`。
- [x] P2 `scripts\check-bom.ps1:17` — `Get-ChildItem -Filter '*.ps1'` 只扫 `.ps1`，**不覆盖**今晚新增的
  `scripts\ArbiterTools.psm1/.psd1`（两者实际带 BOM，本次 check-bom 输出 OK 并不代表查过它们）
  — 证据：脚本第 17 行 + 本夜字节复核（两文件首字节均为 `EF BB BF`）。
  建议扩成 `*.ps1,*.psm1,*.psd1`（保持输出兼容），并补一条自测。
  **19:0x 已修（FIX1）**：扫描改为
  `$files = Get-ChildItem $root -Recurse -File | Where-Object { $patterns -contains ('*' + $_.Extension) }`
  （`$patterns = @('*.ps1','*.psm1','*.psd1')`），BOM 与 PS5.1 语法校验对三类一视同仁；
  输出文案与退出码语义不变（OK/FAIL 行、`0`/`1`）。
  **自测**：临时造两个无 BOM 的 `_selftest_no_bom.psm1/.psd1` → 输出两条 `FAIL` + `共 2 个脚本有问题`、exit 1；
  删掉后 `OK 所有 .ps1/.psm1/.psd1 都带 BOM 且语法正确`、exit 0（`ArbiterTools.psm1`/`.psd1` 现在真的被扫到，
  且 `.psd1` 能被 `ParseFile` 正常解析）。顺带：改这个文件时 edit 工具又把 BOM 写丢了，
  已用 `[IO.File]::WriteAllBytes` 补回并复核首三字节 `EF BB BF`（正好印证脚本存在的意义）。
- [x] P2 `cmd\desktop\build\bin\arbiter.exe` — 可执行文件**自身无版本资源**
  （`(Get-Item).VersionInfo.FileVersion` 为空），`FileVersion=0.0.1` 只存在于安装包；
  用户实装后看 exe 属性「详细信息」看不到版本 — 证据：本夜复核输出 + NSIS 安装包
  `FileDescription=arbiter Installer / FileVersion=0.0.1`。修法：Wails 构建加 versioninfo
  （`build/windows` 资源模板 / `wails.json`），或至少在分发说明里注明。
  **19:0x 已修（FIX1，不是文档限制）**：先读 Wails v2.17.1 源码确认链路——
  `wails build` 默认 `Package=true` → `compileResources` 读 `build/windows/info.json` + `wails.json` 的 `info`
  做模板替换 → 写 `arbiter-res.syso` → 编译时链接。再用 P/Invoke 直接读 exe 资源，确认
  `VarFileInfo\Translation`、`StringFileInfo` **本来就在**（Shell 属性页能看到 版权/公司/文件说明）。
  真正缺口是**模板不完整**：原 `info.json` 只有 `fixed.file_version`，缺 `fixed.product_version` 和
  `FileVersion` / `ProductVersion` 两个字符串键 → `.VersionInfo.FileVersion` 等读不到。
  已补这两处（语言键沿用原 `0000`；实测 `0000` 与 `0409` 结果无差别，未额外改语言）。
  **验证**：`wails build` / `wails build -s` 后
  `(Get-Item cmd\desktop\build\bin\arbiter.exe).VersionInfo` →
  `FileVersion=0.0.1`、`ProductVersion=0.0.1`、`ProductName=arbiter`、`FileDescription=arbiter`、
  `CompanyName=wangzimu2007`、`LegalCopyright=MIT`；`FileVersionRaw=0.0.1.0` / `ProductVersionRaw=0.0.1.0`；
  连建 3 次结果一致；Shell 属性页 `版权=MIT / 公司=wangzimu2007 / 文件说明=arbiter` 此前就有，
  这次 `FileVersion` 也补上了。诚实备注：修复前 .NET 的 `FileVersionInfo` 连其它字符串也一并读空
  （Win32 `VerQueryValue` 与 Shell 却能读到部分），补键后全部恢复；.NET 这一具体行为的内部机制没有深究，
  只把「实测缺哪几个键/补哪几个键」钉住（A/B 各 3 次构建验证）。
- [x] P2 安装版默认是**自己的空库** — 安装版数据落 `%LOCALAPPDATA%\arbiter\data\arbiter.db`，
  看不到 8787 生产库（44→46 任务、16 块课表），用户打开会误以为「数据没了」— 证据：
  `PROGRESS.md` 17:5x 段、T11 实装验收。当前规避：`set ARBITER_DB=E:\task-arbiter-v2\data\arbiter.db`
  （只读查看场景）；产品侧可加「连接现有库」设置或启动提示。
  **19:0x 已修（FIX1，按「启动提示」方案；默认行为不变、不自动连生产库）**：
  `cmd/desktop/main.go` 把 `dbPath()` 拆成 `dbPathSource() (path, source)`（`source` = env/exe/cwd/user），
  `dbPath()` 保持单值签名包装（`cmd/desktop/dbpath_test.go` 既有 4 条测试不用改、仍绿）；
  `main()` 里 `source == "user"` 时调 `logFallbackDataDir()` → `log.Printf` 一行（GUI 双击时同时写
  `desktop.log`，走已有 `logTray`）：说明数据目录在哪、想看 8787 生产库该设什么、同一时刻别让服务和桌面壳
  同时写同一库。
  **验证**（临时环境：exe 同目录与 CWD 的 `data` 都放成文件使其不可建目录 + `LOCALAPPDATA` 指临时目录，
  `Start-Process -RedirectStandardError` 起壳）捕获到：
  `数据目录回退到 …\local\arbiter\data（exe 同目录与 CWD 均不可写，这是安装版自己的空库）。`
  `若想看 8787 生产库的数据：先设 ARBITER_DB=E:\task-arbiter-v2\data\arbiter.db 再启动；`
  `注意同一时刻别让服务和桌面壳同时写同一个库。`（时间戳 2026/12/01 19:03:09；见 `docs/DESKTOP.md` §10 注 3）
### 2026-12-01 18:50 晚间签到首跑（接线后第一次）观察

- [x] 接线本身**首跑通过**，无需回滚（`wire-signin-evening.ps1 -Rollback` 不用动）。
  证据链：计划任务 `18:40:01` 触发（`wscript.exe` 静默启动，Result=0）→ wrap `18:40:02` 拿到租约
  `lease-a652868b`、`18:45:02`/`18:50:03` 续租成功 → 子进程 `18:50:04` 退出码 0 →
  wrap `18:50:08` `已释放租约，result=signed` → v1 `signinDone={"date":"2026-12-01","windowId":"signin-evening","doneAt":"2026-12-01T18:50:08","ok":true}`、`leases=0`。
- [x] P2 `D:\MuMu\签到准备\signin-window.ps1` — `WINDOW_END` 行里 `failed=True` 与 `SUMMARY failed=0` **同时出现**，
  看起来 `failed` 记的是「车道失败」（FAKER 车道没成、回退 CAMPUS 才签到）而不是「签到失败」，两者共用同一字段，
  排查时会被误读成签到失败。证据：`auto-signin-evening-20261201.log`
  `18:50:00 SUMMARY signed=1 already=0 ready=0 failed=0 none_active=0` 紧跟
  `18:50:01 WINDOW_END cycles=2 signed=True already=False faker=False failed=True`。
  **19:20 已修（FIX1）**：
  - `summary.ready > 0` 不再置失败（预览/可签到不算签到失败）；
  - FAKER 的 `NO_ACTIVE location_activity_not_found` 视为可回退状态，不置 lane 失败；
  - `WINDOW_END` 拆成 `laneFailed=... signinFailed=...`，保留 `failed=` 作为 `signinFailed` 的兼容别名；
  - 通知分支改用 `signinFailed`：有 signed/already 走成功，不再因为车道回退误报“签到失败”；
  - 静态回归：`everFailed` 已清零、`ready` 不再置失败、`NO_ACTIVE` 被识别、两个新字段存在、BOM 保留、PowerShell 语法 0 错误。
  - 备份：`signin-window.ps1.bak-20261201-191842` ~ `191849`。
- [ ] P2 登记表 `Signin-Evening` 的 `durationMin=5` 偏小 — 首跑实测 **605.7 秒（约 10.1 分钟）**，
  按 `ceil(max × 1.2)` 应给 **13 分钟**。当前不影响（wrap 每 300 秒续租，TTL 35 分钟兜得住），
  且校准写回要求 ≥3 个样本，现有 1 个。证据：`wrap-20261201.log` `18:50:08 [Signin-Evening] 执行结束 退出码=0 耗时=605.7秒`。
  处理：等积累到 3 次再跑 `scripts\calibrate-durations.ps1 -Apply`。

### 2026-12-01 19:3x 模块化批次 2 收尾

- [x] P2 `scripts/ab_compare.py` 原先**硬编码 `bin\arbiter.exe`**，build 过期时 AB 只验证旧二进制
  （重构白做也看不出来）— 证据：做批次 2 终验时 `E:\task-arbiter-v2\bin\arbiter.exe` 最后构建时间是
  **2026-12-01 12:32:32**，而当天 **19:09–19:24 已有 4 次 `internal/**` 重构提交**（第①–④步）；若沿用默认路径，
  「46 项 0 差异」证明的只是那个旧二进制，新代码等于没验。
  **已修 `d2ead44`**：`scripts/ab_compare.py:23-25`
  `V2_EXE = pathlib.Path(os.environ.get("ARBITER_V2_EXE") or r"E:\task-arbiter-v2\bin\arbiter.exe")`
  —— 默认行为不变（仍指 `bin\arbiter.exe`），可显式指向刚构建的 exe。
  **验证**：2026-12-01 19:3x 起 5 次 AB（批次 2 第①–④步复核 + 第⑤步终验）全部用
  `ARBITER_V2_EXE` 指向**本次新构建**的临时 exe，均 **46 项 0 差异**、exit 0；
  生产 `bin\arbiter.exe` 按红线未重建（12:32 那个还在跑 8787）。

### 2026-12-01 19:51（桌面端服务模式）

- [x] P2 安装版默认是**自己的空库**，看不到 8787 生产数据 —— 已修：桌面端启动先探 8787，
      可达则全程 HTTP（服务模式，不打开本地库），不可达回退本地库；日志写「数据源=本机服务/本地库」。
      真机验证：安装版 pid 53800，日志「19:51:10 数据源=本机服务 http://127.0.0.1:8787」，本地空库未被写。
- [x] P2 `wails build` 期间 stderr 打印会打断 `package.ps1` —— 已修：桌面端启动日志只写 `desktop.log`，
      不写 stderr（`log.Print` 全部移除，仅保留 `logTray`）。

## 2026-12-02 02:0x 夜间新增

- **桌面端缺单实例锁**：手动启动 + 部署自动拉起会产生两个桌面实例/两个托盘图标（本次夜间部署后出现）。建议加单实例互斥（命名 Mutex 或 CreateMutex），第二个实例唤醒已有窗口后退出。
- `docs/screenshot-*.png` 多为 harness 重新生成；提交时已还原旧图避免无意义二进制 diff，后续可考虑把截图产物加入 .gitignore 或改为按需生成。

### 2026-12-02 02:5x（T21 抢占阶段 1 落地，遗留观察）

- [ ] P1 阶段 1 宽限 180s 仍不足以让 v1 `wrap-task.ps1` 进入安全点：该脚本 `YieldPollSec=60`，只能在**本轮子进程结束**后才 `result=yielded`，所以运行 >180s 的任务仍会先撞超时转人工；自动让路只对能在 180s 内结束的短任务有效。文档不要把它写成自动成功路径。\n- [ ] P1 阶段 1 **不杀进程**，但 `wrap-task.ps1` 收到让路后仍是「标记后等本轮子进程结束再以
  `result=yielded` 释放」（v1 脚本原文），所以被让路的任务**这一轮其实已经跑完**；服务端按契约
  把它判成 `preempted` 并重新排队 → 下次会再跑一遍。对「跑完即止」的单次任务（如 Daily-All）
  会多跑一轮。等 T22 做进程树上报 + 强制终止后，`yielded` 才真正表示「中断」。
  现有缓解：冷却期 120s 起 + 指数退避、累计 3 次让路转人工（`needsManual`），不会无限重跑。
- [ ] P2 桌面 UI 还没有 `preempted` 展示与「恢复」按钮：本轮只落了 API/`/api/state`/桌面绑定
  （`state.preempted`、`task.interrupt`、`App.ResumeTask`）；T22 做快照恢复 UI 时一起补，
  并同步前端 i18n 与 harness 场景。
  **T22 已完成**：`cmd/desktop/frontend/dist/index.html` 新增「让路中断」折叠区（快照 + 恢复）、
  租约行「强制终止」入口与二次确认；`preempt.test.js` + harness 场景 `t22-preempt` 覆盖。
- [ ] P2 状态机由「60s 定时器 + 每次 acquire 顺手推进」驱动，最坏多等约 60s；验收测试用注入时钟
  覆盖，不依赖真实等待，故非缺陷、仅记录口径。
- [ ] P3 MCP 工具（`cmd/arbiter-mcp`）未新增 resume / preempted 相关工具；需要时再加，不影响 HTTP 契约。
- [ ] P2 后台 ticker 写入的抢占事件 actor 固定 `"arbiter"`；审计页「类型」下拉暂未加「抢占」筛选
  （未知 kind 原样显示，不影响查询/分页）。
- [ ] P3 `scripts/ab_compare.py` 本轮未复跑（需 v1 8787 + v2 临时端口同时在跑）：T21 只在
  「让路/冲突」路径新增行为，A/B 46 步不触发让路，且正常任务的响应字段均 `omitempty`
  不变；合并门禁时建议由 lead 复跑一次确认 46/0。

### 2026-12-02 03:2x（T22 抢占阶段 2 落地，已知取舍）

- [ ] P1 **v1 原版 `wrap-task.ps1` 未接进程树上报**（脚本在外部 v1 目录、本任务只读参考，不改）。
  T22 提供的是 API（`POST /api/processes`，只上报根 PID + 启动时间，子树由服务端枚举）+
  上报脚本 `scripts/report-process-tree.ps1`；在接入层调用它之前，生产租约没有
  `processReport`，强制终止会按设计返回 `no_process_report`（fail-closed：无法确认归属就不杀）。
  接入后 v1 wrapper 的「yielded 其实等子进程跑完」语义才会真正变成「中断」。
- [ ] P2 **强制终止是硬杀（TerminateProcess）**，没有优雅关闭/保存提示；未保存进度会丢。
  这是 P-1 人工二次确认换来的能力，不提供自动调用：任何非 P-1 请求方都会被 `not_p1` 拒绝。
- [ ] P2 进程枚举（全量 Toolhelp 快照，上限 500ms）在**状态锁之外**执行，避免阻塞 /api/state；
  终止后重新持锁落库。并发窗口里若持有者已自行释放/完成，接口按**状态迁移 CAS**返回
  `{superseded:true,status:"done",...}`（200）：不改任务终态、不清 needsManual、不写 interrupt，
  只写 `task_force_kill_superseded` 审计（review P1-1 修复后的语义；旧的 alreadyReleased 已废弃）。
- [ ] P2 部分/全部终止失败会标 `needsManual` 并**保留租约**（资源可能仍被占），需要人工重试；
  目前没有自动重试，也没有「只杀子进程」的降级路径（宁可不动也不杀一半）。
- [ ] P2 桌面 UI 的「强制终止」入口只出现在**租约行**（running + 让路超时 + P-1 + 已上报）：
  已经进入 `preempted` 的任务只提供「恢复」，不再提供强杀（快照里可能还有历史进程信息，
  但那是过去式，不据此再杀一次）。
- [ ] P3 保护名单匹配只看**进程名**（`Win32_Process.Name`），镜像路径匹配只在外部占用检测里用；
  RustDesk/ToDesk/Tailscale 的进程名包含特征足够，但自定义只匹配路径的条目在这里不会生效。
- [ ] P3 MCP 工具（`cmd/arbiter-mcp`）未新增进程树上报/强制终止工具；HTTP 契约已够桌面端与脚本用，
  需要时再加。
- [ ] P3 `scripts/report-process-tree.ps1` 依赖 `Get-CimInstance`（WMI）：WMI 不可用时只 WARN、
  不上报（fail-open），强制终止自然被拒绝。脚本带 UTF-8 BOM；改动后必须重新加 BOM，
  否则 PowerShell 5.1 会按 ANSI 读、中文注释直接语法错误。
- [ ] P3 `scripts/ab_compare.py` 未复跑（同 T21）：T22 只在让路/强杀路径加行为，A/B 46 步不触发；
  正常任务的响应字段都是 `omitempty`，合并门禁仍建议 lead 复跑 46/0。

### 2026-12-02 04:1x（T24 规则引擎 + 任务队列 DAG 落地，遗留观察）

> 2026-12-02 04:2x review 后更新：P1 ticker 已接线（`cmd/arbiter` 经 lead 批准加入 T24 写范围）；
> P2 规则让路请求失效、`rule_notify` 通知映射、P3 cooldown/DAG ready/文档包名均已修。

- [x] P1 规则引擎的 60s 全局 ticker **已接线**（review 后修复）：
  `cmd/arbiter/main.go` 的 `startExpiryLoop(db, probes)` 每 60s 调 `advanceRulesTick`，
  先 `db.HasEnabledRules()`（只查 rules 表）判断要不要采样探针；无 probe 实现时探针类规则
  fail-closed、time/event 规则仍照常评估（event 由请求路径携带）。测试：
  `cmd/arbiter/rules_tick_test.go`。
- [x] P2 规则发起的让路请求 **不再永久有效**（review 后修复）：`preempt.YieldRequesterLive`
  对 `rule:<id>` 查 `st.Rules`，规则删除/停用 → 请求按孤儿清掉（不标超时/needsManual）。
  测试：`internal/preempt` 的 `TestRuleYieldRequestLifecycle`、`internal/api` 的
  `TestRuleYieldRequestInvalidated`。
- [x] P2 `rule_notify` **已接入通知中心**（review 后修复）：`dist/index.html` 的
  `NOTIFY_AUDIT_KEYS` / `notifyAuditParams` + 中英文案；默认只进列表、不弹系统 toast/微信
  （避免规则每轮触发打扰，要外部通道把 kind 加进 `NOTIFY_IMPORTANT_KINDS`）。
  测试：`node cmd/desktop/frontend/notify.test.js`（163 断言）。
- [x] P3 cooldown=0 口径统一（review 后修复）：所有触发类型都做「同一分钟最多一次」的
  分钟级去抖（幂等；acquire 每分钟可能推进多次），不是「每次推进都触发」。
- [x] P3 `GET /api/dag` 的 `ready` 收紧（review 后修复）：只在「依赖满足 + 状态 approved」
  为 true；pending/running/done/preempted 都不算，`state` 增加对应的可读取值。
- [x] P3 文档包名漂移（`internal/rules` → `internal/ruleengine`）已清理。
- [ ] P2 桌面 UI 没有规则编辑页 / DAG 视图：本轮只落 API + 桌面绑定
  （ListRules/SaveRule/DeleteRule/ToggleRule/RunRules/GetDAG/SetTaskDeps）；
  前端页面与 i18n 未做（未知 kind 原样显示，不影响查询）。
- [ ] P2 `Task.status=failed` 是新增终态：失败任务没有「重置重跑」端点
  （可改依赖/重建，或人工 `POST /api/tasks/resume` 只清 needsManual；不会自动复活）。
- [ ] P3 `verifyCmd`（cmd/arbiter）没打印 rules 数量；低风险，可顺手补。
- [ ] P3 MCP（`cmd/arbiter-mcp`）未新增 rules/dag 工具；HTTP 契约已就绪。
- [ ] P3 A/B 未复跑：无规则、无 DAG 字段的任务响应字节不变（T24 字段只在启用重试策略时
  出现，release 的 `status` 也只在 retryOut != nil 时加）。建议合并门禁由 lead 复跑 46/0。
- [ ] 备注：lead 已批准把 `cmd/arbiter/` 与 `docs/` 加入 T24 写范围（ticker 与文档同步需要）。

- [ ] P3 T24 规则 ticker 仅在 cmd/arbiter 服务进程运行；桌面 pureLocal=true 本地库模式没有 60s 循环，纯时间/探针规则只会在 acquire/release//api/rules/run 时评估。当前生产是服务+桌面模式，不影响验收；若以后纯本地部署，需要补桌面侧 ticker。

## 2026-12-02 08:4x T22（P-1 强杀）review 结论 —— 两条 P1 已修（T22-fix）

独立 review 曾拦下两个 P1（分支 `overnight/T22-lead` 的 WIP 提交保留，worktree 已清理），
现已在分支 `overnight/T22-fix` 上修完并复跑门禁：

1. [x] **并发/重试强杀会覆盖成功结果** —— 已修：状态迁移改用 CAS。
   - 修法：`internal/preempt/force.go` 新增 `CheckForceKillCAS`（判据：任务仍 `running`
     且 `task.leaseId == 发起强杀时的 leaseId` 才允许迁移；已成功强杀过 → Already 幂等；
     同一 lease 已记录逐 PID 相同的失败结果 → Duplicate；其余终态/换租约 → Superseded）。
     `ApplyForceKill` / `MarkForceKillFailed` 入口都先过 CAS；API 层
     `internal/api/tasks/processes.go` 在锁内重新读任务、按判定分派：Superseded 只写
     `task_force_kill_superseded` 审计、返回 200 `{ok:false,superseded:true,status}`，
     **不改任务状态/不清 needsManual/不写 interrupt**；Duplicate/Already 返回 200
     `{alreadyApplied:true,alreadyKilled:true,status}` 且只写 `task_force_kill_duplicate`；
     成功/失败迁移完成后在同一锁内重新读任务，响应 `status`/`task` 用真实终态。
   - 测试：`internal/preempt/process_test.go::TestCheckForceKillCAS`、
     `TestApplyForceKillCASRefusesTerminal`、`TestMarkForceKillFailed`（done 不标 needsManual）；
     `internal/api/forcekill_test.go::TestForceKillSupersededByRelease`、
     `TestForceKillFailedPathCAS`、`TestForceKillSuccessPreemptsAndRequeues`（重复请求
     alreadyApplied + 审计只写一次）。
2. [x] **`/api/processes` 可被只读客户端伪造进程树** —— 已修：服务端自行枚举 + 移出白名单。
   - 修法：`internal/preempt/process.go` 新增 `BuildProcessTree`（按 PPID 从真实快照重建
     子树，最多 500 个子进程、超出截断标记，防环/防重复）；`POST /api/processes` 只信
     `rootPid` + `rootStartedAt`（必填），客户端 `children` 保留兼容但一律忽略并在响应里
     用 `childrenSource:"server"` / `ignoredChildren` 注明；root 校验：必须存在、实测启动
     时间与上报差 ≤2s（`root_mismatch`）、且落在租约窗口 `[acquiredAt-5s, now]` 内
     （`root_too_old`）；存储的 `processReport.source` 固定 `"server"`。强制终止只读服务端
     树，来源不是 `server` 或无报告 → 409 `no_process_report`（fail-closed）。
     `/api/processes` 已从 `internal/apibase/access.go` 的 `readonlyPostPaths` 删除，
     readonly 档调用 403 `read_only`；`docs/API-v1.md`、`docs/AUDIT-LOG.md` 已同步。
   - 测试：`internal/preempt/process_test.go::TestBuildProcessTree`；
     `internal/api/forcekill_test.go::TestProcessReportEndpoint`（伪造 children 不进存储）、
     `TestProcessReportRootValidation`（root 不存在/时间不符/早于租约窗口）、
     `TestProcessReportTruncatesHugeTree`（500 截断）、`TestForceKillUsesServerTree`
     （终止列表来自服务端枚举、伪造 PID 不杀）、`TestForceKillRejectsNonServerReport`；
     `internal/apibase/access_test.go::TestReadOnlyMode`（该端点改为 403 read_only）。

实现分支：`overnight/T22-fix`（含 T22 WIP + 当前 main 的 T24/T25 合并）。合并门禁见
`docs/API-v1.md` 两个端点小节与上表测试名。
