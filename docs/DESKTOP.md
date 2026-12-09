# 桌面壳（分支 B）：结构、接口映射与点击验证

> 对象：`cmd/desktop`（Wails 壳，产物 `cmd/desktop/build/bin/arbiter.exe`）
> 状态：**真机点击验证已通过**（2026-12-01 12:41–12:53，普通用户权限，无 UAC）
> 证据：`docs/screenshot-desktop-branchB-add.png`（新增后出现在列表）、`docs/screenshot-desktop-branchB-delete.png`（删除后消失）

## 1. 启动与数据

| 项 | 说明 |
|---|---|
| 启动 | `cmd\desktop\build\bin\arbiter.exe`，工作目录用仓库根（`E:\task-arbiter-v2`） |
| 单实例 | **T62**：同一登录会话只允许一个桌面实例（命名 Mutex，`Local\` 会话命名空间）；第二个实例不建窗口/托盘，向第一个实例发唤醒信号后退出。机制与验证见 §18 |
| 库选择 | `ARBITER_DB` 环境变量 → 否则 exe 同目录 `data\arbiter.db` → 否则 **当前目录** `data\arbiter.db` |
| 本地回退（T75-B） | 连不上本机服务时打开本地库：**默认只读**（界面顶部「本地只读模式：服务未连接」横幅，写操作返回 `403 read_only` + 可行动提示；通知迁移/自动备份/指标采样等写型初始化全部跳过）。只有传 `-allow-local-write` 才可写，且必须先取得 `<库>.lock`；拿不到锁**拒绝启动**（提示「服务正在使用该库」）。只读回退不会新建库：本地库不存在时明确报错并提示启动服务或用 `-allow-local-write` 初始化。详见 `docs/SINGLE-WRITER.md` §7.1 |
| 演练建议 | 点击演练务必给 `ARBITER_DB` 指一个 scratch 库，别直接拿 `data\arbiter.db` 练（见 §6） |
| 构建 | `wails build -s`，PATH 需含 `E:\Go\bin;E:\Go\go\bin`，缓存 `E:\Go\cache`、`E:\Go\mod` |
| 托盘 | 启动即注册；图标颜色跟 `mode` 走（可用=绿/保留=红），每 5 秒刷一次；`logs\desktop.log` 记 `tray ready` |
| 日志 | `logs\desktop.log`（CWD 不可写时 `%LOCALAPPDATA%\arbiter\logs\desktop.log`）。**T61** 起按大小轮转：默认 10 MB × 5 份（`.1`…`.5`），环境变量 `ARBITER_LOG_MAX_MB` / `ARBITER_LOG_KEEP` 覆盖（0 = 关闭） |
| 关窗 | 点 × 只是**收进托盘**（`OnBeforeClose` → `WindowHide`）；退出走托盘菜单「退出」 |
| 窗口 | 默认 1180×760，最小 900×600 |

## 2. 界面结构（`cmd/desktop/frontend/dist/index.html`）

```
header      品牌 + 状态胶囊（可用 / 保留（需批准））
四张指标卡  VRAM 真可用 · 内存可用 · CPU（槽位/利用率/判定） · 当前时段（第 N 周 + 上课或保留）
CPU 拓扑卡  按物理核分组的逻辑核网格（点击预留）+ 放置建议 + 策略 / 自动绑定（T47，见 §17）
租约表      任务 / 资源 / 到期 / 状态 / 操作（释放）
待批准表    任务 / 原因 / 资源 / 操作（批准、删除）
今日可用时段 时段（HH:MM-HH:MM）/ 标题
footer      更新于 HH:MM:SS · N 条租约 · M 条待批准
三张折叠卡  课表（**周视图网格**，2026-12-01 改）/ 保留段 / 设置（默认收起，在页面最下方，需要往下滚）
浮层        应用内确认框（#mask，取消默认聚焦）+ 轻量 toast（4 秒消失）
```

CPU 指标卡（T45，2026-12-02 修）：值统一为
`CPU 槽位 可用 1/2，利用率 13%，可调度`（不可调度时判定显示 `槽位不足` / `利用率过高`），
有单核数据时末尾追加 `（单核峰值 88%）`；副行 `#fg` 仍是前台状态。
**槽位是租约名额，不是 CPU 占用率**：`usage.cpu=1`、`capacity=2` 表示「2 个 CPU 槽位占了 1 个」，
不等于 CPU 满载，也绝不显示「已满 1/2」。数据源是 `/api/state` 的 `cpuSlots` + `ledger.cpu`
（字段与判定口径见 `docs/API-v1.md`）。i18n key：`stats.cpuSlots` / `stats.cpuUtil` /
`stats.cpuVerdictOk|Slots|Util` / `stats.cpuMaxCore`。

课表卡内部（周视图）：

```
工具行      提示文字 + 「新增课程」
周视图      时间列 07:00–24:00 × 周一–周日；每门课一个色块（点击/拖拽）
            每小时 46px，5 分钟吸附，块内显示「课程名 + 起止时间」
编辑面板    点色块/点空白格后出现：课程名、开始、结束、周次、前/后缓冲、星期多选、
            底色（自动 / 16 色板 / 任意取色）+ 取消 / 删除 / 保存
```

页面每 5 秒 `tick()` 拉一次状态；写操作成功后立刻 `refresh()` 重画列表。

## 3. 操作 → 绑定 → 接口

| UI 操作 | Go 绑定（`cmd/desktop/main.go`） | 等价 HTTP |
|---|---|---|
| 5 秒刷新 / 首屏 | `App.GetState` | `GET /api/state`（`StateSnapshot`，与 HTTP 同一份 JSON） |
| 课表卡「添加」 | `App.SaveCalendar(json)` | `POST /api/calendar` |
| 课表行「删除」 | `App.DeleteCalendar({"id":…})` | `POST /api/calendar/delete` |
| 保留段卡「添加」/「停用」/「启用」 | `App.SaveReserved(json)` | `POST /api/reserved`（`enabled:false` 即停用） |
| 保留段行「删除」 | `App.DeleteReserved({"id":…})` | `POST /api/reserved/delete` |
| 设置卡「保存」 | `App.SaveSettings(json)` | `POST /api/settings` |
| 待批准「批准」 | `App.ApproveTask(id)` | 与 `POST /api/approve` 同一实现 |
| 待批准「删除」 | `App.DeleteTask(id)` | 与 `POST /api/tasks/delete` 同一实现 |
| 租约「释放」 | `App.ReleaseTask(id)` | 与 `POST /api/release` 同一实现 |

课表 / 保留段 / 设置的三个绑定都走 `srv.HandleJSON("POST", "/api/…", body)`，
**和 HTTP 层同一套校验**（不是桌面端另写一份），所以字段限制与 v1 契约完全一致。

## 4. 交互细节（照实测写）

- **课表周视图**（2026-12-01 改版，详见 §9）：
  - 拖色块上下 = 改起止时间（保时长，5 分钟吸附，边界 07:00–23:55）
  - 拖色块左右 = 换星期（只换"被拖的那一天"，多天共用的块其它天保留）
  - 拉色块上/下边 = 只改开始或结束时间
  - 点色块 = 打开编辑面板（预填全部字段）；点空白格 = 以该点为起点新增
  - 同一天内时间重叠的两块**标黄 + 角落「重叠」字样**（不拦，后端本来就允许）
- **课程名必填**、结束时间**不允许 24:00**（服务端 400，前端先拦）；周次留空 = 每周；
  不传 buffer 时服务端用 `settings` 默认值（10/30 分钟）；缓冲 0–240。
- **保留段**：允许 `24:00`；「停用」= 同 id 提交 `enabled:false`（块移除、数组里保留一条）。
- **设置**：学期开始日 + 前后缓冲；缓冲范围 0–240。
- **错误提示**：服务端 400/500 的原样 JSON 会进 toast。实测把标题留空保存，
  toast 显示 `{"detail":"title 必填, days 必须是 1-7","error":"invalid_param"}` ——
  比 `alert()` 体面，也不会打断操作。
- **确认框**：租约「释放」、待批准「删除」、编辑面板「删除课程」都会弹应用内确认框；
  拖拽/拉边保存**不弹框**（那是高频操作，弹框会烦），失败走 toast。

## 5. 已知限制（都不是 bug，但要心里有数）

1. 拖拽/拉边**保存无二次确认**（高频操作）；要撤销只能再拖回去。删除课程有确认框。
2. 周视图**不按周次过滤**：本周不上课的块也会画出来（块上不带周次，要看得点开编辑面板）。
3. 设置卡只回填 `termStart`；两个缓冲格**第一次加载会回填**，之后留空 = 不改。
4. 三张折叠卡在页面最下方，默认收起；分辨率小或窗口没最大化时要先往下滚才看得到。
5. 网格纵向只显示 07:00–24:00，左右两侧的早于 7 点/晚于 0 点的课会被裁（当前课表都在范围内）。
6. 关窗≠退出（收托盘），别以为点 × 就关掉了。
7. **设置里的默认缓冲填 0 等同未设置**：`core.Settings` 字段带 `omitempty`，0 存进去读回来是 `undefined`，
   新建课的默认缓冲会回落 10/30（服务端 `defaultBuffer(v<=0)` 同样回落）。想"真的不要缓冲"要在编辑面板里显式填 0。
8. **原生取色器**（编辑面板「底色 → 自定义」，`<input type=color>`）是 WebView2/Chromium 的**窗口内取色器**，
   不是系统取色器：独立顶层窗、**一失焦就关**；而且只有 **R/G/B 三个数字框，没有十六进制输入**。
   自动化/脚本操作必须一次连续完成「点开 → 填 RGB → 保存」，中间不要切窗口、不要停下来查屏，
   否则弹窗失焦关闭、颜色值不生效（T3 实测，2026-12-01 18:0x）。

## 6. 点击验证记录（2026-12-01）

做法：启动壳 → 展开「课表」卡 → 填 `点击验证-临时课 / 星期2 / 20:00-21:00` →
点「添加」→ 看列表出现 → 点该行「删除」→ 看列表消失。全程真实鼠标/键盘输入（非 setValue）。

| 步骤 | 结果 | 证据 |
|---|---|---|
| 启动 + 展开课表卡 | 列出库里已有课表；三卡可点开 | `screenshot-desktop-branchB.png`（12:33 旧图，仅示首屏） |
| 标题留空点「添加」 | 400 原文进 toast，库不变 | 见 §4 末条 |
| 填好点「添加」 | 新行追加到课表列表**末尾**（保留段之前），标题/星期/时间/缓冲都对 | `screenshot-desktop-branchB-add.png` |
| 点新行「删除」 | 该行消失，其余行不动 | `screenshot-desktop-branchB-delete.png` |
| 库级核对 | 同一组操作走 HTTP（`/api/calendar` + `/api/calendar/delete`）在干净副本上 15 → 16 → 15，**净零** | 12:5x 实测 |

### 验证期间发现并处理的数据差异（重要）

- 演练前 `data\arbiter.db` 的备份是 16 块（15 课表 + 1 保留段），与 v1 `state.json`、
  `data\service-rehearsal.db` **完全一致**。
- 桌面演练结束后该库少了一块：`心理健康教育 星期5 08:30-10:25`（14 课表 + 1 保留段）。
- 定位过程：`arbiter verify -db <副本>` 读同一文件仍是 16 块（`store.Load` 不丢块）；
  `HTTP` 走同一批 handler 做 add+delete 是净零 → **代码路径不丢块**。
  因此缺块来自演练期间多出来的一次输入，而不是保存逻辑。
- 已处理：把 `data\arbiter.db` 恢复成与 v1 一致的副本，`arbiter verify` 回到 16 块，
  三份库（dev / service-rehearsal / v1 state.json）`sameAsV1=True`。

**教训**：备份 SQLite 一定要**连 `-wal` 一起拷**。本次 12:41 的备份只拷了 `.db`，
而 WAL 里已经有过写入，导致"备份看起来比真实状态多一块"，多花了一轮排查。

## 7. 复跑方法（手工，约 3 分钟）

```powershell
cd E:\task-arbiter-v2
# 1) 备份（连 WAL 一起，别只拷 .db）
Copy-Item data\arbiter.db     data\arbiter.db.bak -Force
Copy-Item data\arbiter.db-wal data\arbiter.db.bak-wal -Force -ErrorAction SilentlyContinue

# 2) 起壳（想隔离就加 ARBITER_DB；本次是直接对 dev 库点的）
Start-Process cmd\desktop\build\bin\arbiter.exe -WorkingDirectory E:\task-arbiter-v2

# 3) 窗口拉到最大 → 滚到底 → 点「课表（点击展开编辑）」
#    填 标题/星期/开始/结束 → 点「添加」→ 列表末尾应出现新行
#    点该行「删除」→ 该行应消失

# 4) 库级核对（应与演练前一致）
.\bin\arbiter.exe verify -db data\arbiter.db     # 期望 blocks=16（15 课表 + 1 保留段）
```

## 8. 自动化点它时的坑（本机实测，2026-12-01）

给以后想用 `agent-desktop` 无人值守点这个壳的会话省时间：

1. `AGENT_DESKTOP_HOME` 必须每进程设置（本机默认 state root 有属主问题），
   放 `%LOCALAPPDATA%` 下即可；放仓库子目录会报 `private file DACL grants an untrusted principal`。
2. `agent-desktop click` 走 `LegacyIAccessible.DoDefaultAction`，对 `<details><summary>` **不生效**，
   必须真点鼠标；`type`/`press` 在 headless 模式下被策略拒（`focus fallback is denied`），要 `--headed`。
3. `SetForegroundWindow` 会被前台锁拒；先 `AttachThreadInput(当前线程, 前台窗口线程)` 再激活才稳定。
4. 课表行那 15 个「删除」是**同形控件**，`get --property bounds` 会报 `AMBIGUOUS_TARGET`；
   改从 DOM 顺序走键盘：点过「添加」后，**Shift+Tab 6 次 + 空格** = 删最后一个课表行（5 个输入框夹在中间）。
5. 中文没法用 `keybd_event` 打（扫描码只有 8 位）：要么**剪贴板 + Ctrl+V**，要么用 ASCII 标题。
6. 这个壳的窗口在本机**跨 pwsh 调用会被最小化**：一次点击演练的所有动作要写在**同一个进程**里。
7. **对 `<details>` 的第一次点击只激活窗口、不切换**（Chromium 的激活首击），要再点一次才展开；
   写脚本时别假设"点一次就开"，点完去 a11y 里查 `新增课程` 有没有出现。
8. **前台被提权窗口占用时，真实鼠标点击整条路都不通**（2026-12-01 13:0x 实测：`netbird-ui.exe`
   的「会话即将过期」对话框持续占用前台，`SetForegroundWindow` / `AttachThreadInput` /
   `SwitchToThisWindow` 全被拒，`ShowWindow(SW_MINIMIZE)` 也因 UIPI 无效）。
   判断方法：先 `GetForegroundWindow` 的进程名是不是别的程序；是就先让人关掉，别硬试。

## 9. 课表改周视图（2026-12-01 13:0x）

**需求**（用户原话）：这些做成表格的样子吧。好看。并且要自由调整时间且能编辑。
**结论**：做成「周视图网格 + 拖拽改时间 + 点块编辑」，重叠**标黄不拦**（后端本来就允许重叠，
v1 契约不该为 UI 改）。

### 9.1 实现要点

