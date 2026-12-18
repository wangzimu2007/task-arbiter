# F1 外部进程检测误报修正 — 调研与方案（单独立项；待 C1 审核）

> **性质**：单独立项，**不属于 R3-V6**，不启动 R4。  
> **授权**：用户 2026-12-18 22:2x：“单独立项。你先调研，出方案再让gpt侧审核一下”。  
> **本轮只做**：只读调研 + 方案 + 送 C1 审核；**未改代码、未跑构建/测试、未改生产设置、未部署**；live 保持 `e1e02cd`。  
> **送审件**：`D:\AI\GPT-EXCHANGE\INBOX\DSH_TO_GPT\20261218_Arbiter_A1_F1_ForeignDetection_Proposal_v1.md`。  
> **状态**：proposal（待 C1 复核 + 用户决定是否实施）。

## 0. 结论摘要

- 这不是安全/架构缺陷，而是**外部进程识别与通知的“精度/分类/文案”设计缺陷**（P2–P3）：把“外部占用（含游戏/模拟器/辅助进程/安装器）”和“外部自动化”混为一谈；用**进程名 + 完整路径子串**匹配，导致安装器/工具目录下的辅助进程被标成自动化并触发“重要”通知。
- 现场快照（22:10，`GET /api/foreign-processes`，`ignoredProcesses=[]`）共 11 条，**全部未忽略/未登记**：`WuWa+.exe`（安装器，路径 `_WuWaPlus`）被归 `game`；`pythonw.exe`（`ok-ww` 路径）、`echo_server.exe`（`wuwa-echo` 路径）被归 `game`；`stopwatch.exe`（`bgi-scan` 路径）被归 `bettergi`；MuMu 的 `crashpad_handler.exe`/`adb.exe`/`aria2.exe`/`aria2`/服务进程被归 `emulator`。这些不是自动化行为证据。
- 另一个反向缺陷：`buildForeignItems` 只调用 `Classify(name,image)`，**没有传 cmdline**；`ClassifyWithCmdline`/`scriptCmdlinePatterns` 在生产外部扫描里实际未被调用，`python/powershell` 的真实自动化反而检测不到（`script` 类只剩 AutoHotkey/PyAutoGUI 等名字命中）。
- 推荐方案 **A（分类/置信度/通知分层，API 只增字段）**：把“外部占用”保留为功能定位，但把 `automation` 与 `game`/`emulator`/`helper/installer`/`unknown` 分开；按 exe 名精确命中为高置信，路径/目录命中降为低置信；只有**高置信 automation** 走弹窗/微信“重要”通知，其他仅在面板列出；补测试与文档；**不在本期采集 cmdline**（另列 F1-S2 评估）。
- 等待 C1 审核后再由用户决定是否实施；实施仍遵循隔离测试、全量/vet、CI、fresh verifier、**不部署/不推广/R4**；不混入 R3-V6。

## 1. 触发案例与调研证据

### 1.1 用户案例

手动打开 `WuWa+.exe`（`E:\GameMods\WWMI-Mods\工具\_WuWaPlus\解包\full\WuWa+.exe`；现场进程镜像路径显示 `...\WuWa+.exe.old`）时，桌面弹：

> 检测到外部自动化 — 检测到未登记的外部自动化进程：WuWa+.exe

### 1.2 实时扫描快照（22:10；只读 `GET /api/foreign-processes`）

设置：`foreignScanEnabled=true`、`foreignScanUnknown=None`（未开启未知高占用）、`ignoredProcesses=[]`。共 11 条：

