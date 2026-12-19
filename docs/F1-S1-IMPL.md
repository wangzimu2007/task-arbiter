# F1-S1 实施记录（C1 F1 ScopeReview §2–5；2026-12-19）

> 授权：用户 2026-12-18 23:45 批准 `task-24460964` 并开工 F1-S1（按 `docs/F1-FOREIGN-DETECTION-SPEC.md`；C1 F1 ScopeReview `scope_accepted_with_conditions`/A/F1-S1/不采集 cmdline）。F1 独立，不混 R3-V6、不启动 R4；**不部署、不真实外发、不改用户设置、不预置忽略项**；live `e1e02cd`。
> 资源：`canRun=false`；用户桌面批准；`lease-cf205aee`（到期 02:15）；结束 release。

## 1. 实现

### 后端分类（`internal/adapters/signatures.go`）

- 新增 `ProcessClassification{LegacyCategory,Role,Confidence,Match}` + `ClassifyProcess(name,image)`；旧 `Classify`/`ClassifyWithCmdline` 语义不动，`LegacyCategory` 仍由旧 `Classify` 给出（首个命中/空串/`ok-ww` 仍 `game`）。
- 高置信 automation **仅 3 个精确完整名**（trim、大小写不敏感）：`BetterGI.exe`、`March7thAssistant.exe`、`ok-ww.exe` → `automation/high/name`；无前缀/短词/通配符；不裁任意扩展名。
- 低置信：`March7th Launcher.exe`、`AutoHotkey.exe`/`AutoHotkeyU64.exe`/`AutoHotkeyU32.exe`/`AutoHotkeyA32.exe` → `automation/low/name`；`WuWa+.exe`、`crashpad_handler.exe`、`echo_server.exe`、`adb.exe`、`aria2.exe`、`MuMuRemoteService.exe`、`MuMuNxService.exe` → `helper_installer/low/name`；`WuWa+.exe.old` 等相似名不命中 high（弱名 → `unknown/low/name`）。
- 仅路径证据（`pythonw` 在 ok-ww、`stopwatch` 在 bgi-scan、改名程序）→ `match=path/low`、角色不明 `unknown`（不凭目录断言辅助）；游戏/模拟器精确主程序 → `game`/`emulator`（可 high 角色，但通知按 role 排除）；未命中 → `unknown/low/none` + 旧 `category=""`。
- 名称/路径冲突：高置信 automation 名落在 `_wuwaplus`/`wuwa-echo`/`bgi-scan` 辅助目录 → 降 `low`（仍 `match=name`），不推 high。
- 旧 category 与新 role 独立（如 `GenshinImpact.exe` 在 BetterGI 目录：旧 `bettergi`、新 `game/high/name`，不通知）。

### API（`internal/api/admin/foreign.go`）

- `foreignItem` 新增 `role`、`confidence`、`match`、`notifyEligible`（无 omitempty，false 显式）；保留原字段/`category`/顺序/入选范围/未知开关/缓存/刷新。
- 服务端按当前状态逐次算资格：`notifyEligible = role==automation && confidence==high && match==name && !registered && !protected && !ignored`；只缓存进程快照；register/ignore/保护/批准语义不变。

### 前端（`cmd/desktop/frontend/dist/index.html`）

- 面板：`ROLE_LABELS`/`roleLabel(p)` 显示新角色；旧服务缺 role 回退旧 `category`/“未评估”；非通知项状态用普通样式（`notifyEligible===true` 才 `foreign-warn`）；计数文案改“发现 {n} 个未登记外部进程”；空态改“未发现未登记外部进程”；hint 说明“仅高置信自动化工具候选会提醒，其他仅在面板列出”。
- 通知：`notifyForeignEntries` 在**名单检查/写入之前**要求 `p.notifyEligible === true && role==="automation" && confidence==="high" && match==="name" && !registered && !protected && !ignored`；低置信/游戏/旧服务缺字段/排除/不一致项不通知且不进已见名单；保留首次只初始化合格名单、按名去重、200 名、通知 ID 合并、每轮 3 条上限、语言切换不造新事件、关闭/失败/初始化重绘不冒充首次（原逻辑未改）；合格项才走原总开关/免打扰/渠道。
- i18n：新增中英 `foreign.roleAutomation/roleGame/roleEmulator/roleHelperInstaller/roleUnknown/notEvaluated`；通知标题/正文改“发现未登记的自动化工具 / 发现 {name}，尚未确认是否正在执行任务。”（英同步）；未加“全部提醒”开关、无第二通知。
- 未知项只在旧入选条件下列出；不通知。

### MCP/文档