| 项 | 做法 |
|---|---|
| 布局 | `时间列 07:00–24:00` + `周一–周日` 七列；每块绝对定位，`top/height` 由起止时间换算（46px/小时） |
| 吸附 | 5 分钟；起止都吸附到 5 分钟格 |
| 边界 | 07:00 ≤ start；end ≤ 23:55（calendar 不允许 24:00） |
| 拖拽 | `pointerdown` 记原值 → `pointermove` 实时改 top/height + 文本 → `pointerup` 存库 |
| 换天 | 横向拖过列边界：只把「被拖的那一天」换成目标天，多天共用块的其它天保留 |
| 拉伸 | 块上下各 6px 热区（`.rh`），上边改 start、下边改 end |
| 配色 | 按课程名哈希取 6 色柔和底色，同一门课固定同色（`--bg`/`--bd` 自定义属性，冲突样式可覆盖） |
| 重叠 | 按天排序扫描 `next.start < prev.end` → 双方加 `.conflict`（淡黄底 + 角标「重叠」） |
| 编辑 | 点块 → 下方编辑面板预填；点空白格 → 以该格起点新增 |
| 校验 | 前端先拦：课程名必填、至少一天、end>start、end≠24:00、缓冲 0–240 |
| 保存 | 全部走 `App.SaveCalendar`（同 id 覆盖）→ 与 HTTP 层同一套校验 |

### 9.2 验证状态（**重要**，别当成全绿）

| 层 | 状态 | 证据 |
|---|---|---|
| 构建 | ✅ `wails build -s` 1.3s；`go vet ./cmd/desktop` = 0；`go test ./cmd/desktop` ok | 本机 13:04 |
| 渲染 | ✅ 15 门课按星期/时间正确落位、配色分组、时间刻度对齐 | `docs/screenshot-desktop-calendar-grid.png` |
| 保存通路 | ✅ 备用库实测（13:08）：同 id 覆盖 `POST /api/calendar` → 改时间/改标题，**块数始终 15** 不增不减 | 副本库 + 18792 serve |
| 手势换算（指针位移→分钟数→吸附→夹取） | ✅ 把成品源码里那段原样抽出来跑断言：**27 条全过**（含顶/底夹取、最小 5 分钟、`23:55` 上限、同名同色） | `cmd/desktop/frontend/calmath.test.js` |
| **真机拖拽（move）** | ✅ 13:1x 真鼠标：周一 `08:00-10:25` → `08:40-11:05`（时长 145 分钟不变），其它天/其它块不动，块数 16 不变 | 见下 §9.4 |
| **真机拉下边（resize）** | ✅ 真鼠标压底部热区下拉：`08:40-11:05` → `08:40-11:40`（只改 end），弹「已调整」 | 见下 §9.4 |
| **真机点块开编辑面板** | ✅ 点色块 → 面板出现，课程名预填 `数学分析（Ⅰ）`、周次预填 `15,16,17,18,19` | 见下 §9.4 |
| 拉上边 | ✅ 真机（13:5x）：`10:40-12:15` → `11:15-12:15`（只改 start，end 不动） | 见 §9.9 |
| 横向换天 | ✅ 真机：周一 →（必经周二）→ 周三，库内 `days` 变 `[3]`，不复活始发天 | 见 §9.6 |
| 重叠标黄 | ✅ 真机（13:5x）：拖进 `数学分析 08:00-10:25` 后两块变淡黄 + 角标「重叠」，库内 `09:15-10:50`（时长不变） | 见 §9.9 / `docs/screenshot-desktop-calendar-overlap.png` |

> 结论：**六项手势全部真机验证通过**（移动、拉下边、拉上边、横向换天、开编辑面板、重叠标黄）。
> 剩下的补验项只有原生取色器与指针异常路径，见 §9.3。

### 9.6 独立 review（分支 B）与修复记录（2026-12-01 13:2x–13:3x）

派了 fresh subagent `reviewer-b` 只读审查（自己跑 build/vet/test/A/B）。结论 **FAIL（1 条）+ NIT（10 条）**，逐条处理：

| # | 级别 | 问题 | 处理 |
|---|---|---|---|
| 1 | **FAIL** | 横向换天用 `drag.orig.days` 过滤，跨两列拖会把始发天复活（单天课拖成两天） | ✅ 改成当前 `drag.days`，并抽成纯函数 `swapDay(days, from, to)`；**真机复验**：周一→周三 得 `[3]` |
| 2 | NIT | 无 `pointercancel`/`blur` 兜底、不判 `e.button`，指针被取消后会粘连拖动 | ✅ 三条兜底 + 只认左键 |
| 3 | NIT | 15s 轮询在拖拽中会重建节点，拖到一半弹回 | ✅ 轮询里 `if (drag) return` |
| 4 | NIT | 服务端 5xx 走 Wails 异常而非返回值，新调用缺 try/catch → 无提示 | ✅ 保存/删除/`call()` 全加 try/catch，失败弹 toast |
| 5 | NIT | 设置卡总发 `termStart`，空值必 400；且轮询会覆盖正在输入的内容 | ✅ 空值不发；输入框获焦时不覆盖 |
| 6 | NIT | 新建课硬编码 buffer 10/30，设置卡默认值对新课不生效 | ✅ 新课默认值改为读 `settings` |
| 7 | NIT | 重叠只比相邻项，长块跨短块会漏标；且多天块所有天都被标黄 | ✅ 改全对比较 + `id\|day` 维度 |
| 8 | NIT | 保留段 `data-*` 属性未转义 id，迁移数据里带引号会属性注入 | ✅ 加 `esc()` |
| 9 | NIT | `weeks` 输入不校验，`16-1`/`0`/`1-16周` 会被静默存坏 | ✅ 加 `weeksError()`（1–52、区间递进、支持单/双周） |
| 10 | NIT | 存量块若结束早于 07:00，拉上边会写坏成 `end<=start` | ✅ 区间交叉时直接不动；另加"退化区间不落库"保护 |
| 11 | NIT | 测试缺口：绑定层无「同 id 改时间」、`days` 无测试 | ✅ 新增 `cmd/desktop/calendar_binding_test.go` 2 条；`calmath.test.js` 加换天 6 条 + 周次 9 条 → **51 条全过** |

修复后闸门：`go vet`=0、6 包测试全绿、`ab_compare` **46/46 0 差异**、`wails build` 1.5s、JS 断言 51/51。
未处理（保留说明）：旧 `render()` 里任务标题裸插值 innerHTML 属 8e86838 引入的既有问题，不在分支 B 范围，已记入 PENDING-FIXES。

### 9.7 review #2（复验）：PASS-WITH-NITS

reviewer 在 `d390891` 上自己跑闸门 + 做变异验证（临时副本，仓库零改动），逐条核实上面 11 条**全部修好**，并指出 5 条新 NIT。
其中 3 条当场修：

| NIT | 问题 | 处理 |
|---|---|---|
| 1 | **我上一轮"改回旧写法测试会红"的说法不成立**：`calmath.test.js` 只抽纯函数，pointermove 调用点不在抽取范围，把调用点改回 `orig.days` 测试仍绿 | 抽 `nextDayMove(state, hitDay)` 纯函数，**并加源码级调用点守卫**（断言 `nextDayMove(drag,` 存在、`orig.days.filter` 不存在）。变异验证：把调用点改回初始 days → 2 条断言红；去掉空格容错 → 3 条红 |
| 2 | 退化区间守卫误伤"本来就 <5 分钟"的块换天（2 分钟块横拖会被报"时间太短"且 days 不落库） | 守卫加前置条件 `d.orig.end - d.orig.start >= SNAP`，只有"这次被拖成 <5 分钟"才拦 |
| 3 | `weeksError` 收紧后拒收带空格的旧合法写法（`"1, 3, 5"` / `" 1 - 16 "`） | 校验前先去空格（`t.replace(/\s+/g,"")`），接受面与旧 `textToWeeks` 对齐 |

两条**不修**、留档：
- **旧 `render()` 任务标题未 `esc()`**（8e86838 引入，非分支 B）→ 已进 `docs/PENDING-FIXES.md`。
- **设置里默认缓冲填 0 等同未设置**：`core.Settings` 的字段带 `omitempty`，0 存进去读回来是 `undefined`，
  `defBuf` 只能回落 10/30；服务端 `defaultBuffer(v<=0)` 也是同样回落。属既有语义（改它要动契约），
  不在本轮动；UI 上看到 0 不生效不是新 bug。

review #2 结论：**可以合并**（PASS-WITH-NITS）。JS 断言最终 **60 条**（51 + 换天步进 5 + 调用点守卫 3 + 空格容错 1 组）。

### 9.8 回归：我自己加的指针兜底把拖拽弄坏了（已修）

review #2 的第 2 条要求加 `pointercancel` / `lostpointercapture` / `blur` 三件套。加完之后真机拖拽**全部失效**（块不动、库不变）：

- 现象：同一段拖动（高等代数 10:40-12:15 往上拖）在 `d390891` 前后结果不同——之前能落库，之后完全不动，且没有报错 toast。
- 根因：`lostpointercapture` 在正常 `pointerup` 前后也会触发，`blur` 在本机更频繁（每次 pwsh 命令都会抢一下焦点）。
  这两个监听一起把我 window 级的 `pointerup` 之前就把 `drag` 清成 `null`，于是松手时"没东西可存"。
- 定位手法：只保留 `pointercancel`、重新构建，同一拖拽立刻生效（10:40-12:15 → 09:15-10:50），证明就是这两条监听干的。
- 最终实现：**只留 `pointercancel`**（它才是真正的取消信号）；`lostpointercapture`/`blur` 删除。

> 教训：给拖拽加"兜底"必须真机回归一次——单元测试和 `node --check` 都发现不了这类"监听器互相打架"。
>
> **2026-12-01 18:3x 补记**：当时"每次 pwsh 命令都抢一下焦点"的主因其实是**壳自己每 5 秒**
> 拉 `nvidia-smi`/`tasklist` 探测进程时弹控制台窗抢前台（实测每次 ~0.5s，见 §9.10），
> 不是 pwsh；这也是后来补 `blur` 必须"延迟 + 确认焦点没回来"的原因。

### 9.9 拉上边 / 重叠标黄 的真机验证（补完）

| 手势 | 操作 | 库内结果 |
|---|---|---|
| 拉上边 | 压块顶部热区下拉 40 屏幕 px | `10:40-12:15` → **`11:15-12:15`**（只改 start，end 不动） |
| 重叠标黄 | 把该块往上拖 100px 撞进 `数学分析 08:00-10:25` | 落库成 `09:15-10:50`（时长 95 分钟不变）；**两块都变淡黄 + 角标「重叠」** |

截图：`docs/screenshot-desktop-calendar-overlap.png`。

### 9.10 指针丢失兜底：ALT+TAB 粘连的真机复现与修复（2026-12-01 18:1x–18:3x）

背景：§9.8 删掉 `lostpointercapture` / `blur` 后只剩 `pointercancel`，风险变成反向——窗口失焦时
如果 `pointercancel` 不来，`drag` 会永久粘住。这次专门验证这条异常路径（原 §9.3-B）。

**复现方法**（worktree 独立副本；生产库只读快照，绝不写 `E:\task-arbiter-v2\data\arbiter.db`）：

1. bundled Python 对生产库做只读快照：`file:...?mode=ro` + `VACUUM INTO <temp>\scratch.db`
   （避免直接拷 `.db` 漏 `-wal` 的不一致问题）。
2. `ARBITER_DB=<scratch>` 起壳（`cmd\desktop\build\bin\arbiter.exe`，cwd=仓库根）。
3. **真鼠标** `SetCursorPos` + `mouse_event`、**真键盘** `keybd_event` 发 ALT+TAB；块的位置从 UIA
   （`AutomationElement` 文本 rect）读，不靠截图目测；是否落库直接查 `blocks` 表的 JSON。
4. 目标块：`高等代数 周一 10:40-12:15`（标题 rect y=934；150% DPI 下 46 CSS px = 69 物理 px/小时）。

**修复前：确实粘住**（同一段动作，全程真机，逐值记录）：

| 步骤 | 观测 |
|---|---|
| 按住块中心下拖 60 物理 px | 标题 rect y `934 → 992`（+58 ≈ +50 分钟），拖拽正常 |
| ALT+TAB 切走 | 前台窗口 `arbiter` → `DeepSeek Harness`（`AWAY_CHANGED=True`） |
| ALT+TAB 切回 | 前台回到 `arbiter`（`BACK_IS_APP=True`）；**块仍停在 y=992，没收尾** |
| 不按键移动鼠标 +70 物理 px | **块跟着走：y `992 → 1066`（+74）** |
| 松手 | 块停在 1066；**库仍是 `10:40-12:15`，没落库** |

结论：窗口失焦时 Chromium 只发 `blur`（和已删的 `lostpointercapture`），**不发 `pointercancel`**；
`pointerup` 也回不到 window → `drag` 一直非空，块跟着鼠标走、松手不落库。§9.3-B 的担心成立。

**根因（顺带查明 §9.8 的真凶）**：本壳 **每 5 秒**（`tick()` → `GetState` → `StateSnapshot` 进程探测）
自己拉 `nvidia-smi` / `tasklist` 控制台子进程；父进程是 GUI，子进程不会隐藏，**每次抢前台约
0.5–0.6 秒**。实测 25 秒内 5 个 episode（t≈`2.8s / 8.1s / 13.1s / 18.1s / 23.0s`，每个
477–582ms，前台分别是 `tasklist` / `nvidia-smi`）。所以 §9.8 里"`blur` 每次 pwsh 命令都抢一下焦点"
更准确的说法是**壳自己每 5 秒抢一次**——这正是"无条件挂 blur"必然杀掉正常拖拽的原因。

**修复**（`cmd/desktop/frontend/dist/index.html`，两处，都只在拖拽进行中才生效）：

1. `blur` 兜底：`if (!drag) return` → **700ms 后**再检查，只有 `!document.hasFocus()` 才 `abortDrag()`。
   不能立即 abort：上面那 ~0.5s 的自抢焦点会让正常拖拽被误杀（§9.8 的教训）；
   700ms > 实测最长 582ms，焦点回来了就继续拖。
2. `pointermove` 兜底：`drag` 非空时若 `e.buttons === 0`（按钮已松却还在收移动事件 =
   `pointerup` 被系统吞了）→ 立刻 `abortDrag()`；正常拖拽期间 buttons 恒为 1，不会误伤。
3. `pointercancel` 保留不变。

**修复后真机回归**（每次都是新 scratch 库 + 真鼠标/键盘）：

| 场景 | 结果 |
|---|---|
| 正常拖拽 60 物理 px 后松手 | 标题 y `934 → 992`；库 `10:40-12:15` → **`11:30-13:05`** ✅ |
| ALT+TAB 切走再切回（按住不放） | 回来块归位 y=934（delta **0**）；不按键移动 delta **0**；库不变 ✅ |
| 切走时先把鼠标松开，再切回来移动 | 同上：归位、不跟手、不落库 ✅ |
| 慢拖 6.5 秒、跨过一次真实抢前台 | 期间实测 `nvidia-smi` 抢前台 **572ms**；拖拽没断，落库 `11:30-13:05` ✅ |

第四行专门验证 700ms 延迟不会重演 §9.8：自抢焦点最长 582ms < 700ms，拖拽存活。
（过程截图只在临时目录，未入库；证据是上面的 UIA rect 与库值。）

**测试文件同步**（`cmd/desktop/frontend/calmath.test.js`）：

- 原来硬编码读 `E:/task-arbiter-v2/.../index.html`，在 worktree 里跑等于测主树 → 改成
  `path.join(__dirname, 'dist', 'index.html')`。
- 新增 5 条源码断言钉住兜底写法（blur 存在 / 仅 `drag` 非空 / 延迟 + `document.hasFocus()` /
  pointermove 无键收尾）；断言总数 60 → **68 条**。