| 进程 | 类别 | 现场镜像路径（节选） | 判断 |
|---|---|---|---|
| WuWa+.exe | game | `E:\GameMods\...\_WuWaPlus\解包\full\WuWa+.exe.old` | **误报**：名字/路径含 `wuwa`；是安装器/安装器旧文件，不是游戏本体/自动化 |
| pythonw.exe | game | `E:\Tools\ok-ww\...\python\pythonw.exe` | **误报**：仅因在 `ok-ww` 目录下；不是 ok-ww 自动化本体 |
| echo_server.exe | game | `E:\Tools\wuwa-echo\vendor\...\echo_server.exe` | **误报**：路径含 `wuwa`；是辅助服务 |
| stopwatch.exe | bettergi | `E:\Tools\bgi-scan\bin\stopwatch.exe` | **误报**：路径含 `bgi`；是 bgi-scan 工具，非 BetterGI 自动化 |
| MuMuRemoteService.exe | emulator | `C:\Program Files\Netease\MuMu\nx_main\...` | 模拟器服务（路径/家族）；不是自动化 |
| crashpad_handler.exe ×2 | emulator | `...\MuMu\nx_main\...` | 模拟器崩溃处理辅助进程 |
| MuMuNxService.exe | emulator | `...\MuMu\nx_main\...` | 模拟器服务 |
| adb.exe | emulator | `...\MuMu\nx_device\15.0\shell\adb.exe` | 模拟器附带 adb |
| aria2.exe | emulator | `...\MuMu\nx_main\aria2.exe` | 模拟器附带下载器 |
| March7th Launcher.exe | m7a | `E:\March7thAssistant_full\March7th Launcher.exe` | 三月七小助手启动器（较接近自动化；仍非“正在自动化”的行为证据） |

> 说明：`WuWa+.exe.old` 是现场镜像路径；进程名仍为 `WuWa+.exe`（可能安装器自身/旧文件）；无论 `.old` 与否，命中逻辑都是名字/路径子串。

结论：**11/11 命中签名，全部未登记/未忽略；其中至少 8 条是安装器/辅助/模拟器附带进程，不是自动化**；`foreign` 通知按当前规则对所有未登记/未保护/未忽略项都报“重要”。

### 1.3 代码/文档依据

- `internal/adapters/signatures.go:5-12`：明确“启发式识别，不是权威判断……只提示，由用户决定登记/忽略”。
- `signatures.go:22-28`：`KnownSignatures` 顺序匹配；`game` 含 `yuanshen/genshinimpact/starrail/zenlesszonezero/wuthering/wuwa/ok-ww`；`bettergi` 含 `bgi`；`emulator` 含 `mumu/.../emulator`。
- `signatures.go:51-59`：`hay = lower(name + " " + image)` **全路径子串**匹配；`scriptCmdlinePatterns` 只在 `ClassifyWithCmdline` 且是脚本宿主时生效。
- `internal/api/admin/foreign.go:272-300`：`buildForeignItems` 调用 `adapters.Classify(p.Name, p.Image)`（**不传 cmdline**）；`category` 来自签名；`Ignore/Registered/Protected` 另算。
- `internal/api/admin/foreign.go:116-133`：`ignoredProcesses` 按名字/子串（`strings.Contains`）忽略；`sessionIgnored` 同理。
- `docs/PLAN-20261203-EXTERNAL-AUTOMATION.md` §2：“未纳管观测：`/api/foreign-processes` 和桌面‘外部占用检测’保留，只提示‘未纳管’，不自动建租约、不自动杀进程。” → **产品定位是“未纳管外部占用观测”，不是纯自动化检测**。
- 桌面标题：`cmd/desktop/frontend/dist/index.html:2619` “外部占用检测”；但通知 `:4431-4432` 写“检测到外部自动化 / 检测到未登记的外部自动化进程”。
- `docs/NOTIFICATIONS.md:364`：`foreign` 类型 = 出现未登记、未保护、未忽略的新进程；级别 `warn`；外部通道“重要”（toast/微信）。
- `cmd/desktop/frontend/dist/index.html` `notifyForeignEntries`（约 16340 行）：只排除 `registered/protected/ignored`；**所有剩余项都生成 `foreign` 通知**。
- 现有测试：`internal/adapters/scan_test.go` `TestClassify`（`ok-ww.exe → game`、`renamed.exe` 在 BetterGI 目录 → bettergi、`python.exe` 普通路径 → 空）；`TestClassifyWithCmdline` 只测函数本身；`internal/api/foreign_test.go` 测形状/登记/忽略/保护/设置。
- 通知与设置文案：`foreign.hint` 已写“启发式识别”；`notify.foreign` 却肯定说“外部自动化”。

## 2. 根因与缺陷清单