- `cmd/arbiter-mcp/tools.go`、`docs/MCP-SERVER.md`：foreign 描述改为“未登记外部进程观测候选（不确认正在自动化）；role/confidence/match/notifyEligible 为附加解释”。
- `docs/NOTIFICATIONS.md` foreign 行改“仅 notifyEligible=true 的高置信 automation 候选触发重要通知；其他只列出；旧桌面+新服务仍可能按旧规则误报，需更新桌面”；`docs/API-v1.md` 补外部进程观测字段/混版说明；`docs/F1-FOREIGN-DETECTION-SPEC.md` 为范围依据。

### 测试（新增/修改）

- `internal/adapters/scan_test.go`：`TestClassify` 旧断言保留；新增 `TestClassifyProcessF1S1`（23 例：高/低、大小写、启动器/宿主、安装器/辅助、路径/未知、游戏/模拟器、名称/路径冲突、短词/无扩展名、未命中）。
- `internal/api/foreign_test.go`：旧 `TestForeign*` 全保留；新增 `TestForeignF1S1RolesEligibilityAndLegacy`（10 行：BetterGI/ok-ww/游戏/WuWa+/pythonw/stopwatch/AutoHotkey/Launcher/冲突/未知；登记/保护/忽略使 notifyEligible=false；旧字段/顺序/显式 false；去登记后高置信合格 true；ignore 改变资格）。
- 前端：`notify.test.js` 旧“game/name-only 行正例”改为负例 + 高置信正对照；新增低置信/旧服务/排除/篡改不报不进名单、低转高、200 上限；`foreign.test.js` 旧 category 转义断言改新 role/回退 + 严格 notifyEligible 断言；另修正其“无外链 script”断言允许本地 `qrcode-generator.js`（原断言把本地脚本当外链；仅测试修正）。`i18n.test.js` 仍 2 项**既有**失败（`notifyCh.fieldAppToken` 未在 ZH_NO_CJK 白名单、settings 状态覆盖脚本的既有直接中文），与本 F1 改动无关；F1 新增键中英均存在；如实记录，不冒称全绿。

## 2. 验证（`lease-cf205aee` 内）

- Go：`TestClassify|TestForeign` 定向通过；全量 `go test -mod=readonly -p 1 -count=1 -timeout=900s ./cmd/... ./internal/...` **38 包 exit 0**；`go vet` **0**。
- 前端：`node notify.test.js` **181 passed/0 failed**；`node foreign.test.js` **49 passed/0 failed**（含首次静默 gating 静态断言）；`node i18n.test.js` 82 passed/2 failed（既有，未新增）。
- 证据：`E:\task-arbiter-r3-v1\evidence\raw\f1-isolated.log`、`f1-full-tests.log`、`f1-vet.log`、`f1-vet-exit.txt`、`f1-notify-test.log`、`f1-foreign-test.log`、`f1-i18n-test.log`。
- 独立 verifier：`verifier-f1`（fresh、只读；见回执/state）；CI：待 push 后。

## 3. 边界/未做

- 高置信只表工具角色、不证明正在自动化；低置信/改名工具/宿主脚本可能漏提醒（面板仍按旧入选范围显示）；旧桌面+新服务旧通知仍可能误报（不伪造登记/保护/忽略）；旧 MCP/严格消费者未全部验证；S1 不采集 cmdline；unknown 仅旧入选条件、不通知；无第二通知/无“全部提醒”开关；不预置忽略/不改设置；不部署/不真实外发/不改现场/不启动 R4/不混 R3-V6；live `e1e02cd`。
- 未做：S2（cmdline/执行器主动声明）、S3（额外通知开关/资源压力告警）；真实桌面弹窗/系统 toast/微信未发送（无真实外发授权）；C31 等 R3-V7 项不变。

## 4. 独立 verifier 与修正（2026-12-19 00:0x）

- `verifier-f1`（fresh、只读）首轮 `bc0d203`：**REJECT**，仅 §4 阻断：`__notifyForeignScan` 任何首次调用都把 `foreignReady` 置真；启动时语言重绘 `{items:[]}` / 扫描关闭空结果可抢先完成“首次静默”，首轮真实扫描把既有合格 `BetterGI.exe` 当新项通知（verifier overlay 复现）。§2/§3/§5 未阻断（非阻塞：AutoHotkey64/32、Yuanshen/NemuPlayer 等未列入精确名；测试覆盖缺口；notify.test 尾随空格）。
- 修正（本次提交）：`renderForeign(data, opts)` 仅真实扫描调用通知（`__foreignLangRefresh` 传 `{notify:false}`）；`refreshForeign` 传 `{scan:true, notify:foreignScanEnabled, enabled:foreignScanEnabled}`；`__notifyForeignScan(data, meta)` 要求 `meta.scan===true && meta.enabled===true` 才可 seed；扫描关闭/失败/重绘不置 `foreignReady`；`notify.test.js` 静态断言更新；`foreign.test.js` 增 gating 断言；清理尾随空格。
- 修正后：`notify.test.js` 181/0、`foreign.test.js` 49/0；Go 全量/前端未受产品 Go 改动影响（前次 38 包/vet0）；待 verifier 复检与 CI。

