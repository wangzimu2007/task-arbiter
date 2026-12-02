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
- [ ] P2 状态机由「60s 定时器 + 每次 acquire 顺手推进」驱动，最坏多等约 60s；验收测试用注入时钟
  覆盖，不依赖真实等待，故非缺陷、仅记录口径。
- [ ] P3 MCP 工具（`cmd/arbiter-mcp`）未新增 resume / preempted 相关工具；需要时再加，不影响 HTTP 契约。
- [ ] P2 后台 ticker 写入的抢占事件 actor 固定 `"arbiter"`；审计页「类型」下拉暂未加「抢占」筛选
  （未知 kind 原样显示，不影响查询/分页）。
- [ ] P3 `scripts/ab_compare.py` 本轮未复跑（需 v1 8787 + v2 临时端口同时在跑）：T21 只在
  「让路/冲突」路径新增行为，A/B 46 步不触发让路，且正常任务的响应字段均 `omitempty`
  不变；合并门禁时建议由 lead 复跑一次确认 46/0。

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
- [x] P3 A/B 未复跑（**已核销**：08:50 早间门禁复跑 **46/0**，见 `064f933`）：无规则、无 DAG 字段的任务响应字节不变（T24 字段只在启用重试策略时
  出现，release 的 `status` 也只在 retryOut != nil 时加）。建议合并门禁由 lead 复跑 46/0。
- [ ] 备注：lead 已批准把 `cmd/arbiter/` 与 `docs/` 加入 T24 写范围（ticker 与文档同步需要）。

- [ ] P3 T24 规则 ticker 仅在 cmd/arbiter 服务进程运行；桌面 pureLocal=true 本地库模式没有 60s 循环，纯时间/探针规则只会在 acquire/release//api/rules/run 时评估。当前生产是服务+桌面模式，不影响验收；若以后纯本地部署，需要补桌面侧 ticker。

## 2026-12-02 08:4x T22（P-1 强杀）review 结论 —— 未合并

独立 review 拦下两个 P1（分支 `overnight/T22-lead` 的 WIP 提交保留，worktree 已清理）：

1. **并发/重试强杀会覆盖成功结果**：强杀流程与任务完成状态存在竞态；重试期间可能把已经成功/完成的记录改写回 `preempted` / `needsManual`。修法：状态迁移加 CAS（仅从运行中/让路中迁移），强杀结果只写一次，并在返回前复核任务终态。
2. **`/api/processes` 可被只读客户端伪造进程树**：接口接受客户端上报的 PID 树，写白名单让 readonly 也能调；一个被攻破/出错的调用方可以上报无关进程的 PID → 强杀误杀。修法：服务端自行枚举进程树（只接受根 PID + 服务端校验父子关系），上报轨迹仅作参考；同时把该端点移出 readonly 白名单。

实现分支：`overnight/T22-lead`（WIP commit，勿合并）。补齐上面两点 + 回归测试后才可进主树。

## 2026-12-02 09:00（谷时收工，只记录不动手）

- [ ] **P1 线上部署落后**：`bin\arbiter.exe` 01:57:17、`%LOCALAPPDATA%\Programs\arbiter\arbiter.exe`
  01:57:08、`/api/health` pid=58024，而 T21（02:27）/ T24（04:26）/ T25（05:25）已合并 ——
  只读探测 `/api/rules`、`/api/dag`、`/api/ics` 均 **404**。下一步：谷时跑 `scripts\deploy.ps1`
  （自带空闲闸），部署后复测三条端点与 pid。详见 `PROGRESS.md` 09:00 段 U1。
- [ ] **P2 T22-fix worktree 正在被另一会话修改（勿清理、勿合并）**：8 个未提交改动
  （`internal/preempt/force.go`、`process.go`、`internal/api/tasks/processes.go`、
  `internal/apibase/access.go` + 4 个测试）；分支 `overnight/T22-fix` 的 `3da9ded`（08:54）
  只做了「合并 main、解 5 处冲突」，未跑门禁、P1 也没修。等会话提交后再按 review 清单验收。
- 观察：`git rev-list --count origin/main..main` = **0**（`origin/main` 与 `main` 同为 `064f933`），
  `HANDOFF.md` 08:50 段「102 个提交未 push」已过时，本轮已就地更正。

## 2026-12-02 09:1x T22 修复版独立 review：REJECT（仍未合并）

修复版分支 `overnight/T22-fix`（未提交工作区）经独立 review 复核：