| ID | 缺陷 | 证据 | 影响 | 级别 |
|---|---|---|---|---|
| F1-D1 | **全路径+名字子串**匹配，路径里的目录名也算命中 | `signatures.go:51-59`；现场 `pythonw`(ok-ww)、`echo_server`(wuwa-echo)、`stopwatch`(bgi-scan)、`aria2/adb`(MuMu)、`WuWa+.exe`(_WuWaPlus) | 工具目录下的辅助/安装器/子进程被当自动化；系统性误报 | P2（UX/精度） |
| F1-D2 | **分类与命名混合**：`game` 同时含游戏本体和 `ok-ww` 自动化；安装器/辅助没有角色；面板叫“外部占用检测”，通知叫“外部自动化” | `signatures.go:22-28`、`foreign.go:278`、`index.html:2619/4431`、`PLAN-20261203` §2 | 语义误导；用户以为被当成自动化工具；无法按类别决定提示策略 | P2（产品语义） |
| F1-D3 | **通知无置信度/类别门槛**：任何未登记/保护/忽略项都是 `foreign` 重要通知 | `NOTIFICATIONS.md:364`、`notifyForeignEntries` | 安装器/模拟器辅助/低置信路径项弹 toast/微信；噪音与信任成本；真正的自动化被淹没 | P2（通知策略） |
| F1-D4 | **script 命令行规则生产死路**：`buildForeignItems` 调 `Classify` 不传 cmdline；`ClassifyWithCmdline` 只在测试里用 | `foreign.go:278`、`signatures.go:44-74`、`scan_test.go` | 真实 `python/powershell` 自动化无工具路径时不报；而路径含 `ok-ww` 的 `pythonw` 被误报 `game`（双向错误） | P2/P3（覆盖与精度） |
| F1-D5 | 忽略/登记只看名字/子串，无路径维度 | `foreign.go:116-133`、`MatchRegistry` | 忽略 `pythonw` 可能过宽；无法仅忽略某安装器版本；可接受但需文档/后续 | P3 |
| F1-D6 | 未知高占用进程也复用“外部自动化”通知（`foreignScanUnknown` 开启时 `category=""` 仍进通知） | `foreign.go:276-286` + `notifyForeignEntries` | 未知进程被误称自动化；与 F1-D2/D3 同源 | P2/P3 |
| F1-D7 | 测试未覆盖“安装器/辅助/路径命中”的反例；默认忽略名单为空 | `scan_test.go`、`foreign_test.go`、现场 `ignoredProcesses=[]` | 误报无回归保护；用户逐个点忽略 | P3 |

**不是缺陷的部分**：只提示、不结束进程；`ignoredProcesses`/`sessionIgnored` 机制；手动登记 `Kind=external`；3 秒扫描缓存；`foreignScanUnknown` 高占用未知单独开关。这些是设计取舍，F1 不改变其安全语义。

## 3. 设计目标与边界

**目标**：
1. 让“外部占用检测”准确表达它实际是什么：**未纳管外部占用观测**，不是“所有外部进程都是自动化”；
2. 消除安装器/工具目录辅助进程的自动化误报（尤其是 `WuWa+.exe`、`pythonw`/`echo_server`/`stopwatch` 类）；
3. 通知与置信度/角色绑定：高置信 automation 才走 toast/微信“重要”；游戏/模拟器/安装器/辅助/低置信只进面板；
4. API **只增字段**，保持既有 `category`、`name`、`image`、`ignored/registered/protected` 兼容；
5. 不引入 cmdline 采集（本期）；不新增依赖；不改任务/租约/资源调度/安全边界；不杀进程、不自动纳管。

**非目标**：
- 不做命令行/PEB 采集（单独 F1-S2 评估，见 §5）；
- 不改 `foreign` 的“只提示”性质；不增加自动登记/自动领养/自动终止；
- 不改 `ignoredProcesses` 的数据模型/上限/会话忽略语义（F1-S1 不动）；
- 不改变 `foreignScanUnknown` 阈值/开关；不改变 3 秒缓存/10 秒刷新；
- 不混入 R3-V6、不部署、不启动 R4、不改 live `e1e02cd`；不改 C1/用户现有范围。

## 4. 方案选项