- **复检 `27c0497`**：原 §4 首次静默四类场景通过（启动前切语言/关闭→开启/失败重绘/重复重绘），但 verifier 发现**过度拦截回归**：真实启用扫描空 items 被 `if (!items.length) return;` 拦截→首个新合格项被静默 seed 且永不通知（C1 §5.4 正常合格项失效）；另发现 `window.//` 笔误（功能无碍）。**已修（本次提交）**：删除 `items.length` 提前返回（仅 meta.scan+enabled 门槛；真实启用空快照=有效首快照/空名单 seed）；修 `window.//`；`foreign.test.js` 断言改为“不按 items.length 拦截”；待 verifier 再复检/CI。

- **复检 `1f6deb4`**：**ACCEPT_WITH_CONCERNS（无必须修项）**。overlay 场景：启用空首扫→新合格项通知；启动前切语言→首轮 seed 静默；关闭→开启；失败/重绘→重试；重绘/重复仅新项一次；既有 seen 保留；非合格首快照→合格项通知；非法 meta 不 seed。前端 `notify.test.js` 181/0、`foreign.test.js` 49/0、`node --check` 0；i18n 82/2 既有；Go 自 bc0d203 未改（全量 38/vet0 仍适用）。仅清两处旧注释（本次 docs/前端注释小提交）；剩余非阻断：AutoHotkey64/32、Yuanshen/NemuPlayer 等精确名未列、C1 §5.2 部分边界测试缺口、i18n 既有 2 项。

## 5. C1 F1-S1 复审后收尾（2026-12-19）

- C1 `20261218_Arbiter_C1_F1_S1_FixReview_v1.md`（reviewed `1f6deb4`）：`partial_acceptance`；正常路径接收，另列 F1-S1-01/F1-S1-02 两个 P2 与末版证据（45 vs 49 日志）待补；未授权实施/部署。用户 12-19 授权“都开”收尾。
- 修复：`handleForeignProcesses` 响应增加 `scanEnabled`（关闭 false/启用 true；只增字段）；桌面 `refreshForeign` 记录设置代际（`foreignSettingsGen`）并在响应时校验未跨设置；`__notifyForeignScan` 使用 `foreignSnapshotIsEligible(data,meta)` 只接受真实启用扫描的成功快照（`items` 数组、无 `error`、`scanEnabled===true`），null/错误对象/非数组/缺 scanEnabled 不消耗首次静默，有效空数组仍 seed；`foreignNotifyEligible` 面板与通知共用，三排除标志必须显式 false、name 必须非空字符串（trim 后使用）；面板警告色改用同一 helper；测试补坏快照/空数组/缺字段/错类型/空名/矛盾组合。
- 证据（绑定收尾提交）：Go `TestClassify|TestForeign` 定向 **12 PASS**（f1s2-isolated.log）；全量 **38 包 exit0**；vet **0**（f1s2-full-tests.log / f1s2-vet.log / f1s2-vet-exit.txt）；前端 `node notify.test.js` **188 passed/0 failed**（f1s2-notify-test.log）、`node foreign.test.js` **56 passed/0 failed**（f1s2-foreign-test.log）。旧 `f1-foreign-test.log` 的 45/0 为 `bc0d203` 旧版记录（已保留并如实标注，不再作为末版凭证）；新日志与本提交绑定。i18n 既有 2 失败未变（与 F1 无关）。独立 verifier `verifier-f1s2`（fresh、只读）：**ACCEPT_WITH_CONCERNS（必须修 0 项）**；独立运行 Go 定向 12 PASS/全量 38/vet0/build0，前端 notify 188/0、foreign 56/0，i18n 82/2 既有（与基线同集）；overlay 52 PASS/0（真实 IIFE+回调；旧版 `1f6deb4` 负控 20 PASS/29 FAIL 可抓旧缺陷），覆盖坏快照 21 例/有效空数组/坏→已有→新增/旧服务缺 scanEnabled/重绘/开关/设置读失败/延迟跨代/init-save；证据 `E:\task-arbiter-r3-v1\evidence\raw\f1s2-*.log`。非阻塞 concern：init/save 窄竞态（陈旧 GetState 可回退本地复选框/flag，但服务端 scanEnabled 拒绝 seed/通知、不污染 seen）；跨代在途响应仍会重绘表格（不 seed/通知）；回调级序列测试未入库（外部 overlay 覆盖）；日志未带 commit hash/目录（本节补目录，树层面 4f1f4c0 与 8ee7369 代码相同）；renderForeign 状态文案仍用本地 flag（设置读失败/外部改设置时可能显示“未发现”，通知门禁不受影响）；statusOf 对排除标志 truthy 优先级（异常值显示已登记/已忽略，不通知）。
- CI 待 push 后。
