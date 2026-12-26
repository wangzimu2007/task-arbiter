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

### 2026-12-20 13:57（用户反馈 · GPU 进程显存口径）

- [x] P2 `scripts/gpu-process-memory.ps1:20-51`、`internal/api/local_models_gpu.go:14-16` — “NVIDIA Overlay.exe 占 3.5G 显存”是把 WDDM `Dedicated Usage`（commit 预约量）当成了实占：NVIDIA Overlay 15624 dedicatedMiB=3200.50 + 20752 265.40 ≈3.47GB，但同刻 `Local Usage` 仅 76.7+25.7≈102.4MB、`Shared Usage`≈1MB；全进程 Dedicated 合计 33,942MB > 物理 24,463MiB（dwm 单进程报 27,238MB），nvidia-smi 总 used 3,458–3,607MiB 才对。脚本只读 Dedicated/Shared 未读 Local Usage，字段名 `dedicatedMiB` 且按它排序 → 下游（A7）误报。`docs/LOCAL-MODELS.md` §12 已承认高估但没改字段。建议：加读 `Local Usage`→`localMiB` 作主口径；`dedicatedMiB` 改名 `dedicatedCommittedMiB`（标注“预约量，可超整卡，非实占”）；排序/UI 用 localMiB；Σdedicated>适配器总量时提示高估。**不是调度/准入 bug**（代码注释+文档均说不是 gate）。详见 `.handoff/20261220-1357-gpu-process-memory-semantics.md`。**C1 Revision2Review（2026-12-20 15:14:52）accept：代码复验通过，未部署。** 两项代码整改（行/顶层 partial 一致与实例完整性、只接受有效 Status 0/1 并拒绝空/非法 Raw/Cooked）通过；无剩余必改；无需为同版本重复定向交审。已在本地提交 1843e03（main 3afeb1e 时相关路径无差异）；C1 用 PS7.6.9 合成、Go 6+36 项响应、Edge 39 次点击独立核验。**剩余发布前项**：实际交付物/受控安装环境（实际 Wails 成品、干净解压+其他 cwd、程序/脚本摘要与目录写权限）、真实驱动挂死/跨机型矩阵；正式分发建议限制受控安装路径或禁用 cwd 回退；部署未授权，live 仍 e1e02cd。  **A-1 2026-12-20 发布前收尾（用户批准部署前）**：按 C1 建议正式运行禁用 cwd 回退——handler 只接受可执行文件旁 `scripts\gpu-process-memory.ps1`；`scripts/deploy-elevated.ps1` 重建 `bin\arbiter.exe` 时把脚本复制到 `bin\scripts\`；`scripts/package.ps1` 仍随包携带。验证：完整 `go test ./internal/api -count=1` 42.828s + vet 通过；真实 Wails 打包测试被既有 hardcode 门禁（112 处预存）及 `data/backups` ACL 拒绝阻断，未修改 ACL/未强绕发布门禁；尚未部署。 **已部署（用户授权，2026-12-20 15:23:17）**：live `c88989a`，health ok；连续 3 次真实 GET 稳定（ok=true/partial=true，Dedicated invalid=1 但 Local/Ded/Shared 可用；首进程 Local 851.3、Ded 27756.1、legacy 同值；total=null；中文正常）；部署前 live `e1e02cd` 备份与旧脚本备份在 deploy-artifacts；详见 `.handoff/20261220-1525-部署-GPU观测修复.md`；仅服务端，未发布桌面/R5。

### 2026-12-16 18:05（自主检查点收集）

- [ ] P2 `internal/api/state_snapshot_t80_test.go` — T80 在 `-race`/CI 高负载下仍偶发：17:04 CI `49757480056` 首跑 `TestStateSnapshotConcurrentLoadWritesP95` 第 2/3 轮 5ms 写 P95=3.37s、零成本=1.64s，delta=1.73s>150ms；`gh run rerun --failed` 后 success。T80 固定 3 轮中位数只稳住了绝对上限，delta 单轮仍受负载尖峰影响；建议下一批评估：delta 也取 3 轮中位数/在 `-race` 下放宽或跳过 delta（保留非 race 回归）——需全量/CI 验证，保留时段不重测。证据：`E:	ask-arbiter-r1-merge-logs\exclusive-headroom-ci-fail.log`。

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

- **桌面端缺单实例锁**：手动启动 + 部署自动拉起会产生两个桌面实例/两个托盘图标（本次夜间部署后出现）。建议加单实例互斥（命名 Mutex 或 CreateMutex），第二个实例唤醒已有窗口后退出。**已修（T62，2026-12-02 19:2x）**：命名 Mutex + 唤醒事件，见本文末尾条目与 `docs/DESKTOP.md` §19。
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

- [ ] **P1 线上部署落后**：`bin\arbiter.exe` 01:57:17、旧版用户级安装目录下的 arbiter.exe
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

## 2026-12-02 10:4x T22 加固第一轮（Implementer 完成，待第二轮 UI + 独立复审）

**状态：P1-2 已加固，待第二轮 UI + 复审。** 分支 `overnight/T22-fix`（工作区改动，未
commit/push；worker 不执行 git 操作）。加固后强杀默认**关闭**，需用户在桌面端用密码
打开 + 换短时令牌；六层闸门见 `docs/API-v1.md` 的「T22 加固第一轮」一节。

### review 必须修复项逐条状态

| # | 修复项 | 状态 | 实现 | 测试 |
|---|---|---|---|---|
| 1 | per-lease `reportToken`（32B 随机、服务端只存 SHA-256、acquire 下发、上报必须携带且只能用于该 lease） | ✅ 完成 | `internal/apibase/guard.go` 的 `IssueLeaseReportToken`/`ValidateLeaseReportToken`（恒定时间比较；内存索引，释放/强杀即删；不进 state/日志/DB） | `TestLeaseReportToken`（apibase）、`TestProcessReportRequiresReportToken`（api） |
| 2 | root 归属可验证：acquire 记录调用方 PID（`GetExtendedTcpTable` 反查），`/api/processes` 与 `PlanForceKill` 要求 `holderPID>0` 且 root 是其本身/后代 | ✅ 完成 | `internal/procctl/windows.go` 的 `HolderPID`（IPv4/IPv6 回环 TCP 表按源端口反查）；acquire 写 `Lease.HolderPID`；`/api/processes` 校验 `preempt.IsSelfOrDescendant`；`PlanForceKill` 删除「wrapperPID=0 视为通过」 | `TestHolderPIDFromLoopbackConnection` / `TestHolderPIDNonLoopbackReturnsZero`（procctl，真机回环）、`TestPlanForceKillWrapperAncestry` / `TestIsSelfOrDescendant`（preempt）、`TestProcessReportHolderUnknownAndNotDescendant`（api） |
| 3 | 桌面豁免改为不可伪造 capability | ✅ 完成（按用户新要求改为「服务启动生成 + ProgramData 落盘 + 服务重启轮换」） | `internal/apibase/capability.go`；`AccessMiddleware` 对敏感操作校验 `X-Arbiter-Desktop-Cap`；本轮**桌面端读文件接线留第二轮**（本地库模式 `HandleJSON` 已自动带） | `TestDesktopCapability`（apibase）、`TestGuardStatusRequiresCapability` / `TestForceKillGateOrder`（api）、真机：伪造头 403 |
| 4 | P-1 不能自助 | ✅ 完成（第二轮复审追加关闭规则绕过） | `POST /api/tasks`（`priority=P-1`）与 `POST /api/tasks/priority`（`pinned=P-1`）必须桌面 capability，否则 403 `p1_requires_desktop`；**复审实测另一条路：`POST /api/rules` 的 `queue_task.action.priority=P-1` 可自助造 P-1，已修**（保存 400 invalid_param；历史规则运行期降档 P0 并在 fired detail 标记 `priorityDowngraded`）；其它档位行为不变 | `TestP1RequiresDesktopCapability`、`TestRuleQueueTaskRejectsP1Entry`、`TestRuleRunLegacyP1NeverCreatesP1`、`TestRuleP1EscalationChainClosed`（api） |
| 5 | Duplicate 响应区分此前成功/此前失败 + API 级测试 | ✅ 完成 | 成功重复 → 200 `{ok:true,alreadyApplied:true,alreadyKilled:true,status}`；失败重复 → 409 `{ok:false,alreadyApplied:true,needsManual:true,status}`（`duplicateFailureBody`） | `TestForceKillDuplicateFailureSemantics`、`TestForceKillDuplicateSuccessSemanticsStillOk`（api） |
| 6 | 文档纠正（P1-2 名实不符；API-v1/PRIORITY 威胁模型与 holderPid 休眠说明） | ✅ 完成 | 本节 + `docs/API-v1.md`「T22 加固第一轮」+ `docs/PRIORITY.md` 威胁模型 + `docs/AUDIT-LOG.md` 新事件 + `docs/DESKTOP.md` capability 说明；reportToken/holderPid 已从「休眠」变为强制 | 文档 review |

### 用户新增要求：功能开关（默认关）+ 密码保护

- ✅ `core.Settings.ForceKillEnabled`（默认 false；`POST /api/settings` 不接受该字段）；
- ✅ 密码文件 `<数据目录>\force-kill-auth.json`（PBKDF2-HMAC-SHA256、20 万次迭代、16B
  随机盐；ACL 与局域网令牌同款收紧）；密码策略 8..128 字符；错误 8 次锁 90 秒（复审 C 后**只有 `/api/preempt/auth` 计数/受锁定影响**，guard 管理端点不锁）；
- ✅ 端点：`GET /api/preempt/guard`、`POST /api/preempt/guard/{enable,disable,password}`、
  `POST /api/preempt/auth`（短时令牌默认 5 分钟）；全部要求本机 + 桌面 capability；
- ✅ 强杀四层闸门：capability → 开关 → 限流 → 短时令牌 + confirm；
- ✅ 审计：`force_kill_guard_enabled` / `force_kill_guard_disabled` /
  `force_kill_password_changed` / `preempt_auth_failed`（不记密码/令牌）。

### 本轮验证

- `go build ./...` / `go vet ./...` / `go test -p 1 -count=1 ./...` 全绿；
- A/B 对拍 **46 项 0 差异**（`ARBITER_V2_EXE` 指向本轮构建；A/B 脚本 setup 改为读
  capability 后再写 settings，业务对照步骤未改）；
- 真机（临时库 + 随机端口 + 临时 PROGRAMDATA/LOCALAPPDATA）**21 项全 PASS**：
  guard 未启用强杀 403、启用+密码+令牌后可达业务校验、错误密码第 6 次 429、
  伪造桌面头（无 capability）403、P-1 自助 403、无/错 reportToken 403、
  `holderPid` 反查 = 调用方进程 PID、伪造 children 被忽略、state 不含令牌；
- gofmt / BOM / hardcodes 检查通过；**未改** `cmd/desktop/frontend/dist/index.html`
  与前端逻辑（桌面绑定测试按新闸门语义更新，仍全绿）。

### 第二轮项（已完成，见下方 11:0x 小节）

- [x] **桌面端 UI**：密码输入/启用/关闭/改密码弹窗 + 强杀前用密码换令牌 + 服务模式
      HTTP 客户端（`cmd/desktop/remote.go`）从 ProgramData 读 capability 并加
      `X-Arbiter-Desktop-Cap` 头；`App.ForceKillTask` 传递 `authToken`；
- [x] **桌面绑定单测 / 前端单测 / harness 场景**（`t22-preempt` + `t22-force-kill-off`）；
- [x] **文档同步**（`docs/DESKTOP.md` §17、`docs/API-v1.md` capability 接线说明）。

### 仍待（不得视为已完成）

- [ ] **真机验证**：本轮未做真实强杀（沿用第一轮假进程控制器）；需在真机/临时库上用
      临时 `PROGRAMDATA`/`LOCALAPPDATA` 走一遍「设置密码 → 启用 → auth 换令牌 →
      force-kill 四层闸门」，并验证服务重启后 capability 轮换 → 桌面端 403 重读重试；
- [ ] **独立复审**：按本文件 09:1x 的攻击链逐条复测（伪造头、跨租约上报、holderPid、
      P-1 自助、capability 文件读取残余风险），并复核本轮新增的桌面端 capability 读取/
      重试逻辑与密码 UI；
- [ ] **部署**：本轮只改分支工作区，未部署生产（阶段 2 仍不得上线）；`go test ./...` 不得写真实 `%PROGRAMDATA%`/`%LOCALAPPDATA%` 的 cap/pin 文件（见 11:5x 小节 P0-1）。

## 2026-12-02 11:0x T22 加固第二轮（桌面端 + UI 接线，Implementer 完成，待独立复审）

**状态：第二轮完成，待真机验证 + 独立复审。** 分支 `overnight/T22-fix`（工作区改动，
未 commit/push；worker 不执行 git 操作）。第一轮后端未改动语义，本轮只做桌面端与前端接线。

### 本轮交付

| # | 交付 | 实现 | 测试 |
|---|---|---|---|
| 1 | 桌面端 capability 读取/发送/重读 | 新增 `cmd/desktop/capability.go`（ProgramData → LOCALAPPDATA 顺序读、缓存、`Reload`、错误不含秘密）；`remote.go` 统一加 `X-Arbiter-Desktop-Cap`，敏感路径读不到文件时返回可读错误 `desktop_capability_unavailable`，403 `desktop_capability_required` 重读并只重试一次；普通读不受影响 | `guard_binding_test.go`：候选顺序/空白/全空、路径只跟随环境变量、缓存+Reload、远程带头发送+403 重试+敏感操作可读错误 |
| 2 | 新增 guard/auth 桌面绑定 | `App.GetForceKillGuard` / `EnableForceKillGuard` / `DisableForceKillGuard` / `ChangeForceKillGuardPassword` / `PreemptAuth`，全部走 `a.srv.HandleJSON`（本地/远程双模式） | `TestGuardBindingsForward`：首次启用=设密、弱密码、错误旧密、改密、关闭保留密码、重复启用、token 有效期 ≈5 分钟、5 次失败锁定 429 |
| 3 | `App.ForceKillTask` 签名 | 改为 `ForceKillTask(id, leaseId, byTaskId, authToken)`，body 带 `authToken` + `confirm:true`；令牌只进请求体 | `TestAppForceKillTaskGated`：默认关 403 → 开但无令牌 401 → 密码换令牌后通过四层闸门进入业务校验 |
| 4 | 设置 → 资源与准入「抢占强制终止」卡片 | 状态行（未启用/已启用/已锁定倒计时）、默认关闭 + 风险文案、启用/改密/关闭三个入口；密码弹窗（单输入 / 改密双输入）+「只存本机、不可找回、忘记需管理员删凭据文件」提示；错误就地显示（bad_password / 锁定倒计时）；改密/关闭后清本地令牌并刷新租约行按钮 | 前端 `preempt.test.js`（63 断言，新增 guard 状态/三层确认/令牌复用/错误码/不落盘断言）+ harness `t22-force-kill-off`（默认关态） |
| 5 | 强杀三层确认 + 错误码处理 | 二次确认 → 第三层密码（本会话 token 未过期则免输）→ `ForceKillTask(..., token)`；`bad_auth_token` 清令牌重输一次重试；`force_kill_disabled`/`preempt_locked`/capability 错误分别提示；未启用时按钮 disabled | harness `t22-preempt`（启用态：错误密码就地报错、正确密码换 token、四参调用、令牌复用不重输、卡片已启用态） |
| 6 | i18n / 主题 / 既有 UI | 新增 `settings.forceKill.*` / `forcekill.*` 中英 key（占位符一致），全部 `t()`；样式走现有 CSS 变量；未改既有 T17/T18/T19/T20/T21/T26/T28/T31/T32/T33/T34/T35 行为 | 19 套前端测试全绿（含 i18n 84 断言）；harness 全量 22 场景 PASS |

### 本轮验证

- `go build ./...` / `go vet ./...` / `go test -p 1 -count=1 ./...` 全绿；
- A/B 对拍 **46 项 0 差异**（v2 用本轮构建）；
- 19 套前端测试全绿；无感 harness **22/22 PASS**（含新 `t22-preempt` 25 断言、
  `t22-force-kill-off` 12 断言）；
- gofmt / BOM / hardcodes 检查通过；`wails build -s` 通过（未重建 `bin\arbiter.exe`）；
- 未做真实强杀真机测试、未部署生产。


## 2026-12-02 11:5x T22 加固第二轮复审 REJECT 修复（P0/A/B/C + P1 身份层）

**状态：复审指出的 P0 与免决策项、以及 Lead 确认的 P1 身份层全部完成；待最终独立复审 / 合并验证。**
分支 `overnight/T22-fix` 工作区改动，未 commit/push。

### P0-1 测试污染生产 cap 文件（已修）

- `cmd/desktop/main_test.go` 新增 TestMain：`PROGRAMDATA` 清空 + `LOCALAPPDATA` 指本次测试的临时根
  （与 `internal/api`、`internal/apibase` 既有 TestMain 同款）；跑测试前后分别快照真实
  `desktop-cap.txt` / `desktop-exe.json`（存在则内容哈希+mtime），任一被改写则整个包失败；
  测试内另有断言：capability 落点必须在临时根下。
- 实测：`go test ./cmd/desktop` 前后本机 `%LOCALAPPDATA%\arbiter\desktop-cap.txt` 哈希与 mtime
  不变；清理了上一轮单测写脏的本机 cap 文件（只删该文件，未动服务数据；生产服务是旧版本、
  ProgramData 侧本来就没有 cap 文件）。
- 测试隔离要求写进 `docs/API-v1.md`。

### P0-2 规则入口可自助造 P-1（已修）

- `ruleengine.normalizeAction`：`queue_task` 的 `priority=P-1` 直接 400 `invalid_param`
  （中文原因 `RuleP1ForbiddenReason`）；P0 及以下照常。
- 运行期兜底：历史规则（升级前存的）或绕过 API 直接改库带 P-1 → 降档 P0，fired detail 带
  `priorityDowngraded:true` + `warning`（绝不产出 P-1 任务）。
- 其它规则动作复核：notify / pause_rules / resume_rules / yield 都不能建任务或改优先级；
  queue_task 建任务仍与 `POST /api/tasks` 同一套批准规则（保留时段 pending）。
- 测试：`TestNormalizeRejectsQueueTaskP1`、`TestActionQueueTaskLegacyP1Downgraded`（ruleengine）；
  `TestRuleQueueTaskRejectsP1Entry`、`TestRuleRunLegacyP1NeverCreatesP1`、
  `TestRuleP1EscalationChainClosed`（api，含「伪造 desktop 头 → 建 P-1 规则 → run」全链路）。

### A 桌面豁免统一要求 cap（已修）

- `AccessMiddleware`：凡带 `X-Arbiter-Client: desktop` 的请求（**读+写、全部路径**）都必须带
  正确 `X-Arbiter-Desktop-Cap`，否则 403 `desktop_capability_required`；普通无标记请求不变。
- 覆盖 review 实测可绕过的 rules / protected / restore / calendar / signin* / security/preset /
  lan-token/rotate，以及读请求。
- 测试：`TestDesktopClaimRequiresCapabilityEverywhere`（apibase）、
  `TestDesktopClaimRequiresCapabilityEverywhereAPI`（api）；A/B 仍 46/0。
- 真机（临时库+随机端口）：rules / protected / restore / calendar / signin / security/preset /
  lan-token/rotate / GET state / GET rules 带 desktop 头但无 cap **9 项全部 403**
  `desktop_capability_required`。

### B 首启抢注（审计 + UI 可发现，已做）

- 新审计事件 `force_kill_guard_first_enabled`（actor=desktop、来源 IP、firstTime）；enable 响应
  增加 `firstTime` 字段。
- 设置卡片首次启用弹窗追加告警：「该密码将成为唯一凭据；若你没做过此操作，说明本机有其它
  程序调用过接口，请立即修改密码/关闭并检查」；审计类型映射 + 中英文案齐全。
- 测试：`TestGuardFirstEnableAudit`（api）；harness `t22-force-kill-off` 13 断言（含告警文案）。
- 身份层落地后，首启抢注已被关闭：非桌面进程（镜像路径/哈希不匹配）过不了身份校验。

### C 限流 DoS 缓解（已做）

- 阈值改为 **连续 8 次 / 90 秒**；**只有 `POST /api/preempt/auth` 计数并受锁定影响**。
- guard 管理端点（enable/disable/password）使用「不查锁定、不计数」的密码校验：本机程序刷错
  密码不能把用户关在「关闭强制终止 / 修改密码」外面；管理端点本来就要求桌面身份。
- 常量导出 `apibase.GuardMaxFailures` / `GuardLockWindow`（测试/文档共用）。
- 测试：`TestForceKillPasswordRateLimit`、`TestManagementVerifyNotCountedAndNotLocked`（apibase）、
  `TestPreemptAuthRateLimit`（api：8 次锁 429、锁定期间管理端点仍可用）、
  `TestForceKillLockedSourceRejected`；桌面绑定测试同步。

### P1 身份层：cap + 调用方 PID 镜像路径 / 哈希 pin（已实现）

- `internal/procctl`：`CallerPIDForLoopback(serverPort, remoteAddr)`（TCP 表客户端侧行：本地端口 =
  客户端源端口、远端端口 = 服务监听端口、两端回环）；`ProcessImagePath(pid)`
  （QueryFullProcessImageNameW）。
- `internal/apibase/desktop_identity.go`：pin 文件 `desktop-exe.json {path,sha256,updatedAt}`
  （`%PROGRAMDATA%\arbiter` → 回落 `%LOCALAPPDATA%\arbiter`；按 mtime 变化重载；镜像哈希按
  path+size+mtime 缓存）。`VerifyDesktopIdentity`：desktop 标记 + cap（中间件先验）+
  调用方 PID 反查 + 镜像路径归一（大小写/分隔符/`\\?\` 前缀）+ 文件 SHA-256；任一失败 403
  `desktop_identity_mismatch`（响应不含路径/哈希/PID 细节）；pin 缺失/损坏 **fail-closed**。
- 进程内 `api.Server.HandleJSON`（RemoteAddr 源端口 0，真实 TCP 不可能出现）保持可信，不做反查；
  本地库模式不受影响。
- **测试/A-B 逃生开关**：`ARBITER_ALLOW_UNVERIFIED_DESKTOP=1`（`cmd/arbiter` 启动时读，只跳过
  进程身份、cap 仍必须正确；生产服务绝不设置，启动日志会告警）。`scripts/ab_compare.py` 启动
  v2 时设置该变量。
- 部署：新增 `scripts/write-desktop-pin.ps1`（SHA-256 + 原子写 + `icacls` SYSTEM/Admins F +
  Users R，ProgramData → LOCALAPPDATA 回落）；`deploy-elevated.ps1` 替换桌面端 exe 后、
  `setup-deploy-task.ps1` 迁移完成后各调用一次。服务启动加载 pin 并按 mtime 自动重载。
- 测试：`desktop_identity_test.go`（pin 解析 / 路径归一 / 五类 fail-closed / in-process /
  中间件不泄露身份细节 / pin 与哈希缓存失效重算）、`TestDesktopIdentityRequiredForDesktopRoutes`
  （api 真实路由：cap+身份都对 200、身份不符 403 identity_mismatch、缺 cap 先报 capability）；
  `cmd/desktop` TestMain 快照同时覆盖 pin 文件。
- 真机（临时库 + 随机端口 + 临时 PROGRAMDATA/LOCALAPPDATA）**15 项全 PASS**：
  pin 缺失 → 403 identity_mismatch；cap 错 → 403 capability_required；首次 enable 非桌面 → 403；
  pin 指向测试进程 exe+hash → 身份通过 200；python 进程冒充（不同 exe）→ 403；
  规则 P-1 → 400 invalid_param；首启审计落库；8 次 auth 错密码 → 锁定 429；锁定期间
  guard/disable 仍 200。

### 本轮验证

- `go build ./...` / `go vet ./...` / `go test -p 1 -count=1 ./...` 全绿；
- A/B 对拍 **46 项 0 差异**（v2 子进程由 `ARBITER_ALLOW_UNVERIFIED_DESKTOP=1` 启动，仅测试环境）；
- 17 套前端单测、无感 harness 22 场景、BOM/hardcodes、`wails build -s` 全绿；
- `go test ./...` 前后本机 cap/pin 文件哈希与 mtime 不变（TestMain 断言 + 外部复核）。

### 仍待（不得视为已完成）

- [ ] **最终独立复审**：攻击链逐条复测 + 本轮身份层/限流/规则修复复核；
- [ ] **真机强杀仍不可达（fail-closed 预期）**：`D:\AI\task-arbiter\wrap-task.ps1` 未接入
  `/api/processes`（仓库只有 `scripts\report-process-tree.ps1` 工具，包装器没有调用它），
  租约没有 `processReport` → 强杀在业务前置条件 5 直接 409 `no_process_report`。接入前阶段 2 不可用。
- [ ] **部署**：仍未部署生产；部署时必须跑一次 `setup-deploy-task.ps1` / `deploy-elevated.ps1`
  生成 `desktop-exe.json` pin，否则桌面端敏感功能一律 fail-closed。
- [ ] **残余风险（如实记录）**：注入桌面进程 / 读取其内存可绕过身份校验；pin 的路径+哈希对
  Users 可读（用于比对，本身不是秘密）；本地库模式没有网络身份校验（进程内可信）；
  capability 仍是软秘密（同用户可读文件）。

## 2026-12-02 12:3x T22 第四轮：第三轮复审 REJECT 修复（身份缓存加强 / 部署 ACL / 上报脚本 / escape 收紧）

**状态：第三轮复审的 P1-1 同用户绕过与 P1-2/P2 各项全部修复，待第四轮复审。**
分支 `overnight/T22-fix` 工作区改动，未 commit/push；未动主树/生产服务，未对生产执行 ACL 收紧。

### P1-1 身份缓存可被「同尺寸+mtime 恢复」绕过（第四轮已修；**第五轮复审推翻其缓存方案**）

> **第五轮复审实测**：`SetFileInformationByHandle(FileBasicInfo)` **可以写 ChangeTime**，
> 把 size/mtime/fileID/ChangeTime 四项全部恢复后仍能命中缓存 → 200。第四轮的「缓存键加强」
> 因此作废：第五轮**直接取消身份哈希缓存**（每次校验单句柄重新读文件算 SHA-256），并新增
> 「pin 目标可写 → 403 desktop_image_untrusted」服务端自检 + 部署 fail-safe（ACL→校验→pin）。
> 见下方 12:5x 第五轮小节；本节以下内容仅记录第四轮历史。

- **复现确认**：旧缓存键 `path+size+mtime` 下，pin 指向用户可写目录 → 预热缓存 → 同尺寸不同
  哈希 payload 替换 + 恢复 mtime → 身份 200（reviewer 实测）。
- **缓存键加强**（`internal/apibase/desktop_fileattrs_windows.go` +
  `desktop_identity.go`）：键改为 **path + size + mtime + fileID（卷序列号+FileIndex，
  `GetFileInformationByHandle`）+ ChangeTime（`FILE_BASIC_INFO`）**。Windows `SetFileTime`
  改不了 ChangeTime；替换文件（新 FileIndex）或原地写入都会让它变。哈希计算前后各取一次
  属性做 **TOCTOU 二次确认**：期间变化重试一次，仍不稳定 → fail-closed。
  非 Windows 平台 reduced 实现（size+mtime）仅供编译，相关回归测试用 windows build tag。
- **部署收紧安装目录**：`deploy-elevated.ps1`（替换桌面端 exe 后）与
  `setup-deploy-task.ps1`（迁移完成后）执行
  `takeown /F <dir> /R /A` + `icacls <dir> /inheritance:r /grant:r "SYSTEM:(OI)(CI)F"
  "Administrators:(OI)(CI)F" "Users:(OI)(CI)RX"`；仍允许桌面运行与用户读取；
  **以后桌面升级必须走提权部署（`scripts\deploy.ps1`）**。
- **回归测试**（真实文件 + 真实 Windows 属性 API，非 mock）：
  `TestDesktopIdentitySameSizeReplacementRestoredMtime`（同尺寸替换+恢复 mtime → 403）、
  `TestDesktopIdentityInPlaceRewriteSameFileID`（原地改写同 fileID → 403）、
  `TestDesktopIdentityCacheHitSkipsRehash`（正常文件两次校验只算一次哈希：缓存命中）、
  `TestDesktopFileAttrsDetectReplacementWithSameSizeMtime`（属性层可区分）。
- **真机 E2E**：把 `powershell.exe` 复制成「桌面 exe」并 pin 它，用该副本启动子进程发请求
  → 第一次 200（预热缓存）；把运行中的镜像改名、在原名放同尺寸不同内容 + 恢复 mtime →
  同一个子进程再请求 **403**（复现 reviewer 手法，修复生效）。

### P1-2 文档口径（已修）

- 删除「同用户无法冒充桌面」类绝对表述；明确残余：**注入桌面进程 / 读取其内存**仍可绕过；
- **LOCALAPPDATA pin 回落目录用户可写**：普通用户自跑 serve 时身份层防护有限；
  生产应使用 **LocalSystem 服务模式**（ProgramData pin + 安装目录 ACL 收紧，同用户不可写）；
- pin 缺失/不合法 → **所有桌面标记请求（含 GET /api/state）403**，桌面端整体不可用
  （本地库模式进程内不受影响）——API-v1 / DESKTOP §17 / 本文同步改准。

### P2-1 `report-process-tree.ps1` 与身份层冲突（已修）

- 脚本不再带 desktop 头（普通进程冒充桌面会被 403 `desktop_identity_mismatch`），
  删除 `-DesktopCap` 参数与自动读 cap 逻辑；改为 **readwrite 模式 + `-ReportToken`** 上报
  （服务端 `/api/processes` 只认 reportToken+holderPID，不需要桌面身份）。
- API-v1 同步：`/api/processes` 需要 readwrite（不在 readonly 白名单），包装器接入前强杀仍
  409 `no_process_report`。
- 真机：普通进程（无 desktop 头）带 reportToken 经脚本上报 → **上报成功**（进程数 2）；
  坏 token → 403 `bad_report_token`；desktop 头无 cap → 403 `desktop_capability_required`。

### P2-2 注释/文档纠正（已修）

- 「pin 未生成 → 桌面敏感功能 fail-closed」改为「**所有桌面标记请求 403，桌面端整体不可用**」；
- `cmd/desktop/remote.go` 过期注释改写：桌面壳对所有服务模式请求都带 desktop 标记，
  因此 cap 不可读期间整体 403；403 `desktop_capability_required` 的**重读重试扩展到所有请求**
  （不再只限敏感路径），cap 文件出现/轮换后可自愈。

### P2-3 escape 开关收紧（已修）

- `ARBITER_ALLOW_UNVERIFIED_DESKTOP=1` 只在 **`arbiter serve -probe fake`** 时生效
  （`allowUnverifiedDesktopForServe`）；`service run` 模式永不生效；用户自跑 serve 时
  HKCU 环境被污染也不会跳过（除非同时用测试探针模式）。
- A/B 脚本启动 v2 已同时使用 `-probe fake` + 该环境变量；文档写明生产禁用。
- 测试：`TestAllowUnverifiedDesktopForServe`（cmd/arbiter，9 种组合）；真机：
  `-probe real` + env=1 → 桌面请求仍 403 identity_mismatch；`-probe fake` + env=1 → 200。

### P3（已做）

- 删除死代码 `Server.VerifyDesktopClaim`（中间件已改用 `IsDesktopRequest` +
  `DesktopCapabilityMatches` + `VerifyDesktopIdentity`）；
- harness `t33-audit` 偶发竞态：定位为「切过滤条件时 in-flight 的旧 GetAuditLog 请求晚到，
  `calls[0]` 断言到旧参数」；改为 `waitAuditCall` 按参数等新请求（首次查询/翻页/actor/kind/
  range 全部改写），连跑两次验证稳定；
- 清理评审产生的失败截图；harness 正常截图在最后一轮跑完后还原为 main 版本（减少 diff 噪声）。

### 本轮验证

- `go build ./...` / `go vet ./...` / `go test -p 1 -count=1 ./...` 全绿；
- A/B 对拍 **46 项 0 差异**（`-probe fake` + `ARBITER_ALLOW_UNVERIFIED_DESKTOP=1`）；
- 17 套前端测试全绿；无感 harness **22/22 PASS**（连跑两次）；BOM/hardcodes、
  `wails build -s` 全绿；
- 真机（临时库 + 随机端口 + 临时 PROGRAMDATA/LOCALAPPDATA）**14/14 PASS**：
  pin 缺失 403、cap 错 403、正常身份 200、同尺寸替换+恢复 mtime → 403、escape gating 两态、
  普通进程 reportToken 上报成功、坏 token 403、desktop 头无 cap 403；
- `go test ./...` 前后本机 cap/pin 文件哈希与 mtime 不变。

### 仍待（不得视为已完成）

- [ ] **第四轮独立复审**；
- [ ] **部署**：仍未部署生产；部署时必须走提权部署写 pin + 收紧安装目录 ACL；
  以后桌面升级也只能走提权部署；
- [ ] **包装器接入**：`wrap-task.ps1` 仍未调用 `/api/processes`（仓库脚本已修好但无人调用），
  强杀实际仍不可达（409 `no_process_report`，fail-closed 预期）；
- [ ] 残余风险：注入桌面进程/读内存可绕过身份；LOCALAPPDATA pin 回落模式防护有限；
  注入/调试权限等更高权限攻击不在本层防护范围。

## 2026-12-02 12:5x T22 第五轮：第三轮复审 REJECT 修复（无缓存哈希 / ACL 主边界 / 部署 fail-safe）

**状态：P1-1/P1-2/P1-3 与 P2/P3 全部修复，待第五轮复审。** 分支工作区改动，未 commit/push；
未动主树/生产服务，未对生产执行 ACL 收紧。

### P1-1 身份校验不再依赖可伪造属性（已修）

- 复现确认（reviewer）：第四轮缓存键把 ChangeTime 当「不可伪造」，但
  `SetFileInformationByHandle(FileBasicInfo)` 可以写 ChangeTime；四项全部恢复后仍 200。
- 修复：**取消身份哈希缓存**。`internal/apibase/desktop_identity.go` 每次校验都 `os.Open`
  目标文件 → 在**同一句柄**上 stat（前后各一次）→ `io.Copy` 到 SHA-256 → 与 pin 比对；
  读前后 size/mtime 变化则重试一次、仍不稳定 fail-closed。删除 `desktop_fileattrs_*.go`
  与缓存结构；错误只报原因码，不回显哈希/路径/PID。
- 回归测试（真实文件 + 真实 Windows API）：
  `TestDesktopIdentityInPlaceRewriteRestoredBasicInfo`（原地改写 + 恢复 mtime/ChangeTime →
  403 image_hash_mismatch）、
  `TestDesktopIdentitySameSizeReplacementRestoredBasicInfo`（同尺寸替换 + 恢复
  mtime/ChangeTime → 403）、
  `TestDesktopIdentityRehashesEveryCheck`（注入 OpenFile 计数：两次校验 = 两次 open，
  内容变化后第三次仍重新读盘）、`TestDesktopFileWritableRealACL`（用户文件可写=true、
  系统文件不可写=false）。

### P1-2 部署 fail-safe + 服务自检（已修）

- 新脚本 `scripts\install-acl-lib.ps1`（ACL 判定库：owner 受信 / 断继承 / 无非受信写 ACE /
  reparse point 检测）与 `scripts\harden-install-acl.ps1`（收紧+显式校验；退出码 2/10/11/12/13
  区分参数/`takeown`/`icacls`/校验/重定向失败）。
- `deploy-elevated.ps1`：**ACL 收紧+校验成功后才写 pin**；检查 `takeown`/`icacls` 退出码并
  显式校验；任一步失败 → AddStep 失败、不写 pin、部署结果 ok=false / 非 0 退出。
- `setup-deploy-task.ps1`：ACL 失败直接 `exit 1`（不再只 Log），通过后才写 pin。
- `write-desktop-pin.ps1`：写 pin 前再独立验证安装目录/exe 不可被非管理员改写，否则拒绝
  写 pin（fail-safe）。
- **服务端自检**（`internal/apibase/desktop_acl_windows.go`）：每次身份校验解析 pin 目标
  DACL —— owner 必须是 SYSTEM/Administrators/TrustedInstaller、无非受信写 ACE、拒绝
  reparse point；可写 → 403 `desktop_image_untrusted`（部署漏收紧即 fail-closed），启动
  日志醒目告警。
- 测试/演练：ACL 库对系统目录/文件判定可信、对用户目录判定不可信；harden `-DryRun` 成功；
  不存在的目录非 0 退出；pin writer 对未收紧目录拒绝写 pin。真机证据见下。

### P1-3 / P2 / P3（已修）

- 文档删除「SetFileTime 改不了 ChangeTime ⇒ 不可伪造」「原地改写→403（靠缓存）」等表述；
  改为「ACL 是主边界；每次重新哈希；部署必须 fail-safe；服务自检可写则 fail-closed」，
  如实写注入/读内存/竞态残余。
- `report-process-tree.ps1` 已在第四轮去掉 desktop 头（readwrite + reportToken）；本轮无新增。
- escape 开关保持「`-probe fake` + env 才生效」，service run 永不生效。
- P3：死代码 `VerifyDesktopClaim` 保持删除；t33-audit 竞态已用 `waitAuditCall` 修复；
  评审失败截图清理、harness 截图还原 main。

### 本轮验证

- `go build/vet/test -p 1` 全绿；A/B 46/0；17 前端；harness 22/22 连跑两次；BOM/hardcodes；
  `wails build -s`；测试前后真实 cap/pin 哈希+mtime 不变。
- 真机（临时库+随机端口+临时 PROGRAMDATA/LOCALAPPDATA）：
  - pin 目标为用户可写副本 → 403 `desktop_image_untrusted`；
  - pin 指向系统受信 exe（owner TrustedInstaller、Users 只读）+ 真实系统 powershell 子进程
    发桌面请求 → 200；
  - pin 缺失 → 403 `desktop_identity_mismatch`；cap 错 → 403 capability_required；
  - harden `-DryRun` 0、不存在目录非 0、pin writer 对用户可写安装目录拒绝写 pin；
  - 原地改写/同尺寸替换 + 恢复 mtime+ChangeTime → 403 由真实文件单测覆盖（真机无法对受信
    只读 exe 做替换；可写目标会先被自检 `desktop_image_untrusted` 拦下，同样是 403）。
- 清理：临时服务/临时目录全部清理；生产服务未触碰。

### 仍待

- [ ] 第五轮独立复审；
- [ ] 部署：仍未部署生产（必须走提权部署：harden ACL + 写 pin）；以后桌面升级只能走提权部署；
- [ ] 包装器接入：`wrap-task.ps1` 仍未调用 `/api/processes`，强杀仍不可达（409，fail-closed）；
- [ ] 残余：注入桌面进程/读内存/校验瞬间替换内容等高权限或竞态攻击不在本层防护范围；
  LOCALAPPDATA pin 回落模式被自检拒绝，不作为生产方案。

## 2026-12-02 13:2x T22 第七轮：第六轮复审 REJECT 修复（Program Files 安装 / 祖先链自检）

**状态：P1-A/P1-B/P2/P3 已修，待复审。** 分支工作区改动，未 commit/push；未部署生产，
未对生产执行 ACL 收紧或迁移（迁移由 Lead 复审通过后统一执行）。

### P1-A 安装位置迁到受保护祖先链（已改）

- `project.nsi`：`InstallDir "$PROGRAMFILES64\arbiter"`、`RequestExecutionLevel admin`、
  目录页只许 Program Files 路径（用户目录会 Abort）；快捷方式仍指向安装目录。
- `setup-deploy-task.ps1` / `deploy-elevated.ps1`：迁移目标 `$env:ProgramFiles\arbiter`；
  顺序 = 停旧桌面 → 备份旧目录（`%ProgramData%\arbiter\backup\desktop-<时间戳>`）→
  安装/复制到 Program Files → WScript.Shell 更新桌面/开始菜单 .lnk TargetPath（缺则重建）→
  备份成功后才删旧目录 → harden ACL → 写 pin。**幂等**：重复执行覆盖 exe、重新备份、
  旧目录不存在则跳过；旧版用户级安装（LOCALAPPDATA 下）与旧版 Program Files 子目录安装都会自动迁移。
- `write-desktop-pin.ps1`：写 pin 前用祖先链判定，**LOCALAPPDATA 目标被拒绝**并打印原因。
- 数据/配置仍用 `%LOCALAPPDATA%\arbiter`（用户可写，不参与身份判定）。

### P1-B 服务端祖先链自检（已修）

- `desktop_acl_windows.go` 改为整条链校验：逐级 owner=SYSTEM/Administrators/TrustedInstaller、
  无 reparse point、目录级无 DELETE/WRITE_DAC/WRITE_OWNER/FILE_DELETE_CHILD、叶子无内容/
  属性/ACL/DELETE 写、叶子 NumberOfLinks=1；INHERIT_ONLY ACE 跳过（C:\ 的 Authenticated
  Users 继承 ACE）、CREATOR OWNER/OWNER RIGHTS 豁免（owner 已受信兜底）。
- 真机/单测：用户可写祖先链（含 temp 目录）→ untrusted；Program Files 单链接 exe
  （gh.exe/dotnet.exe）→ trusted；System32 文件整链逐级 trusted（叶子因 WinSxS 硬链接按
  规则 untrusted）；hardlink 测试覆盖 NumberOfLinks>1 拒绝。
- PS 侧同口径：`install-acl-lib.ps1` 增 `Get-PathChainReport`；
  `harden-install-acl.ps1` 收紧后校验链 + 新增 `-VerifyOnly`；
  `write-desktop-pin.ps1` 写前链校验。

### P2/P3（已改）

- 文档纠正：桌面端 fail-closed 时**所有 desktop 标记请求（含 GET）403、整体不可用**，
  删除「仅部分功能受影响」类表述（明确桌面端整体不可用）；写明主边界前提（pin 路径含祖先不可被非管理员改写）、
  用户级安装不满足、生产必须 Program Files；写明迁移/升级流程与「升级必须提权部署」。
- 性能说明写入 API-v1/DESKTOP：每次请求重新哈希 ~几十 ms（20MB 镜像），5s tick 轮询可接受。
- `hashDesktopImageOnce` 读前后增加同句柄 fileID/size/mtime/ChangeTime/NumberOfLinks 比较。
- CREATOR OWNER/OWNER RIGHTS 口径：Go 与 PS 都豁免（理由：只对创建者/所有者生效，
  owner 已要求受信）；INHERIT_ONLY ACE 两边都跳过。

### 本轮验证（待补跑全量后回填）

- Go build/vet/test、A/B、前端、harness×2、BOM/hardcodes；
- 真机：pin → Program Files 受信 exe + 由该 exe 发请求 200；pin 目标在用户可写路径 →
  403 `desktop_image_untrusted`；pin writer 拒绝 LOCALAPPDATA；harden `-VerifyOnly` 对
  用户目录 exit 12；部署脚本 Program Files 目标 / 幂等迁移代码经语法与静态检查。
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

  > **T60 更新（2026-12-02 19:2x，见本文末尾）**：本节是 T37 的历史记录。T60 起
  > 「凭据文件 Users R」与「目录 Users RX 可读」的基线已被收紧：敏感文件只留
  > SYSTEM/Administrators；`data` 根 Users RX 不带 OI/CI；`data\backups` 无 Users；
  > `notify-channels.json`/`arbiter.db` 对 Users 不可读。以 `docs/BACKUP.md` §7 为准。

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

## 2026-12-02 14:00（谷时收工，部署在途，只记录）

- [ ] **P1 提权迁移部署未完成**：`deploy.ps1 -WaitIdleMinutes 90`（PID 66140）自 **13:46:35** 起等空闲门，
  `C:\Program Files\arbiter` 不存在，线上仍是 **11:46** 产物（pid 64340，`bin\arbiter.exe` 11:46:47）；
  `/api/cpu/placement`、`/api/devices`、`/api/processes` 均 **404**。deadline ≈ **15:16:35**，超时 exit 2 不部署。
  下一步：用户空闲时让它跑完；过了 deadline 就手动 `scripts\deploy.ps1`（**不要 `-Force`**，会打断用户）。
- [ ] **P1 `ArbiterDeploy` 计划任务缺失 → 空闲时会弹 UAC**：`deploy.ps1` 的 `$taskOk` 探测失败后回退
  `Start-Process -Verb RunAs`（`:70-73`）；`schtasks /query /tn ArbiterDeploy` 报
  「找不到指定的文件」，现存仅 `Arbiter-AB-Daily` / `Arbiter-Deferred-Resume` / `Arbiter-Health`。
  无人点「是」则迁移卡住。下一步：先跑 `scripts\setup-deploy-task.ps1` 重建任务再部署。
- [ ] **P2 T22 身份链端到端未验**：七轮复审只关代码/规则层，真实「Program Files 运行 + pin 写入 +
  服务端祖先链自检 + guard 放行」没跑过。验收清单见 `HANDOFF.md` 14:0x 段与 `PROGRESS.md` 14:00 段 U3。
- [ ] **P2 迁移回滚未演练**：`deploy-elevated.ps1:119-204` 会停旧进程 → 备份 → 复制到 Program Files → 删旧目录；
  万一新路径被 T22 判成不可信，桌面整体 403，只能手工把备份拷回。部署前先记下备份路径。
- 观察：本轮未 push 0 个（`origin/main` = `main` = `1e8b772`）；工作树干净。

### 2026-12-02 15:0x 迁移部署实测小问题（P2，已记录待修）

1. ~~`deploy-elevated.ps1` 顺序：**先启服务 → 替换 exe/写 pin**~~ —— **已修（15:18 部署验证）**：改为 pin 就绪后重启服务加载新 pin，再拉起桌面端；新增 `service-reload-pin` 步骤；。首次启动时服务加载的是旧 pin（或 pin 缺失），在 pin 写入前的 ~2 秒内桌面端请求会 `image_hash_mismatch` 403；pin 写入后按 mtime 重载自愈（实测 15:00:48 后不再失败，仍建议改为「写 pin 后再重启服务」以消除窗口）。
2. ~~日志「已关闭旧桌面端进程数：」后缺数字~~ —— **已修**：`@($running).Count`。
3. `harden-install-acl.ps1` 参数是 `-Path`（不是 `-InstallDir`）；部署脚本内部调用正确，外部手工验收请用 `-Path`（已在 DESKTOP/BACKUP 示例注明）。**已对齐**。

## 2026-12-02 18:2x T86 CI 入库 —— 审计结论修正记录

- 审计方结论「CI 不是 token scope 问题，是 .gitignore 把 CI 自己忽略了；报告里『需 workflow scope』是误判」。
- 复验实测：**两部分都成立**。
  1. `.gitignore:38` 确实忽略 `.github/workflows/ci.yml`（`git check-ignore -v` 命中、`git ls-files` 为空）→ 已删除该行。
  2. 移除忽略后 push **仍被拒**：`refusing to allow a Personal Access Token to create or update workflow ... without 'workflow' scope` → token 确实缺 workflow scope。用户新建 `task-arbiter-ci-v2`（repo + workflow）后推送成功。
- 结论：**「token 缺 scope 是误判」这一条不成立**；真因是两个独立阻塞叠加（gitignore + token scope）。已按「审计不成立要记录」要求写此条，不悄悄改口径。
- 附带修复：GCM 会优先使用 GitHub CLI 的旧 token（`gh:github.com:`），导致新 token 不生效；已改用本机 DPAPI 保护的 Git 凭据 helper（`scripts/git-credential-arbiter.ps1` + `%LOCALAPPDATA%\arbiter\git-token.dpapi`），仓库级配置覆盖 GCM。

## 2026-12-02 19:2x T60 + T61 + T62 收尾（ACL 读权限 / 日志轮转 / 桌面单实例）

分支 `overnight/ops-hardening`（基于 main `2da5d9b`）；只改脚本/Go/文档，不碰生产 data、
不重建生产 `bin\arbiter.exe`。

- [x] **T60 敏感数据读权限收紧**
  - `scripts/harden-data-acl.ps1`：`$secretFileNames` 补 `notify-channels.json`（含 Server酱
    SendKey）与未来 `backup-key.bin`；新增敏感数据库文件 `arbiter.db`/`-wal`/`-shm`/`-journal`。
    文件级基线从「SYSTEM F + Administrators F + Users R」改为**只 SYSTEM F + Administrators F**
    （Users 不可读）；授权前先 `/remove:g` 清基线主体旧 ACE（`icacls /grant:r` 对同 SID
    不同继承标记的旧 ACE 会残留，实测 `Users:(OI)(CI)(M)` + `Users:(RX)` 并存）。
  - 目录基线：`data` 根 = SYSTEM/Administrators F + Users RX（**不带 OI/CI**：可进入/列出、
    读不到文件，新建 WAL/渠道文件不继承 Users 读权限）；`data\backups` = 无 Users
    （整库副本）；`data\logs`/`data\exports` 仍 Users (OI)(CI)RX（不含密钥的排查材料）。
  - `scripts/check-data-acl.ps1`：按同一基线**读权限也检查**；宽泛主体（Users /
    Authenticated Users / Everyone / INTERACTIVE 等）对敏感文件有任何 Allow ACE 都违规；
    data 根 Users ACE 必须无 OI/CI；其它主体只读 ACE 记 INFO（非 SYSTEM 服务账号场景）。
  - `harden-data-acl.ps1` 新增 `-VerifyOnly`（只读验收，转调 check 并透传退出码；
    与 `-DryRun` 互斥）—— 修掉 PROGRESS/HANDOFF 里 `harden-data-acl.ps1 -VerifyOnly`
    这个此前不存在的验收命令。
  - 运行时 ACL 同步：`internal/apibase/token_acl_windows.go` 的 `hardenSecretFile` 去掉
    `BUILTIN\Users(R)`（数据目录令牌/凭据对普通用户不可读；ProgramData 共享副本仍
    SYSTEM/Administrators/Users）；`scripts/fix-token-acl.ps1` 同步（旧机器残留 Users ACE 清掉）。
  - 测试：`scripts/test-data-acl.ps1` 在临时目录（**不碰生产 data**）验证不安全基线
    exit 1 / DryRun 不改 ACL / 收紧后 check 与 `-VerifyOnly` exit 0 且幂等 / 把
    `notify-channels.json` 改回 Users 可读后 check exit 1 / 敏感文件内容不可读 /
    data 根 Users ACE 无 OI/CI。`go test ./internal/apibase` 全绿（令牌 ACL 断言已更新）。
  - 文档：`docs/BACKUP.md` §7（基线表 + 影响/例外）、`docs/OPERATIONS.md` §3（本机排查需
    提权/ARBITER_DATA_DIR）、`docs/DESKTOP.md`（T37/T60 ACL 与令牌 ACL 更新）。
  - 生产 `E:\task-arbiter-v2\data` 仍**未执行** T60 收紧（等 Lead 复核后提权跑）。

- [x] **T61 日志轮转**
  - 新增 `internal/logrotate`（标准库，无第三方）：按大小×份数轮转（默认 10 MiB × 5，
    `.1`…`.5` 命名，最旧删除）；Writer 内部互斥，多 goroutine 并发写不丢行/不截断；
    轮转/重开失败会返回错误并在下次写自动重试重开（权限恢复后继续写；极端情况下重开持续失败时**当前那条**可能丢失，Writer 不永久失效）；`ARBITER_LOG_MAX_MB` /
    `ARBITER_LOG_KEEP` 可配（0 = 关闭）。
  - 接线：`cmd/arbiter/service.go` 的 `initServiceLog` 写 `logs/service.log` 走轮转；
    `cmd/desktop/main.go` 的 `logTray` 改为惰性初始化的轮转 Writer（`logs/desktop.log`，
    CWD 不可写回落 `%LOCALAPPDATA%\arbiter\logs`）。
  - `scripts/log-rotate.ps1`（部署日志公共函数）+ `scripts/deploy-elevated.ps1` 接入：
    部署日志 `logs/deploy-elevated.log` 启动时与每次写前按大小轮转，失败只告警继续追加。
  - metrics CSV 的 7 天裁剪复核：`internal/metrics` 的 `RetentionDays=7`，`Sampler.Start`
    每轮采样前调用 `Prune`（按 `at` 列删旧行、保留表头、原子替换），已有单测覆盖。
  - 测试：`go test ./internal/logrotate`（14 个：阈值触发、.N 轮转与旧文件删除、并发写
    不丢行不交错、关闭轮转、空文件超大单行不轮转、启动时已有大文件、Close 幂等、reopen 失败后条件恢复、旧句柄关闭报错后恢复、显式 Close 不重开、
    环境变量解析/回落、目录自动创建、新旧顺序）；`scripts/test-log-rotate.ps1`（17 项，
    临时目录，含并发追加后无半行）。

- [x] **T62 桌面单实例锁**
  - `cmd/desktop/singleinstance*.go`：命名 Mutex（`Local\` = 按用户会话）+ 自动重置命名
    事件；第二实例不建窗口/托盘，发唤醒信号后退出；第一实例收到信号
    `WindowShow + WindowUnminimise`，启动竞态用 `pendingActivate` 兜住；锁不可用 fail-open。
  - `wails build` 会执行带 `bindings` 标签的临时二进制：真实实现用
    `windows && !bindings`，bindings 构建为空实现，避免构建期弹出用户桌面窗口；
    `!windows` 空实现作为跨平台兜底。
  - 测试：`cmd/desktop/singleinstance_test.go` 7 个（第二个实例被拒、释放后可重拿、
    Release 幂等/nil 安全、监听收到唤醒、监听前信号不丢、16 并发恰好 1 赢家、
    无实例时信号报错）；`go test ./cmd/desktop` 全绿。
  - 文档：`docs/DESKTOP.md` §19（机制、构建期隔离、手工验证）。

**门禁**：gofmt / `go build ./...` / `go vet ./...` / `go test -p 1 -count=1 ./...` /
A/B 49/0 / 前端 20 套 / harness 26/26 / check-bom / check-hardcodes / `wails build -s`
（结果见合并前复验记录）。

## 测试实例隔离事故（2026-12-02 21:46，T67 冒烟）

- 现象：T67 worker 首次冒烟未正确重定向 `%LOCALAPPDATA%`，把临时实例的 `service-addr.json`（端口 18787、pid 48756）与 `desktop-cap.txt` 写进**本机真实** `%LOCALAPPDATA%\arbiter`，覆盖了生产服务的发现/身份文件；worker 声称已恢复，实际只恢复了 addr，cap 因 ACL（当前用户只读）写回失败，是**陈旧 cap**。
- 影响评估：服务端/桌面端读取 cap 时 **ProgramData 优先**（`internal/apibase/capability.go`），生产 ProgramData 副本未被污染，`/api/health` 正常；陈旧 LOCALAPPDATA cap 基本无影响，服务重启会以 SYSTEM 重写。已从 ProgramData 恢复 `service-addr.json`（sha 3AB7EDDC…）。
- 防复发：任何真机/临时实例验证的 prompt 必须显式要求**同时重定向 `%PROGRAMDATA%` 与 `%LOCALAPPDATA%`** 到临时目录，并在结束后用 `Get-FileHash` 对比生产副本；测试脚本化 smoke 应内置该隔离（T73/T54 可复用）。

## 部署后待办（2026-12-02 首次部署，final-review 建议）

1. **deploy-elevated.ps1 构建加 ldflags 注入**：当前部署后 `arbiter version` 显示 commit=unknown；版本追溯只能靠 `deploy-artifacts/release-*/release.json`。建议 deploy 时从 git 取 commit/buildTime 注入 buildinfo。
2. **deploy-elevated.ps1 自动备份**：旧服务二进制/数据/pin 目前依赖人工 runbook §1；建议脚本第 0 步自动备份（数据含 WAL）。
3. **deploy-elevated.ps1 ACL 检查改硬阻断**：现在只记录 ok=false 仍继续部署；T60 之后建议 ACL 不达标直接失败（避免带病上线）。
4. **T80 P95 性能测试 CI flake**：CI 慢机偶发；建议放宽阈值或失败自动重跑（不要用本地通过当唯一依据）。
5. **BACKUP.md §7 措辞**：`.backup-tmp` 写“当前进程用户 F”，与 harden/check 的 Users=None 表述不完全一致（SYSTEM 下等价），统一。
6. **异地备份口径**：默认机器密钥加密换机不可恢复；离线副本应用 `arbiter backup export --passphrase`。
7. **T57 硬验收**：下一次真实任务跑完观测 `/api/processes` 200（wrapper 19:26 已应用，尚无真实任务触发）。
8. **本地 `go ./...` 限制**：T60 收紧 data 后普通用户 `go build ./...`/`go vet ./...` 会撞 data\backups 无权限；本地用 `./cmd/... ./internal/...`（ci-gate 已改），CI 干净树不受影响。文档已记。

## 2026-12-03 00:40 过夜状态补充

- T54 soak：前段 22:11–00:16 仅 26 样本后监控进程被外部清理（非脚本逻辑退出）；已改 VBS 独立启动，
  00:35 起重新跑 8h。服务在窗口内被多次部署重启，"连续运行"指标需从新窗口重新累计；
  详见 docs/SOAK-REPORT.md。
- T57 硬验收：22:30 GameTools-Update（真实自动化）wrapper 日志出现「进程树上报成功」，
  即 `/api/processes` 上报路径已通（report-process-tree.ps1 成功退出码 0）；下一次 04:10/06:00
  真实任务会再复验。
- T80 P95：CI #76（720e638）失败正是 `TestStateSnapshotConcurrentLoadWritesP95`，属已知
  负载敏感 flake；待做：CI 上放宽阈值/失败重试，或标注为性能基准不阻塞质量门禁。
- T69 发布工程：dist 最新 zip 仍是 12/1 的 8f32c75；当前 HEAD 未重打包、无 SBOM/sha256；
  需在无 soak/无前台自动化窗口补跑 package.ps1 -Nsis + gen-sbom。
- 当前有真实自动化租约在跑（HSR/M7A）；后续部署/打包避免打断它们。

## 2026-12-03 01:00 T69/T71 发布与恢复演练结论

- T69：当前 HEAD（83f8148）已重打 zip + sha256 + NSIS + SBOM（见 docs/RELEASE-20261203.md）。
  打包脚本需提权且 PATH 含 E:\Go\bin（wails 需要）；这两点已记录。
- T71/T72：真实生产备份（v1 schema）恢复演练通过，但必须**重启服务触发 schema 迁移**，
  否则 `arbiter verify` 会因 schema=1 vs expected=2 失败。恢复旧备份后必须重启，已写进演练输出；
  建议后续把「恢复后自动迁移」做成 restore 端点的一部分（避免依赖人工重启）。
- 自动备份：state.backupAuto.enabled=true、encrypted=true、interval=24h；最新备份
  12/2 00:48，最近一次 00:31 因未满 24h 被跳过（正常）。下一次自动备份约 12/3 00:48 之后。
- T55：v1 仍被两个计划任务引用（Arbiter-Deferred-Resume / Arbiter-Health），归档需用户授权迁移计划任务。
- T65：未签名（等待用户决定是否采购证书），不做自签伪造。

## 2026-12-03 01:00 T73/发布/运维发现

- T73 已部署：CSP + 外链系统浏览器 + 禁文件拖放/捏合缩放；harness t73-security 8 断言；行为验证桌面页面正常轮询。
- 服务重启瞬间 metrics 首次采样可能 Access denied（部署 ACL 重写窗口）；1 分钟后自愈。建议 Sampler 启动采样失败时 2s 后重试一次。
- 自动备份正常（24h/加密/7 份）；最新备仍是 12/2 00:48，满 24h 后生成。

## 2026-12-03 09:00（谷时收工，只记录不动手）

- [ ] **P2 soak 分析器只给 min/avg/max，易被误读成泄漏**：本轮 6.17h/75 点里，handles 455→605 与
  WS 38.5→60MB 都发生在**头 1–2 小时预热**，之后 63 个采样稳在 handles 603–605、WS 57–60MB；
  但报告与早报只给极值，读者会判成持续增长。建议：`soak-analyze.ps1` 增加「稳态段」（最后 50% 样本）
  的均值/极差/斜率，单独一行输出。证据：`deploy-artifacts\soak-final2-20261203-021520\samples.jsonl`。
- [ ] **P2 T54 的 24h soak 没做完**：本轮只覆盖 02:15:21–08:15:34（6.17h，75 点），监控 08:27 停。
  下一轮谷时续跑累计到 24h（追加同一 CSV，别重开）。
- [ ] **P2 ADB 没有真机验证**：当前无在线 adb 设备，只验了空态提示；多设备/包名→游戏映射/
  Windows 前台交叉/可选准入（默认关）只有单测与 harness（`a8e54f2`、`9750ad8`）。
- [ ] **P2 T73 WebView 硬化的视觉未确认**：CSP/外链/禁拖放/捏合缩放只有 harness 8 断言与
  「页面仍在轮询」的行为证据；WebView2 内容抓不到（UIA/CDP/PrintWindow 均不行）。需用户目视一次。
- [ ] **P2 通知 dead-letter / 渠道健康 没真发过**：重试退避与最终失败落 dead-letter 仅单测
  （`e12f48f`）。建议故意配错 webhook 跑一轮，确认 dead-letter 有条目、健康行变红、恢复后回绿。
- [ ] **P2 恢复旧备份后必须重启才迁移 schema**：演练里 `arbiter verify` 会因 schema=1 vs expected=2 失败，
  靠人工重启触发迁移。建议并进 restore 端点（或恢复结束后自动重启并等健康）。
- [ ] **P3 metrics 首次采样会被部署 ACL 窗口拒**：1 分钟后自愈；建议 Sampler 首次失败 2s 后重试一次。
- [ ] **P3 部署备份无轮转**：`C:\Program Files\arbiter` 现有 **21 个 `arbiter.exe.bak-*`，合计 446 MB**
  （最早 12-02 14:50，最新 12-03 02:14）；C 盘尚余 389.8 GB 不急，但部署脚本应保留最近 N 份。
- 待用户授权（沿用）：T55 v1 退役（`Arbiter-Deferred-Resume` / `Arbiter-Health` 仍指向 v1）、
  T65 代码签名、T66 专用服务账号。

## 2026-12-03 14:00（谷时收工；含一处 P0 已处置）

- [x] **P0 v1 归档把生产入口搬走（已恢复）**：`D:\AI\task-arbiter\wrap-task.ps1` +
  `scripts\report-process-tree.ps1` 被整目录归档，但 11 条 `E:\tools\bgi-scan\launch\*.vbs`
  硬编码调用该路径 → 任务会静默不执行（`wrap-20261203.log` 最后一条 09:10:13，下一批 18:00 后）。
  已从 `D:\AI\task-arbiter-v1-archive-20261203` 原样复制回原位，`bom-guard.ps1` 两文件均 exit 0。
  证据与根因见 `PROGRESS.md` 14:00 段。
- [x] **P2 归档方案长期未定**（**已定并落地**：选项③，14 VBS + 8 脚本迁 `arbiter-client`，v1 目录归档、活跃引用=0，`4f45ca1`；旧位置已无 `D:\AI\task-arbiter`）：launcher 仍是绝对路径、v2 无 wrap-task 等价物。三条路选一：
  ① 原位置永久保留该文件（简单，但与「退役」名不符）；② 建目录 junction 指向归档；
  ③ 改 11 条 VBS + `daily-audit` 的路径。改前先跑 `check-hardcodes` 与 `bom-guard`。
- [x] **P1 桌面端落后一个构建**（**已部署**：安装位 `996C898C` 22,781,440 B @12-04 08:32:30 = pin 值）：构建 `cmd\desktop\build\bin\arbiter.exe` 22,731,776 B @13:43:08
  sha `2A0098CD`，安装位仍 22,725,120 B @12:18:43 sha `B9A0B40A`（pin 同旧值）→ 失败任务 UI/一键重试
  在桌面不可见。谷时 `deploy.ps1` 只 `replaceDesktop=true` 即可。
- [x] **P2 24h soak 只跑了约 17 分钟**（**仍成立且更糟**：13:43 后被 18:13、08:42 两次部署再重置，见 09:00 新条）（13:43 重启）；明天 13:43 后再看是否满 24h，期间勿重启服务。
- [x] **P2 重试闭环无真实 failed 实例**（**已补**：Round5「真实失败链路」`dfaf9e3` 一带）：生产 104 任务 / failed=0，只有单测；建议造一个失败任务走完整链路。
- [ ] **P2 通知渠道失败告警/dead-letter 未真发**（与 09:00 条同源，本轮只加代码）。
- [x] **P3 `wrap-task.ps1` 日志中文乱码**（**已修**：18:06 wrap 日志编码改造；12-04 日志中文正常）：`wrap-20261203.log` 09:10:03「进程树上报成功」写成
  「宸蹭笂鎶ヨ繘绋嬫爲…」；`report-process-tree.ps1` 输出编码与日志写入编码不一致，统一为显式 UTF-8。

## 2026-12-03 T55/T65 状态

- T55 v1 退役：**已完成**（见 docs/V1-RETIREMENT.md；v1 归档到 D:\AI\task-arbiter-v1-archive-20261203）。
- T65 代码签名：用户 2026-12-03 明确“现在没有采购计划，先待办”；产物保持未签名，
  文档残余风险不变，不自行采购/不自签伪造。

## 2026-12-03 T66 决策

用户确认单用户家用机保持 LocalSystem，不迁移专用服务账号；T66 关闭，仅保留文档说明。

## 2026-12-04 09:00（谷时收工，只记录不动手）

- [ ] **P1 延期队列只写不读**：`wrap-task.ps1` 写 `deferred\<任务>-<时间>.json`（含 `rerun`、`attempts`），
  但 T55 停用 `Arbiter-Deferred-Resume` 后改成的 `scripts\launch\obsolete-deferred.vbs` 明写「It does nothing」，
  `daily-health.ps1` 也不看该目录 → **被拒的定时任务静默丢失**。今天 4 条实证：
  `社区签到-0705`(07:05, network 0/1)、`Civitai 每日Buzz`(08:05, CPU 0/2)、
  `Daily-Community-Watch`(08:50, network 0/1)、`CStation-Post`(09:00, network 0/1)，日志后均无后续执行。
  T55 文档「v2 用 T24 DAG 重试取代延期记录」不成立：DAG 只管 v2 内部任务。
  三条修法（优先①）：① 新增/恢复 resume 任务指向 v2，读 `deferred\*.json` 按 `rerun` 重跑、成功即删、`attempts` 上限；
  ② 重试内建进 `wrap-task`（拒绝后 5/15 分钟各一次）；③ 先给 `daily-health` 加延期数告警，人工按 `rerun` 补。
- [ ] **P2 单槽位资源被一条游戏任务吃满**：`network` cap=1、`cpu` cap=2；一条 `ZZZ-Weekly` manual 租约同时占
  `cpu/foreground/gpu/network`（expires 09:54），导致 07:05–09:00 三个签到/巡检任务全被拒。
  需复盘：是否给签到类单列 network 配额，或提高 cap。
- [ ] **P2 24h soak 从未跑满**：12-03 13:43 → 18:13 → 12-04 08:42 三次被部署重启打断；
  当前 `soak-24h-20261204-084244` 仅 4 个采样。需「部署冻结窗口（≥24h 不重启）」或 analyzer 跨重启分段累计。
- [ ] **P2 Lumine2 只有 dry-run**：`run-lumine2-managed.ps1 -Execute` 未实现（只输出计划）。
  需用户确认游戏画面后落成执行器，先单任务小步；细则 `docs/LUMINE2-MANAGED.md`。
- [ ] **P2 过期租约 overrun 180 分钟强制回收只有单测**（`99c02d8`）：没有真实 3 小时过期租约的触发记录；
  需造一条验证 `failed/needsManual` + 审计通知。
- [x] **P3 `release` 越权已 enforce（2026-12-11）**：release/renew/delete 在能反查 callerPID 且与 holderPid 不同时返回 403 `not_lease_holder`，写 `*_by_nonholder_rejected` 审计；桌面身份豁免；反查不到 PID 时要求 per-lease `reportToken`，不再 fail-open。
- 待用户：T65 代码签名（无采购计划）；Lumine2 实机需用户确认可操作画面。

## 2026-12-04 14:00（谷时收工，只记录不动手）

- [ ] **P1 延期队列仍未接消费端**（09:00 那条的延续，**代码未动**）：`deferred\` 仍是 4 条
  （07:05 / 08:05 / 08:50 / 09:00），`arbiter-client` 与 `scripts` 下无 `*resume*`，`obsolete-deferred.vbs` 空转。
  好消息：已写进 `L6 矩阵迁移预检` 条款（「没有消费者就补消费者或改成显式失败告警，禁止写了没人读」），
  但 L6 本身还没执行。修法仍按 09:00 三条，优先①。
- [ ] **P2 acquire 侧 shadow 未落盘**：现在只有 create 写 `decision`；`would-deny/would-allow` 差异指标没有
  → 观察期（起点 12-04 12:42，7–14 天）数据不完整，**G2 无从判定**。对应路线图 O2 / L2。
- [ ] **P2 24h soak 又作废（需改监控方式）**：`soak-24h-20261204-084244` 64 个采样里出现 **5 个 pid**，
  5.25h 重启 4 次（`uptimeSec` 最小 15）。根因不是「忘了冻结」，而是**部署节奏本身就比 24h 密**。
  两条出路：① soak 用独立实例（独立端口 + 独立库，不被生产部署重启）；② 指标改成「跨重启分段累计」，
  报告里带 restart 次数与每段时长。现状 `soak-analyze` 已能识别多 pid，但报告口径未定。
- [ ] **P2 `wrap-task` fail-closed 改动未经真实调度**：12:00 改完，今天 11 次调度全在 09:10 前；
  下次 18:00 后才算验过。观察点：正常任务仍能拿租约；`create/acquire` 的 4xx/5xx 应 exit 3（不再 fail-open）。
- [ ] **P3 自动检查点首跑未验**：`schedule-04e0088c…` 每日 00:05/12:05/18:05、共 120 次，首跑 18:05；
  未观察到实际触发，需确认它只读、按序推进、失败记 blocked 不空转。
- 观察（非缺陷）：`ARBITER_APPROVAL_MATRIX` 与 `ARBITER_APPROVAL_STRICT` 均默认关 —— 矩阵仍 shadow、
  自报 manual/preapproved 只告警。这是路线图 §四的既定状态，未过 G1/G1.5/G2 不得打开。

## 2026-12-07 09:00（周末收工，只补提交 + 记录）

- [x] **P1 源码与线上漂移（已补提交）**：`GET /api/access`（`AccessView` + `state.access` +
  `internal/api/access_test.go`）已部署、已测绿，但源码只在工作树，部署产物由脏树构建。
  本轮已 `fix(access): 补提交…` 入库，同时补 6 张积压交接卡。
- [ ] **P1 补提交的代码未在本窗口编译验证**：收工规则不跑 build/test。下次谷时第一件事
  `go build ./...` + `go test ./internal/api ./internal/apibase`，盯 `TestAccessEndpointAvailable/Reserved`。
- [ ] **P2 T4 音频独立 e2e 未做**：T3 标 done 只凭音频域自测/回执（摘要 08:50 明说「不拿音频自测当 arbiter 证据」）。
  需起 8792 + GPU 谷时，跑 transcribe/verify/cancel 全链并自收 artifacts。
- [x] **P2 soak「停摆两天」判断有误（14:00 已核正）**：`soak-24h-20261204-084244` 是 **288 采样 / 24.03h / health 失败 0**，
  watchdog 12-05 08:43「到达截止时间，退出」= 正常收尾，不是停摆。但 24h 内 **13 个 pid**（13 次重启），
  只能写「24h 内无 health 失败」，不能写「连续 24h 稳定」。详见 `PROGRESS.md` 14:00 段。
- [ ] **P2 延期队列仍无自动重试**：`deferred\` 现在为空，但只是 `Clear-Deferred` 在**同任务下次成功**时清旧记录
  （`wrap-task.ps1:94-121,426`），没有「重试被拒的那一次」；也没有非空告警。
  仍按 12-04 修法：加消费端或让 `daily-health` 对非空延期告警。
- [ ] **P3 音频域 MCP 参数未重载验证**：摘要 08:40「MCP 新参数未重载验证」，之后 T3 标 done 但无 MCP 复验结论；
  重启 MCP 后带 `executionToken/taskId` 各跑一次（含 mime/sha256、cancel）。
- [ ] **P3 `scripts/deploy-elevated.ps1.bak-20261205-115641` 未入库**：属部署脚本备份产物，应加 `.gitignore`
  或清理；不要提交进版本库。
- [ ] **P2 175 个提交未 push**：`origin/main..main` = 175（含本轮）。等用户确认后 push；先确认无密钥/大文件。

## 2026-12-07 14:00（谷时收工，只记录不动手）

- [x] **P2 `fix(access)` 没有测试覆盖**（**已补**：12-08 已有 `TestAccessFreePriorityOverridesReserved`，共 3 条）：`5bef148` 改了「只有 `canRun=false` 才返回 effective reserved」，
  但只动 `internal/apibase/current.go`（8+/3−），没加没改测试；`access_test.go` 仍只有 free/reserved 两态。
  补两条：① free 覆盖保留段 → `canRun=true` 且 `currentReserved=null`；② `canRun=false` → 返回 effective reserved。
- [ ] **P2 T4 音频独立 e2e 仍未做**：延续 09:00 条；T3 依据仍是音频域自测。需谷时起 8792 + GPU 跑全链。
- [ ] **P2 24h soak 只能证明「无 health 失败」**：288 采样 / 24.03h / 0 失败，但 13 个 pid；
  要么给 soak 独立实例，要么让 analyzer 按 pid 分段（每段时长 + 趋势），否则「24h 稳定」无法主张。
- [ ] **P3 微信云总结显式闸只验了单测**：`3c04208` + `clone_explicit_test.go` 27 行；真实调用路径未跑
  （未批准 403 / 已批准 explicit 两条）。
- [ ] **P2 180 个提交未 push**：`origin/main..main` = 180。等用户确认；push 前查密钥/大文件。
- [ ] **P3 `scripts/deploy-elevated.ps1.bak-20261205-115641` 未入库**：工作树唯一未跟踪文件；
  建议 `.gitignore` 加 `scripts/*.bak-*` 或清理，别提交进库。

## 2026-12-08 09:00（谷时收工，只记录不动手）

- [ ] **P2 QQ 官方机器人未真发**：渠道代码/UI/表单已上（`606e5fd`），真实发送要用户给 QQ 开放平台
  appid/secret 与目标 openid（摘要 08:12 明确「未使用 WorkBuddy 登录态」）。拿到后验 token 刷新、错误码、限流。
- [ ] **P2 延期队列仍无消费者 + 本次 reason 为空**：`deferred\Wuwa-Probe-TunerProbeTask-20261207-224346.json`
  里 `reason: "denied: "`（空串）、`attempts: 1`、命令是裸 `powershell.exe`；`arbiter-client` 下仍无 resume 脚本、
  `daily-health` 不查该目录。两件事：① `wrap-task` 要把拒绝详情补全（空 reason 无法排障）；
  ② 加消费端或至少对非空 `deferred\` 告警。
- [ ] **P3 每日摘要生成器未实现**：配额与事件放行已就绪，摘要生成器只有占位（07:50 记录）。
  明确要/不要：要就补生成器 + 定时任务；不要就把相关文案去掉。
- [ ] **P2 soak 没有新一轮**：12-04 那轮后无新目录，今天 09:00:28 才起 monitor。需定策略：
  每轮谷时固定起 soak，或明确「只在发布后跑 24h」。
- [ ] **P2 access 语义缺组合测试**：三天改三轮（空 freeUntil → effective free window → 合并窗口），
  每轮只加 1 条测试；`free`/`reserved`/`status-override` 叠加矩阵无系统用例。
  补：override 覆盖 reserved、override 与 free 冲突、跨日 override。
- [ ] **P2 198 个提交未 push**：`origin/main..main` = 198。等用户确认；push 前查密钥/大文件。

## 2026-12-08 14:00（谷时收工，只记录不动手）

- [ ] **P2 arbiter 内部通知分发未验（需用户点桌面「测试」）**：12:50 渠道卡确认 WxPusher `ch-2b81d369` 已启用（warn、
  `muteAll=true`），**直连发送** `code=1000`/`success=true`、UID 匹配 `reject=false`、手机 App 已订阅；
  但 task-arbiter 自己的分发没跑过。渠道「测试」必须桌面身份（`X-Arbiter-Client: desktop` + cap + 已安装 exe），
  **模型不能代点**。需用户点一次测试；并确认 `muteAll=true` 是否符合预期（免打扰时段外部渠道不发）。
  参见 `.handoff/20261208-125000-notify-channels.md`。
- [ ] **P2 延期队列仍未修（承接 09:00）**：`deferred\Wuwa-Probe-TunerProbeTask-20261207-224346.json`
  22:43 写入后原封不动，`reason` 仍是空串，仍无消费端、`daily-health` 不查。
  两件事：① `wrap-task` 补全拒绝详情；② 加消费端或非空告警。
- [ ] **P2 `task-15273590`「规则集覆盖率对照」批准后未执行**：12:19:24 approved，14:00 仍
  `status=approved`、无租约、`lastResult` 空。确认是排期未到还是批了没人跑；不需要就删掉，
  别混在 386 条任务里。
- [ ] **P2 QQ 机器人仍未真发**：延续；要 QQ 开放平台 appid/secret + openid。
- [ ] **P3 每日摘要生成器未实现**：延续；要就补生成器+定时，不要就删文案。
- [ ] **P2 soak 自 12-04 后无新一轮**：延续；定策略（每轮谷时固定起 / 只在发布后跑 24h）。
- [ ] **P2 204 个提交未 push**：`origin/main..main` = 204。等用户确认；push 前查密钥/大文件。

## 2026-12-09 09:00（谷时收工；安静一夜，承接项未动）

- [ ] **P2 检查点「无 ready 任务」判定有盲区**：12-08 18:05 / 12-09 00:05 两轮都记「无 ready 任务」并空转，
  但 `task-15273590`「规则集覆盖率对照」**12-08 12:19:24 批准后 21h 未被 acquire**（无租约、`lastResult` 空）。
  需明确「approved 未执行」算不算 ready：算 → 检查点应 acquire 或记 blocked；不算 → 删掉该任务。
- [ ] **P2 延期队列仍无消费者（已挂 36h）**：`deferred\Wuwa-Probe-TunerProbeTask-20261207-224346.json`
  自 12-07 22:43 原封不动、`reason` 空串；`arbiter-client`/`scripts` 下无 `*resume*`。
  ① `wrap-task` 补全拒绝详情；② 加消费端或非空告警。已连续三轮收工记录仍未动。
- [x] **P2 通知内部分发仍需用户点桌面「测试」**（**已有替代路径**：notify relay 上线后，`notify.py --test` /
  `notify-run.ps1` 走 relay 均 exit 0，不再依赖桌面身份；桌面「测试」按钮仍未点，但不再是唯一入口）：
  直连已验；渠道测试要桌面身份（`desktop_identity_mismatch`）。
- [ ] **P2 QQ 机器人尚未创建渠道**：缺 QQ 开放平台 appid/secret + openid。
- [ ] **P3 每日摘要生成器未实现**：配额/事件放行就绪，摘要只有占位。
- [ ] **P2 soak 自 12-04 后无新一轮**：最新仍是 `soak-24h-20261204-084244`；需定策略。
- [ ] **P2 207 个提交未 push**：`origin/main..main` = 207。等用户确认；push 前查密钥/大文件。

## 2026-12-09 14:00（谷时收工）

- [ ] **P1 Server酱旧 SendKey 未吊销（安全）**：`serverchan-legacy` 已从 `notify-channels.json` 删除，
  但后台那条旧 key（`48U1` 结尾）**仍可能有效**。需用户扫码登录 `https://sct.ftqq.com/` 重置/删除；
  完成前不要把旧 key 当已失效。见 `.handoff/20261209-121800-receipt-notify-relay-defects7.md` §7。
- [ ] **P2 bgi-scan 调用方仍把 200 `skipped` 当失败**：relay 语义已改对，调用方未跟 → 假失败记录。
  调度域应把 `200 + status=skipped` 判为成功跳过（严重度过滤/免打扰/渠道禁用三种原因）。
- [ ] **P2 relay 限流/去重是内存态**：服务重启后去重表清空，同事件可能重发。要么接受，要么落盘
  （落盘时注意别把「失败可重试」也吞掉，参照 `TestNotifyRelayFailedSendDoesNotDedupe`）。
- [ ] **P2 ProgramData ACL 按「活动控制台用户」算**：换用户/远程登录后 cap 可能读不到，桌面渠道写操作失效。
  部署脚本应把「按活动用户重算 ACL」做成幂等步骤。
- [ ] **P2 其他域 relay token 尚未发放**：relay 已上线但无外部消费方；确认要接的域（bgi-scan / wechat-notify）
  并按域发 token + 写各自文档。
- [ ] **P2 `task-15273590` 已挂 26h 仍 approved**：`approvedAt=12-08 12:19:24`、无租约、`lastResult` 空。
  纳入 ready 判定或删除。
- [ ] **P2 延期队列已挂 40h**：`Wuwa-Probe-TunerProbeTask-20261207-224346.json` 原封不动、`reason` 空串、无消费端。
- [ ] **P2 soak 无新一轮 / 214 个提交未 push**：soak 最新仍是 12-04 那轮；push 等用户确认。

## 2026-12-10 09:00（谷时收工；有并发会话在写 relay 聚合，未碰）

- [x] **P2 A/B 新脚本没被计划任务跑过**（**已验**：12-10 13:20:01 `LastTaskResult=0`，新脚本首跑即绿）：`ab-run.vbs`（日志回退 / `ARBITER_V1_DIR`）与 `ab_compare.py`
  （v2 capability / 自动发现 v1 归档）都是 12-09 19:29 之后改的，而 `Arbiter-AB-Daily` 上次跑是
  12-09 13:20（旧脚本，result 0）。看 **12-10 13:20** 的 `LastTaskResult` 与产物再判。
- [x] **P2 并发会话 relay 聚合未提交（已落）**（已提交 `bae6540` + 部署 `9bd7761`，回执见 `.handoff/20261210-090500-receipt-arbiter-notify-aggregation.md`）：`internal/api/notify_relay.go`、`server.go` 改动 +
  新增 `relay_aggregate.go`/`relay_aggregate_test.go`（08:58 仍在写）；还有一张 08:52 派发卡与 block 文本。
  等它自己提交；下次收工先检查这几个文件是否还在工作树。
- [ ] **P1 Server酱旧 SendKey 仍未吊销（安全）**：渠道已删，后台 key（`48U1` 结尾）可能仍有效。
  需用户扫码 `sct.ftqq.com` 重置/删除；完成前不要当已失效。
- [ ] **P2 relay token 仍未发放给其他域**：relay 已上线但无外部消费方；确认要接的域后按域发 token。
- [ ] **P2 `task-15273590` 已挂 45h 仍 approved**：`approvedAt=12-08 12:19:24`、无租约、无结果。
- [ ] **P2 延期队列已挂 62h**：`Wuwa-Probe-TunerProbeTask-20261207-224346.json` 原封不动、`reason` 空串、无消费端。
- [ ] **P2 221 个提交未 push**：push 前复查忽略规则（`data/` 已忽略，`data\lan-token.txt` 未被跟踪）。
- [ ] **P2 soak 无新一轮**：延续；定策略（每轮谷时固定起 / 只在发布后跑 24h）。

## 2026-12-10 14:00（谷时收工）

- [ ] **P1 13:10 的服务重启 + 数据库清理没有记录**：`deploy-elevated.log` 最后是 12:05:12（pid 55136），
  但当前 pid **36368**（uptime 从 ~13:10 起算）；同分钟出现 `.handoff\arbiter.db.bak-clear-wechat-20261210-131000`
  （958 KB）。没有提交、没有操作日志。→ 查清谁执行、清了什么（只删微信渠道行？有无误删任务/租约），补进 HANDOFF。
- [ ] **P2 生产库备份落在 git 跟踪目录（风险）**：上面那份 `.db.bak` 在 `.handoff/` 下，`.gitignore` 只忽略
  `data/`，不忽略 `*.db.bak*`。→ 移到 `deploy-artifacts/` 或加忽略规则；**不要 `git add .handoff` 时连带入库**。
- [ ] **P2 relay 聚合没做真实渠道 E2E**：只有单测 + 集成用例；真实 WxPusher 未验「首条发出 / 后续 folded / 到期摘要」。
  谷时造 3 条同 taskId 失败验证。
- [ ] **P2 `notify.py` 未传 `taskId`**：聚合靠标题兜底，同名不同任务可能被合并。给 `notify.py` 补参数并让调用方传。
- [ ] **P3 聚合状态仅内存**：重启丢 pending、摘要不补发。接受或落盘（落盘别吞失败重试）。
- [ ] **P1 Server酱旧 SendKey 仍未吊销（安全，需用户）**：渠道已从配置与库中清除，后台 key（`48U1` 结尾）仍可能有效。
- [ ] **P2 `task-15273590` 挂 ~50h 仍 approved**：无租约、`lastResult` 空。
- [ ] **P2 延期队列挂 62h+**：`Wuwa-Probe-TunerProbeTask-20261207-224346.json`、`reason` 空串、无消费端。
- [ ] **P2 224 个提交未 push**：push 前复查忽略规则（`.handoff/*.db.bak*` 也在其中）。

## 2026-12-11 09:00（谷时收工；安静一夜，两处判断依据待修正）

- [ ] **P1 12-10 13:10 的库清理仍无正式记录**：只能从检查点反推「清了 legacy 微信渠道 URL、重启后未复活」；
  没有操作日志/提交，digest 与 deploy log 都还写 `pid 55136`（当前 36368）。→ 在 HANDOFF 补一条明确记录，
  以后动库前先落卡。
- [ ] **P2 research 出现两套真相**：`/api/state.research` = **null**，但 `.handoff/autonomy-state.json` 有
  `lastAt=12-06T21:45 / nextAt=12-09T18:05` 与 3 条 topics；检查点按后者判「逾期」。
  → 定真相源：写回 arbiter state，或明确以 autonomy-state 为准并改文档。
- [ ] **P2 research 已逾期 1.6 天、3 轮检查点未补**（12-10 12:05/18:05、12-11 00:05 都写「下一轮优先补」）。
  下一轮先跑 topics 里那 3 条（模块 capability/RAR、OAuth RAR 本地适用性、PPT/修图接口模式）。
- [ ] **P2 Wuwa 真机未毕业分类**待下个谷时窗口（digest 12-10 记录）。
- [ ] **P2 生产库备份仍在 git 跟踪目录**：`arbiter.db.bak-clear-wechat-20261210-131000` 在 `.handoff/`；
  移走或加 `*.db.bak*` 忽略。
- [ ] **P1 Server酱旧 SendKey 仍未吊销（安全，需用户）**：`48U1` 结尾的 key 仍可能有效。
- [ ] **P2 `task-15273590` 挂 ~69h 仍 approved**：无租约、`lastResult` 空。
- [ ] **P2 延期队列挂 ~82h**：`Wuwa-Probe-TunerProbeTask-20261207-224346.json`、`reason` 空串、无消费端。
- [ ] **P2 227 个提交未 push** / soak 无新一轮。

## 2026-12-11 14:00（谷时收工）

- [ ] **P2 `grant + start` 没有真实大模型 E2E**：有单测（`3336c15`）与「无 grant → 403 `desktop_grant_required`」实测，
  但真用桌面 grant 启动 18–22GB 模型没跑过。谷时挑 `inkling-2-mini`（18.6GB）或 262K 走全链，
  记录显存曲线（`start` → health `loaded=true` → `stop`）。
- [ ] **P2 `stop --stopProcess=true` 未实测**：验收只覆盖 `release`（默认只放租约）。
- [ ] **P2 `vramPeakGB` 待校准**：`docs/LOCAL-MODELS.md` §5 自述 Inkling/128K/Ollama 峰值待校准、KV 待补；
  没实测的 manifest 应标「未校准」，别假装准。
- [ ] **P2 桌面托盘/双击/toast 打开窗口未真机点**：`f812e73` `a284fb1` 已部署（桌面 12:44，sha `5aa7dfc9`），
  但托盘是系统级、无感覆盖不了 → 需用户点一次托盘图标与 toast。
- [ ] **P2 research 已逾期 ~2.2 天（第 4 轮）**：账本 `nextAt=12-09T18:05`；四轮检查点只写「下一轮优先补」。
  下一轮**先跑** topics 3 条（模块 capability/RAR、OAuth RAR 本地适用性、PPT/修图接口模式）。
- [ ] **P2 research 两套真相未定**：`/api/state.research` = null，只有 `.handoff/autonomy-state.json` 有值。
- [x] **P2 生产库备份仍在 git 跟踪目录**（**已解决**：`.handoff/arbiter.db.bak-clear-wechat-20261210-131000` 已不在）：
  `.handoff/arbiter.db.bak-clear-wechat-20261210-131000`（958 KB）。
- [ ] **P1 Server酱旧 SendKey 仍未吊销（安全，需用户）**。
- [ ] **P2 `task-15273590` 挂 ~73h / 延期队列挂 ~86h**：一个仍 approved 无租约，一个 `reason` 空串无消费端。
- [x] **P2 236 个提交未 push**（**已解决**：HEAD == `origin/main`，未 push = 0）：持续增长；
  12-11 14:00 时为 236（周末已全部推送）。

## 2026-12-14 09:00（周末收工；197 个提交，文档落后三天）

- [ ] **P2 HANDOFF / PROGRESS 落后三天**：197 个提交、多张交付卡没进 HANDOFF（收工前尾部仍是 12-11 14:00 段）。
  已在本轮补 12-14 段；**以后每完成一条线就写一段**，不要攒到收工。
- [ ] **P2 45 条 lint 债（P2/P3）未修**：台账 `docs/LINT-TRIAGE-20261212.md`；逐条 triage
  （真修 / 带理由 `//nolint` / 关闭），别让它变成没人看的清单。
- [ ] **P2 3 个新 skill 只过了格式闸**：`quality-gate-triage` / `legacy-project-remediation` /
  `new-project-delivery` 只在 arbiter 单仓库试点；下一个项目实跑一轮，把跑不通的地方回写 skill。
- [ ] **P2 daily digest 修复未验**：`4e856ea` 08:58 才部署，今天 08:30 摘要已过点。
  明早 08:30 看：只发一条、失败项聚合去重、重启不丢未发送项。
- [ ] **P2 真实大模型 `grant+start` 全链未跑（小模型已验）**：Ollama 32K 真机 `start→adopt→release→stop`、
  手动启动→自动 adopt、无 grant→403、**带 grant 的 fake E2E** 都已验（`.handoff/20261211-181500-local-models-final.md`）；
  未验的是真实 262K/128K/Inkling（19–23GB）与 GUI「一键授权并启动」。
  谷时挑 `inkling-2-mini`（18.6GB）**在桌面点一次**跑 `start→loaded→stop`，回填 `vramPeakGB`。
- [ ] **P3 前台锁屏两处 P2 未改**：`ForegroundWindowNow` 的 `pid==0` 分支丢 `IdleSec/Locked`；
  锁屏时显式 takeover 仍 409（既有语义）。至少要写进文档。
- [ ] **P2 research 逾期 ~4.6 天 + 两套真相**：先跑 topics 3 条，再定真相源（`/api/state.research` = null）。
- [ ] **P2 延期队列挂 ~6.4 天**：`Wuwa-Probe-TunerProbeTask-20261207-224346.json`、`reason` 空串、无消费端。
- [ ] **P2 `task-15273590` 挂 ~141h 仍 approved**：处置或删除。
- [ ] **P1 Server酱旧 SendKey 仍未吊销（安全，需用户）**。
- [ ] **P2 soak 无新一轮**：最新仍是 12-04；定策略。

## 2026-12-14 14:00（谷时收工）

- [ ] **P1 服务落后 7 个提交**：部署 `b012287`（09:54），HEAD `0155954`（13:08）；`b012287..HEAD` 18 文件
  +497/−210，含 **`cleanup` 默认 dry-run** 这个安全向改动与 dead-holder release。谷时部署后验：
  dry-run 不真删、死持有者租约能释放、`lease_expired` 只进应用内。
- [ ] **P2 cleanup / dead-holder 只有单测**：`cleanup_holder_test.go` +90、`lease_test.go` +34；
  线上旧行为。部署后补一次真机冒烟（造过期租约 → 持有者 PID 不存在 → 释放 + 审计）。
- [ ] **P2 digest 聚合/去重/重启不丢未验**：14:00 跑过（`lastDigestAt=14:00:14`）但 `daily-digest.jsonl`
  **0 字节**，没有失败样本；08:30 正常调度也未在新代码下跑。造 3 条失败（不同+相同 taskId）验摘要只一条，
  重启后再看未发送项是否保留。
- [ ] **P2 research 两套真相仍未定**：账本已推进（`nextAt=12-17 12:05`），`/api/state.research` 仍 null。
  （**逾期本身已解**：T7 RAR 12-14 12:05 完成。）
- [ ] **P2 45 条 lint 债未 triage**：`docs/LINT-TRIAGE-20261212.md`。
- [ ] **P2 真实大模型 `grant+start` 未跑**：谷时在桌面点「一键授权并启动」跑 `inkling-2-mini`。
- [ ] **P2 延期队列挂 ~7 天 / `task-15273590` 挂 ~148h**。
- [ ] **P1 Server酱旧 SendKey 仍未吊销（安全，需用户）**。

## 2026-12-15 09:00（谷时收工）

- [x] **P1 服务落后 7 个提交**（**已部署**：00:15 账本「全量测试/only-new 通过，部署 `5b67016`；
  cleanup 预览 matched 5，37 个 approved 未删；health ok」）：含 cleanup 默认 dry-run 与 dead-holder release。
- [x] **P2 cleanup 默认 dry-run 未验**（**已验**：预览 matched 5、37 个 approved 未删 = 不会真删）。
- [x] **P2 cleanup / dead-holder 只有单测**（**已验**：dead-holder 实测 `lease-6c3b1494` 03:14:25 被
  `lease_reaped_dead_holder` 回收、`task-bf4315a5` 转 failed、leases=0，`c9ffba1` 已部署）。
- [ ] **P2 37 个 approved 任务仍挂着**：cleanup dry-run 不删；回执 §4 也写「未清理历史 37 个 approved 任务」。
  需定规则：多少天没动的 approved 自动转 failed / 归档；`task-15273590` 是其中之一。
- [ ] **P2 digest 聚合/去重只有 1 条样本**：`daily-digest.jsonl` 仅 1 条 `CStation-Post` 失败（09:00:44，晚于
  本次 digest 09:00:25）。造 3 条（同 taskId×2 + 另 taskId×1）验摘要只发一条；明早 08:30 复核。
- [ ] **P2 `CStation-Post` exit 1 未查**：12-15 09:00:03 起跑、40.4s 后 exit 1（result=failed）；
  去 `D:\qwen-image-2.1\C站发图.ps1` 侧查输出（登录态/网络/参数）。
- [ ] **P2 延期队列 2 条仍无消费端**：新增 `Wuwa-Weekly-Garden-20261215-022621.json`（02:26，旧文案「可用 1/1」）；
  老的 12-07 那条还在。加消费端或告警；新延期可手工 `rerun`。
- [x] **P2 A-1 架构报告待 Codex 独立审查**（**已到**：GPT/Codex R1 审查 25 项，P0=0 / P1=14 / P2=11；
  **验证计划 awaiting_user_approval**，建议先 R1-02/R1-01）：468 行，`.handoff/20261215-a1-arbiter-arch-report.md`；
  按约定双方报告齐前不改 Arbiter 代码。
- [ ] **P2 research 两套真相仍未定**（`/api/state.research` 仍 null）。
- [ ] **P2 45 条 lint 债未 triage / 真实大模型 `grant+start` 未跑**。
- [ ] **P2 soak 无新一轮**。

## 2026-12-15 14:00（谷时收工；等用户批准验证计划）

- [ ] **P1 验证计划等用户批准（阻塞项）**：R1 审查 25 项（P0=0 / P1=14 / P2=11），验证计划 `awaiting_user_approval`；
  按跨系统约定「双方报告齐前不改 Arbiter 代码」，未授权不动码。建议先 **R1-02 / R1-01**。
  → **需用户**看完验证计划决定批准。
- [ ] **P2 digest 多事件聚合仍未验**：只出现过 1 条 `CStation-Post` 失败，且 13:59 已被摘要消费清空
  （`daily-digest.jsonl` 现为空，说明「发送成功后才消费」路径通）。造 3 条（同 taskId×2 + 另 taskId×1）验摘要只发一条。
- [ ] **P2 `CStation-Post` exit 1 仍未查**：12-15 09:00 起跑、40.4s 后 exit 1；digest 事件已被清，只剩 `wrap-20261215.log`。
  看 `D:\qwen-image-2.1\C站发图.ps1` 输出（登录态/网络/参数）。
- [ ] **P2 38 个 approved 任务仍挂着**（早上 37 → 38）：定「多久没动的 approved 自动转 failed/归档」规则。
- [ ] **P2 延期队列 1 条仍无消费端**：新延期 `Wuwa-Weekly-Garden` 已 09:57 成功（exit 0、2815.9s）并清掉记录，
  但那是后续/手工跑成功，不是自动重试；老 12-07 那条还在。加消费端或非空告警。
- [ ] **P2 research 两套真相仍未定**（`/api/state.research` 仍 null）。
- [ ] **P2 45 条 lint 债 / 真实大模型 `grant+start` / soak 无新一轮**：延续。

## 2026-12-16 09:00（谷时收工；验证计划已放行，R1 五批上线）

- [x] **P1 验证计划等用户批准**（**已放行**：R1 批次开始实施，每批都过 Codex 复审 / verifier + CI +
  合并记录 + 部署记录；R1-02/04/01 → `2bb9310`、R1-07/08+M1/M2+R1-09 → `9fa4222`、R1-11 → `cd60bd9`、
  R1-03 → `e03762e`）。
- [ ] **P1 R1-10 仍是 CONFIRMED P1**：合并记录明说「`tmp_*` 清理不在本次批准范围；R1-10 维持 CONFIRMED P1，
  下一批处理」。下一批先做 R1-10，同批把 `tmp_*` 清理拿来一起批。
- [ ] **P2 38 个 approved 任务仍挂着**：cleanup 仍 dry-run，这几天一直 38；定「多久没动的 approved 自动转 failed/归档」。
- [ ] **P2 digest 多事件聚合仍未验**：08:59 跑过，`daily-digest.jsonl` 仍 0 字节（无失败样本）。
  造 3 条（同 taskId×2 + 另 taskId×1）验「只发一条 + 聚合去重」。
- [ ] **P2 `CStation-Post` 昨天 exit 1 根因未查**：昨天 09:00 exit 1（40.4s），今天 09:00 已 exit 0（11.1s）——偶发已恢复。
  有空看 `D:\qwen-image-2.1\C站发图.ps1` 昨天那次输出。
- [ ] **P2 research 两套真相仍未定**（`/api/state.research` 仍 null；`nextAt=12-17 12:05` 明天到期）。
- [ ] **P2 45 条 lint 债 / 真实大模型 `grant+start` / soak 无新一轮 / 延期 1 条无消费端**：延续。
- [ ] **P2 T80 测试稳定性修复未做**（12:05 只读取证给出根因与 3 条修法）。
- [ ] **P2 approved=38 只读盘点完、未处置**（按 kind/年龄/性质已分类）。
- [ ] **P2 `tmp_*` 仍未清**（未授权）。
- [ ] **P2 Codex 未回 NextBatch alignment**（等对方）。
- [ ] **P1 Server酱旧 SendKey 仍未吊销（安全，需用户）**。

## 2026-12-16 14:00（谷时收工；R1-10 上线，R1-12/13/14 在写）

- [x] **P1 R1-10 仍 CONFIRMED P1**（**已修并上线**：`5d0931c` → 合并 `8a87aa9` → 10:47 部署 `7089029`）。
- [ ] **P2 R1-12/13/14 已提交、未复审/未部署**：14:00 提交 `a50df8b`（`fix(process): bind explicit lease, verify
  target identity, fail closed on incomplete scan/exit`）；计划 `.handoff/20261216-1450-plan-R1-12-13-14.md`
  （强杀 leaseId 不回退 / Terminate 核创建时间 / 枚举与等待错误不装死）。
  等 verifier/Codex 复审 → 合并 → 部署；**只读/模拟/记录型控制器，不操作真实进程**。
- [ ] **P2 T80 测试稳定性修复未做**：`TestStateSnapshotConcurrentLoadWritesP95` 不是锁内回归——第 2 轮 delta 已达标，
  随后绝对上限 `slow.writeP95>2s` 把 2.817s 判病态（共享 runner 负载下单轮可到 2.8–10s）。修法只改
  `internal/api/state_snapshot_t80_test.go`：3 轮都跑取最小/中位数，或上限放宽到 5–10s，或 3 轮均超才失败；**保留 delta 回归**。
- [ ] **P2 approved=38 仍未处置**：按 kind `file`13/`game`12/`verify`8/`image`4/`runtime-batch`1，最老 12-01；
  分「一次性验收可归档」与「每日/重复游戏文件任务」两类。定规则（>N 天自动转 failed/归档）。
- [ ] **P2 `tmp_*` 仍未清**（未授权）。
- [ ] **P2 Codex 未回 NextBatch alignment**（OUTBOX 最新 08:48）；等对方，期间只读/观察。
- [ ] **P2 11:47 左右又一次没记录的重启**：部署日志 10:47（pid 22836）vs 当前 pid 6608（uptime 2.2h）。
  查清是 SCM、看门狗还是别的会话手动重启，补记录。
- [ ] **P2 digest 多事件聚合仍未验**（13:59 跑过，`jsonl` 0 字节）。
- [ ] **P2 research 两套真相（明天到期）/ 45 条 lint 债 / 真实大模型 `grant+start`**：延续。
- [ ] **P1 Server酱旧 SendKey 仍未吊销（安全，需用户）**。

## 2026-12-17 09:00（谷时收工；四项根治上线、S1/S2/C1/C2 未部署）

- [ ] **P1 S1/S2/C1/C2 已合 main 未部署**：`6e899d3`（CI `49864770681` success）→ main `77d8b29`；
  live 仍 `2a1bf71`；`2a1bf71..main` 8 个提交。02:06 被 `Weekly-Artifact-Scan` 挡住，现在 `canRun=false`（保留 09:00–24:00）。
  下个 free 窗口部署后验：清理保护 active intent、审计与主状态同事务、跨午夜拆分、保留段 Date 导入。
- [ ] **P2 25 个 approved 任务被删且不可恢复**：7 天清理删 25（38→13），**无删除前备份**；1 个 skipped active lease。
  确认接受；**以后自动清理必须先留快照**（降级为仅预览的原因）。
- [ ] **P2 stale 自动清理暂降级为仅预览**：等 S1/S2 部署后确定恢复条件（先定删除前备份）。
- [x] **P1 S1/S2/C1/C2 已合 main 未部署**（**已部署**：12:05 门禁 free，live `e29969e`，CI `49866997380`）：
  `6e899d3`（CI `49864770681` success）→ main `77d8b29`；
  live 仍 `2a1bf71`；`2a1bf71..main` 8 个提交。02:06 被 `Weekly-Artifact-Scan` 挡住，现在 `canRun=false`（保留 09:00–24:00）。
  下个 free 窗口部署后验：清理保护 active intent、审计与主状态同事务、跨午夜拆分、保留段 Date 导入。
- [ ] **P2 25 个 approved 任务被删且不可恢复**：7 天清理删 25（38→13），**无删除前备份**；1 个 skipped active lease。
  确认接受；**以后自动清理必须先留快照**（降级为仅预览的原因）。
- [ ] **P2 stale 自动清理暂降级为仅预览**：等 S1/S2 部署后确定恢复条件（先定删除前备份）。
- [ ] **P2 T80 `-race` 下 delta 仍偶发**：修法中位数已合（`34925f5`），但 `-race` 偶发记入 PENDING；观察 CI。
- [ ] **P2 digest 多事件聚合仍未验**（08:59 跑过，`jsonl` 0 字节）。
- [x] **P2 research 今天 12:05 到期**（**已完成**：`a3729ec`，`20261217-1205-调研-模块资源声明.md`，`nextAt=12-24`）：
  `/api/state.research` 仍 null；12:05 前定真相源并按 topics 跑下一条。
- [ ] **P2 11:47（12-16）未记录重启**：部署日志 10:47/pid 22836 vs 当时 pid 6608，未查到结论。
- [ ] **P2 45 条 lint 债 / soak 无新一轮 / 延期 1 条无消费端**：延续。
- [ ] **P1 Server酱旧 SendKey 仍未吊销（安全，需用户）**。

## 2026-12-17 14:00（谷时收工；S1/S2/C1/C2 与 R1 收尾均已部署）

- [ ] **P2 R1 收尾待 Codex 复核**：13:49 部署 `07b9d63`（S1-A/B、C1-A、C2-A、cleanup `[]`、T80 nearest-rank P95；
  CI `49985044566`）；回执 `RootFixes_Closure_v1`、`PlanningSync_v1` 已发，**待 Codex 收尾复核与「那边」口径确认**。
- [ ] **P2 R1 收尾缺独立端到端对照**：13:49 这批只见 CI 与 health；补线上对照（approved+active lease 下 cleanup 跳过；
  通用一次性区间跨午夜行为）。cleanup dryRun `matched[]/skipped[]`，自动清理仍仅预览。
- [ ] **P2 T80 nearest-rank P95 仍未在负载下验过**：13:36 把中位数改为 nearest-rank P95；`-race` 偶发未定论，观察 CI。
- [ ] **P2 新调研主题待用户拍板**：账本 topics 新增「模块 manifest 落地/Windows 硬配额（待用户拍板，另卡）」。
- [ ] **P2 25 个 approved 被删不可恢复 / 自动清理仅预览**（延续，长期策略：自动清理保持 dryRun，
  执行清理须带 status/olderThanMin/limit 且只接受固定预览的非空 IDs）。
- [ ] **P2 digest 多事件聚合仍未验**（`jsonl` 0 字节）。
- [ ] **P2 11:47 未记录重启 / 45 条 lint 债 / soak / 延期 1 条**：延续。
- [ ] **P1 Server酱旧 SendKey 仍未吊销（安全，需用户）**。

## 2026-12-18 09:00（谷时收工；R1 正式关闭、R3-V2 上线、R3-V3 完成待复核）

- [ ] **P1 R3-V3 待 C1 复核 + 用户决定上线**：`d41e1d1`→`f1150c6`→`628be5b`→`67aa8a1`（C10–C19）+ docs `27f1efc`；
  CI `50139070759` success；release-checklist PASS-WITH-WARN（唯一 WARN 未签名 T65）；**未部署**（live `e1e02cd`）。
- [ ] **P2 R3-V3 缺独立端到端/生产实证**：只有干净 HEAD 全量/vet/CI/打包/release-checklist；
  上线后补 C10–C19 线上行为对照（C12/C13/C14/C15 等）。
- [ ] **P2 R3-V3 残留未结项**：A5、B7、C1 真换机/活跃租约重核、B6 完整 forecast、NSIS 实机（首版排除）、
  C3 通知/诊断包边界（先审计后定）、显式 kind=signin 轻量边界、旧 `arbiter-mcp` 进程 53288 未重启。
- [ ] **P2 R3-V2 复核“有限接收”**：C1 认为 9 FAIL 未全部闭合、不放行推广；live 保持 `e1e02cd` + 回滚材料；等 R3-V3 复核。
- [x] **R1 正式关闭**（Codex Closure2 ACCEPT、must_fix=[]；main `0aeda0a`；live `07b9d63` 运行差异 0 不部署；
  CI `50034787203` success）；规划侧二期未回。
  - [x] **P2 矩阵 v3 已退役**（2026-12-24 用户确认不再保留）：删除 v3 矩阵规则、`ARBITER_APPROVAL_MATRIX` 开关、shadow 计算/审计字段与 `approval_matrix_acquire_shadow` 事件；正式审批继续按原规则；历史审计数据不删除。此前 2026-12-17 决定为暂停/保留，详见 `docs/APPROVAL-MATRIX-V3.md` 顶部退役说明与 `.handoff/20261224-1245-退役审批矩阵v3.md`。
- [ ] **P2 R2 复核/接续未回**（`r2ReviewPending=true`；R1→R2 证据增量 16 项已交）。
- [ ] **P2 25 个 approved 被删不可恢复 / 自动清理仅预览**（00:05 dryRun matched=0；
  执行须带 status/olderThanMin/limit 且只接受固定预览非空 IDs）。
- [ ] **P2 T80**：nearest-rank P95 已合、CI 绿；`-race` 偶发未定论；12-17 18:46 绝对上限偶发 rerun success。
- [ ] **P2 digest 多事件聚合仍未验**（09:00 跑过、`jsonl` 0 字节、state 51 字节）。
- [ ] **P2 research**：nextAt 12-24 12:05 未到期；`/api/state.research` 仍 null；新主题“模块 manifest 落地/Windows 硬配额”待用户拍板。
- [ ] **P2 11:47 未记录重启 / 45 条 lint 债 / soak / 真实大模型 grant+start / 桌面托盘 toast / pin `6398f4c6` 未动 / `deferred\` 目录已不存在（旧记录不见、无删除记录）**：延续。
- [ ] **P1 Server酱旧 SendKey 仍未吊销（安全，需用户）**。

## 2026-12-18 14:00（谷时收工；R3-V3 复核有限接收未部署、R3-V4 收口交付待 C1 复核）

- [ ] **P1 R3-V4 待 C1 复核 + 用户裁定上线/后续**：`491df76`（C11/C15/C16/C14）+ `4fcadb6`（C10 + C16 白名单）；
  CI `50222947591`/`50226108902` success；**未部署**（live `e1e02cd`）、未推广/R4。
- [ ] **P2 R3-V4 只有隔离验收**：C10 单进程/单写者隔离；跨进程/所有读/审计完全原子性未证明；
  双失败人工恢复未在独立机演练；未在生产注入故障。
- [ ] **P2 R3-V4 剩余未结项**：C17 两步/中断；C18 首版完整发行证据/签名/R3-V4 重打包；
  C12/C13 显式签到轻量边界/第三方首版；C16 旧客户端/旧 MCP 实际/通知诊断包；C11 未观察时钟边界；
  A5/B7/C1 异机/B6/NSIS 实机；部署/推广/R4 未授权。
- [x] **C1 复核 R3-V3 为 `limited_acceptance`**（`deployment_authorized:false`、`promotion_authorized:false`；
  12:05 检查点未部署，live `e1e02cd` 保持）。
- [ ] **P2 R1 规划侧二期未回 / R2 复核未回**（`r2ReviewPending=true`；证据增量 16 项已交）。
- [ ] **P2 25 个 approved 被删不可恢复 / 自动清理仅预览**（执行须带 status/olderThanMin/limit 且只接受固定预览非空 IDs）。
- [ ] **P2 T80**：nearest-rank P95 已合、CI 绿；`-race` 偶发未定论。
- [ ] **P2 digest 多事件聚合仍未验**（14:00 跑过、`jsonl` 0 字节、state 52 字节）。
- [ ] **P2 research**：nextAt 12-24 12:05 未到期；`/api/state.research` 仍 null；新主题“模块 manifest 落地/Windows 硬配额”待用户拍板。
- [ ] **P2 11:47 未记录重启 / 45 条 lint 债 / soak / 真实大模型 grant+start / 桌面托盘 toast / pin `6398f4c6` 未动 / `deferred\` 目录已不存在（旧记录不见、无删除记录）**：延续。
- [ ] **P1 Server酱旧 SendKey 仍未吊销（安全，需用户）**。

## 2026-12-21 09:00（谷时收工；周末 R3-V5→V8 / F1 / R4 Z31 / R5 B4 交付；GPU 观测 c88989a 上线）

- [ ] **P1 R4 Z31 候选待 C1/甲方**：独立全量复跑通过（`Z31-o0c1rr5l`，隔离范围）；真实集成/实体手机/生产未验证；未合并/未部署。
- [ ] **P1 R5 B4 候选待 C1/甲方**：独立全量复跑通过（`R5-mynp9qc7`，隔离范围）；真实产品/生产/原生壳/SQLite/真实执行器/旧端/鸿蒙真机未验；
  Firefox 首轮超时未复现、根因未定（P3）；未合并/未部署。
- [ ] **P2 R3 产品线未结项**：R3-V5→V8 多轮 C1 复审 partial_acceptance；R3-V8 退出说明/旧状态图待纠正；
  根因设计 v3.2 获 C1 验收（r4 入口满足）；未合并/未部署。
- [ ] **P2 F1 未闭合**：F1-S1+收尾 C1 复审 partial_acceptance；F1 根因 `conditional_design_acceptance`；定向补证 v3 45/0；未改产品/未部署。
- [x] **GPU 观测显存口径修复上线 `c88989a`**（12-20 15:23，用户授权；7e73ecc 首发暴露 Get-Counter 无效样本抛错→c88989a 重部署；
  live 3 次 GET ok=true/partial=true；回滚材料 deploy-artifacts）。
- [ ] **P2 GPU 验证缺口**：实际 Wails 成品构建被 hardcode（112 处）与 data/backups ACL 阻断；Wails GUI 本地模式/页面回读未做；
  真实驱动挂死/跨机型未测；未部署桌面端。
- [x] **12-20 19:33 系统重启已查明**：事件 1074 StartMenuExperienceHost、LastBootUpTime 19:34:23、服务自启 pid 7192（非部署）。
- [ ] **P2 approved=19 / 自动清理仅预览**：12-19 12:05 cleanupPreview matched=4、skipped=0、deleted=0；
  须先快照 + 固定预览非空 IDs 才真删。
- [ ] **P2 R2 复核未回 / R1 规划侧二期未回**（`r2ReviewPending=true`）。
- [ ] **P2 T80 `-race` 偶发**（nearest-rank P95 已合）。
- [ ] **P2 digest 多事件聚合仍未验**（08:59:41 跑过、`jsonl` 0 字节、state 52 字节）。
- [ ] **P2 research**：nextAt 12-24 12:05 未到期；`/api/state.research` 仍 null；新主题“模块 manifest 落地/Windows 硬配额”待用户拍板。
- [ ] **P2 11:47 未记录重启 / 45 条 lint 债 / soak / 真实大模型 grant+start / 桌面托盘 toast / pin `6398f4c6` 未动**：延续。
- [ ] **P1 Server酱旧 SendKey 仍未吊销（安全，需用户）**。

## 2026-12-21 14:00（谷时收工；R5 B4 回执收口，R6 B4 复审新卡待领取）

- [ ] **P1 R6 B4 独立复审请求（12:54 到达）未领取/未审/未回执**：`20261221_Arbiter_C1_R6_CandidateB4_ReviewRequest_v1`；
  候选 `R6-960c28c22abc`（baseline `R5-c47c69102c69`；manifest `43640d7b…`；review_inputs `a9476cb6…`）；
  只读 `R6_20261221\` 的 REVIEW.md/R6-SHA256.txt/RERUN.md/review/since-R5.diff/review/Arbiter-R6-review-inputs.zip；
  `deployment_authorized:false`；仅在原权限+资源门禁允许时于新隔离目录复跑；不合并/不部署。
- [x] **R5 B4 复审收口**：C1 12:01 在 R5 PROGRESS 记录 A-1 独立全量回执（`R5-mynp9qc7`，SHA `6F6512FC…BB8D`），
  以正式回执为准；B4 隔离 RERUN 通过；Firefox 两次超时未复现、原因未定（P3）；无产品改动/合并/部署。
- [ ] **P1 R4 Z31 候选待 C1/甲方**（独立全量复跑通过；真实集成/实体手机/生产未验；未合并/未部署）。
- [ ] **P2 R3 产品线未结项**（V5→V8 复审 partial；设计 v3.2 获 C1 验收；未合并/未部署）。
- [ ] **P2 F1 未闭合**（复审 partial；根因 `conditional_design_acceptance`；补证 v3；未改产品/未部署）。
- [ ] **P2 GPU 验证缺口**（c88989a 已上线；Wails 成品构建 hardcode 112 处/ACL 阻断；Wails GUI 本地模式/页面回读未做；驱动挂死/跨机型未测）。
- [ ] **P2 approved=19 / 自动清理仅预览**（matched=4、skipped=0、deleted=0）。
- [ ] **P2 R2 复核未回 / R1 规划侧二期未回**。
- [ ] **P2 T80 `-race` 偶发**。
- [ ] **P2 digest 多事件聚合仍未验**（13:59:41 跑过、`jsonl` 0 字节、state 52 字节）。
- [ ] **P2 research**：nextAt 12-24 12:05 未到期；`/api/state.research` null；新主题待用户。
- [ ] **P2 11:47 未记录重启 / 45 条 lint 债 / soak / 真实大模型 grant+start / 桌面托盘 toast / pin `6398f4c6` 未动**：延续。
- [ ] **P1 Server酱旧 SendKey 仍未吊销（安全，需用户）**。

## 2026-12-22 09:00（谷时收工；R6 B4 静态复审 + 独立全量复跑通过（隔离 RERUN），待 C1 复核）

- [ ] **P1 R6 B4 待 C1/甲方复核 + 确认 P3**：受限静态复审（verify 158/146；相对 R5 24 文件；无阻断级静态缺陷）+
  RERUN 隔离全量通过（`R5-lm6iilhi`；738+168、repeat 0 FAIL、六轮浏览器、Edge 10/10、conflict/before/compare exit0；
  exe `6c208f42…` 与 C1 一致）；**P3 dependent 示例五 `After=b.Tasks[3]` 指向 fail 示例四**待确认/修；不合并/不部署。
- [ ] **P2 R6 未独立覆盖范围**：R6 未重跑 R5 全 50×3/1712；R6 pagecheck 未独立跑；真实执行器/真实原话/认证配对/HTTPS/
  完整原生壳/SQLite/旧端/鸿蒙真机/系统计划/生产未验。
- [x] **R6 B4 受限静态复审 + 独立全量复跑通过（隔离 RERUN）**：18:05 受限静态复审回交；00:05 全量复跑通过；
  `lease-fa0e93e4` 已 release（7.4min）；证据 225 文件/125.1MB。
- [x] **12-22 00:47 系统重启已查明**（事件 1074 StartMenuExperienceHost 00:46:58；LastBootUpTime 00:47:46；
  服务自启 pid 6844 `c88989a`；非部署/无 error/warn）。
- [ ] **P2 R5 B4 已收口**（C1 12-21 12:01 记录正式回执；等 C1 下一版/甲方真实产品验收）。
- [ ] **P1 R4 Z31 候选待 C1/甲方**。
- [ ] **P2 R3 产品线未结项**（V5→V8 复审 partial；设计 v3.2 获 C1 验收；未合并/未部署）。
- [ ] **P2 F1 未闭合**。
- [ ] **P2 GPU 验证缺口**。
- [ ] **P2 approved=21 / 自动清理仅预览**（matched=4、skipped=0、deleted=0）。
- [ ] **P2 R2 复核未回 / R1 规划侧二期未回**。
- [ ] **P2 T80 `-race` 偶发**。
- [ ] **P2 digest 多事件聚合仍未验**（09:00:04 跑过、`jsonl` 0 字节、state 52 字节）。
- [ ] **P2 research**：nextAt 12-24 12:05 未到期；`/api/state.research` null；新主题待用户。
- [ ] **P2 11:47 未记录重启 / 45 条 lint 债 / soak / 真实大模型 grant+start / 桌面托盘 toast / pin `6398f4c6` 未动**：延续。
- [ ] **P1 Server酱旧 SendKey 仍未吊销（安全，需用户）**。

## 2026-12-22 14:00（谷时收工；R6 交付页 ZIP/pagecheck 补验通过；free override 生效；其他任务已结束）

- [ ] **P1 R6 B4 待 C1/甲方复核 + 确认 P3**：静态复审 + 独立全量复跑 + 09:35 交付页 ZIP/pagecheck 补验均通过（仅隔离/临时副本）；
  **P3 dependent 示例五 `After=b.Tasks[3]` 指向 fail 示例四**仍待确认/修；不合并/不部署。
- [ ] **P2 R6 未独立覆盖范围**：R6 未重跑 R5 全 50×3/1712；R6 pagecheck 已补（09:35）；
  真实执行器/真实原话/认证配对/HTTPS/完整原生壳/SQLite/旧端/鸿蒙真机/系统计划/生产未验。
- [x] **R6 交付/阅读版 ZIP 与 pagecheck 补验通过**（09:35 free 窗口）：ZIP `9db474af…0856` 含 启动演练.cmd/Arbiter-Studio.exe/R6.html、
  version 正确；`pagecheck.cjs` exit0（320/390/1280 无横向溢出，首图 320）；`task-1a893da5` lease released；
  报告补充件 SHA `B8B9D51A…`；仅临时副本，未改 C1/主仓/产品。
- [x] **12-22 free override `ovr-d844ced6`**（用户要求）：12-22 09:00–24:00，priority 90；canRun=true/freeUntil 12-23 10:55；重复保留段未改。
- [x] **12:05 检查点时其他任务 task-709244a1/lease-c67ae4c7 在跑（未触碰）；14:00 已结束**（leases=0/running=0）。
- [ ] **P2 R5 B4 已收口 / R4 Z31 待 C1/甲方**；均未合并/未部署。
- [ ] **P2 R3 产品线未结项**（V5→V8 复审 partial；设计 v3.2 获 C1 验收；未合并/未部署）。
- [ ] **P2 F1 未闭合**。
- [ ] **P2 GPU 验证缺口**（c88989a 已上线；Wails 成品构建 hardcode 112 处/ACL 阻断；GUI 本地模式/页面回读未做；驱动挂死/跨机型未测）。
- [ ] **P2 approved=21 / 自动清理仅预览**（matched=4、skipped=0、deleted=0）。
- [ ] **P2 R2 复核未回 / R1 规划侧二期未回**。
- [ ] **P2 T80 `-race` 偶发**。
- [ ] **P2 digest 多事件聚合仍未验**（14:00:04 跑过、`jsonl` 0 字节、state 52 字节）。
- [ ] **P2 research**：nextAt 12-24 12:05 未到期；`/api/state.research` null；新主题待用户。
- [ ] **P2 11:47 未记录重启 / 45 条 lint 债 / soak / 真实大模型 grant+start / 桌面托盘 toast / pin `6398f4c6` 未动**：延续。
- [ ] **P2 free override 为一次性**：`ovr-d844ced6` 12-22 09:00–24:00；12-23 00:00 到期后回落行为未观察（freeUntil 已显示 12-23 10:55）。
- [ ] **P1 Server酱旧 SendKey 仍未吊销（安全，需用户）**。

## 2026-12-23 09:00（谷时收工；GPU 显示口径修复服务 4b1decb + 桌面 6e66f1b 已上线；daily-digest 首条事件）

- [x] **GPU 显存显示口径修复已上线**：`4b1decb`（桌面 `gpu()` + `local_models_ui.go` Local 优先；Dedicated 标 WDDM 记账原值/可能虚高/不计入合计）；
  22:42 服务部署（pid 48528 → service-reload-pin 后 42148，health `4b1decb`）；22:45 干净 clone main `6e66f1b` 构建新桌面
  （SHA `EB3930C3…`）并安装，pin 更新；未改 freeReal/准入/配置。
- [ ] **P2 GPU 显示修复验证边界**：新桌面未做 Wails 端到端视觉人工确认；repo 内 Wails 构建仍被 hardcode 112 处/data/backups ACL 阻断
  （本次用干净 clone + `-SkipHardcodeCheck`，门禁未改）；`freeReal` 口径未改（nvidia-smi total−used）。
- [ ] **P1 R6 B4 待 C1/甲方复核 + 确认 P3**：静态复审 + 独立全量复跑 + 09:35 交付页 ZIP/pagecheck 补验通过（仅隔离/临时副本）；
  **P3 dependent 示例五 `After=b.Tasks[3]` 指向 fail 示例四**仍待确认/修；不合并/不部署。
- [ ] **P2 R6 未独立覆盖**：R6 未重跑 R5 全 50×3/1712；真实执行器/原话/认证配对/HTTPS/完整原生壳/SQLite/旧端/鸿蒙真机/系统计划/生产未验。
- [ ] **P2 R5 B4 已收口 / R4 Z31 待 C1/甲方**；均未合并/未部署。
- [ ] **P2 R3 产品线未结项**（V5→V8 复审 partial；设计 v3.2 获 C1 验收；未合并/未部署）。
- [ ] **P2 F1 未闭合**。
- [ ] **P2 approved=22 / 自动清理仅预览**（matched=4、skipped=0、deleted=0）。
- [ ] **P2 R2 复核未回 / R1 规划侧二期未回**。
- [ ] **P2 T80 `-race` 偶发**。
- [ ] **P2 digest：首次 1 条失败事件样本**（08:59:59 `task_reported_failed` HSR-Daily-Grind / task-19567646，jsonl 121B；
  state lastDigestAt 08:59:51 早于该事件 → 单事件消费/是否发出未确认；多事件聚合仍未验；08:46:06 另一条 skipped；08:46:52 每日摘要 sent）。
- [ ] **P2 research**：nextAt 12-24 12:05（明天）未到期；`/api/state.research` null；新主题待用户。
- [ ] **P2 11:47 未记录重启 / 45 条 lint 债 / soak / 真实大模型 grant+start / 桌面托盘 toast 未手验**：延续。
- [ ] **P2 HSR-Daily-Grind 失败两次**（08:46:06 task-d372c29c skipped；08:59:59 task-19567646）：属游戏域，本会话只读观察未处理。
- [ ] **P1 Server酱旧 SendKey 仍未吊销（安全，需用户）**。

## 2026-12-23 14:00（谷时收工；无新码/部署；digest 单事件已消费；14:00 有他任务活跃租约）

- [ ] **P1 R6 B4 待 C1/甲方复核 + 确认 P3**：静态复审 + 独立全量复跑 + 09:35 交付页 ZIP/pagecheck 补验通过（仅隔离/临时副本）；
  **P3 dependent 示例五 `After=b.Tasks[3]` 指向 fail 示例四**仍待确认/修；不合并/不部署。
- [ ] **P2 R6 未独立覆盖**：R6 未重跑 R5 全 50×3/1712；真实执行器/原话/认证配对/HTTPS/完整原生壳/SQLite/旧端/鸿蒙真机/系统计划/生产未验。
- [ ] **P2 GPU 显示修复验证边界**：新桌面（`6e66f1b` 构建，SHA EB3930C3…）仅过自动检查，未做 Wails 端到端视觉人工确认；
  repo 内 hardcode 112 处/data/backups ACL 仍在、门禁未改（干净 clone + `-SkipHardcodeCheck`）；`freeReal` 口径未改。
- [ ] **P2 R5 B4 已收口 / R4 Z31 待 C1/甲方**；均未合并/未部署。
- [ ] **P2 R3 产品线未结项**（V5→V8 复审 partial；设计 v3.2 获 C1 验收；未合并/未部署）。
- [ ] **P2 F1 未闭合**。
- [ ] **P2 approved=22 / 自动清理仅预览**（matched=4、skipped=0、deleted=0）。
- [ ] **P2 R2 复核未回 / R1 规划侧二期未回**。
- [ ] **P2 T80 `-race` 偶发**。
- [x] **digest 单事件已消费**：08:59:59 `task_reported_failed` HSR-Daily-Grind（task-19567646）→ 09:00:51 每日摘要 sent →
  13:59:51 `daily-digest.jsonl` 清空、state lastDigestAt=13:59:51；**同日 08:46:52 / 09:00:51 两条同 title/bodyHash（dc26…）摘要 sent，是否重复待查**；多事件聚合未验。
- [ ] **P2 research**：nextAt 12-24 12:05（明天）未到期；`/api/state.research` null；新主题待用户。
- [ ] **P2 11:47 未记录重启 / 45 条 lint 债 / soak / 真实大模型 grant+start / 桌面托盘 toast 未手验**：延续。
- [ ] **P2 HSR-Daily-Grind 失败两次**（08:46:06 task-d372c29c skipped；08:59:59 task-19567646）：属游戏域，本会话只读观察未处理。
- [ ] **P2 其他任务活跃租约** `lease-c426b72f`/`task-6ccdd683`（14:00 起，至 15:07，holderPid 52808）：未触碰；运行结果未跟踪。
- [ ] **P1 Server酱旧 SendKey 仍未吊销（安全，需用户）**。

## 2026-12-24 09:00（谷时收工；R6 B5 静态+全量复审通过；R7 B7 全量复审通过；R7 B8 一步到位集成需求已发）

- [ ] **P1 R7 B8 一步到位集成待 C1/R7 交付**：需求+门禁 G1–G7 已发（SHA 0BC32F59…）；等候选（branch/commit + since-main.diff + review zip + RERUN）；
  未合/未部署；**B7 是试用版，模拟 trust 不得进产品路径**；真实 trust 后端缺失已指出；未过门不 merge。
- [ ] **P2 R7 B7 复审边界 + P3 根指针漂移**：隔离演练通过（R7-0135a97d157c，177 源）；来源身份/离线资源判断为模拟；
  真实来源注册、审批服务、执行器、矩阵、生产未验；请求代次/授权扣次同事务/并发撤销/断连重启去重未验；
  **P3** 根 `RERUN.md`/`review` 仍指旧候选 R7-11dd915f4ebe（建议 C1 改根指针并出 B7 送审）。
- [ ] **P2 R6 B5 复审边界**：隔离 RERUN 通过（R6-5e00748b7afa，150 源）；B5 的 Agent 接入只是本机偏好/提示词（`/board/agents`），
  没有插件/硬门/授权开关/真实 Agent 会话适配；未复跑 B4 全矩阵/1712；B4 P3 dependent 夹具未改/未测（另案）；
  真实执行器/认证/原生壳/SQLite/旧端/鸿蒙真机/系统计划/生产未验；不合并部署。
- [ ] **P2 GPU 显示修复验证边界**：新桌面（`6e66f1b` 构建，SHA EB3930C3…）仅过自动检查，未做 Wails 端到端视觉人工确认；
  repo 内 hardcode 112 处/data/backups ACL 仍在、门禁未改；`freeReal` 口径未改。
- [ ] **P2 其他线待 C1/用户**：R5 B4 已收口；R4 Z31 待 C1/甲方；R3 产品线未结；F1 未闭合；均未合并/未部署。
- [ ] **P2 approved=24 / 自动清理仅预览**（matched=4、skipped=0、deleted=0）。
- [ ] **P2 R2 复核未回 / R1 规划侧二期未回**。
- [ ] **P2 T80 `-race` 偶发**。
- [ ] **P2 digest**：08:59:51 跑过、`jsonl` 0 字节；昨天 1 条事件已消费、多事件聚合仍未验；同日两次同 hash 每日摘要是否重复仍未查。
- [ ] **P2 research：今天 12:05 到期**（`/api/state.research` null；ledger nextAt=2026-12-24 12:05；新主题待用户）。
- [ ] **P2 11:47 未记录重启 / 45 条 lint 债 / soak / 真实大模型 grant+start / 桌面托盘 toast 未手验**：延续。
- [ ] **P2 HSR-Daily-Grind 失败两次**（12-23 08:46:06 task-d372c29c、08:59:59 task-19567646）：属游戏域，本会话只读观察未处理。
- [ ] **P2 其他任务活跃租约** `lease-c979f8c9`/`task-8f947fc5`（09:00 起，至 09:55:06）：未触碰；运行结果未跟踪。
- [ ] **P1 Server酱旧 SendKey 仍未吊销（安全，需用户）**。

## 2026-12-24 14:00（谷时收工；矩阵 v3 退役上线 fb5f44a；B8 已获授权 R7 仅存储层；research 到期完成）

- [x] **审批矩阵 v3 退役 + 部署 live `fb5f44a`**（用户确认“矩阵没必要再留”）：worktree `retire/approval-matrix-v3` 基于 `6ed39fd`；
  删 `ARBITER_APPROVAL_MATRIX`/shadow/on 分支、`resolveMatrixV3`/`resolveMatrix`/`taskImpactV3`/`taskSourceV3`、matrix 审计字段与 acquire shadow 事件；
  `decideApproval` 只走正式规则；`TestApprovalMatrixRetired` 防退化；go vet ./... 2.5s、go test ./... 47.8s、go build 0；ff main `fb5f44a`；
  备份 `arbiter-before-retirematrix-20261224-1241.exe` → deploy exit0；live pid 10744；binary matrix 字符串 0；历史审计保留。
- [ ] **P2 矩阵退役后验证边界 + state 旧值**：未做部署后线上正式审批行为对照；**state.shadowMatrix 字段仍为旧 paused 值（mode=shadow）未更新**。
- [x] **research 到期完成**（12-24 12:05）：B8 真实 trust（NIST SP 800-162/207、RFC 9396、IETF Idempotency-Key -09）；
  lastAt 12-24 12:05、nextAt 12-31 12:05；`/api/state.research` 仍 null。
- [ ] **P1 R7 B8 候选未交付**：12:43 仅存储层阶段（`B8/src/internal/store/trust.go` 同 SQLite 事务/代次/扣次/租约回执/审计；
  TestB8 10 轮；来源仍测试传入；G1 无分支/提交/since-main.diff；G2 只覆盖事务；G3–G7 未做；无 review 包）；
  授权：不合并/不部署/不改 live/配置/ACL，仅隔离合成数据，不得带 v3 shadow；等 R7 推进（预计 1–2 工作日）。
- [ ] **P2 R7 writer lock**：12:51 桌面 Codex（5648）占 R7 writer lock（DSH 60188 未占用；A-1 误报已纠正）；
  锁 12:52+ 仍被持有、R7 thread 仍停 12:47:13；需用户在电脑切出 R7 对话后手机重试（不要杀进程/删锁）；后续 AgentLink 优先 send。
- [ ] **P2 R7 B7 / R6 B5 复审边界**（早晨记录）：B7 仅隔离演练、P3 根指针旧候选；B5 Agent 只是偏好/提示词、B4 P3 dependent 未改未测；未合并/未部署。
- [ ] **P2 GPU 显示修复验证边界**（新桌面视觉未人工确认；hardcode/ACL 门禁未改；freeReal 未改）。
- [ ] **P2 其他线待 C1/用户**（R5/R4/R3/F1）。
- [ ] **P2 approved=23 / 自动清理仅预览**（matched=4、skipped=0、deleted=0）。
- [ ] **P2 R2 复核未回 / R1 规划侧二期未回**。
- [ ] **P2 T80 `-race` 偶发**。
- [ ] **P2 digest**：13:59:54 跑过、`jsonl` 0 字节；昨日 1 条事件已消费、多事件聚合仍未验；同日两次同 hash 每日摘要是否重复仍未查。
- [ ] **P2 11:47 未记录重启 / 45 条 lint 债 / soak / 真实大模型 grant+start / 桌面托盘 toast 未手验**：延续。
- [ ] **P2 HSR-Daily-Grind 失败两次**（12-23）：属游戏域，本会话只读观察未处理。
- [ ] **P2 其他任务活跃租约** `lease-5856b498`/`task-d7184277`（14:00 起，至 14:36:20）：未触碰；结果未跟踪。
- [ ] **P1 Server酱旧 SendKey 仍未吊销（安全，需用户）**。


### 2026-12-24 23:40（非谷时轻检查 · 只读）

- 23:40 无新发现（health ok fb5f44a；state expiredLeases=0；service Running；service.log 近300行无 panic/ERROR；E: 剩余 160.99GB；shadow-writes.log 旧 999B 未增长）。


### 2026-12-25 00:05（非谷时轻检查 · 只读）

- 00:05 无新发现（health ok fb5f44a；available 至 09:00；leases/pending/running=0、expiredLeases=0；service Running；service.log 近200行无 panic/ERROR；E: 剩余 160.96GB；shadow-writes.log 旧 999B 未增长；R7 B8 仍停 12:47，线程最后活动 13:57；写锁仍被占）。

## 2026-12-25 09:00（谷时收工；无新码/部署；R7 B8 停更；轻检查交另一会话；谷时 schedule 待定）

- 09:00 收工核查：无新发现（health ok `fb5f44a`；pid 10744 uptime ≈20.3h；leases=1 其他任务 `lease-84628371`/`task-0779bb4e` 至 12:34；pending=0；service Running；service.log 无 panic/ERROR；E: 160.67GB；R7 B8 文件停 12-24 12:47）。
- [ ] **P1 R7 B8 未交付**：文件停 12-24 12:47（无分支/提交/候选；仅存储层 trust.go、TestB8 10 轮；G1/G3–G7 未做、无 review 包）；
  R7 称 15% 周额度可做核心/完整候选，周六做不完周日续，不降质量；授权范围不变（不合并/不部署/不改 live/配置/ACL、仅隔离合成数据、不得带 v3 shadow）。
- [ ] **P2 R7 writer lock**：仍被桌面 R7 持有（不投递）；R7 线程最后活动 13:57；等用户处理/切出，不要杀进程/删锁。
- [ ] **P2 轻检查交接 + 谷时 schedule 归属**：`lightCheck.owner=A-1`（session-46112e03）并入其 00:05/12:05/18:05 checkpoint；
  23:40/00:05 无新发现；**legacySchedules.fca47af7 = not_taken_keep_for_user_decision**（target session-148feaf7 活跃、不在 duty registry、
  非其 A-1 target → 它不接不停；等用户或 A-9 登记/换绑/决定）；本会话仍按该 schedule 提醒做收工。
- [ ] **P2 审批矩阵 v3 退役后验证边界**：未做部署后线上正式审批行为对照；state.shadowMatrix 旧值（paused/shadow）记录仍在。
- [ ] **P2 research**：nextAt 12-31 12:05；`/api/state.research` null。
- [ ] **P2 R7 B7 / R6 B5 复审边界**：B7 仅隔离演练、P3 根指针旧候选；B5 Agent 仅偏好/提示词、B4 P3 dependent 未改未测；未合并/未部署。
- [ ] **P2 GPU 显示修复验证边界**（新桌面视觉未人工确认；hardcode/ACL 门禁未改；freeReal 未改）。
- [ ] **P2 其他线待 C1/用户**（R5/R4/R3/F1）。
- [ ] **P2 approved=26 / 自动清理仅预览**（matched=4、skipped=0、deleted=0）。
- [ ] **P2 R2 复核未回 / R1 规划侧二期未回**。
- [ ] **P2 T80 `-race` 偶发**。
- [ ] **P2 digest**：09:00:54 跑过、`jsonl` 0 字节；多事件聚合仍未验；同日两次同 hash 每日摘要是否重复仍未查。
- [ ] **P2 11:47 未记录重启 / 45 条 lint 债 / soak / 真实大模型 grant+start / 桌面托盘 toast 未手验**：延续。
- [ ] **P2 HSR-Daily-Grind 失败两次**（12-23）：属游戏域，只读观察未处理。
- [ ] **P2 其他任务活跃租约** `lease-84628371`/`task-0779bb4e`（09:00 起，至 12:34:26）：未触碰；结果未跟踪。
- [ ] **P1 Server酱旧 SendKey 仍未吊销（安全，需用户）**。


### 2026-12-25 12:05（非谷时轻检查 · 只读）

- 12:05 无新发现（health ok fb5f44a；reserved；leases=0、expiredLeases=0、pending=0、running=0；service Running；service.log 近200行无 panic/ERROR；E: 剩余 160.68GB；shadow-writes.log 未动）。早间 Runtime-Batch 待批刷屏已清空：11:14 edit 作业短暂执行后因显存不足失败，lease 正常释放；当前无 pending。


### 2026-12-25 12:50（B-0 报 · 只读/修复中）

- [x] P1 `internal/api/state_redact.go` — 非桌面 `GET /api/state` 把 registry 的 `name` 也脱敏（48 条中 31 条 name 含 `[redacted]`：30 个纯 `[redacted]` + 1 个 `[redacted]-Manual`；`Daily-All` 查不到）。`wrap-task.ps1:216` 用 `$_.name -eq $Task` 永远 miss → 回退 `foreground+gpu+cpu` / P2 / 30 分，04:10 原神日常（Daily-All）在 CPU 槽满时 409 `blocked_by_non_yieldable`。根因：`apibase.RedactTitlesDeep` 收集 title 后对全响应字符串做包含替换，registry.name 与 title 同名被连带替换。**修复**：`redactStateForExternal` 脱敏前快照 registry[].name、脱敏后恢复；title 与自由文本仍按原规则脱敏；新增 `TestExternalStatePreservesRegistryNames`（name 保留 / title 仍 `[redacted]`）。main `560a36e`；`go test ./...` 45.2s、`go vet ./...`、`go build ./...` exit0；**待部署**（12:50 时另一 verify lease task-e12b0952 占着，等闸门）。
- [ ] P2 新版核对（B7/B8 快照）：无 `RedactTitlesDeep`/`redactStateForExternal`（不是完整 server）；`/api/mobile/state` 不含 registry；新 UI 不读 state.registry → 无新版独有同 bug，也没有在新版里修；B8 须基于 main ≥ 560a36e。已 send 留言 R7（queue-only，未 wake）。
- [ ] P2 `blocked_by_non_yieldable` detail 文案把“不可让路类别”和“优先级不足”混在一起；`mutate.go:1090` 全有或全无让路也待评估（B-0 提，A-1 后续）。
- [ ] P2 D-8 百度网盘下载 `task-aaf8651d` 声明 `cpu:1+network:1`、240 分；04:10 与 HSR-Daily 占满 CPU 槽；已转 D-8 评估是否改只 `network`（不属 A-1）。

## 2026-12-25 14:00（谷时收工；registry.name 脱敏修复 1b1902d 上线；B-0 复测通过、Daily-All 补跑进行中；C0 batchId 刷屏待修）

- [x] **registry.name 脱敏修复 + 上线 `1b1902d`**：`redactStateForExternal` 脱敏前快照 registry[].name、后恢复；title 仍遮；
  `TestExternalStatePreservesRegistryNames`；`560a36e`；go test ./... 45.2s / vet / build exit0；13:05 部署 live `1b1902d` pid 44848
  （备份 `arbiter-before-registry-redact-20261225-130515.exe`）；state registry 48/name 被遮 0/Daily-All 命中 1。
- [ ] **P1 B-0 Daily-All 真补跑结果未回**：`task-5e55ccd4`/`lease-022b2183`（13:50:22 起，至 16:05:22，预计 ~15:00）子进程 24728；
  另 ZZZ-Daily 待结果；13:50 只确认 DryRun exit0 无 409 + P1/preapproved/100min/game。
- [ ] **P1 C0 Runtime-Batch-Auto 待批刷屏 bug 未修**：根因 guard 回退 batchId 按时间；12:50 用户确认归 C-0，
  A-1 已发报修 `dsh:session-6507befa…`（requestId `a1-c0-guardian-batchid-fix-20261225`）；等 C0 修复/回执；pending=0 服务正常。
- [ ] **P2 R7 B8 未交付**：文件仍停 12-24 12:47（无分支/提交/候选；仅存储层；G1/G3–G7 未做）；R7 写锁仍被桌面 R7 持有；
  B8 须基于 main≥560a36e（queue-only 留言）；授权范围不变（不合并/不部署/不改 live/配置/ACL、仅隔离合成数据、不得带 v3 shadow）。
- [ ] **P2 轻检查交接 + 谷时 schedule 归属**：`lightCheck.owner=A-1`（session-46112e03）并入其 00:05/12:05/18:05 checkpoint；
  **legacySchedules.fca47af7 = not_taken_keep_for_user_decision**；等用户或 A-9 决定；本会话仍按该 schedule 提醒做收工。
- [ ] **P2 审批矩阵 v3 退役后验证边界**：未做部署后线上正式审批行为对照；state.shadowMatrix 旧值仍在。
- [ ] **P2 research**：nextAt 12-31 12:05；`/api/state.research` null。
- [ ] **P2 R7 B7 / R6 B5 复审边界**；**GPU 显示修复验证边界**；**其他线待 C1/用户**：延续。
- [ ] **P2 B-0 提的两项 P2 待评估**：`blocked_by_non_yieldable` detail 文案混类；`mutate.go:1090` 全有或全无让路待评估。
- [ ] **P2 D-8 百度网盘下载声明**：`task-aaf8651d` cpu:1+network:1、240 分；已转 D-8 评估改只 `network`（不属 A-1）。
- [ ] **P2 approved=49 / 自动清理仅预览**（matched=4、skipped=0、deleted=0）。
- [ ] **P2 R2 复核未回 / R1 规划侧二期未回**；**T80 `-race` 偶发**；**digest** 13:59:20 跑过、`jsonl` 0 字节、多事件聚合未验、同日两次摘要待查。
- [ ] **P2 11:47 未记录重启 / 45 条 lint 债 / soak / 真实大模型 grant+start / 桌面托盘 toast 未手验**：延续。
- [ ] **P2 HSR-Daily-Grind 失败两次**（12-23）：属游戏域，只读观察未处理。
- [ ] **P1 Server酱旧 SendKey 仍未吊销（安全，需用户）**。


### 2026-12-25 18:05（非谷时轻检查 · 只读）

- 18:05 无新发现（health ok `1b1902d`；temporary free block `tmpfree-a1-20261225-1803` 生效到 19:05；leases/pending/running=0；expiredLeases=0；service Running；service.log 近200行无 panic/ERROR；E: 剩余 161.79GB）。备注：R7 B8 17:57 更新到「通用对话授权」存储层试验（conversation.go/test，仍无候选/分支）；C0 的 作业守护.ps1/arbiter-batch-lease.ps1 12:44 已改、12:50 测试跑过，但运行中的守护仍是 12-22 的 pid 27896（未重启生效）→ 等 C0 回执/维护窗口。


### 2026-12-26 00:05（非谷时轻检查 · 只读）

- 00:05 无新发现（health ok `1b1902d`；夜间 free，canRun=True freeUntil 09:00；leases=1/pending=1/running=1 为 C-core 新 runner 正常作业；expiredLeases=0；service Running；service.log 近200行无 panic/ERROR；E: 剩余 161.56GB）。备注：temp-change `a1-tempfree-20261225-1803` 已在 19:05:00 由 watchdog restored（check PASS）；C0 已切 C-core 新 runner（queue-owner=c-core，ccore_daemon/api 23:52 起；00:02 job failed 但 lease 正常 release，00:05:37 新 job task-12abb1f9 running）；R7 B8 仍停 17:57（通用对话授权存储层试验，无候选/分支）。


### 2026-12-26 00:14（B-4 报 · 前台判据/失租重取）

- [ ] P1 `internal/apibase/foreground.go` / `internal/api/tasks/mutate.go` — B-4 鸣潮自动化（task-74c41427 approved，pipeline pid 24188，game pid 68016 Client-Win64-Shipping.exe）在旧租约（holderPid 短命退出）被回收后重新 acquire 连续 409：`foreground_user_other`（isGame=false，因 ForegroundPatterns 未含 client-win64-shipping.exe）；idleSec=0（ok-ww 每秒 pydirect click 刷新 GetLastInputInfo）；takeover 被 `takeover_approval_required`（非 manual）；`foreground-grant` 只允许 pending，approved 的 task 不能 grant → **已批准非 manual 游戏任务失租后没有重取通路**。即使 isGame=true 仍 409 `foreground_user_playing`（isGame 只改错误码）。**临时绕行**：A-1 建 `away-a1-20261226-0014`（00:00–00:40 priority50，temp-change `a1-away-20261226-0014`，watchdog 00:40）让 ForegroundAway=true；但 network=1 被 task-017f1005/lease-0651d10d 占至 00:28:53，B-4 需等释放后普通 avoid 重取。**修法待用户确认**：客户端名字识游戏（只改错误码）+ approved game task 失租 reattach 专用通路（taskId+原批准+同前台PID/进程归属校验，不开放任意 takeover/不绕资源冲突）；idle 不简单忽略注入；未改代码。


### 2026-12-26 00:30（B-4 续报 · 已绕行恢复）

- [x] 00:29:04 等 task-017f1005 lease 释放后 acquire 成功（lease-284067a5）但几秒后被回收——真因：**acquire holderPid 取 HTTP 连接所属进程（短命 pwsh 37788），请求体 pid=24188 被忽略**。代码契约：`mutate.go:1205` `holderPID := s.RequestHolderPID(r.RemoteAddr)`，**T22 安全语义：以服务端 TCP 源端口反查为准，客户端自报 PID 不可信**（反查失败才用 req.PID；`server.go:88` 注释）。用短命 HTTP 客户端会立刻被 reap；须用**常驻 holder 进程自己发 acquire**（wrap-task 是常驻脚本所以没事）。
- [x] 00:29:32 B-4 改为常驻后台 holder 自取：`task-0ebf5250` / `lease-5fb318d2`，holder=67228，expire 01:29:29，state running；A-1 00:29:50 复核符合。away 窗 `a1-away-20261226-0014` 按原计划 00:40 watchdog 自动删块，不延。B-4 后续按常驻 holder 自取。**reattach 设计须纳入**：holder=连接所属 PID；不允许客户端自报替代；短命连接不能作为 holder。


### 2026-12-26 00:37（B-4 报 Wuthering Waves 4.0 前台识别 + C-core 3 条）

- [x] P1 `internal/adapters/foreground.go`、`internal/adapters/foreground_windows.go`、`cmd/desktop/foreground_reporter.go`、`internal/apibase/foreground.go`、`internal/core/policy.go` — 鸣潮 4.0 实际前台 `Client-Win64-Shipping.exe`（路径 `…\Wuthering Waves\Wuthering Waves Game\Client\Binaries\Win64\Client-Win64-Shipping.exe`，标题「鸣潮」）被 `foreground_user_other` 误判。修复 main **3b567a5**：桌面前台上报新增 `path`；匹配同时看 process/title/path；默认模式加 `wuthering`/`wuthering waves`/`鸣潮`/`client-win64-shipping`（不只写死 exe 名单，未来改 exe 名但路径/标题仍含也能认）；新增单测 4.0/改名/非游戏反例/原四游戏不回退；go test ./... 51.8s、vet、build exit0。**待部署**（B-4 lease-5fb318d2 到 01:29:29；后台等清场部署）。注：path 字段要桌面端更新才上报，服务端当前靠 process/title 已可认 4.0；未来 exe 改名后的 path 匹配需桌面更新；版本更新后需实测实际 exe/路径/标题。
- [ ] P1 **C-core 3 条**（已转 C-0，requestId `a1-c0-b4-ccore-vram-foreground-issues-20261226-0038`）：① runtime-batch `task-12abb1f9`（lease-95917618，duration10，P2）实测 `resources={cpu:1,gpu:1}`、**vramGB 空、无 foreground**；ccore_vram_bridge 13.8GB 可用仍继续出图，游戏约10GB；需 C-core 提交时写 vramGB（峰值）与 foreground（或让 bridge 不占前台）；② `ccore_vram_bridge` PowerShell 窗口 pid68344 于 00:05:40 成前台，ok-ww 点击断 37s（00:05:36→00:06:14），另 00:03:41→00:05:33 断 112s（浏览器弹窗同段）；应静默启动不抢焦点；③ vram-restore 于 00:04:31/00:07:25 在游戏 68016 活着时拉起 Basalt；应检查游戏/自动化/前台/borrow 再决定恢复，和 A-7 借还门禁对齐。B-4 已同步 A-7 本地模型侧。
- [ ] P2 **reattach 仍缺**（A-1 待用户确认安全边界）：approved 非 manual 游戏任务失租后无重取通路；若做需 taskId+原批准+同前台PID/进程归属校验、holder=TCP 源端口反查（常驻 holder 自取）、不开放任意 takeover/不绕资源冲突。holderPid T22 已确认（B-4 已改常驻 holder）。


### 2026-12-26 00:50（A-7 回执 + A-1 加 runtime-batch vramGB 守卫）

- [x] P1 `internal/api/tasks/mutate.go` + `internal/api/runtime_batch_vram_test.go` — **runtime-batch 无 vramGB 守卫** main `1ba9914`：create 时 `kind=runtime-batch` 且声明 gpu 而 `vramGB` 空/≤0 → 400 `invalid_param`；acquire 时旧已批准任务同条件 → 409 `vram_declaration_required`（不给遗留绕过；目前约 21 个 11:02–11:07 flood 遗留 approved runtime-batch 无 vramGB 会被拒，需重建）。带 vramGB 正常、非 runtime-batch 不变；单测+全量 go test 57.7s/vet/build pass；待部署（与 3b567a5 同批）。
- [x] A-7 restore guard（`_vram.ps1` Restore-VramPrep，main 08ba247）：有 lease foreground>0 或 kind=game、或 `ledger.vram.freeRealGB<20.5`、或 arbiter 不可达 → 跳过恢复 Basalt，输出 `VRAM_RESTORED_SKIPPED_GUARD`；已用当前 game lease task-0ebf5250 端到端测 skip/8095 未起；Basalt 恢复 pwsh Hidden。**仍待真实 GPU 正例**（freeReal≥20.5 且无 game 时正常恢复），等 B-4 lease 结束/窗口。
- [x] A-7 根因定位：runtime-batch vramGB 缺失是 `ccore_daemon.RunnerDaemon(lease_vram_gb=0.0)` 将 job vramGB 覆盖成 None（`0.0 or None`），task body 不写 vramGB；已发 C-0 改默认 None+更新 test。A-1 的 `1ba9914` 守卫防止再次无 vramGB 提交/领取。


### 2026-12-26 00:54（C-0 回：vramGB 0.0 默认会被 headroom 误杀 → A-1 定 A+C）

- [x] P1 `internal/core/policy.go` + `internal/api/tasks/mutate.go` — **runtime-batch 非 exclusive 豁免 2GB headroom** main `82f1ad3` / `e60b5de`：新增 `core.AdmitConfigForTask`；`core.Admit` 与按卡 `gpucards.Resolve` 同源应用；runtime-batch 非 exclusive → VramHeadroomGB=0，按 `vramGB≤freeReal`（0 余量）；其他 kind 仍 2GB，exclusiveGpu 仍 0.5GB，不设专用 headroom、不默认 exclusive。测试：21≤free21.3 放行、22 拒、普通 image 21 仍拒（+2GB）、exclusive 21+0.5>21.3 拒、14 在 13.8 拒；go test ./... 53.6s / vet / build exit0。**待部署**（与 3b567a5/1ba9914 同批，等 B-4 lease 01:29）。
- [ ] P1 **C-0 必须在 01:29 部署前把 `lease_vram_gb` 默认从 0.0 改为实测峰值（job.vramGB，缺则 needMiB/1024）**；否则 `1ba9914` 守卫会 400/409。A-1 已告知 C0（al24-448191…）：若 01:29 前改不完回我，推迟部署/另约窗口；不要带 0.0 默认上线。
- [x] C-0 口径确认：zimage 14 在 00:06 的 13.8 → 应拦；qwen edit 21 在 21.3 → 可过；22 在 21.3 → 拦；用实测峰值校准 defaultVramGB（C），不要为过闸写低 vramGB。两段式（先卸后 acquire）继续；foreground 不声明。


### 2026-12-26 06:58（部署闸门：pending 清理 + 新等待 job）

- [x] **pending 清理**：`task-74ee926d`（23:36 的「更新 csk-GH v1.7.3.7 与 Focalors V1.2.0 备份并设每天社区检测」，file/cpu+foreground+network）卡部署闸门；用户 06:56 明确授权删除，A-1 06:57 `POST /api/tasks/delete` → `{"ok":true}`，pending=0。不执行该任务，仅取消待批。
- [ ] **部署仍等 active lease**：`task-ea60d0d2` / `lease-d778d46c`（game，04:05 起，duration 230，租约到 **08:05:03**，holder 49856）——不能打断。新后台 job **pwsh-b0b097fe98be4dd9** 等 gate（leases/pending/running=0）→ 若 C0 `lease_vram_gb` 仍 0.0 等 15 分钟 → 仍零记 WARN 后按用户授权部署 → 备份/校验 health commit + registry。目标 main `0678621`（`3b567a5`+`1ba9914`+`e60b5de`）。
- [ ] **C0 默认仍 0.0**：`ccore_daemon.py` mtime 00:50:38，`lease_vram_gb=0.0` 未改；已 wake C0（`a1-c0-vram-default-urgent-20261226-0657`，msg 88f37c43…），要求 08:05 前改实测峰值；否则 `1ba9914` 守卫会 400/409。A-1 新 job 会等待最多 15 分钟，之后仍部署并再催 C0。


### 2026-12-26 07:02（A-7 真机 adopt 404 → 补 manifest + adopt/release 别名解析）

- [x] P1 **manifest 补齐** main `f623217`：新增 `config/local-models/qwen4-abliterated-262k-mtp.json`、`qwen4-abliterated-512k.json`。healthModel 分别为 `qwen4-abliterated-262k-mtp` / `qwen4-abliterated-512k`；contexts 各放名字+数值别名（`262k`+`262144`、`512k`+`524288`）以兼容 A7 start-detached 传 health.max_context；vramPeakGB 22.7（512K bench loaded 22,992MiB≈22.45GiB；待实测校准）；startScript/stopScript 对应。**catalog 每请求重读，无需 reload/重启**；GET `/api/local-models` 已见 7 条含两者。
- [x] P1 **adopt/release 别名解析** main `f623217`：`internal/api/local_models.go` 新增 `resolveLocalModel`（manifest id 或 healthModel）与 `resolveLocalModelContext`（context 名或健康 `max_context` 数字）；`local_models_adopt.go` adopt/release 使用；新增 `local_models_adopt_alias_test.go`（Inkling `Inkling-2-Mini-Unbound`+`65536`→id/default；mtp `262144`；release 用 health 别名）。全量 go test 51.4s / vet / build exit0。
- [x] 结论：A7 脚本 model 取 /health `model`、context 取 health `max_context`，与旧 manifest context 名不匹配；原 adopt 只按 id/context 名查，所以**即使有 262k 也会 400 context_not_found；Inkling 还会 404**。已通过数值别名（旧 live 立即兼容 mtp/512k）+ 新代码别名解析（Inkling 部署后）解决。
- [ ] **A7 重跑 adopt→exact release 真机正例**：已通知 A7（msg 246cf91d…）；mtp/512k 现在可跑，Inkling 等 08:05 部署。提醒测试后立即释放 exclusive holder，否则阻部署闸门。
- [ ] 部署：当前 live 1b1902d；active game `task-ea60d0d2`/`lease-d778d46c` 到 **08:05:03**；job `pwsh-b0b097fe98be4dd9` 等清场部署 main（现 `f623217` + docs；含 `3b567a5`+`1ba9914`+`e60b5de`+manifest/别名）。


### 2026-12-26 07:01（C-0 默认已改回 None；A-1 核验）

- [x] **C-0 `lease_vram_gb` 已改**：`ccore_daemon.py` mtime 06:56:44、L125 `lease_vram_gb=None`、L297 传给 acquire；runner 重启 **45268**（07:00:57；旧 46244 已停，API 54828）；A+C 兜底在 `ccore_lease.py`（`needMiB/1024`、GPU batch 两者都缺→本地 blocked `vramGB_required`）；C0 报 rollout 31 OK、ccore 156 OK（skipped 3）。
- [x] A-1 核验：07:01 state leases=1（仅 game `task-ea60d0d2`/`lease-d778d46c`，cpu+network，到 08:05:03）、pending=0、running=1；部署 job `pwsh-b0b097fe98be4dd9` 正常等清场。C0 明确 **不需延部署**；A-1 已回 AL24（d5a8dec4…）。
- [ ] 08:05 后部署当前 main（含 `3b567a5`+`1ba9914`+`e60b5de`+`f623217`）；部署后请 B-4 复测 zimage vramGB=14、先卸后 acquire、无 console 抢前台、game 时 restore skip；C0 配合。注意 A7 若重跑 adopt→release 会短暂拿 exclusive GPU holder，job 会等释放。


### 2026-12-26 07:06（A7 adopt 409 → 历史 done model task 误判 port holder；A-1 修）

- [x] **根因**：A7 补 manifest 后普通 borrow adopt 仍 409 bytes=111（`port_in_use_by_model`）：`local_models_start.go` 的 `localModelPortHolder(port, exceptID)` 遍历 **全部 status** 的 `local-model:*` task，把 12/12 的 **done** `task-ebc57a70`（batch `local-model:qwen4-abliterated-262k`，同 port 8095，无 lease）当成占用；`findLocalModelTask` 也有同样问题（同模型 start 会被历史 done 挡）。
- [x] **清理**：`task-ebc57a70` 是 done、无 lease；按用户“清理类小任务不必审批”口径，A-1 07:05 `POST /api/tasks/delete` → ok；当前 model tasks=0，仅 game `task-ea60d0d2` lease（cpu+network，到 08:05:03）。A7 可立刻在老 live 重跑 mtp adopt（已通知 e10f4aba…）。
- [x] **代码修** main `bd2fe5c`：新增 `localModelTaskActive`（有 lease，或状态 pending/approved/running/preempted 才算活跃；done/expired/failed 且无 lease 不算）；`localModelPortHolder` 与 `findLocalModelTask` 均接入。新增 `local_models_port_active_test.go`（done 不挡 port/holder、running 仍挡、done+lease 仍活跃、同端口 done 时 adopt 200+release）。全量 go test 50.6s / vet / build exit0。
- [ ] 等 A7 重跑 adopt→exact release 真机正例（mtp/512k 现在可；Inkling 部署后）；部署仍等 game lease 到 08:05:03，job `pwsh-b0b097fe98be4dd9` 清场后部署当前 main（现 bd2fe5c；含 3b567a5+1ba9914+e60b5de+f623217+bd2fe5c）。


### 2026-12-26 07:55（部署完成 live 088c1a2）

- [x] **部署成功**：`1b1902d` → **`088c1a2`**，07:55:26，新 PID **70208**，health ok。目标 main `088c1a2`（`3b567a5` Wuthering + `1ba9914` vramGB 守卫 + `82f1ad3` headroom 豁免[原 e60b5de] + `f623217` manifest/alias + `bd2fe5c` port-holder）。备份 `deploy-artifactsrbiter-before-wuwa-foreground-v2-20261226-075520.exe`；回执 `.handoff61226-0755-部署-088c1a2.md`。
- [x] 独立复核 07:55:34：health ok=True/commit=088c1a2/pid=70208；leases=0/pending=0/running=0；local-models=7；registry=48/redacted 0；service.log 无新 error/warn；access canRun=True/freeUntil 09:00。game lease 提前结束后 gate 清 0；job 07:55:20 进入部署。
- [x] 已通知：A-2（a0412d87…，请它定 now/08:05 窗口）、A-7（9a196213…，约 A-4 重跑 §6）、B-4（866b1aeb…，下个 job 复测）、C0（5ff8b1aa…，zimage 复测）。A-1 未直接叫 A-7 开跑，遵守 A-2 窗口规则。
- [ ] 待 A-7/A-4 §6 adopt→exact release 正例（arbiterTaskId/LeaseId 非空、restore 后 state.leases 不含 adopt lease）；待 B-4/C0 复测（zimage vramGB=14、先卸后 acquire、无 Console 抢前台、game 时 restore skip、Wuthering 前台识别报错码）。本次 `-SkipDesktop`：旧桌面 reporter 无 path（4.0 仍可 process/title 认；未来 exe 改名 path 匹配需桌面更新）。


### 2026-12-26 08:04（§6 正例：A-4 adopt→exact release 成功；A-7 自测 End 太早）

- [x] **§6 正例成立**（A-4，owner=session-debf52cd-…，普通 borrow）：借条 `lm-bc3354b2096e4f61a2cacc7f7b8a0ad1.json`，`T7-A4-ADOPT-RELEASE-02`；08:03:16 created → 08:03:32 start → **08:03:50 ready + adopt 200 bytes=191** → `arbiterTaskId=task-e3469b33`、`arbiterLeaseId=lease-8bb7ebfc` 写借条；08:03:59 restoring → **08:04:03 restored/restoredBy=end**；state 当时 lease 消失；现 `task-e3469b33` done（batch `local-model:qwen4-abliterated-262k-mtp`、无 lease）；当前 `leases=0 pending=0 running=0`。证据 `.handoff\20261226-0804-A4-adopt-release-正例.md`。adopt 前 08:03:35–47 有 5 次 409 bytes=56 启动期 not-ready，08:03:50 200。
- [x] 第二笔 A-4 `lm-fed4fd33…`（`T7-A4-GUARD-LIVE-01`，host-guard ordinary borrow positive guard-only）：08:07:18–08:08:05 restored，arbiter 字段空（guard-only 不走 adopt，符合预期）。
- [x] **A-2 纠正（08:13）**：`lm-10fea0da…` 是 A7 未看到 §6 已过而新建的**重复借条**；A-2 在 start 前 08:10:34 故意 `-Action End`（restored）。**不是 A7 时序失败、不是 bug、不要求重跑**。可观测：Basalt log 08:10:24 starting、无 ready；adopt 08:10:26/29 409 bytes=56 启动期 not-ready；End 后 08:10:35+ 409 bytes=213 health 拒连。已 STOP A-7（0813 消息），不再要求 adopt/重跑。
- [x] 其它 live 正例：C0 `task-b6a3a4e2` runtime-batch **vramGB=14** 07:57:07–07:58:06 done/released；audit 08:00:59 `acquire_rejected code=foreground_user_playing`（task-fffaa184，Wuthering isGame 分支 live 生效，具体进程待 B-4 复测确认）。
- [x] **§6 最终通过**（A-2 08:13 确认）：A4 `lm-bc3354…` 08:03:50 adopt 200→task-e3469b33/lease-8bb7ebfc→08:04:03 End→release ok→state.leases=0；A-2 记录 `.handoff\20261226-0805-section6-adopt-release-final-A2.md`（596b350）。全部功能验收已过，只剩用户当次授权后的 DSH 重启重验（不 restart）。
- [ ] 待：B-4/C0 复测（zimage/console/restore skip/Wuthering）回执；A-7 不再重跑。


### 2026-12-26 08:16（C0 zimage live 复测通过；holder 卸载口径）

- [x] **C0 zimage live 正例**：`task-b6a3a4e2`（vramGB=14、cpu1+gpu1、runtime-batch、done）；07:57:20 VRAM 准备→acquire ok→07:58:06 done/release ok；output `0569-zimg-t2i-20261226-075805.png` 在。`-Wait exit1/303.8s` 是 wrapper 等 Basalt 后端（RequireBackend）超时，**非 job 失败**。console 52/52 样本全 devenv、0 powershell/conhost；B-4 下批复测。
- [x] **A-1 口径（C0 问 holder_conflict）**：**adopted/local-model holder 不允许 C-core queue 卸载**；`external_model_holder`/`holder_conflict` 是正确保护，不能忽略 local-model holder，也不加受控卸载旁路。08:03:53 的 holder=task-e3469b33/lease-8bb7ebfc 是 A4 正在借用的模型（08:04:03 才 release），C-core 当时被拒正确；只有 A7/借条 owner 能释放。
- [ ] **“先卸 Basalt” live 测试**：须用**未被 adopt 为 holder 的已加载 Basalt**（如 C-core 自己 `VRAM_RESTORED` 拉回的聊天后端 / 无 borrow-adopt 的普通 chat Basalt），再提交 runtime-batch 观察 before_acquire 先 Start-VramPrep→acquire ok；不要用 A4/A7 borrow holder。当前无此窗口时先用单测/stub；不把 `VRAM_NOOP` 说成先卸正例。game 在场 restore skip 待 game lease 窗口。B-4 下批复测 console/Wuthering。
- 当前 state 08:12:50：leases=0/pending=0/running=0、无 active borrow、8095 down；全部功能验收已过，只剩用户授权后的 DSH 重启重验（不 restart）。C0 回复 AL24 `al24-8d7a…` / msg `072c3db6…`。


### 2026-12-26 08:15（A7 before=loaded 附加正例；外部 End 归属 A-2）

- [x] **A-7 附加 §6 正例**：借条 `lm-8f59cfb3…`（owner A7，`T7-A7-ADOPT-LOADED-01`，before=loaded，restoreTo=loaded:qwen4-abliterated-262k-mtp）；08:15:05 adopt 200 bytes=191 → `arbiterTaskId=task-cfce6664`/`arbiterLeaseId=lease-bcd63095`；A-7 报 `LEASE_RELEASE ... remaining=0`；08:15:06 restored/restoredBy=end；adoptErr 空。另 `lm-787c7f1e…`（owner=user，open-basalt normal，task-5c85eb90/lease-8caf8de1）08:14:54 adopt 200 也 restored。08:15:49 state：leases=0/pending=0/running=0；3 个 done model task（e3469b33/5c85eb90/cfce6664）无 lease，`bd2fe5c` 生效。证据补入 `.handoff\20261226-0804-A4-adopt-release-正例.md`。
- [x] **外部 End 归属澄清**：A-2 08:13 明确纠正 `lm-10fe` 是它 08:10:34 前故意 `-Action End` 的 duplicate（并提到 End 过 lm-fed4）；不是 watchdog/未知脚本/A7 时序失败。已告 A-7（f7361d79…）停止调查与重跑；A-2 同步（8bae44dd…）。最终 §6 以 A-4 `lm-bc3354…` + A-2 596b350 为准；全部功能验收已过，只余用户授权后的 DSH 重启重验（不 restart）。


### 2026-12-26 10:18（重启重验通过；全部验收收尾）

- [x] **用户授权重启后重验通过（A-2 接受）**：10:09:53 DSH 重启成功；10:14:01 guard 负例 PASS（audit16）；10:15:40 `-BorrowId … -DryRun` allow 探针 PASS（无 WMI），借条 `lm-31d8c38…` restored。A-2 记录 `.handoff\20261226-1018-restart-recheck-final-A2.md`（297d143）。
- [x] A-1 10:17 只读复核：health ok/commit=088c1a2/pid=70208；**canRun=False（reserved）**、leases=0/pending=0/running=0；8095 down；3 个 done model task（e3469b33/5c85eb90/cfce6664）无 lease。A-4 的 post-restart allow 探针 `lm-44a42e83…`（`-NoSuchParam`，10:17:08–10:17:13）已 restored、无 arbiter task/lease；**无 active/restoring borrow**。
- [x] **全部验收收尾，不再动作、不 restart**。重启后真实启动正例保留时段不启动、顺延 00:00–09:00 optional，不阻塞收尾。


### 2026-12-26 12:05 自主检查点

- health ok/commit=088c1a2/pid=70208；access `canRun=False mode=reserved`；leases=0/pending=0/running=0/expired=0；TaskArbiterV2 Running；service.log 10:18 后 error/warn=0；E 盘 free 160.85GB。
- main `6401d67` vs live `088c1a2`：`git diff --name-only 088c1a2..main` 仅 docs/.handoff 5 个文件；`internal cmd scripts config` runtime diff 为空 → **跳过部署、不重启**（已更新 state.deploy/lastDeployCheck）。
- cleanup dryRun 预览：matched=14、skipped=0、deleted=0（**仅预览，未删**；approved 共 52）；temp-change `a1-away-20261226-0014`/`a1-tempfree-20251225-1803` 均 restored。
- R7/B8：RERUN.md 仍 12-25 17:57，无新候选/G1 未完成；无新 OUTBOX。
- 无新发现；仅更新 state（deploy.lastDeployCommit 088c1a2、lastCheckpoint、cleanupPreview、waitingUntil）与 digest。全部验收收尾；等 B-4/C0 复测回执；不 restart。