| 选项 | 内容 | 改动面 | 误报消除 | 兼容/风险 | 建议 |
|---|---|---|---|---|---|
| **A（推荐）**：角色+置信度+通知分层（F1-S1） | 新 `role/confidence/match/notifyEligible`；精确 exe 名=高置信；路径仅作低置信；安装器/辅助归 helper_installer；通知只发高置信 automation；旧 `category` 保留作 legacy 家族；UI 显示 role/置信度；测试/文档 | `signatures.go`、`foreign.go`、前端 `index.html`（JS/i18n）、测试、docs | 高：解决 WuWa+/路径辅助；保留真自动化通知；面板仍可见低置信 | 中：API 只增；旧 `category` 语义保持“命中家族”（`ok-ww` 仍 legacy `game`），新 UI 按 role；需更新测试/文案 | **推荐**；先 F1-S1 |
| B：最小补丁 | 收窄 `wuwa`→`wuthering`/`ok-ww`、`bgi`→`bettergi`（并排除 `bgi-scan`）；加 `wuwa+` 安装器排除；通知加“非 game/emulator”粗略过滤 | 小：`signatures.go` + 通知条件 + 少量测试 | 中：修 WuWa+ 和少数；`pythonw`/`echo_server`/`stopwatch` 仍可能靠路径命中；无 role/置信度；后续仍会漏 | 低-中：改动小但规则仍含糊，测试/语义欠债 | 仅当用户/C1 要最小改动时 |
| C：只加忽略名单 | 把 `wuwa+.exe` 加入 `ignoredProcesses`（配置，不改代码） | 无产品代码；设置 | 仅当前案例；其他误报仍在；不改通知/分类 | 低；需改生产设置；不能根治 | 临时缓解，不替代立项 |
| D：关闭 `foreignScanEnabled` | 关整个检测 | 设置 | 全无提示 | 漏真正自动化；不推荐 | 不推荐 |
| E：只改文案（“外部占用”） | 通知/标题统一叫外部占用，不修分类/通知 | 小 | 不消除 WuWa+ 被当自动化的实质；只是措辞 | 低；仍弹安装器 | 可作为 A 的一部分，不单独 |

**推荐 A 的 F1-S1**；如果 C1/用户认为范围需收紧，可退到 B；C 仅作临时手段。

## 5. 推荐方案 A（F1-S1）细节

### 5.1 分类模型

新增（或扩展）分类结果：

```go
type Classification struct {
    LegacyCategory string // 既有 category：bettergi/m7a/emulator/game/script/""（兼容旧消费者）
    Role           string // automation | game | emulator | helper_installer | unknown
    Confidence     string // high | low
    Match          string // name | path | none
}
```

- **匹配优先级**：
  1. **exe 名精确命中**（大小写不敏感，去掉/保留 `.exe` 两种写法；只按 `Name`，不看路径）→ 高置信；
  2. **安装器/辅助/更新器名称**（`wuwa+`、`crashpad_handler`、`echo_server` 等明确表/模式）→ `helper_installer`，低置信（即使路径命中工具目录）；
  3. **已知工具目录路径命中**（`BetterGI`、`ok-ww`、`March7thAssistant`、`MuMu`、`LDPlayer` 等）→ 仅低置信（`match=path`），用于面板“疑似/路径命中”；通知不发；
  4. 未命中 → `unknown`（`category=""`）；`foreignScanUnknown` 只影响是否列面板，不受通知门槛影响。
- 高置信 `automation` 名单（F1-S1 候选；实施前由 C1 审核/可调整）：
  - `BetterGI.exe`（legacy bettergi）
  - `March7thAssistant.exe`、`March7th Launcher.exe`（legacy m7a）
  - `ok-ww.exe`（legacy `game` 保留以兼容旧 API，但 `role=automation`、confidence=high）
  - `AutoHotkey*.exe`、`AutoHotkeyU64.exe` 等（legacy script）；`pyautogui` 不按路径猜，若没有 exe 名证据则低置信。
  - **不把** `WuWa+.exe`、`Wuthering Waves.exe`（游戏本体）、`genshinimpact.exe`/`starrail.exe`/`zenlesszonezero.exe`、MuMu 辅助、任意目录下 `pythonw/echo_server/stopwatch/aria2/adb` 放进高置信 automation。
- 保留 `KnownSignatures`/`Classify`/`ClassifyWithCmdline` 函数名/行为兼容（内部可改为委托新分类）；`TestClassify` 中 `ok-ww.exe` 仍返回 `game`（legacy）；新增 `ClassifyProcess`/`Classification` 查 role/confidence；旧调用者不动。
- **不改变** legacy `category` 对旧客户端的含义；`role/confidence/match/notifyEligible` 为新增字段；新 UI 用 role/confidence 展示（旧前端仍可显示 legacy 类别）。

### 5.2 API（只增）