**已修（2026-12-01 19:0x，FIX1）**：壳每 5 秒拉 `nvidia-smi`/`tasklist` 弹控制台窗抢前台的问题已消除。
`internal/adapters/probes_windows.go` 抽了 `runHidden(ctx, name, args...)` 给两处共用，给 `exec.Cmd` 设
`SysProcAttr: &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}`（SW_HIDE + 让子进程根本不分配控制台）。
真机 A/B（同一脚本、22s、每 50ms 采样前台窗口 + `ConsoleWindowClass`）：
- **改前**（临时去掉隐藏重建的对照 exe）：17 次前台切换 / 48 个控制台窗口采样，严格 5 秒周期
  （t≈0.46 与 5.18 是 `tasklist`、10.29 `nvidia-smi` + 10.41 `tasklist` …，每次约 0.5s，与之前 477–582ms 吻合）；
- **改后**：22s 内只有启动时 2 次切换（DSH→壳窗口），控制台窗口采样 **0 次**。
前端那段 700ms `blur` 延迟**保留**——真实 ALT+TAB 失焦仍需要它。

### 9.4 真机手势验证记录（2026-12-01 13:12，150% DPI）

手法：`SetCursorPos` + `mouse_event` 真鼠标事件（不是 JS 合成）；每步都比对**库里的数据**，不只看界面。

| 步骤 | 操作 | 库内结果 | UI 结果 |
|---|---|---|---|
| 1 | 在周一 `08:00-10:25` 块体上按住，往下拖 46 屏幕 px | `days=[1] 08:40-11:05`（145 分钟不变） | 色块下移 46px（a11y 标题 y 1320→1366） |
| 2 | 压块底部热区下拉 40 屏幕 px | `08:40-11:40`（只 end +35 分钟） | 弹 toast「已调整」 |
| 3 | 块体中部按住下拖 30 屏幕 px | `09:05-12:05`（时长 180 分钟保持） | 弹 toast「已调整」 |
| 4 | 点块体 | 未改数据 | 编辑面板出现：保存/删除按钮 + 课程名、周次预填 |

**150% DPI 换算**（写脚本时踩过）：窗口 1180×760 逻辑 → 3862×2182 物理，1 CSS px = 1.5 屏幕 px。
所以「拖 46 屏幕 px」= 30.7 CSS px = **40 分钟**，不是 60 分钟。脚本里按屏幕像素算分钟会差 1.5 倍。

## 9.5 课表配色：16 色自动 + 自定义（2026-12-01 13:4x）

用户要求「颜色多一些，并且支持自定义」。做法：**配色存在课表块自己身上**，跟着块走，不另建映射表。

| 项 | 做法 |
|---|---|
| 自动色 | 16 种基础色（`BASE`），按课程名哈希取 → 同一门课永远同色 |
| 自定义 | 编辑面板里三档：`自动` / 16 色板 / 原生取色器（任意 `#rrggbb`） |
| 呈现 | 统一「淡底 + 左侧色条 + 同色描边」：底 = 基色混白 86%，描边混白 64%，色条用原色 → 文字始终可读 |
| 存储 | `core.Block.Color`（可选，空=自动）；`/api/calendar` 入参/回包都带 `color` |
| 校验 | 后端 `normHexColor`：空或 `#rrggbb`，否则 400 `invalid_param`；前端先拦一次 |
| 兼容 | v1 没有这个键，**只增不改**：`Block` 加 `omitempty` 字段、`LegacyCalendarEvent` 加同名字段做往返；A/B 只比 `id/title/start/enabled`，仍 46/46 0 差异 |
| 拖拽不丢色 | 拖动保存时把 `color` 一起回传（否则拖一下自定义色就没了） |

**真机验证**（13:4x，scratch 库）：

| 步骤 | 库内结果 |
|---|---|
| 点「高等代数 周一」→ 点色板 `#1971c2` → 保存 | 该块 `color='#1971c2'`；同名但周四那块 `color=None` 不受影响 |
| 再打开 → 点「自动」→ 保存 | 该块 `color=None`（清空成功） |
| 网格渲染 | 16 色生效，蓝/粉/紫/绿各有左侧色条，见 `docs/screenshot-desktop-calendar-colors.png` |

**未验证（14:00 收工后唯一剩下的主项）**：原生取色器（`<input type=color>`）只做了代码路径，没在真机点过——
它的 `input` 事件不重画面板（避免取色器被替换掉），风险点是取色器弹窗被 WebView 挡住。
验证步骤见 §9.3-A，清单登记在 `PROGRESS.md` 14:00 段 U1。

> 这张图是**临时**把那 `details` 设成 `open` 拍的（拍完已改回默认折叠并重新构建，产物时间 13:04:26），
> 所以它证明的是渲染与布局，不证明拖拽。拖拽那层留到 18:00 谷时窗口、前台空出来时补验，**别在没验之前当成品交付**。

### 9.3 收工后的补验清单（2026-12-01 14:00 起：只剩 1 项主验 + 1 项异常路径）

> **不要重验这些**（13:0x–13:5x 已真机通过，结果在 §9.4 / §9.6 / §9.9 / §9.5）：
> 拖拽移动、拉下边、拉上边、横向换天、点块开编辑面板、重叠标黄、16 色板、自动清色。
> 原清单里那 6 步（拖 1 小时 / 拉下边 / 改名 / 拖重叠）都已跑过，别再照单重做。

**A. 原生取色器 `<input type=color>`（约 2 分钟，唯一没点过的主项）**

```powershell
cd E:\task-arbiter-v2
# 先造 scratch 库（别拿 dev 库练；备份要连 -wal）
New-Item -ItemType Directory -Force .tmp-ui | Out-Null
Copy-Item data\arbiter.db .tmp-ui\scratch.db -Force
Remove-Item .tmp-ui\scratch.db-wal,.tmp-ui\scratch.db-shm -ErrorAction SilentlyContinue
.\bin\arbiter.exe verify -db .tmp-ui\scratch.db
$env:ARBITER_DB='E:\task-arbiter-v2\.tmp-ui\scratch.db'
Start-Process cmd\desktop\build\bin\arbiter.exe -WorkingDirectory E:\task-arbiter-v2
```

点任意课块 → 编辑面板展开「自定义」→ 点原生取色器 → 选一个**非 16 色板**的颜色 → 保存 → 查库是否等于所选值、面板预览是否同步。
两个已知风险（写代码时就担心过）：取色器弹窗被 WebView 挡住；`input` 事件按设计不重画面板，选完色预览可能停在旧值。
兜底方案：弹窗真被挡就只留「16 色板 + `#rrggbb` 文本输入」，去掉原生取色器。

**B. 指针丢失的异常路径（约 1 分钟）**

拖某块到一半按 `ALT+TAB` 切走再回来：块应停住、不跟手、不落库。
若粘住 → 补「**仅 `drag` 非空时才生效**的 `blur`」。13:45 的教训：无条件挂 `blur`/`lostpointercapture` 会把正常拖拽一起杀掉（§9.8）。

> **已完成（2026-12-01 18:1x–18:3x）**：真机实测**确实会粘住**（切回来后块跟着鼠标走、松手不落库），
> 已按"仅 `drag` 非空 + 延迟确认焦点没回来"的方式补了 `blur` 兜底，并真机回归正常拖拽。
> 完整数据、根因（壳自己每 5 秒拉 `nvidia-smi`/`tasklist` 抢前台）和遗留问题见 **§9.10**。

**C. 便携包重打**（不是验证，是待办）：`dist\` 里的 zip 停在 `cd6af8a`，缺 16 色与 `escHtml` 修复，见 `PROGRESS.md` 14:00 段 U2。

## 10. 两种分发方式（便携 zip / NSIS 安装包）

2026-12-01 17:34 起两种都有，选哪个看用途：

| | 便携 zip | NSIS 安装包 |
|---|---|---|
| 产物 | `dist\arbiter-<版本>-<sha>-win64.zip`（8.6MB） | `cmd\desktop\build\bin\arbiter-amd64-installer.exe`（10.1MB） |
| 怎么用 | 解压到任意目录，双击 `arbiter.exe`；数据落在同目录 `data\`、日志 `logs\` | 双击 → 向导（提权/UAC）→ 装到 **`%ProgramFiles%\arbiter`** → 开始菜单快捷方式 + 控制面板卸载项 |
| 数据目录 | 同目录 `data\`、`logs\` | Program Files 不可写 → 自动退到 **`%LOCALAPPDATA%\arbiter\data`** 与 `%LOCALAPPDATA%\arbiter\logs`（2026-12-01 修复，见下行注意） |
| 适合 | 自己临时跑、换机器、不想留痕迹、要指定数据目录（配 `ARBITER_DB`） | 长期装在一台机器上、要快捷方式和正规卸载 |
| 注意 | 解压即用，无注册表、无快捷方式 | **未签名**：首次运行会弹 SmartScreen「未知发布者」，需点「更多信息→仍要运行」；安装包 `FileVersion=0.0.1`（已与 wails.json 对齐；2026-12-01 起 **exe 自身**也带版本资源，见下行注 1），`arbiter --version` 报的是 `0.0.1-dev` |

> **2026-12-01 踩过的坑**：安装版最初装到 Program Files 后双击 **exit 1**（无权限建 `data\`）。
> 已修：`dbPath()` 会探测可写性，前两档写不了就退到 `%LOCALAPPDATA%\arbiter\data`。
> 已实测通过（从安装目录启动 → 进程存活、窗口正常、库/日志落在 `%LOCALAPPDATA%\arbiter\`）。
>
> 三个仍然要知道的点：
> 1. **`arbiter.exe` 现在自带版本资源**（2026-12-01 19:0x 修复）：exe 属性「详细信息」能看到
>    `FileVersion=0.0.1` / `ProductVersion=0.0.1` / `ProductName=arbiter` / `FileDescription=arbiter`
>    / 公司 `wangzimu2007` / 版权 `MIT`。之前为空的原因是 `cmd/desktop/build/windows/info.json` 模板不完整：
>    只有 `fixed.file_version`，缺 `fixed.product_version` 和 `FileVersion` / `ProductVersion` 两个字符串键
>    （`wails build` 会把这个模板编译成 `arbiter-res.syso` 再链接进 exe；模板缺键，exe 里就没有这两项）。
> 2. 安装版的库是**它自己的空库**（`%LOCALAPPDATA%\arbiter\data\arbiter.db`），看不到 8787 服务的生产数据。
>    要在桌面壳里看生产数据：`set ARBITER_DB=E:\task-arbiter-v2\data\arbiter.db` 再启动（服务在跑时别同时写这个库）。
> 3. 回退到 `%LOCALAPPDATA%\arbiter\data` 时，壳会在启动日志里打一行提示（`log.Printf`，GUI 双击时同时写
>    `desktop.log`，落点见 `logTray`）：数据目录在哪、想看 8787 生产库该设什么、同一时刻别让服务和桌面壳
>    同时写同一库。**默认行为不变**：不会自动连生产库。

重新出包：

```powershell
cd E:\task-arbiter-v2
$env:Path='E:\Go\bin;E:\Go\go\bin;'+$env:Path   # wails 需要
.\scripts\package.ps1        # 只出 zip
.\scripts\package.ps1 -Nsis  # zip + 安装包（脚本会自己找 C:\Program Files (x86)\NSIS，不要求 makensis 在 PATH）
```

> Wails 的 `-nsis` 在找不到 makensis 时**只打 warning、退出码仍是 0**，别拿退出码当成功判据——
> `package.ps1` 会检查产物是否存在，以它打印的「NSIS 产物」为准。

### 10.1 T8 打包与沙箱验证记录（2026-12-02 20:0x，HEAD `d7b8fbd`）

| 项 | 值 |
|---|---|
| 版本 | `0.0.1-dev`（`internal/core.Version`），HEAD `d7b8fbd`，分支 `overnight/pkg-verify` |
| portable zip | `dist\arbiter-0.0.1-dev-d7b8fbd-win64.zip`，9,020,920 B（8.6 MB），SHA256 `f83b21952f1f0841ace9e6a01cd26ed2162e75574357e2813fcbd9535bc60cb2` |
| NSIS 安装包 | `cmd\desktop\build\bin\arbiter-amd64-installer.exe`，10,602,535 B（10.1 MB），SHA256 `11eaa59d6181c7f3f4509d669e14539a7bbe89e30fc826dac8054e8e079b703c` |
| 内含桌面 exe | 21,761,536 B，SHA256 `63a58a91a33fdaf60f04151d0d0fce029ae8ee24e84282bab8db1ba5fc80831d` |

**打包步骤**（不要直接 `wails build -nsis`，走脚本）：

```powershell
# 仓库根；PATH 里要有 wails 和 go（package.ps1 会自己从注册表找 NSIS 并临时加 PATH）
.\scripts\package.ps1 -Nsis     # 先跑 check-hardcodes，再出 zip + NSIS
```

- `project.nsi` 含中文，**必须带 UTF-8 BOM**：T22 加中文注释时丢了 BOM，2026-12-02 打包实测
  `Bad text encoding: project.nsi:35`，整个 NSIS 构建失败；已修复（只加 BOM，内容未变）。
- 从 T8 起 `scripts\check-bom.ps1` **覆盖 `.nsi`**（只查 BOM，不跑 PS 语法；`.ps1/.psm1/.psd1` 仍查 BOM+语法）。
  负向测试：临时建一个无 BOM 的 `.nsi` → 检查 exit 1；删掉 → exit 0。

**portable 冒烟**（`%TEMP%` 解压，不碰生产）：

| 场景 | 结果 |
|---|---|
| 默认启动 | 进程存活、窗口标题「任务仲裁 · task-arbiter」、`logs\desktop.log` 创建；本机 8787 在跑时自动走服务模式 → **不建 `data\`**（设计行为） |
| 强制本地模式（`ARBITER_REMOTE_BASE` 指不可达地址） | 进程存活、标题正确、`data\arbiter.db`（含 `-shm/-wal/backups`）与 `logs\desktop.log` 均自动创建 |

**NSIS 沙箱安装/卸载**（只 `/S /D=%TEMP%\arbiter-install-test`，**绝不默认路径**）：

| 步骤 | 结果 |
|---|---|
| 静默安装 | exit 0；沙箱目录得到 `arbiter.exe`（21,761,536 B）+ `uninstall.exe`（61,748 B） |
| 快捷方式 | `C:\Users\Public\Desktop\arbiter.lnk` 与 `C:\ProgramData\Microsoft\Windows\Start Menu\Programs\arbiter.lnk` 的 TargetPath 都指向**沙箱目录** |
| 卸载项 | `HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\wangzimu2007arbiter`，UninstallString 指向沙箱 `uninstall.exe` |
| 静默卸载 | `uninstall.exe /S` exit 0；沙箱目录、All Users 桌面/开始菜单快捷方式、HKLM 卸载项全部移除 |
| 用户数据保留 | `%LOCALAPPDATA%\arbiter\data`（`arbiter.db/-shm/-wal`）未被删 |
| 生产隔离 | `C:\Program Files\arbiter\arbiter.exe` 的 size/mtime/SHA256 前后一致（全程未触碰） |
| 遗留 | 卸载器在 `%TEMP%` 留了 `~nsu2.tmp\Un.exe`（ACL 仅 Administrators，非提权删不掉），已提权清理；不影响安装目录/快捷方式/注册表清理 |

> **守卫边界**：`.onVerifyInstDir` 只在目录页（**交互**安装）触发；`/S` 静默安装跳过目录页，
> 所以静默安装能装到任意 `/D` 目录。装到用户可写路径的桌面端仍会被服务端祖先链自检拒绝
> （403 `desktop_image_untrusted`）——可信边界在 pin/祖先链，不在安装器 UI。

**安装包 vs 生产部署（两条路径分开）**：

- 安装包只做三件事：复制 `arbiter.exe`（+`uninstall.exe`）、建快捷方式、写卸载项。
  它**不**迁移旧目录、**不**收紧安装目录 ACL、**不**写身份 pin。
- **「安装包用户」**（新机器首装）：双击安装包 → 装到 `%ProgramFiles%\arbiter` →
  仍须以管理员跑一次 `scripts\deploy.ps1`（或按 §17.8 手工执行
  `harden-install-acl.ps1` → `write-desktop-pin.ps1` → 重启服务加载 pin），否则桌面端请求会
  因 pin 缺失/路径不可信被 **403 fail-closed**。
- **「生产升级」**：直接 `scripts\deploy.ps1`（它内部走 `deploy-elevated.ps1`：停旧桌面 →
  备份 → 替换 Program Files 下 exe → 迁移快捷方式 → 收紧 ACL → **写 pin** → 重启服务加载 pin →
  拉起桌面）。只双击新安装包**不会**更新 pin，旧 pin 对新 exe 哈希不匹配 → `image_hash_mismatch`
  → 带 desktop 标记的请求全 403。

## 11. 数据源：服务模式（连本机 8787，2026-12-01 19:49）

桌面端启动顺序：

1. `probeRemote("http://127.0.0.1:8787")` → `GET /api/health`（800ms 超时，`ok==true` 才算可达）
2. **可达**：全程走 HTTP（`cmd/desktop/remote.go` 实现 `arbiterAPI`），**不打开本地库**。
   界面/托盘/账本/租约 = 生产调度器的真实状态。日志：`数据源=本机服务 http://127.0.0.1:8787`
