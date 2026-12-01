# v2 完整版验收报告（草稿）

> 状态：**已正式切换**（2026-12-01 15:18，用户点 UAC）。P0 三项全绿、P1 两项闭环；
> 剩余未闭环只有「CI 入库（需 token）」和几条例行（见 §4）。
> NSIS 安装包与**模块化批次 1/2/3 已全部完成**：批次 1 `59ec288`（桌面依赖接口）、批次 2 五步
> `c144eb7`/`14960ac`/`deab735`/`306f4d8` + 第⑤步 `routes.go`（api 拆子包，2026-12-01 19:3x）、批次 3 `846e1c2`（脚本模块）。
> 自动生成/更新的段落标了日期；数据以 commit 与命令输出为准。

## 1. 结论速览

| 目标项 | 状态 | 证据 |
|---|---|---|
| P0-1 服务化 | ✅ | 服务 `TaskArbiterV2` RUNNING；强杀后 SCM 自动拉起（pid 61012→63844）；**切换后服务改跑 8787**（pid 61728，`/api/health` → `version=0.0.1-dev`） |
| P0-2 切换演练 + 正式切换 | ✅ **已正式切换**（2026-12-01 15:18，用户点 UAC） | 阶段 2 影子（6 条写请求全拦、库不变）✅；阶段 3 真实 wrapper（3 条任务租约闭环）✅；阶段 4 数据步 ✅；切换/回滚脚本干跑 exit 0 ✅。**切换动作**：v1 python（pid 34564）停止；`state.json` 快照 `D:\AI\task-arbiter\data\state.json.bak-20261201-151841`（31,834 B，已复核存在）；导入 `data\arbiter.db`：时间块 16 / 任务 44 / 租约 0 / 令牌 0 / 登记 16；`TaskArbiterV2` Running/Automatic、监听 **8787**（pid 61728），`GET /api/health` → `version=0.0.1-dev`、`GET /api/state` → `mode=available tasks=44 leases=0 registry=16`。**回滚随时可用**：`scripts\rollback-to-v1.ps1 -Confirm`（<60s，未执行）。**夜间复核**：8787 仍 `0.0.1-dev`、46 任务/1 租约（生产在跑，数字随任务变化） |
| P0-3 安装包 | ✅ | **便携 zip**：`dist\arbiter-0.0.1-dev-703591d-win64.zip`（6,850,580 B ≈ 6.85 MB，2026-12-01 18:01 重打并冒烟通过；旧 `5586278` 已被覆盖为同尺寸基线）；**NSIS 安装包**：`cmd\desktop\build\bin\arbiter-amd64-installer.exe`（8.2MB，FileVersion `0.0.1`，NSIS 3.13）。**安装验收通过（2026-12-01 17:5x 用户实装）**：装到 `C:\Program Files\wangzimu2007\arbiter`、开始菜单快捷方式有效、HKLM 卸载项 `arbiter 0.0.1` 在列；从安装目录启动 → 进程存活 / 窗口标题正常 / 数据落 `%LOCALAPPDATA%\arbiter\data`（Program Files 内不产生 `data\`）。**仍未签名**（SmartScreen 提示） |
| P1 桌面课表/保留段/设置 | ✅ | 5 个绑定 + 9 个测试全绿；**课表已改周视图网格（拖拽改时间 + 点块编辑 + 重叠标黄）见 §1.1**；增删交互真机点击验证通过（12:53）；拖拽层待补验 |
| P1 duration-stats | ✅ | 2 轮独立 review 通过；12 条测试；A/B 46/46 |
| P1 CI 入库 | ⬜ | 需 token 的 `workflow` scope，未推 |

### 1.1 桌面课表周视图（2026-12-01 13:0x 改版）

用户要求「做成表格、好看、能自由调整时间且能编辑」，落地为：

| 能力 | 做法 | 验证 |
|---|---|---|
| 周视图 | 时间列 07:00–24:00 × 周一–周日，46px/小时，按起止绝对定位 | ✅ 截图 `docs/screenshot-desktop-calendar-grid.png` |
| 拖拽改时间 | 上下拖改起止（保时长）、拉上/下边改单侧、左右拖换星期；5 分钟吸附，边界 07:00/23:55 | 🟡 保存通路已实测，手势层未真机验证 |
| 编辑 | 点色块 → 编辑面板（名/起止/周次/前后缓冲/星期多选）；点空白格新增 | 🟡 同上 |
| 重叠 | 同一天时间相撞 → 两块淡黄 + 角标「重叠」，不拦（后端契约不动） | 🟡 同上 |

**保存通路已实测**（13:08，副本库 + 18792）：同 id 覆盖 `POST /api/calendar` 把 08:00-10:25 改成
09:00-11:25（时长保持 145 分钟）、拉边到 11:55、改标题，全程**块数 15 不增不减** ——
所以拖拽真正只剩「指针位移 → 分钟数 → 吸附/夹取」这段手势换算没验。
| 配色 | 16 色自动（按课程名哈希）+ 自定义（色板/任意取色）；存在块上加可选 `color` 字段，v1 忽略、A/B 仍 46/0 | ✅ 截图 + 库内实测（设色 / 清色都验过） |

**未真机验证的原因**：`netbird-ui.exe` 的「会话即将过期」提权对话框当时持续占用前台，
`SetForegroundWindow` / `AttachThreadInput` / `SwitchToThisWindow` 全被 UIPI 拒绝，鼠标事件送不进 webview。**13:1x 该对话框消失后已补验**：
真鼠标完成 move / 拉下边 / 点块开面板 / 横向换天（周一→经周二→周三，库内 `days` 变 `[3]`）、
以及配色设色与清色（`color=#1971c2` / `None`）。剩下"拉上边"和"重叠标黄"只有代码级验证。