`GET /api/foreign-processes` 每项新增：
- `role`: `automation|game|emulator|helper_installer|unknown`
- `confidence`: `high|low`
- `match`: `name|path|none`
- `notifyEligible`: bool（服务端计算：`!registered && !protected && !ignored && role==="automation" && confidence==="high"`）
- 可选 `matchReason`：描述“命中名/路径/排除规则”，UI tooltip 用（注意不含敏感路径外发；本机 UI）。

保持现有字段不变；`category` 仍按 legacy 返回；`Ignored/Registered/Protected` 逻辑不变；不新增写接口；不改登记/忽略语义。

### 5.3 通知与 UI

- `notifyForeignEntries`（前端）：仅当 `p.notifyEligible === true` 才生成 `foreign` 通知；首次扫描仍只记 `seen`；`seen` 仍按 name；`registered/protected/ignored` 仍排除。
- 面板：显示所有命中项（含低置信/安装器/辅助/未知）；类别列改为按 `role` 显示（自动化/游戏/模拟器/安装器或辅助/未知）+ 置信度/命中提示；`foreign.statusPending` 仍统计未登记未忽略数量（可在 tooltip 区分 high/low）；保留“登记/忽略”按钮；`foreign.hint` 说明“高置信自动化才通知，其他仅列出”。
- 文案：`notify.foreign.title/body` 改为“检测到未纳管的外部自动化进程”；面板保持“外部占用检测”；`NOTIFICATIONS.md` `foreign` 行改为“仅高置信 automation 才走重要通知；其余面板列出”；`foreign.emptyNone` 等不变/微调。
- 阈值：`foreignScanUnknown` 仅面板；不因 unknown 触发通知（修复 F1-D6）。

### 5.4 测试计划（实施阶段）

- `internal/adapters` 单测（表驱动）：
  - 高置信：`BetterGI.exe`、`March7thAssistant.exe`、`March7th Launcher.exe`、`ok-ww.exe`、`AutoHotkey.exe` → role automation/high/name；legacy category 预期保留（`ok-ww` game）。
  - 游戏/模拟器：`GenshinImpact.exe`→game（low/name? 可 high+role=game，但 **不 notify**；建议 role=game/confidence=high，notifyEligible=false）；`Wuthering Waves.exe`→game；`MuMuPlayer.exe`→emulator；`adb.exe`/`crashpad_handler` 等 → emulator/helper low（notify=false）。
  - 误报反例：`WuWa+.exe` 在 `_WuWaPlus` 路径 → helper_installer/low；`pythonw.exe` 在 `ok-ww` 路径 → helper_installer/low（非 automation）；`echo_server.exe` 在 `wuwa-echo` → helper/ low；`stopwatch.exe` 在 `bgi-scan` → helper/low（非 bettergi high）；`renamed.exe` 在 BetterGI 目录 → legacy bettergi/low（不通知）。
  - `python.exe` 普通路径 → unknown；`ClassifyWithCmdline` 保留旧测试（生产不调用，文档注明）。
  - legacy `TestClassify` 既有断言保持或按上述更新。
- API 测试：`foreignItem` JSON 含新字段；`notifyEligible` 计算（registered/ignored/protected/role/confidence）；`buildForeignItems` 对上述样本；`foreignScanUnknown` 不通知（前端测试或 API 字段）；`TestForeignIgnore/Register` 不回归。
- 前端/通知测试：`notifyForeignEntries` 只有 `notifyEligible` 才产生条目；低置信/安装器不弹；旧字段兼容。若 JS 无单测框架，可抽出纯函数并在 `cmd/desktop/frontend/*test.js`（现有 `backup.test.js` 模式）补用例。
- 文档：`NOTIFICATIONS.md`、`docs/API-v1.md`（foreign 响应字段）、`docs/MCP-SERVER.md`（可选）、`docs/F1-...`、`cmd/desktop/frontend/dist/index.html` 中英 i18n。
- 流程：实施时按 long-task-dev（SPEC/plan）、全量 `cmd+internal`、vet、CI、fresh verifier；**不部署**；切换/发布另批；保留回滚 commit。

### 5.5 兼容/风险