3. **不可达**：回退本地库（`%LOCALAPPDATA%\arbiter\data` 或便携目录），日志：`数据源=本地库 <path>`

托盘图标与应用图标统一：`build/tray-app.ico`（应用图标）/ `build/tray-app-busy.ico`（应用图标+右下红点，
表示保留段需批准）；tooltip 追加「· 本机服务」。旧 `tray-free.ico`/`tray-busy.ico` 已不再 embed。

> 服务模式下 App 的写操作（批准/删除/释放）会**真实写 8787 生产数据**，这是有意的；
> 切回本地模式只要让 8787 不可达（服务停掉）再启动桌面端。

> **服务状态查询不需要管理员（T85）**：`scripts\install-service.ps1 -Status` 与
> `arbiter service status` 都改成只读查询（`SERVICE_QUERY_STATUS` / `SERVICE_QUERY_CONFIG`），
> 非管理员能看到「在不在、跑没跑」；只有详细配置读不到时才提示「需管理员查看」。
> 安装/卸载仍然要 UAC（那是写 SCM 的操作）。

## 12. 安装包行为（2026-12-01 20:11 起）

| 项 | 行为 |
|---|---|
| 权限 | **机器级安装（admin）**：`RequestExecutionLevel admin`，安装时弹 UAC；卸载项写 `HKLM` |
| 默认位置 | `%ProgramFiles%\arbiter`（T22 第七轮：安装位置必须位于受保护祖先链下） |
| 目录可选 | 目录页只允许 Program Files 下的路径；选用户目录会弹窗并 `Abort`（用户级安装不满足祖先链前提，服务端会 403 `desktop_image_untrusted`） |
| 路径校验 | `.onVerifyInstDir` 只做 Program Files 前缀检查；路径规范化/最终可信性由 pin 写出前的祖先链校验与服务端自检兜底 |
| 数据落点 | Program Files 不可写 → `data\`/`logs\` 自动退到 `%LOCALAPPDATA%\arbiter\`（见 §10） |
| 已验证 | NSIS 脚本语法通过；**静默安装/卸载沙箱实测通过**（2026-12-02，见 §10.1：文件/快捷方式/HKLM 卸载项/卸载清理/用户数据保留/生产隔离）；迁移/升级路径由提权部署脚本执行（见 §17.8） |
| 静默安装 | `/S` 跳过目录页，`.onVerifyInstDir` **不触发**（可装任意 `/D` 目录）；装到用户可写路径仍会被服务端祖先链自检拒绝（403 `desktop_image_untrusted`），可信边界不在安装器 UI |

> NSIS 侧注意：`project.nsi` 含中文，必须是 **UTF-8 with BOM**（NSIS 3 以 ACP 读无 BOM 文件会报 `Bad text encoding`）；
> `wails build` 直接跑找不到 makensis，要走 `scripts\package.ps1 -Nsis`（它会把 NSIS 目录临时加进 PATH）。

## 13. 首开向导 / 历史页 / 局域网 / 时间表导入（2026-12-01 21:0x）

| 能力 | 说明 |
|---|---|
| 首开向导 | 首次运行弹一屏卡片：纯本地声明、数据源与端口（自动探测，不写死 8787）、周期开始日、历史留存（**永久**/档位/自定义 0–3650）、AI 代理访问（可读写/只读/禁止）、局域网（开关+端口+令牌+防火墙提示）、时间表导入（CSV/TSV/JSON/ICS/XLSX + 模板下载）、关窗=托盘说明。标记存 `localStorage["arbiter.onboarded.v2"]`，设置卡可「重新打开向导」 |
| 历史页 | 「历史（实测耗时）」：留存行 + 统计表（样本/中位数/最大/建议/最近）+ 最近记录表（时间/任务/起止/实际分钟/结果），数据来自 `/api/duration-stats` 与 `/api/history` |
| 历史留存 | `settings.historyRetentionDays`（0=永久，0..3650）；保存时与启动时各裁一次 `logs/durations.csv`（保留表头、原子替换） |
| 时间表导入 | `POST /api/timetable/import`（base64 文件）追加块；`GET /api/timetable/template?format=csv|xlsx` 下载模板；支持 5 种格式，坏行跳过并报行号 |
| 局域网访问 | `settings.lanAccess/lanPort` + 令牌 `data\lan-token.txt`；服务 `-addr auto` 时按设置绑 `0.0.0.0`；非本机请求必须带 `X-Arbiter-Token`；防火墙脚本 `scripts\lan-firewall.ps1 -Action add -Port <端口>`（管理员）。**T36 起桌面端默认只显示 `configured` + `hint`（末尾 …xxxx）**：不教复制/粘贴完整令牌；仅在用户主动点「显示令牌」时调 `App.RevealLANToken()` 一次性 reveal（30 秒后自动隐藏），复制/ICS 也先按需 reveal；`/api/lan-info` 只返回 `configured` |
| 敏感读回（T36） | 微信推送 URL 等密钥**读回脱敏**：`/api/state` 不再返回 `notifyWechatURL`，只有 `notifyWechatConfigured` / `notifyWechatHint`（主机 + key 末 4 位）。桌面端设置页输入框**留空 + placeholder/状态行提示「已配置（…abcd），输入新值以更换」**；保存时只有用户真的输入新值才提交 `notifyWechatURL`（空输入 = 不传 = 不清除），清除必须点「清除推送地址…」二次确认（**提交 `notifyWechatClear:true`**）。微信实际发送由**本机服务代发** `POST /api/notify/wechat`（桌面端 `App.WechatPush` 只转发；URL 只在服务端），保存成功只提示「已保存（密钥不回显）」。**远程模式（`ARBITER_REMOTE_BASE` 连另一台机器）不支持微信推送**（代发端点仅 loopback），设置页会提示「远程模式不支持微信推送，请在本机桌面端配置/发送」 |
| AI 访问分级 | `settings.aiAccessMode`：**`readonly`（默认）**/`readwrite`/`off`（仅 health）；带 `X-Arbiter-Client: desktop` 的桌面端豁免。默认只读下调度脚本不受影响（`/api/tasks`、`/api/tasks/delete`、`/api/yield`、`/api/acquire`、`/api/release`、`/api/renew` + GET `/api/state` 照旧放行），审批/改设置/课表/登记表/保护名单/令牌等写操作要显式切 readwrite 或用桌面端 |
| 端口发现 | 桌面端顺序：`ARBITER_REMOTE_BASE` > `ARBITER_URL` > `ARBITER_ADDR` > `data\addr.txt` > 服务公布 `%LOCALAPPDATA%` > 服务公布 `%PROGRAMDATA%`（两处都 health 验活）> 探测 8787/8788/8790–8850 > 本地库回退 |
| 访问控制硬校验 | 所有请求（含 `/api/health`）先过 Host 白名单（`127.0.0.1` / `[::1]` / `localhost:<服务端口>`；`lanAccess=true` 时本机私网 IPv4）→ 否则 421 `bad_host`；带 `Origin` 时必须与 `http://<Host>` 完全同源 → 否则 403 `bad_origin`。详见 §14 |

运行层：服务本次已重装为 `-addr auto`（当前解析 127.0.0.1:8787），**局域网开关改动后需重启服务生效**。
桌面端列表：安装版 exe 已替换为 19281408 B（20:49:46 构建），备份 `arbiter.exe.bak-20261201205005`。

### 运行目录 ACL（T37 + T60，安全审计 P0-2）