**独立 review（分支 B）**：`reviewer-b` 两轮只读审查，自己跑 build/vet/test/A/B。
第 1 轮 **FAIL 1 + NIT 10**（FAIL 是横向换天会把始发天复活，真落库），全部修完；
第 2 轮 **PASS-WITH-NITS**，新提 5 条里修 3 条（含"我的变异验证方法不成立"这条），2 条留档
（旧 `render()` 未转义→已核销；默认缓冲填 0 等同未设置→写进已知限制）。
修复后闸门：`vet`=0、6 包测试全绿、`ab_compare` **46/46 0 差异**、`wails build` 1.5s、JS 断言 **60 条**全过。
详见 `docs/DESKTOP.md` §9.6 / §9.7。

### 1.2 夜间通宵成果（2026-12-01 18:00–，切换后首夜）

背景：15:18 正式切换完成后，开发转入 `D:\AI\overnight-dev` 的 `plan.json`（11 任务、窗口 18:00–09:00），
每任务独立 worktree + 合并门禁。本夜已完成 **7 项开发/验收任务（T1–T6、T11）**，另有 T7 文档同步；
逐条证据见 `PROGRESS.md`「2026-12-01 夜间（18:00–）」一节。

| 任务 | 成果 | 关键证据 |
|---|---|---|
| T1 基线 | 开工全量闸门 | HEAD `9e574f5`；`go vet`=0；6 包 ok；`ab_compare` 46/0；calmath 60/0 |
| T2 便携包 | 重打 + 冒烟 | `arbiter-0.0.1-dev-703591d-win64.zip` 6,850,580 B（18:01）；解压跑：进程存活 / 标题正常 / data+logs 自动建 |
| T3 取色器 | 原生取色器真机验证 | WebView2 in-window Chromium 弹窗（失焦即关、只有 RGB 无 hex）；`RGB=18/52/86` → `#123456` 落库；截图 `screenshot-desktop-colorpicker.png` |
| T4 指针异常路径 | ALT+TAB 粘住 → 修复 → 回归 | 真机复现（块跟手、不落库）；修法 `blur` 700ms+`hasFocus`、`pointermove` 里 `buttons===0` 收尾；正常拖拽 3 次落库、572ms 抢前台仍存活；calmath 60→68；合并 `233824d` |
| T5 模块化批次 1 | `cmd/desktop` 依赖 `arbiterAPI` 五方法 | `internal/` 零改动；build/vet/6 包/AB 全绿；合并 `59ec288` |
| T6 模块化批次 3 | 脚本抽 `ArbiterTools.psm1/.psd1` | 8 个调用方零改动；`rollback`/`cutover` 干跑 exit 0、`migrate -DryRun` exit 0、`check-bom` OK；合并 `846e1c2` |
| T11 NSIS | 安装包产出 + 用户实装验收 | `cmd\desktop\build\bin\arbiter-amd64-installer.exe` 8,628,151 B，`FileVersion=0.0.1`，未签名；实装 `C:\Program Files\wangzimu2007\arbiter` 通过 |