- 旧 API 消费者：新增字段可忽略；`category` 不变；低置信项仍列出，不丢可见性；但**通知行为变窄**（game/emulator/helper/low 不再 toast/微信）是有意的行为变化，需 C1/用户确认。
- 漏报风险：低置信路径项不再通知，可能漏掉改名后的工具；面板仍显示、可登记/忽略；C1 可要求保留高占用/foreground 通知或提供 opt-in 设置（F1-S2）。
- `ok-ww` legacy `category=game` 与新 role=automation 不一致：文档明确 `role` 为准，旧字段仅兼容；后续大版本可再统一（不在 F1-S1）。
- 无 cmdline：`python/powershell` 自动化仍不检测；F1-S1 不引入 PEB/WMI（成本/权限/杀软/稳定性），仅文档注明；F1-S2 再评估是否需要。

## 6. 分阶段与边界

- **F1-S1（本次建议范围）**：分类模型 + 置信度 + API 只增 + 通知门槛 + UI/文案 + 测试/文档。目标：WuWa+ 等安装器/辅助不再弹“自动化”；真正高置信 automation 仍弹；面板保留全部。
- **F1-S2（可选，另批）**：cmdline/脚本宿主识别（PEB/WMI）可行性/权限/杀软/性能评估；若做需单独威胁/隐私/性能评审。
- **F1-S3（可选，另批）**：设置项（如“通知所有外部占用/仅高置信”开关）、unknown 高占用通知策略、UI 更名/分组；需产品决定。
- **不做**：杀进程/自动纳管/自动领养/改租约/改 GPU/改服务；不混 R3-V6；不启动 R4；不部署；live `e1e02cd` 保持。
- **停止条件**：若实施引入“误杀/自动处理/无可见性/旧客户端破坏/测试不通过/无法独立复核”，停止并保留原现场；任何生产部署另批。

## 7. 请 C1 审核的问题

1. **问题定性**：是否同意这是“分类/置信度/通知策略”的 P2–P3 设计缺陷（非安全/架构），且“外部占用检测”这一定位应保留（PLAN-20261203 §2）？
2. **方案选择**：推荐 A（role/confidence/API 只增/通知仅高置信 automation）是否接受？还是先只做 B（最小补丁）或缩到仅 WuWa+ 排除？是否同意 F1-S1 不采集 cmdline，把脚本宿主识别留 F1-S2？
3. **API 兼容**：保留 legacy `category`（`ok-ww` 仍 `game`）、新增 `role/confidence/match/notifyEligible`、新 UI 以 role 为准——是否可接受？或要求改 category/大版本？
4. **通知策略**：game/emulator/helper_installer/unknown/低置信只进面板、不弹 toast/微信（高置信 automation 才重要通知）——是否同意？是否需要保留“高占用/前台未知”通知或配置开关？
5. **范围/验收**：是否接受 F1-S1 的测试/文档/独立 verifier/CI 门禁与“不部署/不混 R3-V6/不 R4”的边界？请回 `OUTBOX\GPT_TO_DSH\20261218_Arbiter_C1_F1_ScopeReview_v1.md`（或等价件），只读审核、不改代码、不部署；用户批准后才实施。

## 8. 五行回执

1 完成内容｜按用户“单独立项”完成 F1 外部进程检测误报调研（代码/UI/通知/测试/文档 + 22:10 实时 11 条样本）与方案（A 推荐：role/confidence/API 只增/通知仅高置信 automation；B 最小补丁；C 仅忽略；D 关闭）；未改代码/未跑构建测试/未部署；不混 R3-V6、不启动 R4；live e1e02cd；送 C1 审核。
2 验证证据｜只读调研：`signatures.go`、`foreign.go`、`index.html`、`NOTIFICATIONS.md`、`PLAN-20261203`；实时 `/api/foreign-processes` 快照 11 条（WuWa+、pythonw、echo_server、stopwatch、MuMu 辅助等）；现有 `TestClassify`/`TestClassifyWithCmdline`/`foreign_test.go` 阅读；未改产品。
3 回滚方式｜无产品改动；未部署/未改设置；live e1e02cd；方案/送审件可独立修订/撤回。
4 未做事项｜未实施 F1-S1/S2/S3；未改忽略名单/签名/通知；未跑测试/CI（本轮只调研+方案）；未部署/未改生产；R3-V6 等待 C1 不受影响。
5 风险提示｜方案 A 会收窄通知（低置信/游戏/模拟器/辅助不再 toast）；可能漏改名工具（面板仍可见）；不采集 cmdline 则 python/powershell 自动化仍不识别（F1-S2）；需 C1 审核与用户批准；不部署。