**P1-1 已关闭**：CAS 判据（同 leaseId + status=running）、同一把状态锁内 Load→CAS→迁移→Save→重读、release 同锁插入时判 Superseded、失败路径同样 CAS、幂等。剩余 P2/P3：Duplicate 响应把「此前失败」也返回 ok:true/alreadyKilled:true（语义误导）；重复请求每次写一条 duplicate 审计；清 NeedsManual 未核对原因归属；缺杀进程期间任务被删除的边角测试。

**P1-2 未关闭（核心安全目标未达成）**：
- 实测：readonly 档 POST /api/processes 403，但**加伪造 `X-Arbiter-Client: desktop` 头即 200**，可把与租约无关的临时进程写成该租约的 `processReport(source=server)`。header 无认证，只是名义边界。
- `/api/processes` 无「调用方↔租约」绑定：无 per-lease nonce，任何人可覆盖他人租约报告；`GET /api/state` 即可拿到 taskId/leaseId。
- `holderPid` 是死代码（acquire 不记录、脚本不上报），`PlanForceKill(wrapperPID=0)` 时 `isDescendantOf` 恒真。
- 自助链（实测）：readonly 白名单放行 `POST /api/tasks` 可建 `priority=P-1`、`POST /api/tasks/priority` 可把任务钉成 P-1；P-1 触发 yield → 180s 后伪造 desktop 头 `POST /api/preempt/force-kill` → 强杀伪造 root 的整棵子树。**任意本机程序 ≈3–4 分钟可强杀某 running 租约开始后启动的任意进程树**（仅保护名单/系统进程可挡）。

**必须修复项（reviewer 给出）**：
1. per-lease `reportToken`（32B random，服务端只存 hash，acquire 时下发，上报必须携带且只能用于该 lease）
2. root 归属可验证：acquire 记录调用方 PID（`GetExtendedTcpTable` 反查），`/api/processes` 与 `PlanForceKill` 要求 `wrapperPID>0` 且 root 是其本身/后代
3. 桌面豁免改为不可伪造 capability（桌面壳启动生成随机头值，仅内存、不落盘）
4. P-1 不能自助：`POST /api/tasks` 的 `priority=P-1` 与 `POST /api/tasks/priority` 的 `pinned=P-1` 移出 readonly 白名单/要求桌面 actor
5. Duplicate 响应区分「此前成功/此前失败」，失败重复返回 `ok:false/needsManual:true`，补 API 级测试
6. 文档纠正：PENDING-FIXES 的「P1-2 已修」名实不符；API-v1/PRIORITY 补 root 由调用方指定 + 时间窗的实际威胁模型与 holderPid 休眠说明

结论：**T22 阶段 2（强制终止）不得上线**；分支 `overnight/T22-fix` 保留（未提交工作区），或按上述 6 项加固后重审。阶段 1（让路/宽限/快照/恢复）已在主树，不受影响。

## 2026-12-02 10:5x 安全审计 P0 项修复（T36 脱敏 + T37 ACL）

> 修复分支 `overnight/sec-redact`（基于 main `f4e56cc`）。只解 P0-1/P0-2/P0-3，
> 备份库/导出加密（T38）与 capability/DPAPI 加固不在本轮。

- [x] **P0-1 敏感字段随 API/审计/导出泄漏已修（T36）**
  原问题：`core.Settings.NotifyWechatURL`（Server酱 key）随 `/api/state` 的
  `"settings"` 泄漏给只读 AI/MCP/局域网令牌持有者；`settings_updated` 审计把
  from→to 原值写进 events，`/api/audit` 与导出 zip 都会带出去。
  修复：`core.RedactSettings`（`internal/core/redact.go`）—— 所有返回 settings 的
  端点（`/api/state`、`POST /api/settings`）统一走脱敏副本：`notifyWechatURL` 不返回，
  只给 `notifyWechatConfigured` + `notifyWechatHint`（主机 + key 末 4 位）。`settingsDiff` 对
  `core.SensitiveSettingFields` 里的字段只记 `{field,secret:true,changed:true}`，不写
  from/to。导出 zip 的 `settings.json` 用脱敏版；`events.json` 与 `GET /api/audit`
  对历史事件按字段名做防御性清洗（`[REDACTED]`）。写入语义（三态）：不传/null=保持、
  非空新值=更换、`notifyWechatClear:true`=清除；**只传空串不再清除**（混版本保护：
  旧桌面端整份回传空串不会抹配置）。MCP `settings_get` 对 `notifyWechatURL` 再剥一层兜底。
  测试：`internal/api/redact_test.go`（TestStateRedactsWechatURL /
  TestPostSettingsResponseRedacted / TestSettingsSecretUpdateSemantics /
  TestSettingsAuditRedactsSecret / TestAuditRedactsLegacyEvent）、
  `internal/api/admin/settings_diff_test.go`、`internal/backup` 的
  `TestExportRedactsSecrets`。
  后端 + 桌面设置页均已适配（读回脱敏 / 写时才发 / 显式清除传 clear 标志）；harness settings 场景与 notify.test.js 覆盖。
  **T36 补（review 阻塞项）**：脱敏后桌面端读不到 URL → 微信推送被打哑。新增服务端代发
  `POST /api/notify/wechat`（本机 + 桌面身份 + 每分钟 ≤6 条限流；服务端读 DB 真实 URL 发送，
  响应/日志不含 URL），桌面 `App.WechatPush` 改为转发；测试：真 `api.Server` + 假 TLS 推送
  服务的集成测试（断言服务端真实 POST）、端点级 skip/403/429 测试。
  遗留：备份 DB 文件本身仍含密钥（不改库结构无法脱敏）—— 见 docs/BACKUP.md §3，
  **T38 做加密导出**。