**本夜新增 P1 遗留（详见 `docs/PENDING-FIXES.md`）**：桌面壳每 5 秒拉 `nvidia-smi`/`tasklist` 弹控制台窗、
抢前台 477–582ms —— 这是课表拖拽「每隔几秒被打断」的根因，修法在 `internal/adapters`（`HideWindow`）。
**未验证**：合并后未重跑统一全量闸门（T9 终验负责）、远端桌面抢鼠标未真机测、`rehearse-wrap` 需 8788 实例。

## 2. 关键证据（可直接复跑）

```powershell
go vet ./...                 # 0
go test -p 1 ./...           # 6 包全绿
python scripts\ab_compare.py # 46 项，差异 0
powershell -NoProfile -File scripts\check-bom.ps1   # OK
scripts\rollback-to-v1.ps1   # 干跑 exit 0（13:06）
scripts\cutover-to-v2.ps1    # 干跑 exit 0，识别 v1 pid=34564 / tasks=43 / leases=0（13:06）
```

- 影子演练：`scripts\rehearse-shadow.ps1 -BaseUrl http://127.0.0.1:8790`
- 阶段 3：`scripts\rehearse-wrap.ps1 -BaseUrl http://127.0.0.1:8790`（3 条 `result=ok`，无 fail-open）
- 崩溃恢复：`taskkill /F` 服务进程 → 约 60 秒由 SCM 拉起
- 桌面点击验证：`Start-Process cmd\desktop\build\bin\arbiter.exe -WorkingDirectory E:\task-arbiter-v2`
  → 课表卡「添加」→ 列表出现 → 「删除」→ 消失 → `bin\arbiter.exe verify -db data\arbiter.db` 仍是 16 块
- 便携包冒烟：解压 `dist\arbiter-0.0.1-dev-703591d-win64.zip`（6,850,580 B，18:01）到临时目录直接跑 →
  进程存活、窗口标题 `任务仲裁 · task-arbiter`、`data`/`logs` 自动创建（2026-12-01 18:0x；
  13:06 冒烟过的 `cd6af8a` 已过期，被本包取代）
- 夜间复核（18:3x）：`GET /api/health` → `0.0.1-dev`、`TaskArbiterV2` Running、8787 pid 61728；
  安装包/便携包体积与版本元数据见 §1.2

## 3. 演练抓到的真问题（均已修 + 回归测试）