> **上线硬前提**：部署/启用服务前必须以管理员执行
> `scripts\harden-data-acl.ps1 -IncludeRepoRoot`，且 `scripts\check-data-acl.ps1` 返回 **0**
> （或等价的 `harden-data-acl.ps1 -VerifyOnly` 返回 0）。
> 仓库根 / `scripts\` 未收紧时，本机用户可改写部署脚本 → 提权任务（ArbiterDeploy）执行它们
> 等于提权执行任意代码。`package.ps1` 会做只读检查并醒目告警「未收紧 ACL，禁止上线」
> （不阻断打包）；`deploy-elevated.ps1` 记录 acl-check 步骤（不阻断，避免自锁）。

- **T37**：`data` / `data\logs` / `data\backups` / `data\exports` 与工作目录 `bin\`（服务可执行）/
  `logs\`（生产日志）断继承并收紧；`bin\arbiter.exe` 收紧后普通用户不能替换（防拿 SYSTEM）。
- **T60（读权限）**：`arbiter.db` / `notify-channels.json` / 凭据文件 / `data\backups` 对
  `BUILTIN\Users` **不可读**；`data` 根的 Users ACE 只给 `RX` 且**不带 OI/CI**（可进入/列出，
  读不到文件，新建的 WAL/渠道文件也不会继承 Users 读权限）；`data\logs` / `data\exports`
  仍可读（不含密钥的排查材料）。影响：本机开发/排查直接读 data 需提权或把复制品放到
  `ARBITER_DATA_DIR` 指向的用户目录；桌面端生产走服务 API，不直接读 data。
- 完整基线、命令、混版本/只读查看注意事项见 **`docs/BACKUP.md` §7**。
- 新增/变更由 `scripts\test-data-acl.ps1` 在临时目录验证（不碰生产 data）。

### 令牌文件 ACL（动态派生，2026-12-01 夜）

`data\lan-token.txt` 等同密码，权限按**运行身份动态派生**，不再把用户名写死：

| 主体 | 权限 | 来源 |
|---|---|---|
| SYSTEM（`S-1-5-18`） | F（完全控制） | Windows 内置 SID；服务默认以 LocalSystem 运行 |
| BUILTIN\Administrators（`S-1-5-32-544`） | F | Windows 内置 SID |
| 当前进程用户 | R（只读） | `GetCurrentProcessToken()`（Go）/ 当前登录身份（脚本）；与前面重复时去重 |

固定规则：**无继承**（`SE_DACL_PROTECTED`，父目录的 ACL 不会漏进来）+ 去重后 2–3 条显式 ACE
（服务以 LocalSystem 跑时「当前用户」=SYSTEM，最终 2 条）。

**T60 起不再给 `BUILTIN\Users` R**：data 下的令牌等同密码，普通交互用户不可读；
交互程序/脚本需要令牌时读 `%PROGRAMDATA%\arbiter\lan-token.txt` 共享副本（仍 Users R）。

**令牌副本同步到机器级共享位置**（服务以 LocalSystem 跑时 `%LOCALAPPDATA%` 是系统 profile，
交互用户根本读不到）：

| 文件 | ACL |
|---|---|
| `%PROGRAMDATA%\arbiter\lan-token.txt` | SYSTEM(F) + Administrators(F) + Users(R)，无继承 |
| `%PROGRAMDATA%\arbiter\service-addr.json` | 同上 |
| `%PROGRAMDATA%\arbiter\`（目录） | SYSTEM(F) + Administrators(F) + Users(RX)（Users 要能进入/列出） |

- Go 侧：`internal/apibase/token_acl_windows.go` 的 `hardenSecretFile`（数据目录：SYSTEM/Administrators F + 当前进程用户 R，**T60 起不含 Users**）/ `hardenSharedFile`+`hardenSharedDir`（ProgramData：SYSTEM/Administrators + Users），在令牌**创建后/已有令牌加载后/轮换后**与公布文件写入后各调一次；失败只记一行日志，不影响功能。
- 非 Windows 是空实现（靠 0600/0755）。
- 落点规则就是「能写就写 ProgramData，写不进去才回落」：普通用户跑 `arbiter serve` 第一次也能写进 ProgramData，但 ACL 收紧后该身份覆盖/删除不了（优雅停止会记一条删除失败警告），**下一次启动会自动回落 `%LOCALAPPDATA%`**；服务以 LocalSystem 跑时 ProgramData 那一份始终归它维护。
- 注意：Go 侧「当前进程用户」按**进程运行身份**派生（服务跑 LocalSystem 时它与 SYSTEM 是同一个 SID，去重后 2 条）。T60 起交互用户不再能读 data 副本，改读 ProgramData 共享副本；旧版「data 令牌 4 条 ACE（含 Users R）」的说明已作废。
- 脚本侧：`scripts\fix-token-acl.ps1`，可对既有文件重施（换机器/换账号/升级后用）：

```powershell
# 需管理员（改 DACL 必须提权）；服务账号从 Windows 服务配置读，不写死
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\fix-token-acl.ps1
# 指定其它令牌路径 / 服务名
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\fix-token-acl.ps1 -Path D:\arbiter\data\lan-token.txt -ServiceName TaskArbiterV2
```

脚本派生逻辑：当前用户 SID 取 `WindowsIdentity.GetCurrent().User`；服务账号取 `(Get-CimInstance Win32_Service -Filter "Name='<服务>'"）.StartName`（`LocalSystem`→`S-1-5-18`、`NT AUTHORITY\LocalService`→`S-1-5-19`、`NT AUTHORITY\NetworkService`→`S-1-5-20`，其它账号走 `NTAccount→SID` 翻译）；管理员组固定 `S-1-5-32-544`。**T60 起不再授权 `BUILTIN\Users`**（旧机器上残留的 Users ACE 会被清掉）。执行 `icacls <path> /inheritance:r /grant:r ...`，并清理旧机器/旧用户留下的显式 ACE，最后打印 `icacls` 结果并校验（**无继承 + ACE 数 = 去重后的目标主体数，2 或 3 条**）。非管理员退出 1。

## 14. 访问控制加固（2026-12-01 夜，SEC-CORE）

### 14.1 Host / Origin 校验（防浏览器与 DNS rebinding）

所有请求（**包括 `/api/health`**，只豁免令牌）先过两层，未通过直接返回、不进入令牌/业务层：

| 检查 | 规则 | 失败响应 |
|---|---|---|
| Host | 必须是 `127.0.0.1`、`[::1]`、`localhost`（仅当端口 = 服务端口）之一；`lanAccess=true` 时额外允许**本机非回环私有 IPv4**（`net.InterfaceAddrs` 取）。`0.0.0.0`、公网 IP、任意域名一律拒绝 | **421** `{"error":"bad_host"}` |
| Origin | 请求带 `Origin` 时必须与 `http://<Host>` 的 scheme+host+port **完全一致**；不带 Origin（curl/脚本/桌面端）放行 | **403** `{"error":"bad_origin"}` |

为什么：浏览器里打开的恶意页面可以 fetch 到 127.0.0.1，CORS 挡不住 no-cors 简单请求；
DNS rebinding 还能让攻击者域名解析到 127.0.0.1。Host 白名单是最省事的一层。
**注意**：桌面端/脚本手动把服务地址写成机器名（如 `http://myhost:8787`）会被 421 拒，
局域网请用 IP；这是有意的（只信回环字面量与私网 IP）。

### 14.2 严格模式（`settings.localAuthRequired`，默认 false）

打开后**本机请求也必须带 `X-Arbiter-Token`**（`/api/health` 仍豁免），否则 403 `unauthorized`。
用 `/api/lan-token/reveal`（本机 + `{"confirm":true}`，T36 起默认不回读）或直接读
`data\lan-token.txt` / `%PROGRAMDATA%\arbiter\lan-token.txt` 取令牌。
改动**立即生效、不需要重启**（`POST /api/settings` 回 `restartRequired=false`）。
桌面端服务模式启动时会从 `%PROGRAMDATA%\arbiter\lan-token.txt` 读一次令牌并带上
（`cmd/desktop/remote.go`）；轮换令牌后要重启桌面端才会拿到新值。

### 14.3 令牌轮换 `POST /api/lan-token/rotate`

- **仅本机可调**（非本机 403）；只接受 POST。
- 生成新令牌 → 覆盖 `data\lan-token.txt`（T60 基线：SYSTEM/Administrators F + 当前进程用户 R，**不含 Users**）→ 同步 `%PROGRAMDATA%\arbiter\lan-token.txt`（3 条）→ 内存立即切换。
- **T36 起返回 `{"ok":true,"rotatedAt":"YYYY-MM-DDThh:mm:ss"}`，不再回传令牌值**；
  需要新令牌时走 `POST /api/lan-token/reveal`（仅本机 + `{"confirm":true}`）。
  桌面端轮换成功后会自动 reveal 刷新本地缓存，并提示「其它设备需重新配置令牌」。
- **旧令牌立即失效**（LAN 请求用旧令牌 403）。
- 令牌不进日志；写文件失败返回 500 且不切换（旧令牌继续有效）。

### 14.4 默认只读：调度脚本不受影响，其余写操作要显式开

`settings.aiAccessMode` 的空值默认从 `readwrite` 改成 **`readonly`**（安全默认）：

| 请求 | readonly（默认） |
|---|---|
| GET/HEAD/OPTIONS | 放行 |
| POST `/api/tasks`、`/api/tasks/delete`、`/api/yield`、`/api/acquire`、`/api/release`、`/api/renew` | 放行（`wrap-task.ps1` 只用这些 + GET `/api/state`） |
| POST `/api/approve`、`/api/settings`、`/api/calendar`、`/api/reserved`、`/api/registry`、`/api/protected`、`/api/signin`、`/api/debts*`、`/api/lan-token/rotate` 等 | 403 `read_only` |

要桌面端之外的写操作（审批/改设置/课表/导入/令牌域），要么把 `aiAccessMode` 切 `readwrite`，
要么走桌面端（带 `X-Arbiter-Client: desktop` 豁免）。注意：**切 readwrite 本身也是写设置**，
默认只读下只能用桌面端或临时把值写进库来做。依赖债务 API 的辅助脚本
（`_debt.ps1` / `arbiter-executor.ps1`）在默认只读下会被拦，需要时显式切 readwrite。

## 15. 安全档位预设（T19，2026-12-01 夜）

三个访问控制开关（`aiAccessMode` / `localAuthRequired` / `lanAccess`）对普通用户太抽象。
T19 把它们打包成 **6 个档位卡片**：5 个可应用档位 + 「自定义」显示态。

**单一事实源在 Go 侧**（`internal/api/security/presets.go`）：桌面设置抽屉与将来的
MCP 插件都调同一组 HTTP 接口拿表、切档位，前端不复制「档位 → 三个开关」的映射，
避免两边漂移。

### 15.1 档位表

| slug | 名称 | aiAccessMode | localAuthRequired | lanAccess | 二次确认 |
|---|---|---|---|---|---|
| `local-readonly` | 本机只读（推荐） | `readonly` | false | false | 否 |
| `local-write` | 本机可写 | `readwrite` | false | false | 否 |
| `offline` | 离线最严 | `off` | true | false | **是**（A 类） |
| `lan-readonly` | 局域网只读共享 | `readonly` | true | true | **是**（D 类） |
| `lan-write` | 局域网可写共享 | `readwrite` | true | true | **是**（D+ 类） |
| `custom` | 自定义 | —（不应用，仅显示态） | | | — |

- 语义：**只改**上面三个字段；`lanPort` / `servicePort` / 历史留存等其它设置原样保留。
- 默认值不变：本功能不写任何初始化副作用，必须用户显式点档位并确认才会改设置。
- `lanAccess` 变化 → 监听地址在启动时决定，响应回 `restartRequired=true`（黄色提示）；
  另外两个开关改完立即生效。
- 档位不匹配时 `current=custom`：前端显示「自定义（原为 X）」，X = 上次匹配到的档位。

### 15.2 风险说明（界面上就写死这一段，别只写在文档里）

- **只读 ≠ 防外泄**：只读只防改、不防看。AI 代理能读到的任务 / 日程表 / 设置会进入它的
  上下文（云端模型时等于上传），能读就能被带走；**只有 `off` 才是防看**。
- **严格模式 ≠ 加密**：本机请求也要令牌，挡的是忘关的脚本与浏览器里的跨站请求，
  不是同机恶意程序；数据本身仍然明文落盘。
- **局域网 = 同网段可达**：打开后同网段设备凭令牌就能访问；只读档可看全部数据，
  可写档还能改；令牌泄露等于控制权泄露（`/api/lan-token/rotate` 可轮换，桌面端要重启）。

### 15.3 接口

`GET /api/security/presets`（本机可读，免 AI 访问模式限制）：

```json
{
  "presets": [ { "name", "label", "description", "risk", "danger", "aiAccessMode",
                 "localAuthRequired", "lanAccess", "requiresConfirm" }, ... 5 项 ],
  "custom": { "name": "custom", "label": "自定义", "description": "..." },
  "current": "local-readonly",
  "currentLabel": "本机只读（推荐）",
  "settings": { "aiAccessMode": "readonly", "localAuthRequired": false, "lanAccess": false, "lanPort": 0 }
}
```

`POST /api/security/preset`，body `{"name":"offline","confirm":true}`：

- **仅本机**：非回环 403 `unauthorized`（中间件先按令牌拦，handler 再按 `RemoteAddr` 兜底）。
- **严格模式下本机也要令牌**（现有 `tokenMatches` 逻辑，未被本例外绕过）。
- **不受 aiAccessMode 限制**：`readonly` / `off` 下本机脚本仍能切档位 —— 否则切到只读/全禁
  就再也切不回来。`internal/apibase/access.go` 的中间件第 2.5 步例外
  （`GET /api/security/presets` 与 `POST /api/security/preset` 两个端点）。
- `name` 必须是 5 个可应用档位之一（`custom` 也 400 `invalid_param`）。
- `offline` / `lan-readonly` / `lan-write` 必须 `confirm=true`，否则 400 `confirm_required`
  （界面弹二次确认只是入口之一，脚本/ MCP 同样要被这道闸拦）。
- 成功返回 `{"ok":true,"name":"...","settings":{...},"restartRequired":bool}`。
- 档位把严格模式**从关切到开**时，服务端会先把令牌生成出来（与 `POST /api/settings`
  同一逻辑，否则本机请求此后都要令牌却还没有令牌，等于把自己锁在门外）；桌面端的令牌
  是启动时读的，**要重启桌面端才拿得到新副本**，脚本则要带 `X-Arbiter-Token`。
- **审计事件**：写一条 `events` 表记录（`kind=security_preset_applied`，`actor=api`，
  data 里含 `preset` / `from`（旧值）/ `to`（新值）/ `confirm` / `source=api`）。
  表结构没改；`store.InsertEvent` / `store.RecentEvents` 是新增的读写方法。
  审计写入失败只记日志（设置已经生效，不把用户卡在报错上）。

### 15.4 对话里切档位（预告，T27）

MCP 插件将来直接调这两个接口：先 `GET /api/security/presets` 让模型知道有哪些档位、
当前在哪一档，用户在对话里说「切到局域网只读」时 `POST /api/security/preset`
（高风险档位必须由用户在对话里明确确认，等价于界面的二次确认）。
因为接口不依赖桌面端标记，MCP 走 127.0.0.1 的普通本机请求即可，不需要 `X-Arbiter-Client`。

### 15.5 测试

- Go：`internal/api/security_presets_test.go`（表完整性 / GET 匹配 / 逐档应用 /
  confirm 缺失 / 非法 name / 非本机 / readonly 与 off 逃生口 / 严格模式令牌 /
  restartRequired / 审计事件）；`internal/store` 的事件读写；`cmd/desktop` 的绑定转发。
- 前端：`cmd/desktop/frontend/presets.test.js`（vm 纯函数：slug→中文名、设置→档位匹配、
  风险文案、确认分级、自定义（原为 X）；源码断言：6 卡片 / 二次确认 / escHtml）。
- 无感 GUI：`scripts\ui-headless-test.ps1 -Scenario t19-presets`
  （6 卡片、高亮、风险表、确认分级、`ApplySecurityPreset` 参数、自定义态）。



## 16. 移动端 / PWA / ICS 订阅 / 排期建议（T25）

> 功能契约与安全细节见 `docs/MOBILE-PWA-ICS.md`；API 见 `docs/API-v1.md` §12。
> 本节只记录桌面壳侧「怎么用、怎么验」。

### 16.1 响应式 / PWA

- `dist/` 新增 `manifest.webmanifest`、`sw.js`、`icons/`（192/512/maskable/apple-touch/favicon），
  由 `main.go` 的 `//go:embed all:frontend/dist` 一起打包。
- **安装入口**：顶栏 `#pwaInstall` + 设置「关于与更新 → 安装与离线」的 `#pwaInstallBtn2`；
  只在浏览器触发 `beforeinstallprompt` 时显示（Wails 窗口里通常不显示，属预期）。
- **离线提示**：`#offlineBanner`，`online/offline` 事件驱动；SW 只缓存应用壳，
  离线导航回退到缓存的 `index.html`；数据仍需服务在线。
- **响应式断点**：900 / 719 / 479px；设置抽屉全宽、导航横滚、表格与日历各自容器内横滚、
  按钮触控高度 ≥34px、输入框 16px（iOS 不缩放）。修复 grid min-content 溢出：
  `main/.cards { grid-template-columns: minmax(0,1fr) }` + 子项 `min-width:0`。
- 桌面端 1440×900 布局不变；既有 15 套前端测试与 18 个无感场景全部照旧通过。

### 16.2 ICS 只读订阅

- 设置 →「访问与安全」→「日历订阅（ICS）」卡片：只读地址（含令牌）+ 复制按钮；
  服务模式 + 开启局域网后地址用 `http://<局域网IP>:<端口>`，否则提示「仅本机可用」。
- 地址形如 `http://192.168.1.20:8787/api/ics?token=<64hex>`；手机/系统日历「订阅日历」
  粘贴即可；支持 `?from=&to=&days=&include=calendar,reserved,tasks`。
- 令牌只写在输入框 `value` 里：不写 localStorage、不进 Cache Storage、不做外链自动打开。

### 16.3 自动排期建议

- 主面板新增可折叠「排期建议（N）」卡片（默认展开）：标题、来源（登记表/任务队列）、
  置信度徽标、预计/中位/最长耗时、样本数、建议时间窗；样本不足/无空闲窗有明确原因。
- 天数下拉 3/7/14 天；工作时段取「设置 → 日程表 → 显示时段」偏好；「刷新」只重算只读建议。

### 16.4 测试

- 前端：`cmd/desktop/frontend/pwa.test.js`（62 断言：manifest/图标/SW 接线/响应式 + 端到端
  SW 接管、断网壳可用、`/api` 零缓存、缓存体无敏感内容）；`schedule.test.js`（45 断言：
  置信度映射、时间窗文案、订阅地址拼接、面板接线、i18n 成对）。
- 无感 GUI：`scripts\ui-headless-test.ps1 -Scenario t25-mobile`（390×844 无整页横滚、
  抽屉全宽、安装按钮隐藏、建议两态渲染、切天数传参）；
  `-Scenario t25-ics`（服务模式 + 局域网时订阅地址含令牌、只读、复制提示、安装卡片位置）。
- Go：`go test ./internal/ics ./internal/schedule ./internal/apibase ./internal/api ./cmd/desktop`。

## 17. T22 加固：桌面身份（cap + 进程路径/哈希 pin）+ 强杀密码/三层确认

状态（2026-12-02）：第一轮后端、第二轮桌面端 + UI、以及复审后的 P0/A/B/C、P1 身份层、
第五轮 ACL fail-safe 修复均已完成；分支工作区改动、未提交/未部署。剩余：最终独立复审、
真机强杀（包装器尚未接入进程树上报）与部署。

### 17.1 capability（后端：生成 / 落盘 / 轮换）

- 服务启动时生成 32B 随机 capability（64 hex），优先写
  `%PROGRAMDATA%\arbiter\desktop-cap.txt`（SYSTEM/Admins F + Users R，回落
  `%LOCALAPPDATA%\arbiter\`），**服务重启即轮换**；
- **凡带 `X-Arbiter-Client: desktop` 的请求（读+写、全部路径）都必须带正确
  `X-Arbiter-Desktop-Cap`**；普通无标记读写不受影响；P-1 建任务/钉优先级无条件要求；
- 本地库模式（进程内 `HandleJSON`）自动带本进程 capability。

### 17.2 桌面身份（P1）：调用方进程镜像路径 + 内容 SHA-256 pin

- 判定（`internal/apibase/desktop_identity.go`）：桌面标记 + 正确 cap → 按「监听端口 +
  RemoteAddr」反查客户端 PID（只回环）→ `QueryFullProcessImageNameW` 取镜像路径 → 与 pin
  路径比对（Clean/大小写不敏感/忽略 `\\?\`）→ **每次重新打开该文件、同一句柄读完内容算
  SHA-256** → 与 pin 比对。**不缓存哈希**：size/mtime/fileID/ChangeTime 都可被同用户伪造
  （`SetFileInformationByHandle(FileBasicInfo)` 能写 ChangeTime），属性不可作安全判据。
  读前后同句柄各 Stat 一次，size/mtime 变化重试一次、仍不稳定 fail-closed。
- **目标可写自检**：每次校验检查 pin 目标是否可被非管理员写（owner 必须
  SYSTEM/Administrators/TrustedInstaller；DACL 无非受信写 ACE；reparse point 拒绝）→
  可写则 403 `desktop_image_untrusted` 并在启动日志醒目告警。
- pin 文件：`%PROGRAMDATA%\arbiter\desktop-exe.json`（回落 LOCALAPPDATA），
  `{"path","sha256","updatedAt"}`，按 mtime 重载。**fail-closed**：pin 缺失/不合法 →
  所有桌面标记请求 403（桌面端整体不可用；本地库模式进程内不受影响）。
- 进程内模式：RemoteAddr 源端口 0（真实 TCP 不可能出现）→ 视为用户自己的桌面壳，
  不做 PID 反查。
- 错误码：`desktop_capability_required` / `desktop_identity_mismatch` /
  `desktop_image_untrusted`（均不在响应里回显路径/哈希/PID）。

### 17.3 部署 fail-safe（ACL 主边界）

- `scripts\harden-install-acl.ps1`：拒绝 reparse point 路径链 → `takeown /F <dir> /R /A`
  → `icacls <dir> /inheritance:r /grant:r "SYSTEM:(OI)(CI)F" "Administrators:(OI)(CI)F"
  "Users:(OI)(CI)RX"` → **显式校验** owner/断继承/无非受信写 ACE；失败非 0 退出。
- `deploy-elevated.ps1`（替换桌面端 exe 后）与 `setup-deploy-task.ps1`（迁移后）按
  **ACL → 校验 → 才写 pin** 顺序执行；任一步失败：不写 pin、部署结果 ok=false /
  setup 非 0 退出。
- `scripts\write-desktop-pin.ps1`：写 pin 前再独立校验安装目录/exe 不可被非管理员改写
  （fail-safe），通过后才算 SHA-256、原子写 pin、收紧 pin 文件 ACL。
- 收紧后仍允许桌面端运行与用户读取；**以后桌面升级必须走提权部署（scripts\deploy.ps1）**。

### 17.4 桌面端读取与发送

- `cmd/desktop/capability.go`：ProgramData → LOCALAPPDATA 顺序读 `desktop-cap.txt`（环境
  变量推导路径，不写死），缓存 + `Reload()`；capability 值不进日志/错误/前端；
- `cmd/desktop/remote.go`：所有服务模式请求带 `X-Arbiter-Client: desktop` +
  `X-Arbiter-Desktop-Cap`；收到 403 `desktop_capability_required` → 重读文件 → **所有请求
  只重试一次**（cap 出现/轮换后自愈）；敏感路径读不到 cap 时返回可读错误
  `desktop_capability_unavailable`。
- 桌面端无需为身份层改代码：服务端按连接反查 PID；exe 升级时由部署脚本重写 pin。
- `App.ForceKillTask(id, leaseId, byTaskId, authToken)`：body 带 `confirm:true` +
  `authToken`；令牌只进请求体，不记日志、不回显。

### 17.5 强杀密码 UI / 三层确认

- 设置 → 资源与准入「抢占强制终止」卡片：状态行（未启用/已启用/已锁定倒计时）、默认关闭 +
  不可撤销风险文案、启用/改密/关闭；密码弹窗（单输入/改密双输入）+「只存本机、不可找回、
  忘记需删凭据文件」提示；首次启用额外告警「该密码将成为唯一凭据，若非本人操作请立即检查」。
- 租约行「强制终止」：二次确认 → 第三层密码（本会话 token 未过期免输）→
  `ForceKillTask(..., token)`；`bad_auth_token` 清令牌重输一次；`force_kill_disabled` /
  `preempt_locked` / `desktop_image_untrusted` 分别提示；guard 未启用时按钮 disabled。
- 限流：8 次/90 秒，仅 auth 计数；管理端点不锁（被刷锁仍可改密/关闭）。

### 17.6 测试

- Go：capability 读取/重读、身份层（pin 解析/路径归一/每次重新哈希/真实 SetFileInformation
  恢复 mtime+ChangeTime 仍 403/ACL 自检双向/不可信 fail-closed）、guard 绑定与限流、
  cmd/desktop TestMain 隔离 + 真实 cap/pin 哈希不变断言；
- 前端 17 套测试（preempt 64 断言含 guard 卡片/三层确认/令牌复用/错误码/不落盘）；
- harness 22 场景（t22-preempt 25、t22-force-kill-off 13）；
- 真机（临时库+随机端口+临时 PROGRAMDATA/LOCALAPPDATA）：pin 缺失 403、cap 错 403、
  正常身份 200、目标可写 403 `desktop_image_untrusted`、escape gating 两态、
  普通进程 reportToken 上报成功、坏 token 403；ACL 脚本 dry-run / ACL 失败非 0 且不写 pin；
- 全量：gofmt/build/vet/test -p 1、A/B 46/0、BOM、hardcodes、`wails build -s` 全绿；
  `go test ./...` 前后真实 cap/pin 哈希与 mtime 不变。

### 17.7 残余风险

- 身份校验每次重新哈希，但**注入桌面进程/读取其内存/在校验瞬间替换内容**仍可绕过；
- ACL 是主边界：LOCALAPPDATA pin 回落模式（用户自跑 serve）会被自检拒绝，不作为生产方案；
  生产用 LocalSystem 服务 + 提权部署收紧安装目录；
- 部署 ACL 收紧依赖提权；失败时**所有带 desktop 标记的请求（含 GET /api/state）都会 403，桌面端整体不可用**（不是只有部分功能受影响；本地库模式进程内除外）；
- `wrap-task.ps1` 未接入进程树上报前，强杀实际不可达（409 `no_process_report`）；
- 服务重启作废 reportToken/强杀令牌（内存索引）是 fail-closed 预期行为。

### 17.8 第七轮复审修复：安装位置迁到 Program Files + 祖先链自检

**绕过链条（reviewer 实测，历史旧安装位置）**：桌面端曾按用户安装（安装在用户可写的 LOCALAPPDATA 下），父目录
`Programs` 对当前用户 FullControl（含 FILE_DELETE_CHILD）→ 改名已收紧的 `arbiter` 目录、
原路径放 payload 启动、再把原目录改回来 → 进程镜像路径仍是 pin 路径、叶子文件
owner/ACL/哈希全部受信 → 200。

- **P1-A 安装位置**：`cmd\desktop\build\windows\installer\project.nsi` 改为
  `InstallDir "$PROGRAMFILES64\arbiter"` + `RequestExecutionLevel admin`，目录页只允许
  Program Files 路径（选用户目录会 Abort）；快捷方式仍指向 `$INSTDIR` 新路径。
  `setup-deploy-task.ps1` / `deploy-elevated.ps1` 迁移顺序：停旧桌面 → 备份旧目录到
  `%ProgramData%\arbiter\backup\desktop-<时间戳>` → 安装/复制到 `Program Files\arbiter` →
  用 WScript.Shell 把桌面/开始菜单里指向旧路径的 .lnk TargetPath 改成新 exe（缺则重建）→
  删除旧目录（先备份成功才删）→ 收紧新目录 ACL → 写 pin。**幂等**：重复执行会重新覆盖 exe、
  再次备份、旧目录不存在则跳过迁移；旧版用户级安装（LOCALAPPDATA 下）与旧版 Program Files 子目录安装均自动迁移。
- **P1-B 服务端祖先链自检**（`desktop_acl_windows.go`）：从盘根到叶子逐级校验 owner /
  reparse / 写 ACE（目录级 DELETE+WRITE_DAC+WRITE_OWNER+FILE_DELETE_CHILD；叶子级内容/
  属性/ACL/DELETE）；INHERIT_ONLY ACE 不参与本对象判定；CREATOR OWNER/OWNER RIGHTS 豁免
  （只对创建者/所有者生效，owner 已要求受信）；叶子 NumberOfLinks>1（硬链接）拒绝。
  任一不满足 → 403 `desktop_image_untrusted`，日志提示迁移到 Program Files。
- **PS 侧同口径**：`install-acl-lib.ps1` 新增 `Get-PathChainReport`（同 Go 规则），
  `harden-install-acl.ps1` 收紧后校验祖先链并支持 `-VerifyOnly`（**仅用于「已收紧之后」的
  验收/演练**：它同时要求目标目录 DACL 已断继承，因此对未收紧的用户目录必然 exit 12，
  不是通用祖先链检查器）；`write-desktop-pin.ps1` 写 pin 前用祖先链判定，
  **LOCALAPPDATA 目标直接拒绝**（fail-safe）。
- **P3**：`hashDesktopImageOnce` 读前后额外比较同句柄 fileID/size/mtime/ChangeTime/
  NumberOfLinks；每次请求哈希开销写入文档（20MB 约几十 ms、5s 轮询无压力）。
- **文档口径**：桌面端 fail-closed 时**所有带 desktop 标记的请求（含 GET /api/state）都 403**，
  桌面端整体不可用（不是仅部分功能受影响）；数据/配置仍在 LOCALAPPDATA。
- **迁移/升级流程**：安装或升级桌面端必须提权（UAC/计划任务 ArbiterDeploy），
  走 `scripts\deploy.ps1` → `deploy-elevated.ps1`（替换 exe + 迁移 + ACL + pin）；
  普通用户不能改 Program Files 内容，也不能替换 exe。
## 17. CPU 拓扑与预留核心（T47，2026-12-02）

> 数据契约见 `docs/CPU-TOPOLOGY.md`；本节只写桌面壳「卡片在哪、怎么点、失败怎么办」。
> 后端（T46）未改动；UI 只消费 `/api/state.cpuTopology` 与 `/api/settings`。

### 17.1 卡片位置与结构

主面板「资源趋势」卡之后、「排期建议」之前新增 `#cpuCard`（`section.card.cpu-card`）：

- 头部：标题 + 运行概览 `#cpuTopoMeta`（逻辑核 / 物理核 / 超线程 / 占用来源 / 探测方式）；
- 拓扑网格 `#cpuTopoRows`：**每个物理核一组**（`.cpu-phys[data-phys]`），组头写「物理核 N」，
  组内有 SMT 兄弟时追加「同物理核」；每个逻辑核一个按钮 `.cpu-core`：编号、P/E 标签
  （只有 `hasEfficiencyClasses=true` 才显示；AMD/同质机器只显示编号与占用）、占用百分比 +
  小占用条（低/中/高三档热力，走主题 token）；
- 图例 `#cpuLegend`：P/E（按需）、可用 / 已预留 / 亲和性排除、占用色阶；
- 预留摘要 `#cpuResvSummary` + 高级选项 `#cpuResvThreads`「只预留单逻辑线程」+ 提示 `#cpuResvHint`；
- 放置建议：建议核组 chip `#cpuPlacementCores` / 策略 + 示例参数 `#cpuPlacementMeta` /
  置信度 `#cpuPlacementConfidence` / 可折叠理由 `#cpuPlacementReasons`；
- 策略与自动绑定：`#cpuStrategy`（4 种枚举）、`#cpuAffinityAuto`；打开自动绑定后
  `#cpuAffinityWarn` 显示醒目警告（仅启动时设一次 / 前台 / 保护名单 / 预留核跳过 / 可在审计查看）；
  策略=off 时另显示 `#cpuAffinityOffWarn`。

### 17.2 操作与语义

| 操作 | 行为 | 提交字段 |
|---|---|---|
| 点一个逻辑核 | 切换「预留 / 不预留」；默认按**物理核粒度**（点 P 核连带 SMT 兄弟一起选中） | `cpuReservedCores`（展开到兄弟、去重升序）+ `cpuReservedThreads` |
| 勾「只预留单逻辑线程」 | 高级语义：点核心只预留被点的那一个逻辑线程（同一物理核的另一线程仍可调度） | `cpuReservedThreads` |
| 策略下拉 | 4 种：balanced-stagger（默认）/ prefer-p / background-aware / off | `cpuPlacementStrategy` |
| 自动绑定开关 | 默认关；打开后显示警告。只对 arbiter 管理任务在 acquire 成功后设置一次 | `cpuAffinityAuto` |
| 「重新计算建议」 | 重拉 `App.GetState` 重算并重画；桌面壳没有 `/api/cpu/placement` 绑定，而 state 里的 `placement` 就是 slots=1 / durationMin=30 / manual=false 的同一份建议 | 只读 |

- 已有预留核在页面加载时按 `settings.cpuReservedCores` + 拓扑展开回显（成对显示）。
- 保存成功 toast「已保存，自动化不会使用这些核」；失败（如预留全部可用核的 400）→ 中文
  toast（服务端 detail 原样透传）+ **回滚本次点击**到点击前的已保存集合（不是初始 state）。
- 预留核只影响**建议与自动绑定**：不改变 `resources.cpu` 槽位语义 / 利用率门限
  （见 `docs/CPU-TOPOLOGY.md` §2）。

### 17.3 三种状态与降级

- **可用**：正常底色；近 30s 平均 ≥80% 加暖色边框提示「建议避开」（仍然是可用核）。
- **用户预留**：红色边框 + 斜纹底 + tooltip「已预留：自动化不会使用这个核」。
- **亲和性排除**（`usable=false`）：灰化 + 虚线边框 + `disabled`，tooltip 写明原因；不可点击。
- 无 `cpuTopology`（老服务端 / 探针不提供拓扑）：整卡只显示「拓扑不可用」，主体隐藏；
  P/E 标签在 `hasEfficiencyClasses=false`（AMD/同质）时完全不渲染。
- 深色主题：卡片所有颜色引用主题变量（`--ink/--muted/--line/--field/--free/--busy/--warn-*/--resv-*`），
  没有写死颜色；深色主题下预留 / 热力色有亮色变体。

### 17.4 测试

- 前端：`cmd/desktop/frontend/cpui.test.js`（141 断言：物理核分组 / 预留展开与切换 / 热力分级 /
  P-E 标签 / 置信度 / 源码接线 / 400 回滚 / 主题 token / i18n 双语）；17 套前端测试全绿。
- 无感 GUI：`scripts\ui-headless-test.ps1 -Scenario t47-cpu-topology`（43 checks：分组 / 三态 /
  点击预留参数 / 400 回滚 / 建议 / 策略 / 自动绑定 / 重新计算）；
  `-Scenario t47-cpu-degraded`（6 checks：无拓扑时只显示「拓扑不可用」，其它卡片不受影响）。
- Go：`go test ./internal/cpuplace ./internal/api ./cmd/desktop`（T46 已覆盖；本次未改 Go）。

## 18. 通知渠道 UI（T43，2026-12-02）

> 后端契约见 `docs/NOTIFICATIONS.md` §0（T42）；本节只写桌面壳「在哪、怎么点、密钥怎么处理」。
> 本次未改 `internal/` 任何代码，只消费 T42 的桌面绑定：
> `ListNotifyChannels / SaveNotifyChannel / DeleteNotifyChannel / TestNotifyChannel / ListNotifyDeliveries`。

### 18.1 入口与结构

`设置 → 通知 → 通知渠道`（`#setCardNotifyChannels`，位于「应用内通知中心」卡之后、
「Windows 系统通知」卡之前；通知组仍是 7 组之一，没有新增分组）：

- 卡片头：标题 + 一句说明 + 「添加渠道」按钮（`#notifyChAdd`）；
- 列表 `#notifyChList`：每行 `div.nch-row[data-ch-id]` 显示类型图标 / 名称 / 类型名 /
  配置状态（配置完整 / 配置不完整）/ 最低级别 / 免打扰时段 / 已停用标记；底行是
  「最近发送：<状态> · <时间>」（失败时附脱敏错误摘要）、启用开关、发送测试 / 编辑 / 删除；
- 空态 `#notifyChEmpty`：「还没有通知渠道」+ 引导 + 「添加一个」按钮；下方固定说明
  「本机通知中心 / Windows Toast 始终可用，不依赖这些渠道」；
- legacy 提示 `#notifyChLegacyHint`：`/api/state.notifyChannels` 或渠道列表里出现
  `serverchan-legacy` 时显示「已从旧版微信设置迁移，可在下方编辑/删除」；
- 发送记录 `#notifyChDelivWrap`（`<details>`，默认折叠）：最近 20 条，列为
  时间 / 渠道 / 级别 / 状态 / 尝试次数 / 错误摘要；有「刷新」按钮与空态文案。

### 18.2 新增 / 编辑弹窗

`#notifyChMask` + `#notifyChDlg`（z-index 68，Esc / 取消 / 点遮罩关闭；Esc 只关这一层，
不会连带关掉设置抽屉）：

1. 先选类型（8 种：Webhook / Server酱 / SMTP / PushPlus / ntfy / Gotify / Bark / Telegram），
   选中后下方显示一句类型说明；
2. 公共字段：名称、最低级别（info/warn/critical）、启用、免打扰开始/结束（可空）；
3. 类型字段（键名与后端 provider 白名单一致）：webhook 可选预设
   （企业微信/钉钉/飞书/Slack/Discord）→ 自动填正文模板 + `Content-Type` + POST，
   也可自定义；smtp 是 host/port/user/pass/from/to/tls；telegram 是 bottoken/chatid/apibase 等；
4. 客户端先做必填/格式校验（URL、端口 1–65535、免打扰成对、SMTP 用户名要配密码），
   标红字段 + 顶部消息行；服务端 400 的中文 detail 原样显示在弹窗里；
5. 保存成功 → 弹窗关闭并刷新列表；「添加渠道」用 `POST`（无 id），编辑用 `PUT`（带 id）。

### 18.3 密钥语义（重要）

- 密钥字段（webhook/Server酱 URL、token、SMTP 密码、Bark key、Telegram bot token 等）
  一律渲染成 `type=password`，保存后**永不回显**；输入框 placeholder 显示
  「已配置（末4位 …）；留空 = 不修改」或「未配置」；
- **文档/聊天/回执只写 `configured` + `hint`（末 4 位），不教复制/粘贴完整值**；
  需要核对时仅按需一次性 reveal（30 秒隐藏），完整值不进入日志/审计/仓库；
- 列表/摘要只有 `configured` + `hint`（服务端 `ChannelSummary`），前端拿不到、也不渲染 config；
- 编辑时**所有配置字段留空 = 保持原值**：服务端 `PUT` 的 `config` 按键合并、空值删键，
  前端只发送用户真正填了的键；因此改配置 = 重新填该字段，不是「回填后修改」；
- 类型创建后锁定（下拉 disabled + 提示「需要换类型请删除后重建」），避免旧类型配置键
  残留导致服务端「未知配置项」拒绝；
- 清空免打扰：服务端把 `quietHours` 全零对象当作「保持原值」，所以 UI 在编辑态清空时
  发送 `{from:"",to:"",muteAll:true}`（非零才能让服务端接受清空；muteAll 对渠道外发无影响）。

### 18.4 测试 / 记录 / 失败处理

- 每行「发送测试」→ `TestNotifyChannel(id)`：成功显示「<渠道名>测试消息已发出」+ toast；
  失败显示服务端脱敏原因。若绑定层把 5xx 收敛成「服务端错误」，前端会回读
  `ListNotifyDeliveries` 用最近一条的 `lastError` 补出真实原因；
- 启用开关 `change` 即 `SaveNotifyChannel({id,enabled})`，不依赖底部「保存」；
- 删除走应用内二次确认（`askConfirm`），确认后 `DeleteNotifyChannel(id)` 并刷新列表；
- 发送记录按 `limit=20` 拉取；状态映射覆盖 `sent/failed/auth_failed/rate_limited/
  skipped_disabled/skipped_severity/skipped_quiet/invalid_config`；
- 所有文案 `t()`（`notifyCh.*`，中英各约 120 条，占位符一致）；样式只用主题 CSS token
  （`--card/--ink/--muted/--line/--soft/--field/--accent*/--warn-*/--resv-*/--busy`），
  深色主题自动可读，没有写死颜色。

### 18.5 验证入口

- 前端单测：`node cmd\desktop\frontend\notifych.test.js`（140 断言：8 类型字段 schema /
  预设模板 / URL 端口免打扰校验 / 新建与编辑 payload 语义 / 密钥不回显与留空不改 /
  发送记录归并与状态映射 / 桌面绑定接线 / i18n / 主题 token）；
- 无感 GUI：`.\scripts\ui-headless-test.ps1 -Scenario t43-notify-channels`（38 checks：
  2 渠道列表 + legacy 提示 / 启停捕获 SaveNotifyChannel 参数 / 测试捕获调用 /
  新增 smtp 必填校验与保存参数 / 编辑留空不改 / 发送记录渲染 / 空态引导）；
- 全量门禁：19+1 套前端测试、26 个 harness 场景、`go build ./...`、check-bom / hardcodes、
  `wails build -s` 全绿（T43 验收时实测）。

## 19. 单实例锁（T62，2026-12-02）

> 背景：手动启动 + 部署自动拉起会产生两个桌面实例 / 两个托盘图标（夜间部署实测）。

**机制**（`cmd/desktop/singleinstance*.go`）：

- 命名 Mutex：`Local\` + 固定后缀 —— `Local\` 是**当前登录会话**命名空间，所以
  「同一会话只允许一个桌面实例」，同一机器另一个 Windows 用户仍可各跑一个（按用户会话）。
- 第一个实例：`CreateMutex` 创建成功 → 再创建**自动重置**命名事件（`Local\...-activate`）→
  起一个协程等待事件；收到信号调用 `activateDesktopWindow()`（`WindowShow` +
  `WindowUnminimise`）。窗口上下文还没就绪时用 `pendingActivate` 标记，`OnStartup`
  拿到 wails 上下文后补一次显示（启动竞态不丢唤醒）。
- 第二个实例：`CreateMutex` 返回 `ERROR_ALREADY_EXISTS` → **不建窗口/托盘**，向已有
  实例发一次 `SetEvent` 唤醒后退出（exit 0，无残留进程）。第一个实例刚启动时事件可能
  还没创建，第二实例重试最多 1 秒。
- 失败策略 **fail-open**：锁机制不可用（创建失败等）时记一行日志并继续启动 —— 不能因为
  单实例机制让桌面端起不来。
- **构建期隔离**：`wails build` 会编译并执行一个带 `bindings` 标签的临时二进制来生成
  前端绑定，那次执行也会走 `main()`。真实单实例实现用 `//go:build windows && !bindings`，
  bindings 构建改用空实现（`singleinstance_bindings_windows.go`），避免在用户桌面上
  弹出正在运行的主实例。正式产物不带 `bindings` 标签，不受影响。
- 非 Windows 兜底：`singleinstance_other.go`（`!windows`）是空实现（`cmd/desktop` 本身
  是 Windows 专用；将来跨平台时在这里换成 flock/Unix socket 等实现）。

**测试**：`cmd/desktop/singleinstance_test.go`（7 个，`go test ./cmd/desktop`）：
同一会话第二个实例被拒、释放后可重新拿锁、`Release` 幂等且 nil 安全、监听协程能收到
唤醒信号、**监听启动前的信号不丢**、16 并发抢锁恰好 1 个赢家、无实例时信号返回错误。

**手工验证**（真机，无需管理员）：

```powershell
# 启动两个实例：第二个应退出、第一个窗口被调到前台，任务管理器只剩 1 个 arbiter 进程
Start-Process .\cmd\desktop\build\bin\arbiter.exe
Start-Sleep -Seconds 2
Start-Process .\cmd\desktop\build\bin\arbiter.exe
Start-Sleep -Seconds 2
Get-Process arbiter | Select-Object Id, Path, StartTime
# 日志里应看到：已有桌面实例，已请求唤醒窗口，本实例退出
Get-Content .\logs\desktop.log -Tail 5
```

## 20. 未来排期（T89，2026-12-02）
**定位**：把 T88 的 `GET /api/schedule/forecast?days=7`（两层时间表达）画成一条时间轴，
放在「设备」卡之后、「排期建议」之前。与「排期建议」的分工写在同一张卡上：
未来排期 = 时间轴上的两层排期视图（窗口带 + 已设定 + 预计）；排期建议 = 单任务实测耗时建议。

**两个数据通道**（桌面端优先绑定，浏览器/自托管走 HTTP，都没有就降级）：

1. `App.GetScheduleForecast(days)`（新增的只读薄绑定，`cmd/desktop/main.go`）：
   Wails 页面从 `wails://` 资源源加载，直接 `fetch` 本机服务是跨源请求（服务端不设 CORS），
   会被 WebView 拦掉，所以桌面壳内必须走绑定；绑定只是把 `GET /api/schedule/forecast`
   转发进 `HandleJSON`，与服务端同一条 HTTP 客户端，不新增写操作。
2. 普通 `GET /api/schedule/forecast?days=N`：页面同源（浏览器/自托管/反向代理）时用相对路径；
   桌面壳里若没有绑定但 `GetRuntimeInfo().baseUrl` 存在，再试绝对 URL。
3. 都没有 / 404 / 非 2xx / JSON 形状不符 → 整卡降级为「排期预测暂不可用」+ 一行提示，
   其它区块不受影响；接口恢复后点「刷新」即自动可用（不需要重启）。

**UI 结构**（`#forecastCard`）：

- 顶部：三态切换 `已设定 / 预计 / 全部`（默认全部，`aria-pressed`）、天数 1/3/7（默认 7）、刷新；
- 图例 + 「与排期建议的区别」一行 + **冲突条**（T88 `conflicts[]`：规则落在保留/占用/签到里、
  多条规则同分钟触发；只展示预警，不提供自动改配置入口）；
- 时间轴：左列 0/6/12/18/24 点刻度；每天一列（列数 = horizon 覆盖的自然日；
  now 不在 0 点时 7 天会跨 8 个日期，最后一列只画到 horizonEnd 为止）；
  - **窗口带**：`windows[].type` 五类底色（`class` 占用 / `reserved` 保留 / `signin` 签到 /
    `away` 日程 / `free` 可用），按层叠放（free → away → class → signin → reserved）；
  - **已设定 `fixed[]`**：实色块 + 左侧来源色 + 来源徽标（规则 / 窗口 / 签到 / 日程 / 日历），
    精确 `start–end`；`kind=rule` 没有 `end` 时按 30 分钟兜底画；
  - **预计 `projected[]`**：虚线边框 + 斜纹半透明块 + 「预计」徽标 + 置信度徽标（高/中/低）+
    优先级色（沿用 `--prio-*`）；`earliestStart–latestStart` 画成列左缘的细虚线轨
    （可能跨整周，铺满会压住窗口带，tooltip/详情给完整时间）；
  - 当前时间线（今天那列的红色「现在」线）；
  - **排不上区**（`estimatedStart` 为空）：单独列出（标题 + 置信度 + 优先级 + 中文阻塞原因），
    点一行看详情；这是 T88 §2.2 的「预测区间内排不上」，不是空数据；
- 详情（点块/排不上行）：标题、精确/预计时间、最近窗口、阻塞原因（6 个真实码的中文映射
  `pending_approval / dependency_blocked / resource_conflict / window_wait / signin_window /
  insufficient_history`，未知码原样显示）、理由列表、时长来源（历史实测/兜底估算）；
- 交互：「去批准」只展开既有「待批准」列表并高亮对应行的批准按钮（**不代点写操作**）；
  「查看任务列表」滚到租约区；已设定项「查看来源」滚到日程表/保留段/今日可用时段；
- 空态三种文案：无数据 / 没有可推算的待排任务 / 当前视图没有条目；
- i18n：所有新增 key 以 `fc.` 开头，中英各一份（占位符一致）、动态区块在语言切换后重画；
- 主题：颜色全部引用既有主题 token（`--accent / --resv-* / --warn-* / --prio-* / --free`），
  深色主题自动跟随，T89 样式里没有写死色值；
- 响应式：窄屏时间轴在卡片内部横向滚动（页面不横滚），控制条换行。

**测试**：

- 单测 `node cmd/desktop/frontend/scheduleui.test.js`（160+ 断言）：纯函数（时间解析/日期加减/
  块几何/区间切片/列数/优先级/置信度/窗口/来源/6 个真实阻塞码/响应解析与 404、error、形状不符
  的降级原因/三态过滤/窗口查找）+ 结构/i18n/主题/响应式/通道源码断言；
- 无感 GUI `scripts\ui-headless-test.ps1 -Scenario t89`：59 断言，用 **T88 真实形状 fixture**
  （naive ISO、horizonStart/End、conflicts、summary、无 `end` 的规则、`estimatedStart` 为空的
  排不上任务）覆盖三态/窗口带/实色 vs 虚线/置信度/区间轨/详情/去批准/空态/404 降级/恢复/
  i18n/深色 token/窄屏；
- 真实端点联调（2026-12-02，临时库+随机端口+fake 探针，隔离 ProgramData/LOCALAPPDATA）：
  真实响应 `fixed=19（window/signin/calendar/away/rule 五类）`、`projected=3（含 1 条排不上；
  blockedBy 覆盖 pending_approval/dependency_blocked/window_wait/resource_conflict）`、
  `windows=32（free/reserved/signin/away）`、`conflicts=1（rule_in_reserved）`，
  UI 15/15 断言通过（含停掉服务后的降级），截图见联调临时目录
  `t89-ui-integration.json / t89-real-endpoint.png / t89-real-endpoint-degraded.png`。

**已知限制**：

- 桌面壳内跨源 `fetch` 不可用（服务端不发 CORS），所以桌面端依赖上面的只读绑定；
  若只想增量上线前端而尚未更新桌面壳，桌面端会显示「排期预测暂不可用」（不会报错/白屏）。
- 时间轴按自然日画列，`horizonStart` 不是 0 点时列数 = `days+1`；最后一列只覆盖到
  `horizonEnd`（视觉上不做半列裁切）。
- 不做「拖拽改排期」：预测只读，`estimatedStart` 不是承诺（T88 安全边界）。


## 21. T52：局域网凭据与传输强化（2026-12-02）

> 完整说明见 `docs/LAN-ACCESS.md`；这里只列与桌面端相关的变化。

- **设置抽屉（安全档位）**：`POST /api/security/preset` 与 `POST /api/settings` 的「放宽方向」现在要求桌面身份（capability + 进程镜像 pin）。桌面端本来就走这条路径，用户无感；但**MCP/AI 代理不能再自己升档** —— 需要用户在桌面端点一次，或用桌面端设置抽屉。收紧/降档仍可由本机脚本调用。
- **`/api/lan-info` 新字段（仅桌面端可见）**：`tls.enabled` / `tls.fingerprintSha256`（自签证书指纹，供手机/PWA 首次信任核对）与 `lanTokenStatus`（`configured/rotatedAt/expiresAt/expired`；`expiresAt` 空 = 永不过期）。非桌面本机请求的响应形状**不变**（T36 的 `lanAccess/lanPort/configured/urls`）。
- **令牌轮换**：`App.RotateLANToken` 仍调 `POST /api/lan-token/rotate`，服务端现在要求桌面身份；桌面端正常可用。可选 TTL 由调用方传（当前桌面 UI 不传 = 永不过期）。
- **TLS**：桌面端**不需要**改连接方式 —— 服务开 TLS 时仍额外监听 `127.0.0.1:<端口>` 明文 HTTP，`service-addr.json` 公布的也是这条回环地址；桌面端继续连 `http://127.0.0.1:...`。证书指纹只是在设置抽屉里展示给用户抄去手机核对。
- **启动参数**：`service install -tls-cert <pem> -tls-key <pem>` 会把绝对路径写进服务命令行；未启用时不加任何参数（行为与之前完全一致）。

## 22. 令牌/密钥环境变量与端点限流（T53）

**桌面壳读取 capability 的优先级**：`ARBITER_DESKTOP_CAP` 环境变量 >
`%PROGRAMDATA%\arbiter\desktop-cap.txt` > `%LOCALAPPDATA%\arbiter\desktop-cap.txt`。

- 服务端与桌面壳读**同一个变量**、同一格式（64 个 hex 字符，与自动生成一致）；
  命中时服务端不生成/不覆盖文件，桌面壳不读文件，两边不会因为「服务没写文件」而对不上；
- 非法值（长度不对/非 hex）两边都忽略并落回文件路径，口径一致；
- 用途：无人值守/演练/CI 里让服务与桌面端对齐一个已知 capability，不必落盘；
- 安全影响见 `docs/OPERATIONS.md` §10.2：环境变量对能读进程环境的身份可见，
  不等于更强隔离；演练结束请移除，避免长期固定（服务重启轮换 capability 是默认安全属性）。

桌面端相关环境变量一览（完整优先级与安全说明在 `docs/OPERATIONS.md` §10.2）：

| 变量 | 桌面端用途 |
|---|---|
| `ARBITER_DESKTOP_CAP` | 覆盖从文件读取的 capability（敏感操作请求头 `X-Arbiter-Desktop-Cap`） |
| `ARBITER_LAN_TOKEN` | 服务端侧令牌来源；严格模式/局域网下桌面端仍需从自己的 secret 渠道拿到同一令牌（服务端注入时不再写 ProgramData 副本） |
| `ARBITER_NOTIFY_SECRET_<ID>_<KEY>` | 通知渠道密钥（服务端发送时只读注入；桌面 UI 显示「未配置」属预期） |

**端点限流对桌面的影响**：`/api/health`、`/api/state`、`/api/audit`、`/api/audit/verify`
默认 1200 次/分钟、突发 200——桌面轮询约 1 次/秒，不会触发；极端情况（多开页面/失控
前端循环）会收到 **429 + `Retry-After`**，桌面按该值退避即可。限流状态内存态、重启清空。


## 23. 桌面入口补齐：签到 / 令牌待还 / 保护名单 / 规则 DAG / 新建任务（T83，2026-12-02）

### 23.1 为什么有这一版

之前桌面壳只有状态卡、任务列表、租约/债务折叠、日历、通知、设置、设备、未来排期，
但**用户被拒绝时界面无法解释原因**：签到窗口内 `acquire` 被 403/409 拒绝时，界面看不到
「当前在签到窗口内」；本地库没有令牌/待还入口；保护名单、规则/DAG、新建任务也都只能靠
API 或脚本。T83 把这五块补成**桌面入口**，顺序按用户痛感排：签到 → 令牌/待还 →
保护名单 → 规则/DAG → 新建任务。

### 23.2 位置与结构

五张卡片插在 **设备卡之后、未来排期卡之前**（`cmd/desktop/frontend/dist/index.html`）：

| 卡片 | 根 id | 数据来源 |
|---|---|---|
| 签到窗口 | `#signinCard` | `state.currentSignin / signinWindows / signinDone` |
| 令牌与待还 | `#tokenCard` | `GetLANInfo`（`/api/lan-info`）+ `GetDebts`（`/api/debts`）+ `state.ledger` |
| 保护名单 | `#protectedCard` | `state.protected`（写操作走 `/api/protected*`） |
| 规则与 DAG | `#rulesCard` | `GET /api/rules` + `GET /api/dag`（只读 DAG） |
| 新建任务 | `#newTaskCard` | `POST /api/tasks`（表单字段与请求体一一对应） |

样式全部走既有主题 token（`--ink / --muted / --line / --soft / --field / --warn-* /
--resv-* / --free / --busy`），深色主题自动跟随；窄屏（≤760px）单列、表格在卡片内横向滚动。
所有静态文案带 `data-i18n`，动态区块在语言切换后重画；中英各一份、占位符一致。

### 23.3 五块能力与接口映射

**① 签到窗口（最痛）**

- 展示 `currentSignin`：窗口名、起止、剩余分钟（跨零点窗口按 `end - now` 回绕算，
  `end ≤ start` 时加 24h）、今天是否已签、今日签到记录（`signinDone`）；
- 展示 `signinWindows` 列表：标题 / 星期（空或 7 天显示「每天」）/ 时间 / 启停；
- 动作：「标记今天已签到」→ 桌面绑定 `SigninDone("")` → `POST /api/signin/done`
  （空 windowId = 服务端自己判定当前窗口或「刚结束 30 分钟内」）；
  「重置今天」→ `SigninReset("{}")` → `POST /api/signin/reset`；
- 被拒解释：卡片底部写明「签到窗口内非签到前台任务会被服务端拒绝（403/409）」；
  服务端回 `409 no_window` 时显示专门原因（`signin.noWindowReason`），不静默。

**② 令牌 / 待还恢复**

- 局域网令牌：只展示 `configured`（已生成/未生成）、局域网开关与端口、地址；
  **不回显明文**。`指纹` 需要用户点「显示指纹」显式 `RevealLANToken`（T36 语义），
  页面内用 FNV-1a 32 位算成 8 位十六进制后**立刻丢弃明文**（只存内存、不写
  localStorage、不进 innerHTML）；指纹 = 哈希前 8 位，用于「换没换令牌」的目视比对；
- 有效期：局域网令牌**没有过期时间**（后端语义），卡片明写「长期有效；轮换后旧令牌
  立即失效」，不编造过期状态；「轮换令牌」= 二次确认 → `RotateLANToken`（T52/T36 的
  `POST /api/lan-token/rotate`），旧令牌立即失效，桌面端重启后才用新令牌；
- 待还令牌：`GET /api/debts` 的 `debts[] + check{id:{repayable,hint,freeRealGB}}`；
  老服务端没有该端点时**退回 `state.debts`** 的读时字段 `repayable/repayHint`；
  两边都没有可还信息时显示「未知」，不冒充可还；
- 动作：「试还」→ `DebtRepayStart(id)` → `POST /api/debts/repay-start`（成功返回 5 分钟
  还原租约）；还不回去时服务端回 `409 not_repayable + detail`，界面把 detail 原文
  展示成「现在还不了：装不下：可用 2.0 GB…」——这正是「界面无法解释原因」的修复点；
  「请求归还」→ `DebtRequestRepay(id)` → `POST /api/debts/request-repay`（只打标记）。

**③ 保护名单**

- 列表来自 `state.protected`，显示名称 / 匹配串 / 类型（进程 / 窗口 / 进程+窗口）/ 原因 / 启停；
- 新增：内联表单（名称、匹配串、类型、原因）→ `SaveProtected(body)` → `POST /api/protected`；
- 启停：服务端没有单独 toggle，按**同 id 覆盖整条**（名称/匹配/类型/原因/enabled 全带上）→
  同一 `SaveProtected`；停用后条目保留（`enabled=false`）；
- 删除：**两段式确认**（第一次点只把按钮变成「确认删除」，3 秒内再点才发请求）→
  `DeleteProtected(id)`；「恢复默认三项」→ `RestoreProtectedDefaults()` →
  `POST /api/protected/defaults`（幂等，已存在不重复加）。

**④ 规则 / DAG 接线**

- 规则列表：`ListRules` → `GET /api/rules`（名称 / 触发 / 动作 / 启停 / 已触发次数）；
- 启停：`ToggleRule(id, enabled)` → `POST /api/rules/toggle`；
- 立即运行：`RunRules` → `POST /api/rules/run`，显示「已运行一轮：触发 N 条、变更 M 项」；
- DAG：`GetDAG` → `GET /api/dag`（nodes / edges / order / running / maxConcurrent /
  cycles / failed），渲染节点数、依赖边数、运行数、拓扑序、依赖关系、环与失败节点；
  老服务端没有 `/api/dag` 时退回 `state.dag` 摘要（只有 order/计数），仍可展示；
- **明确只做现有后端能力**：DAG 是只读视图，依赖在新建任务时通过 `dependsOn` 选，
  卡片里不提供「改依赖/拖图/改规则」；规则的新增/删除/编辑仍走 `/api/rules` 脚本或既有接口，
  本卡只做列表、启停、立即运行。

**⑤ 新建任务**

- 表单：标题、类型（file/image/video/game/signin/verify）、优先级（自动 / P-1 / P0–P3）、
  预计时长（1–1440 分钟）、显存 GB / 内存 GB（可选、0–4096）、资源（CPU/GPU/前台/网络）、
  依赖任务多选（来自 `state.tasks`）、manual / preapproved 复选；
- 提交：客户端先校验（标题必填、至少一个资源、时长整数范围、GB 范围），
  再 `CreateTask(body)` → `POST /api/tasks`；请求体与 HTTP 接口一一对应：
  `{title, resources:{k:1}, kind, priority?, durationMin, vramGB?, ramGB?, manual?,
  preapproved?, dependsOn?}`（`priority` 空串不传 = 交给机器评分）；
- 结果分三态：`task.status=pending` → 「已创建，但处于待批准：…（保留时段需人工批准）」；
  `approved` → 「已创建并批准」；业务错误按 error 码分档：
  `invalid_param/bad_request` → 参数不合法；`read_only/forbidden/unauthorized/
  p1_requires_desktop/desktop_capability_*` → 没有权限（detail 原文）；其它 → 服务端拒绝。
  **403 只读/无权限不会静默**：本地只读模式下写操作被 `readOnlyAPI` 拒绝，
  错误显示在表单下方，卡片里也写明 `error=read_only` 的预期。

### 23.4 绑定层（cmd/desktop/main.go）

新增的都是**薄转发**，语义/校验/状态码/错误体全在 `internal/api`，桌面层不复制业务规则：

```go
SigninDone(windowId)            // POST /api/signin/done
SigninReset(body)               // POST /api/signin/reset
SaveProtected(body)             // POST /api/protected
DeleteProtected(id)             // POST /api/protected/delete
RestoreProtectedDefaults()      // POST /api/protected/defaults
GetDebts()                      // GET  /api/debts
DebtRepayStart(id)              // POST /api/debts/repay-start
DebtRequestRepay(id)            // POST /api/debts/request-repay
CreateTask(body)                // POST /api/tasks
```

规则/DAG 的四条绑定（`ListRules / ToggleRule / RunRules / GetDAG`）与令牌三条
（`GetLANInfo / RevealLANToken / RotateLANToken`）是 T24/T36 已有的，T83 只补 UI。

只读/无权限链路：`HandleJSON` 走进程内 HTTP（自动带桌面 client 头 + capability），
4xx 是**业务体**不是 JS 异常，`result()` 只在 5xx 转 Go error；前端解析 `{error,detail}`
并按 code 显示明确文案。本地只读模式（T75-B）写操作在服务层被拒绝 → 界面显示原因。

### 23.5 测试与证据

- **前端套件 `entries.test.js`（第 22 套）**：111 断言
  - 纯函数（从 dist 抽同一份实现）：`entClockMinutes / entRemainMin`（跨零点）、
    星期、签到视图、令牌指纹（8 位 hex、稳定、不同令牌不同、不含子串）、
    债务行（`check` 优先、`state.debts` 兜底、未知→null）、保护名单行/类型、
    规则触发/动作、DAG（含 `state.dag` 摘要）、建任务 payload（必填/范围/可选字段/
    依赖）与 400/403/其它错误码映射；
  - 源码断言：五张卡片与控件 id、16 个绑定调用、每个写动作的失败文案、
    两段式删除、轮换二次确认、明文令牌不进 innerHTML/不写 localStorage、动态文本过 escHtml；
  - i18n：T83 全部 key 中英一致（实测 197 条，中英各一份）、占位符一致、卡片上的
    `data-i18n` 全部可解析；
  - 刷新接线：启动立即刷新 + 15s 轮询、语言切换重画、四路只读数据并发拉取、
    债务绑定失败退回 `state.debts`。
- **无感 GUI harness 第 29 个场景 `t83-entries`**（38 断言）：stub Wails 桥 + headless Edge，
  覆盖签到标记→chip 变窗口外→重置清空、令牌指纹（reveal 一次、页面无明文）、
  待还试还展示服务端原因、保护名单启停（SaveProtected 参数）+ 两段删除、
  规则列表/立即运行、新建任务（CreateTask 请求体/pending 文案/标题清空）、
  空标题客户端拦截、i18n 中英切换、390px 窄屏不横滚、0 console error。
- **Go 测试**（`cmd/desktop/app_test.go` 新增 4 个，包内 `go test` 全过）：
  `TestAppSigninBindings`（窗口内→done→state.signinDone→currentSignin 解除→reset→重新生效→
  无窗口 409 no_window）、`TestAppProtectedBindings`（新增/停用保留/删除/重复删除 404/
  默认三项幂等）、`TestAppDebtBindings`（debts+check 形状、可还 repay-start 建还原租约、
  不可还 409 + 原因、request-repay 与未知 id）、`TestAppCreateTaskBindings`
  （保留时段 pending / manual approved / 空 title 400 / 未知依赖 400 / P-1 桌面放行）。
- **真机截图**（2026-12-02 21:0x，静默）：临时种子库 + `ARBITER_DB` 指向临时库 +
  `ARBITER_REMOTE_BASE=http://127.0.0.1:1`（不可达 → 本地库模式，**不连生产服务**）+
  `ARBITER_NOTIFY_DISABLED=1` 启动 `wails build -s` 的真实桌面实例，窗口用
  `SetWindowPos(..., SWP_NOZORDER|SWP_NOACTIVATE)` 移到屏幕外（-5000,-5000）后，
  通过 agent-desktop（UIA ScrollPattern + 窗口截图，无鼠标/无前台）逐卡取证：
  `screenshot-t83-signin.png`、`screenshot-t83-token-debt.png`、
  `screenshot-t83-protected.png`、`screenshot-t83-rules-dag.png`、
  `screenshot-t83-new-task.png`；截完只结束本脚本启动的临时实例并删临时库。

### 23.6 已知限制 / 不做的部分

- 签到窗口的**新增/删除/编辑**不在本卡范围（只做展示 + 完成/重置）：窗口表仍走
  `POST /api/signin` / `/api/signin/delete` 或脚本；本卡只解决「看不到窗口 + 无法解释被拒」。
- 局域网令牌**没有过期时间**这一后端语义：卡片显示「长期有效」，不伪造 `expired`；
  `指纹` 是本地哈希前 8 位，**不是**服务端签发的指纹，只用于目视比对是否轮换过。
- 本地库模式（未连服务）下 `/api/lan-info` 的 `configured=false`，卡片显示「未生成」是
  正确行为（本地库没有局域网令牌）；接服务时才显示「已生成」。
- DAG 只读；规则编辑/新增仍走既有 API/脚本（本卡只做列表、启停、立即运行）。
- 新建任务的 P-1 仍受服务端「桌面 capability」限制；普通本机脚本建 P-1 会被 403，
  界面会把 `p1_requires_desktop` 显示成「没有权限」。

### 23.7 本轮门禁（2026-12-02，worktree `overnight/desktop-entries`，合并后基线 HEAD `343126d`）

> 合并说明：分支基点 `898611d` 之上 main 已到 `343126d`（含 T71/T72/T73/T50 前置/T52/T53/T69）。
> `git merge main` 为快进；本地 T83 改动以 "stash → merge → pop" 方式落到新基线。
> 冲突只有 `docs/DESKTOP.md`：main 新增 §21（T52）/§22（T53）保留，T83 从 §21 顺延为 **§23**
> （子节 23.1–23.7）；其余文件（`cmd/desktop/main.go`、`frontend/dist/index.html`、
> `frontend/tools/scenarios.mjs`、`frontend/i18n.test.js`、`app_test.go`）自动合并后人工复核，
> 两侧内容共存、无重复 i18n key（zh/en 各 1708 条）。

| 门禁 | 结果 |
|---|---|
| `gofmt -l`（改动文件） | 无输出（干净） |
| `go build ./...` / `go vet ./...` | OK |
| `go test -p 1 -count=1 ./...` | 全绿（`cmd/desktop` 18 个 Test 函数，包内共 130 个；全仓 1190 个 Test；新增 4 个 T83 绑定测试） |
| `scripts/ab_compare.py`（临时 v2 exe） | A/B 49 步、0 差异 |
| 前端 JS 套件 | 22/22（新增 `entries.test.js`，111 断言） |
| 无感 GUI harness | 29/29（新增 `t83-entries`，38 断言） |
| `check-bom.ps1` | OK（所有 .ps1/.psm1/.psd1 带 BOM 且语法正确） |
| `check-hardcodes.ps1` | OK（扫描 248 个文件，无未白名单写死路径） |
| `wails build -s` | OK（`cmd/desktop/build/bin/arbiter.exe`） |
| 真机截图 | 5 张（`docs/screenshot-t83-*.png`，离屏窗口 + 临时库，未触碰生产服务） |