- [x] **P0-2 运行目录 ACL 过宽已修（脚本 T37，范围已补齐）**
  原问题：`E:\task-arbiter-v2\data`、`arbiter.db`、以及 `bin\arbiter.exe` 对
  `Authenticated Users` 有 M → 任意本机用户可改库/删库/篡改审计/替换凭据文件；
  更严重的是 **bin 可被替换**（服务以 LocalSystem 跑它 = 本机用户可拿 SYSTEM）。
  修复：`scripts/harden-data-acl.ps1`（UTF-8 BOM / PS5.1；`-DryRun` / `-DataDir` /
  `-Log` / `-IncludeRepoRoot`）：
  - 目录范围：`data` / `data\logs` / `data\backups` / `data\exports` + 工作目录 `bin\` / `logs\`
    断继承 + `SYSTEM F` + `Administrators F` + `Users RX`（SID 动态派生）；`-IncludeRepoRoot`
    才额外收紧工作目录根 + `scripts\`（**默认关**，开发环境 P0 残余；生产交付时开）；
  - 凭据文件（data 下 lan-token.txt / force-kill-auth.json / service-addr.json）文件级 F/F/R；
  - 清理基线外显式 ACE（含 Authenticated Users），不删除文件，幂等；
  - **必须管理员执行**（非管理员 exit 2 + 中文拒绝，避免自锁）；DryRun 不受限。
  `arbiter.db-wal/-shm` 是 SQLite 运行时文件，继承 data 目录基线（Users RX 只读）。
  只读复核 `scripts/check-data-acl.ps1`（过宽 exit 1；目标未初始化 exit 0；`-DataDir`
  指向文件等前置错误 exit 2）。
  **上线硬前提（P2-3）**：部署/启用服务前必须管理员执行
  `scripts\harden-data-acl.ps1 -IncludeRepoRoot` 且 `check-data-acl.ps1` exit 0 才允许上线；
  `package.ps1` 做只读检查并醒目告警「未收紧 ACL，禁止上线」（不阻断打包），
  `deploy-elevated.ps1` 记录 acl-check 步骤（不阻断，避免自锁）。
  **P2-1 修复**：bin/logs 只在 `<工作目录>\bin\arbiter.exe` 存在时纳入（避免 `-DataDir`
  指向任意目录时把父目录同名 logs 当目标）；`-IncludeRepoRoot` 只在工作目录像部署根/仓库根时生效。
  验证：DryRun 输出含 data/bin/logs/exports；`-IncludeRepoRoot` 输出含根/scripts；
  非管理员实际执行 exit 2 且 ACL 未变；只读 check 在「继承未断」exit 1、按基线手动收紧后
  exit 0、`-DataDir` 指向文件 exit 2、不存在目录 exit 0。文档：docs/BACKUP.md §7。
  **生产目录本轮未实际收紧**（等 Lead 复核后提权跑）。

- [x] **P0-3 局域网令牌默认回读已收紧（T36）**
  原问题：`GET /api/lan-info` 对任何本机读请求返回令牌明文（MCP `arbiter_lan_info`
  也会把它带进模型上下文）。
  修复：`/api/lan-info` 默认**不再返回 token**（保留 lanAccess/lanPort/urls/configured）；
  新增 `POST /api/lan-token/reveal`（仅本机 + body `{"confirm":true}` 才返回令牌；
  默认只读档下非桌面端 403，桌面壳豁免）；`POST /api/lan-token/rotate` 改为只返回
  `{ok:true,rotatedAt}`，不回令牌；MCP `arbiter_lan_info` 描述与返回同步、不提供
  reveal 工具；桌面端新增 Go 绑定 `RevealLANToken`，前端已接入（默认掩码，按需 reveal）。
  **P2-2**：远程模式（`ARBITER_REMOTE_BASE`）不支持微信推送（代发端点仅 loopback），
  设置页有中文提示；如需远程/LAN 代发另开任务。
  测试：`internal/apibase/access_test.go`（TestLANInfo / TestLANTokenReveal /
  TestRotateLANToken）、`internal/api/settings_access_test.go` 的
  TestLANInfoRouteRegistered、`cmd/desktop` 的 TestAppGetLANInfo / TestAppRevealLANToken、
  `cmd/arbiter-mcp` 的 TestToolDescriptionsSecretRedacted。
  前端已适配（T36 补轮）：令牌默认掩码显示「已配置」，点「显示令牌」/复制/生成 ICS 地址时按需 `reveal`（30 秒自动隐藏），轮换成功后自动重新 reveal；设置页微信 URL 回显留空、只在用户输入新值时提交、清除走显式二次确认（**提交 `notifyWechatClear:true`**）。测试：notify.test.js / onboarding.test.js / ui.test.js 源码断言 + harness settings/t25-ics 场景（显示令牌=64hex、空输入不提交、旧请求体不清空、clear 标志提交、ICS 点复制才 reveal）。
  遗留：reveal 是**软边界**（本机任意程序可调，伪造桌面头拦不住），属提示性；
  真正防泄露靠默认不回读 + 后续 capability 加固（T38）。

### 2026-12-02 11:4x 复审 APPROVE-WITH-NITS 的 P2/P3 收尾（T36/T37）

- [x] **P2-1 ACL 工作目录误判**：`-DataDir` 任意父目录不再带入兄弟 `bin`/`logs`；
  只有 `<工作目录>\bin\arbiter.exe` 存在才纳入；`-IncludeRepoRoot` 只在工作目录像
  部署根（有 exe）或仓库根（有 go.mod+scripts）时生效。DryRun 验证：
  `-DataDir %TEMP%\xxx` 输出「跳过 bin/logs：未发现 …\bin\arbiter.exe」，不再列 `%TEMP%\logs`；
  含 `bin\arbiter.exe` 的临时部署根仍正确列出 bin/logs。
- [x] **P2-2 远程模式微信推送**：明确「远程模式不支持微信推送」（代发端点仅 loopback），
  设置页新增中文提示（`settings.notifyWechatRemoteHint`，中英双语）；DESKTOP/NOTIFICATIONS 写明；
  远程/LAN 代发另开任务。
- [x] **P2-3 部署硬前提**：DESKTOP/BACKUP/PENDING 写明必须管理员
  `harden-data-acl.ps1 -IncludeRepoRoot` 且 `check-data-acl.ps1` exit 0 才允许上线；
  `package.ps1` 只读检查 + 醒目告警「未收紧 ACL，禁止上线」（不阻断打包）；
  `deploy-elevated.ps1` 记录 `acl-check` 步骤（不阻断，避免自锁）。
- [x] **P3**：服务端代发尊重 `notifyEnabled` 总开关（skipped）；限流只对**成功发送**
  计数（未配置/免打扰/总开关关闭/发送失败不烧额度）；桌面 `remoteAPI` 超时 12s
  （服务端发送 8s + 余量）。测试：`TestNotifyWechatEndpointDisabledSkips` /
  `TestNotifyWechatFailuresDoNotBurnQuota`。
- [x] 陈旧文案清理：DESKTOP「提交空串」→ `notifyWechatClear:true`；UI 文案
  「桌面端直接 POST」→「本机服务代发（桌面端只转发）」中英同步；NOTIFICATIONS 补
  服务端链路/限流/远程/混版本。
## 2026-12-02 T45 CPU 语义与报告修复（分支 `overnight/cpu-semantics`，已修）

**实测背景**：机器 24 逻辑核、总 CPU 12.6%；单核 core12 88%、core15 64%，其余 0–17%。
arbiter 账面 `resources.cpu.capacity=2`、`usage.cpu=1`、`ledger.cpu.utilPct=13`、`policy.cpuGatePct=95`；
当时租约 `崩铁-每日一条龙 resources={cpu:1, network:1}`、`foreground.busy=false`。
旧实现把 `usage.cpu=1` 说成「CPU 已满 1/2」，被读成「CPU 1/1 满 / 一个核心占满」，
于是误以为不能调度前台任务——实际 CPU 槽位还剩 1 个、总体利用率 13% 远低于门限。

**修了什么**（不改业务规则 / 容量默认值 / 门限；只增字段、改文案、修采样）：
- `internal/core/lease.go`：`Allocate` 拒绝文案改为 `<资源> 槽位不足：可用 free/cap`
  （free = cap−used，clamp ≥0；CPU/GPU/VRAM/RAM 大写缩写），不再输出「已满 x/y」；
  新增 `SlotInfo` / `SlotsOf` / `CapacityOf`。
- `internal/core/policy.go`：`Admit` 的 CPU 门限文案改为 `CPU 利用率 z% ≥ 门限 g%，拒绝准入`；
  新增判定唯一口径 `CPUVerdictOf`（`slots_exhausted` 优先，其次 `util_gate`，否则 `ok`）；
  `ProbeResult` 增加 `CPUPerCorePct` / `CPUMaxCorePct`（单核峰值不参与门限）。
- `internal/api/server.go` + `internal/apibase/ledger.go`：`/api/state` 只增派生字段——
  顶层 `cpuSlots{capacity,used,free}`；`ledger.cpu` 增加 `slotsFree/gatePct/utilTotalPct/
  utilMaxCorePct/verdict/schedulable`（`utilPct` 保留兼容）。
- `internal/adapters/probes_windows.go`：`queryCPU` 改为 3 个约 100ms 样本相邻 delta 求平均
  （1s 缓存，避免每请求付 200ms）；Windows 用 `NtQuerySystemInformation(SystemProcessorPerformance-
  Information=8)` 取每核 idle/total 并暴露 `CPUPerCorePct` / `CPUMaxCorePct`；非 Windows 或失败时
  nil/0（单核数据缺失不影响整体判定）。
- 前台语义：确认批准链只由「手动 / 签到 / 预批准 / 保留时段 / 签到窗口」决定，`Admit` 的前台占用
  只看 `p.Foreground`；cpu/network 租约不影响前台批准与准入——未发现需修的 bug，已加测试锁定。
- 桌面 `cmd/desktop/frontend/dist/index.html`：状态卡 CPU 值统一为
  `CPU 槽位 可用 1/2，利用率 13%，可调度（单核峰值 88%）`；i18n 新增
  `stats.cpuSlots/cpuUtil/cpuSep/cpuVerdictOk|Slots|Util/cpuMaxCore`（zh/en）。
- 服务端没有单独的 acquire/deny 日志行（拒绝原因只经 HTTP `detail` 返回），因此没有第二套
  日志措辞需要对齐；`detail` 的文案就是上面两条。

**测试**：
- `internal/core/cpu_semantics_test.go`：`TestAdmitCPUSlotsVsUtilization`（cap2/used1/util13 放行、
  used2 槽位不足文案、util99 与 util95 边界门限、单核 88 不影响、探针不可用不触发门限、
  槽位耗尽优先）、`TestAllocateSlotMessages`、`TestSlotsOf`、`TestCPUVerdictOf`、
  `TestAdmitForegroundIgnoresCPUNetworkLeases`。
- `internal/api/cpu_semantics_test.go`：`TestStateCPUSlotsAndVerdict`（state 派生字段 5 组）、
  `TestForegroundApprovalIgnoresCPUNetworkLeases`（有租约时手动前台仍 approved+acquire；
  保留时段 pending 规则不变）。
- `internal/adapters/cpu_windows_test.go`：`TestDeltaPct` / `TestAvgPct` / `TestPerCorePct` /
  `TestMaxPct` 纯函数 + `TestSampleCPURealSmoke` / `TestQueryCPURealSmoke` 真机 smoke
  （ok 且 0..100，不要求具体数值）。
- 前端：`ui.test.js` 增 `cpuCardText` 断言（含「槽位」「可调度」、不含「已满」）；
  `tools/scenarios.mjs` boot 场景断言状态卡文案；`i18n.test.js` 白名单加 `stats.cpuSep`。

**A/B**：`scripts/ab_compare.py` 46 项、差异 0。拒绝文案在 `detail` 里，`norm()` 只比较 `error`，
因此无需对 v1↔v2 拒绝消息做语义归一化（未改 `ab_compare.py`）。

**已知边界**：`ledger.cpu.schedulable` 只回答「CPU 资源维度能否再放一个 cpu 任务」，
不等于任意任务可调度（gpu/ram/前台/保留时段仍各自有闸）。