1. `/api/tasks` 的 `resources` 只收对象，v1 的 wrap-task 发数组 → 真实任务全部 fail-open（A/B 抓不到）
2. 建课表不传 buffer 时 v2 用 0、v1 用 settings 默认 10/30 → 保留时段内 mode 判反
3. `/api/state` 的 buffer 为 0 被 `omitempty` 省略（v1 总是带键）
4. `package.ps1` 的 `Join-Path $PSScriptRoot` 被展开成空 → 打包脚本一直是坏的
5. duration-stats：NaN/Inf 导致 200 空响应、持久读错误会死循环（review 指出，已修 + 变异验证）
6. **NSIS 安装包装出来的应用打不开**（2026-12-01 17:4x 安装包验收时发现）：
   装到 `C:\Program Files\arbiter\arbiter` 后双击 **exit 1**，不建 `data\`、不建 `logs\`。
   根因：`cmd/desktop/main.go` 的 `dbPath()` 只往 exe 目录/CWD 的 `data\` 写，而 Program Files
   对普通用户只读 → `store.Open` 失败 → `log.Fatalf`。
   修法：加 `dirWritable()` 可写性探测，前两档不可写就退到 `%LOCALAPPDATA%\arbiter\data`
   （日志同理退到 `%LOCALAPPDATA%\arbiter\logs`）；同时把安装包版本从 Wails 默认 `1.0.0`
   改成 `0.0.1`（`cmd/desktop/wails.json` 的 `info.productVersion`）。
   验证：用 icacls 造只读目录模拟 Program Files → 进程存活、窗口标题正常、库落在
   `%LOCALAPPDATA%\arbiter\data\arbiter.db`、只读目录内不再产生 `data\`；
   新增 4 条回归测试 `cmd/desktop/dbpath_test.go`。

## 4. 未闭环（2026-12-01 夜间同步）

> 已闭环移出本表：**正式切换**（15:18 完成，见 P0-2）、**NSIS 安装包**（17:34 产出、17:5x 用户实装验收，
> 见 P0-3）、**模块化批次 1/2/3 全部完成**——批次 1 `59ec288`（桌面依赖接口）、批次 2 `c144eb7`/`14960ac`/`deab735`/`306f4d8`
> + 第⑤步 `routes.go`（api 拆子包，2026-12-01 19:3x，五步 AB 均 46/0，见 `docs/PLAN-MODULARIZATION.md` 批次 2 完成情况）、批次 3 `846e1c2`（脚本模块）。

| 项 | 原因 | 计划 |
|---|---|---|
| CI 入库 | token 缺 `workflow` scope | 记录现状，待补权限 |
| `-race` | 本机 CGO 关闭 | 只能 CI 跑 |
| 例行：`rehearse-wrap` 真跑验收 | 需 8788 演练实例；当前无监听 → 干跑 exit 1（改前基线同样，非回归） | 起 8788 后跑一次 |
| 例行：其余 4 条新发现（壳每 5s 抢前台、`check-bom` 不覆盖 `.psm1/.psd1`、`arbiter.exe` 无版本资源、安装版空库） | 均不阻塞交付 | 逐条见 `docs/PENDING-FIXES.md` 2026-12-01 18:35 段 |

## 4.1 点击验证期间的数据差异（已处理，留档）

2026-12-01 12:41–12:53 在 `data\arbiter.db` 上做点击演练，收尾时该库比 v1 少一条课表块
（`心理健康教育 星期5 08:30-10:25`）。已查清并处理：

- `arbiter verify -db <同一文件副本>` = 16 块 → `store.Load` 不丢块；
- 同一组 add+delete 走 HTTP（`/api/calendar` + `/api/calendar/delete`，与桌面绑定同一批 handler）
  在干净副本上 15 → 16 → 15，**净零** → 保存路径不丢块；
- 结论：缺块来自演练期间多出的一次输入（不是代码路径），随后已把 `data\arbiter.db`
  恢复为与 v1 一致的副本：`verify` 回到 16 块，dev / service-rehearsal / v1 `state.json` 三者 `sameAsV1=True`。

**顺手记一个坑**：备份 SQLite 必须连 `-wal` 一起拷。只拷 `.db` 会得到"比真实状态多一块"的假备份，
本次因此多花了一轮排查（详见 `docs/DESKTOP.md` §6）。

**待观察**：日后在同一个库上做 GUI 演练，优先用 `ARBITER_DB` 指向 scratch 库，别直接练 dev 库。

## 5. 切换步骤（2026-12-01 15:18 已执行，留档）

> 本节步骤已于 2026-12-01 15:18 按用户确认执行完毕（证据见 P0-2）。保留原文供回滚演练/新机部署复用。

1. 选无任务窗口（`GET 8787/api/state` 的 `leases` 为空，且距下一批任务 ≥ 30 分钟）
2. `scripts\cutover-to-v2.ps1`（干跑）→ `-Confirm`（会停 v1、装服务到 8787、弹 UAC）
3. 失败自动回滚：`scripts\rollback-to-v1.ps1 -Confirm`（<60 秒）
4. 切换后观察 30 分钟，重点看 `logs\service.log` 与下一批任务结果

## 6. 回滚步骤（随时可用）

```
scripts\rollback-to-v1.ps1 -Confirm   # 卸服务 → 拉起 Python v1 → 校验 /api/state
```
v1 的 `state.json` 全程只读，回滚不涉及数据恢复。
