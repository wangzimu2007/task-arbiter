# HANDOFF · task-arbiter v2

## 当前状态（2026-12-09 12:00）

- **在做什么**：T0–T8 自主计划全部完成，当前维护期；2026-12-09 已上线 **通知 relay**（其他域凭独立 token 发消息，渠道 AppToken/UID 永不离开 arbiter）。
- **下一步**：① 观察 relay 调用方（daily-checkin 已迁移）；② 可选：桌面通知页展示 relay 令牌状态；③ QQ 官方机器人渠道真实发送待凭据；④ 2026-12-09 18:05 定期调研。
- **阻塞**：无。QQ 渠道代码/UI 已就绪，但真实发送待凭据；不拿 WorkBuddy 登录态替代官方 Bot 凭据。
- **被否决的方案**：HMAC executionToken（改 opaque + verify，2026-12-07）；微信待办常驻轮询（改一次性 runner，2026-12-07）；file-intake 当消息内核（改独立 inbox-core，2026-12-07）；用 `currentAway.title`/固定谷时判准入（改 `/api/access.canRun`，2026-12-07）；把 24h soak 当连续稳定（13 个 pid，2026-12-07）。

## 通知渠道现状（2026-12-08 12:50）

- 当前只有两条渠道：
  - `serverchan-legacy`（Server酱）：**enabled=false**，minSeverity=`info`；
  - `ch-2b81d369`（WxPusher）：**enabled=true**，minSeverity=`warn`，`quietHours.muteAll=true`；
- 没有 SMTP、PushPlus、QQ 官方机器人渠道；
- 变更：Server酱 5 条/天持久配额 + 邮件兜底（`2269385`）；QQ 官方机器人 provider（`606e5fd`，未建渠道）；WxPusher provider（`826bbc5`，已建渠道）；
- WxPusher AppToken 加密在 `%LOCALAPPDATA%\arbiter-secrets\wxpusher-apptoken.dpapi`，UID 在 `wxpusher-uid.txt`；不要把 AppToken 发聊天/提交仓库；
- 直连 WxPusher 测试 `code=1000`，应用用户列表 UID 一致；WxPusher 走 App/桌面客户端接收，不是微信公众号；
- 详情见 `.handoff/20261208-125000-notify-channels.md`。

## 通知 relay（2026-12-09）

- `POST /api/notify/relay` + `X-Arbiter-Notify-Token`；只发消息，不暴露渠道/凭据/历史
- 令牌只存 SHA-256：`%PROGRAMDATA%\arbiter\notify-relay-tokens.json`；CLI `arbiter notify-token create|list|revoke`
- 每 token 默认 30/min、200/day；event 5 分钟去重；401/400/429/502 语义固定
- 单测：`internal/notifyrelay`、`internal/api/notify_relay_test.go`；交接卡 `.handoff/20261209-120000-notify-relay.md`

> **项目入口**。新会话/新模型接手先读本文，再按需读：
> `PROGRESS.md`（按时间的事实日志）、`docs/V2-COMPLETE-REPORT.md`（验收报告）、
> `docs/PENDING-FIXES.md`（待修清单）、`docs/HARDCODES.md`（路径规范）、
> `docs/DESKTOP.md`（桌面壳细节与踩坑）。最后更新：2026-12-07 23:25。
>
> **自主推进入口（2026-12-06 起）**：每日 3 次自动检查点已改为读
> `.handoff/AUTONOMY.md` + `.handoff/autonomy-state.json` + `.handoff/AUTONOMY-PLAN.md`
> 自动开工；用户已授权不再逐次询问是否开始。汇报看 `.handoff/AUTONOMY-DIGEST.md`。

## 一句话状态

**v2 已于 2026-12-01 15:18 正式切换**，8787 跑 Go v2（`0.0.1-dev`）。
切换后首夜完成：模块化批次 1/2/3、桌面端远程/服务模式、历史页+留存、首开向导、多格式导入、
端口自动发现（不写死 8787）、局域网+令牌+访问分级、严格模式、Host/Origin 校验、令牌轮换、
外部自动化识别（一键登记/忽略）、写死路径 19→0。
**planctl（`D:\AI\overnight-dev`）：43 任务，done 32 / blocked 3 / doing 1(T22 复审) / todo 7**（T36/T37 脱敏+ACL、T45 CPU 语义已完成并部署/合并；T22 身份层待复审；T42-T49 已登记排队）。

## 现在跑着什么

| 组件 | 状态 |
|---|---|
| 8787 生产 | `TaskArbiterV2` Running/Automatic，`E:\task-arbiter-v2\bin\arbiter.exe service run -addr auto`，**pid 29312**，监听 `127.0.0.1:8787` |
| 服务二进制 | 最新构建 @11:46（pid 64340，含 T36/T37；**被服务占用，换用 `scripts\deploy.ps1`**） |
| 桌面端（安装） | 20,571,648 B @11:46:41（含 T36/T37 脱敏/令牌按需 reveal/服务端代发微信；备份 `…bak-20261202-114649`） |
| 机器级共享 | `C:\ProgramData\arbiter\service-addr.json` + `lan-token.txt`（ACL：SYSTEM/Administrators 全权 + Users 只读，断继承） |
| 安全状态 | `lanAccess=false`、`localAuthRequired=false`、`aiAccessMode=readwrite`（**生产显式设**，因默认已改 readonly） |
| 防火墙 | arbiter 相关入站规则 **0 条**；测试代码不再 bind 通配地址（`bindProbe` 注入），`go test` 不再弹窗 |
| v1 Python | 已停（15:18），`state.json` 只读保留，回滚脚本可用 |
| 8788 演练实例 | 无监听（`rehearse-wrap` 干跑 exit 1 属环境，非回归） |

## 常用命令

```powershell
# 状态
curl http://127.0.0.1:8787/api/health
curl http://127.0.0.1:8787/api/state
Get-Service TaskArbiterV2

# 门禁（改代码后；生产库只读，测试用副本）
go build ./... ; go vet ./... ; go test -p 1 -count=1 ./...
powershell -File scripts\check-bom.ps1
powershell -File scripts\check-hardcodes.ps1        # 写死路径检查（0 处才过）
$env:ARBITER_V2_EXE='<新构建 exe>'; python scripts\ab_compare.py   # 49 项 0 差异（T82 起逐字段）
powershell -File scripts\smoke-debt-compat.ps1                   # 令牌兼容冒烟（模拟 v1 消费方，临时库+随机端口）
node cmd\desktop\frontend\calmath.test.js          # 68
node cmd\desktop\frontend\onboarding.test.js       # 138
node cmd\desktop\frontend\foreign.test.js          # 40

# 打包（zip 在 dist\，安装包在 cmd\desktop\build\bin\；打包前自动跑 hardcodes 检查）
powershell -File scripts\package.ps1 -Nsis

# 回滚（<60s）
powershell -File scripts\rollback-to-v1.ps1 -Confirm

# 通宵任务框架（planctl 一律走 wrapper，系统 python 是商店占位符）
cd D:\AI\overnight-dev
.\tools\planctl.cmd status / next / report
```

## 今晚做了什么（2026-12-01 夜间，切换后首夜）

| 批次 | 结果 |
|---|---|
| T1 基线 | HEAD `9e574f5`：vet=0、6 包 ok、AB 46/0、JS 60/0 |
| T2 便携包 | `dist\arbiter-0.0.1-dev-703591d-win64.zip` 6,850,580 B，18:01 冒烟通过 |
| T3 取色器 | WebView2 in-window 取色器（失焦即关、只有 RGB）；`#123456` 真机落库 |
| T4 指针异常 | 真机复现 ALT+TAB 拖拽粘住 → 修复（700ms+hasFocus）→ 合并 `233824d`；JS 68 |
| T5/T6/T7/T9/T11 | 模块化批次1 `59ec288`、批次3 `846e1c2`、文档收口、终验、NSIS 安装包+实装验收 |
| 批次2 | 5 步抽基座→4 领域包→路由集中，`684ec7c` 部署（19:31） |
| T12 端口发现 | ProgramData 公布 + 候选 8780–8850 并行探测 + `servicePort`；`6835206` |
| T13 外部识别 | Toolhelp 扫描 + 签名分类 + 登记/忽略 + UI 卡片（真机识别 March7th/MuMu/adb）；`f4380c5` |
| T14 安全核心 | Host/Origin（421/403）+ 严格模式 + 令牌轮换 + 默认只读 + ProgramData ACL + 测试不 bind 通配；`3cc5525` |
| T15 路径清理 | 写死路径 19→0 + `check-hardcodes.ps1` 门禁 + v1 脚本改 `$PSScriptRoot`；`d6f4039` |
| T16 令牌同步 | 启动无条件初始化令牌 + ProgramData 副本；`358687a` |
| T17 UI 核心 | **done（`51cdb56`）**：日程表改名 0 残留、徽标显示保留段时间+点击改、7 组设置抽屉、日历六项（三视图/导航/搜索/拖选新建/导出ICS/快捷键）；497 前端断言 + headless CDP 冒烟 63/63 |

## 待办（用户已确认，按序）

1. **T17/T28/T29/T31 已完成**（UI 核心、弹层折叠、无感 harness、议程多选批量）→ T18 主题/背景/更新推送（进行中）
2. **T18 主题/背景 + 更新推送**（7 套主题、自定义强调色、背景导入透明度/模糊、A GitHub+B manifest 双源检查）
3. **T19 安全预设档位（中文名，前端派生，可微调）**：A 离线最严 / B 本机只读（推荐默认，严格模式关）/
   C 本机可写 / D 局域网只读共享 / D+ 局域网可写共享 / E 自定义；A/D/D+ 二次确认 + 「只读≠防外泄」风险表
4. **T20 优先级模型**（P-1..P3 + 机器打分 + 人工钉住）
5. **T21 抢占阶段1**（让路宽限期 + preempted + 自动重排队）→ **T22 阶段2**（进程树上报 + 强杀 + 恢复）
6. **T23 P0 四项**（通知/备份恢复/审计日志/仪表盘趋势）
7. **T24 规则引擎+队列 DAG**、**T25 PWA/ICS 订阅/自动排期**
8. **T26 全局语言**：默认跟随系统，中 / English 双语（工具栏/设置/向导/历史/外部占用/提示），切换即时生效并持久化。

9. **T27 DSH 插件入口（MCP server）**：暴露全量工具，档位只由后端拦截；**权限不足闭环**：后端 403 返回结构化提示（`hint`/`suggested_preset`/`can_switch`）→ DSH 弹审批询问用户 → 允许后 agent 调 `arbiter_preset_apply` 切档（写审计）→ 重试原操作一次；拒绝则停止、不自动降级。MCP 自身不弹窗（审批交给 DSH）；不带桌面头，普通工具受档位约束；严格模式自动读 `%PROGRAMDATA%\arbiter\lan-token.txt`。
10. **T28 T17 追加需求**（交接卡 `.handoff/20261201-2210-ui-reserved-popover-and-sections.md`）：保留段改为块旁弹层（名称/开始/结束/保存/取消/删除，新增复用同弹层，点外部或 Esc 关闭、键盘可达）；租约/待批准/今日可用时段可折叠，展开后内容区固定高度 + 右侧滚动条，标题带数量。弹层时间字段用 `input[type=time]`，**删除需二次确认**。只改前端、等 T17 合并后做。
11. **T29 无感 GUI 测试 harness**：`msedge --headless` + CDP + stub Wails 桥做真实 DOM 行为断言与离屏截图；真实 Wails 模式用 `WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS=--remote-debugging-port` + `SetWindowPos` 移屏外；**禁止**再使用真实鼠标/前台聚焦做 GUI 验证（AGENTS §6 已加红线）。
## 验证策略（2026-12-01 22:2x 用户定，长期有效）

| 层级 | 手段 | 是否影响用户 |
|---|---|---|
| 纯逻辑 | 单元测试 / `node` 纯函数断言 | ❌ |
| **前端真实 DOM** | `msedge --headless` + CDP + stub `window.go.main.App`（T29 harness） | ❌ 无窗口 |
| **真实 Wails** | 窗口 `SetWindowPos` 移屏幕外/最小化 + `PrintWindow` 截图 + CDP 驱动 | ❌ 不动鼠标/不抢前台 |
| 必须真前台（短任务/白天） | **先告知用户、征得同意**再用；用完立即恢复 | ✅ 需同意 |
| **必须真前台（长任务/谷时/通宵 tick）** | **不必询问**，但须：task-arbiter 准入、检测到用户在用电脑时让路、用完恢复前台窗口与鼠标并记日志 | ⚠️ 仅无人值守时 |
| 需用户本人 | UAC、观感判断、真实环境（安装/卸载/扫码等） | ✅ 明确说明要测什么并等结果 |

**红线**：不得用真实鼠标/键盘"顺手补测"；不得把窗口切到前台；无感覆盖不了的项如实标注「未验证」。

## 回滚命令（随时可用）

```powershell
cd E:\task-arbiter-v2
powershell -File .\scripts\rollback-to-v1.ps1 -Confirm   # 卸服务 → 拉起 Python v1 → 校验 /api/state（<60s）
```

- 切换前快照：`D:\AI\task-arbiter\data\state.json.bak-20261201-151841`
- v1 的 `state.json` 全程只读，回滚不涉及数据恢复。

## 纪律与坑（接手必读）

- **禁止写死本机绝对路径**（AGENTS §3）：用 `$PSScriptRoot` / 环境变量 / `os.Executable()` 推导；`check-hardcodes.ps1` 会拦。
- **生产库只读/副本**：`data\arbiter.db` 不要直接跑测试，用 `ARBITER_DB` 指 scratch；备份必须带 `-wal`/`-shm`。
- **改前端后必须真机回归拖拽**（DESKTOP §9.8/§9.10）：纯函数测试发现不了监听器互相打架。
- **AI 档位默认 readonly**：桌面端豁免；本机脚本只放行调度 6 条写路径（`/api/tasks`、`tasks/delete`、`yield`、`acquire`、`release`、`renew`），其余写操作需显式 `readwrite` 或带桌面头。
- **严格模式开启后**本机也要令牌：桌面端/脚本从 `%PROGRAMDATA%\arbiter\lan-token.txt` 读；轮换后桌面端需重启。
- **测试不要真 bind 通配地址**（会弹 Windows 防火墙）：用 `bindProbe` 注入或只测字符串。
- **仓库可能有其它会话并发改**：commit 用显式路径，别 `git add -A`；worker 不 commit，Lead 合并。
- 桌面壳自己的 5 秒探针已加 `HideWindow`，不再弹控制台/抢前台。

## 交接卡索引

| 卡片 | 内容 |
|---|---|
| `.handoff/20261201-2210-ui-reserved-popover-and-sections.md` | **最新**：保留段块旁弹层 + 小栏目折叠/右侧滚动条（转交 T17，等 ui-core 合并） |
| `.handoff/20261201-2145-security-deployed.md` | 安全大版本部署（244 测试/A-B 46-0/ProgramData 令牌/防火墙清理/待办） |
| `.handoff/20261201-2120-security-and-foreign-scan.md` | 安全升级+外部识别两单并行状态与决策 |
| `.handoff/20261201-2105-feature-batch-deployed.md` | 历史页/向导/导入/局域网大版本部署 + 局域网验证矩阵 |
| `.handoff/20261201-1948-overnight-no-ready-task.md` | 19:48 无 ready 任务收口 + 批次2 口径偏差 |
| `.handoff/20261201-1837-overnight-summary.md` | 夜间汇总（T1–T7/T11） |
| `.handoff/20261201-1805-overnight-t3-inprogress.md` | T3 进行中恢复卡（含取色器坐标坑） |
| `.handoff/20261201-1658-nsis-ready.md` | NSIS 就绪与出安装包步骤 |
| `.handoff/20261201-1400-wrapup.md` | 14:00 收工交接 |
| `.handoff/20261201-1312-branchB-verified.md` | 分支 B 周视图真机验证 |
| `.handoff/20261201-1240-v2-cutover-ready.md` | 切换就绪卡 |

## 夜间自动机制（2026-12-01 22:5x 起）

- **goal 已创建**：无人值守自动续跑，失败两次即停；范围 T29→T18→T19→T26→T27→T20。
- **免 UAC 部署**：计划任务 `ArbiterDeploy`（最高权限）+ `scripts\deploy.ps1`（普通权限触发）；
  空闲闸：键鼠空闲 ≥45s 且 0 活跃租约才部署，超时不动；`-Force` 强制；`-SkipServiceRebuild` 只换前端。
- **无感 GUI 测试**：`cmd/desktop/frontend/tools/`（T29 harness），`scripts\ui-headless-test.ps1`；
  9 场景 135 断言；启动 Edge 已加 3 次重试（首跑偶发 CDP 超时已修，连续 3 次 9/9）。
- **桌面端安装位**：`%LOCALAPPDATA%\Programs\arbiter`（用户可写，取代 Program Files）。
- 回退：`git log` 选版本 → `wails build -s` → `scripts\deploy.ps1`；或恢复 `arbiter.exe.bak-*`。

## 2026-12-02 08:50 早间收尾（主树 5c2308f）

- 主线：T21 抢占阶段1 / T24 规则引擎+队列 DAG / T25 PWA+ICS+排期建议 已合并；门禁实测 build=0 / vet=0 / go test 全绿（573 测试函数）/ A/B 46/0 / hardcodes 0 / BOM OK / 16 套前端测试全过。
- **T22 未合并**（独立 review 拦下两个 P1），WIP 在分支 `overnight/T22-lead`（`56eb3d8`，禁止合并），修法见 `docs/PENDING-FIXES.md`；worktree 已清理。
- 清理：11 个残留 worktree 目录、已合并分支 T21/T24/T25 与 T4–T7、仓库根误建 `.overnight/`。
- `planctl.py` 增加 plan.json 结构门禁（JSON/必填字段/id 唯一/依赖存在），防止 worker 写出坏 plan 后拖到晚步骤才炸。
- ~~**102 个提交未 push**（origin/main 落后），等用户确认后 push。~~
  → **09:00 复核：已全部推送**（`origin/main` 与 `main` 同为 `064f933`，未 push **0** 个）。

## 2026-12-02 09:00 谷时收工

- 工作树干净；**没有暂停目标**（`get_goal` = null，本来也没有活动 goal）。
- **线上部署落后（P1）**：服务与桌面端仍是 `01:57` 产物，T21/T24/T25 只合了源码。
  只读探测 `/api/rules`、`/api/dag`、`/api/ics` 全 404（`/api/health` 200，pid 58024）。
  谷时跑 `scripts\deploy.ps1`（自带空闲闸）后复测。
- **T22 正在另一会话的 `worktree T22-fix` 里修**（8 个未提交改动，都是 P1 相关文件）——
  收工期间**不要清理该 worktree、不要合并 `overnight/T22-fix`**。
- 未验证清单：`PROGRESS.md` 09:00 段 U1–U6（部署 / T22 进行中 / T21 演练 / T25 真环境 / T24 无 UI / 文档陈旧）。

## 2026-12-02 11:46 安全落地（T36/T37）

- 服务 pid 64340；桌面端 20,571,648 B @11:46（含服务端代发微信/令牌按需 reveal/通知写时才发/混版本防护）
- **ACL 已收紧**：data / data\logs / data\backups / bin / logs = SYSTEM/Administrators F + Users RX，check-data-acl exit 0；普通用户不可写 data/bin
- **ArbiterDeploy 常驻提权任务已删除**；`scripts\deploy.ps1` 任务缺失时回退 UAC 静默 RunAs
- 仓库根/scripts 仍可写（开发期）；上线硬前提：`harden-data-acl.ps1 -IncludeRepoRoot` 且 check exit 0
- T22 身份层已在分支完成（pin+cap+调用方进程路径/哈希校验），待独立复审后合并

## 2026-12-02 12:0x T45 CPU 语义已合并

- main 含 T36/T37 + T45（`d3d0097`）；619 个 Go 测试全绿、A/B 46/0、harness 20/20
- CPU 语义：`cpuSlots{capacity,used,free}`、`ledger.cpu.{slotsFree,gatePct,utilTotalPct,utilMaxCorePct,verdict,schedulable}`；文案统一「槽位可用 x/y，利用率 z%」
- 待部署：T45 桌面/服务（生产仍是 T36/T37 版 pid 64340）；T22 身份层待 review 通过后一起部署

## 2026-12-02 13:0x CPU 拓扑与预留核心已合并（待部署）

- main 含 T36/T37 + T45 + T46 + T47；677 Go 测试、17+1 套 JS、harness 22/22、A/B 46/0
- T46 后端：拓扑/预留核/SMT 映射/放置建议/可选自动绑定（默认关）；T47 UI：`#cpuCard` 分组热力图 + 预留点选 + 建议理由 + 策略
- T22 第五轮身份修复（无缓存每次哈希 + 部署 fail-safe + 服务端 ACL 自检）待最终复审；通过后合并并**一次性部署**（服务+桌面+写 pin+收紧安装目录 ACL）

## 2026-12-02 13:30 T22 复审七轮与 T48 开工

- T22 身份层经历 6 次 REJECT（伪造头/规则P-1/测试污染/cap可读/ChangeTime可写/祖先目录可写）后进入 APPROVE-WITH-NITS：最终方案 = **Program Files 安装 + 每次同句柄重哈希 + 整条祖先链 ACL 自检 + 部署 fail-safe（ACL→校验→pin）**；剩余仅文档/部署 NIT。
- T46/T47（CPU 拓扑与预留核心）已合并（`0e949ca`/`4241f20`），待部署。
- T48（设备事实层）进行中；T49（多卡按卡分配）待 T48 后。
- 部署计划：T22 合并后**一次性提权迁移部署**（LOCALAPPDATA → Program Files、写 pin、收紧/校验 ACL、改快捷方式），然后验证 guard/微信/CPU 拓扑/身份 200。

## 2026-12-02 13:4x T48 设备事实层已合并

- main 含 T36/T37 + T45 + T46 + T47 + T48；720 Go 测试、18+1 套 JS、harness 23/23、A/B 46/0
- T48：GPU 列表（核显/独显/多卡）、磁盘、电源、网络、会话、虚拟化、Defender/WU、音频（不可用）；14 类警告但**不参与准入**
- T49（多卡按卡分配）待 T22 合并后可开工；T22 正在合并最新 main（含 T48）解决冲突

## 2026-12-02 14:0x T22 已合并，进入迁移部署

- main = `301e0d4`：T36/T37 + T45 + T46 + T47 + T48 + T22（七轮复审）
- 814 Go 测试、19+1 套 JS、harness 25/25、A/B 46/0
- 部署：`%ProgramFiles%\arbiter` 迁移 + pin + ACL（空闲门控后台执行）；部署后验证：桌面从新路径运行、pin 存在、harden -VerifyOnly exit 0、`/api/state` 含 cpuSlots/cpuTopology/devices、guard 身份链、微信推送

## 2026-12-02 14:00 谷时收工（部署仍在等空闲门）

- 工作树干净、**未 push 0**（`origin/main` = `main` = `1e8b772`）、**没有暂停目标**（无活动 goal）。
- **部署没跑完**：`deploy.ps1 -WaitIdleMinutes 90`（PID 66140）自 **13:46:35** 起等空闲门，
  `C:\Program Files\arbiter` 仍不存在，线上是 **11:46** 产物（pid 64340）。
  `/api/cpu/placement`、`/api/devices`、`/api/processes` 实测均为 **404**。
  deadline ≈ **15:16:35**，超时 exit 2 且不部署。
- **风险：`ArbiterDeploy` 计划任务不存在** → 空闲后回退 `Start-Process -Verb RunAs`，会弹 UAC；
  无人点「是」迁移就卡住。部署前建议先跑 `scripts\setup-deploy-task.ps1` 重建任务。
- 未验证清单：`PROGRESS.md` 14:00 段 U1–U6（部署在途 / UAC 缺口 / T22 端到端 / 迁移回滚 / CPU 拓扑真机 / 设备层复核）；
  待办 T49（多卡按卡分配）等 T22 部署验证通过再开。

## 2026-12-02 14:1x T49 多卡按卡分配已合并

- main = `fe9bdbd`：T36/T37 + T45 + T46 + T47 + T48 + T22 + T49；843 Go 测试、19 套 JS、harness 25/25、A/B 46/0
- GPU 资源键 gpu/gpu:N/igpu、核显共享预算、按卡准入、state.gpuCards；单卡机器行为不变
- 剩余任务：T42/T43（通知渠道框架）、T44（可选华为 Push Kit）
- 部署：迁移部署空闲门控中（会带全部已合并功能）

## 2026-12-02 14:3x T42 通知渠道框架已合并

- main = `63b4e72`：888 Go 测试、19 套 JS、harness 25/25、A/B 46/0
- 8 provider + 渠道存储/分发/发送记录/API/迁移；T43 UI 进行中；T44 可选
- 部署：仍按用户选择「等空闲自动部署」（后台进程在等键鼠空闲）

## 2026-12-02 14:43 生产迁移部署完成

- 服务 pid 57276（pin 已加载）；桌面端 `C:\Program Filesrbiterrbiter.exe`（旧 LOCALAPPDATA 已备份并删除）；快捷方式已更新
- ACL：安装目录 ACL-OK / VERIFY-OK exit 0；data/bin/logs check exit 0
- 身份 pin 已生效：普通进程伪造 desktop+cap → 403；桌面端从 Program Files 正常运行
- state 验证：cpuSlots/cpuTopology(P=8/E=16)/devices/gpuCards=2/notifyChannels=1（微信迁移）/settings 脱敏
- 待做：T43 通知渠道 UI（进行中）、T44（可选）；部署后可随时 `scripts\deploy.ps1`（任务缺失时 UAC 静默提权）

## 2026-12-02 15:18 收尾（全部计划任务完成）

- **planctl**：45 任务，done 42 / blocked 3（T8/T10/T23 历史无法执行项）/ todo 0。
- **生产**：服务 pid 55176；桌面 `C:\Program Files\arbiter\arbiter.exe` 21,621,760 B @15:17:53；pin `9515d109…` 匹配；`service-reload-pin` 步骤正常；data/bin/logs ACL exit 0；身份层反向验证 403。
- **主树**：`4f916d9`（含 T44 + 部署修复）；899 Go 测试、A/B 46/0、20 套 JS、harness 26/26。
- **上线**：脱敏/LAN 令牌、身份加固、CPU 语义与拓扑、设备事实、多卡分配、通知渠道（微信迁移 + 8 类 + 华为骨架）。
- **待用户参与**：① 华为 Push Kit 真机联调需开发者账号与 deviceToken；② T8/T10/T23 如需要可重新定义；③ 视觉验收可直接打开桌面端（CPU 拓扑卡/设备卡/通知渠道卡）。

## 2026-12-02 15:3x 停工（等谷时 18:00 后继续）

- 用户要求先不开工，等谷时再继续。三个 worker（T8 打包验证 / T50 备份加密 / T51 审计哈希链）已在安全点收工，未 commit；工作树保留在 `.overnight/worktrees/{pkg-verify,backup-enc,audit-chain}`。
- 计划：52 任务，done 44 / todo 8（T8/T50-T56）。生产保持当前版本（服务 pid 55176；桌面 Program Files 21,621,760 B；pin 9515d109），不做新改动。
- 谷时恢复顺序：先看三个 worktree 的 `git status` 与收工汇报 → 完成/复核 T8、T50、T51 → T52/T53 → T55 → T54（24h soak）→ T56（可选）。

## 2026-12-02 15:4x 计划外缺口已入计划（59 任务 / todo 15）

- 新增 T57 强杀可达性（wrap-task 进程树上报+让路安全点）、T58 通知事件接线、T59 自动备份调度、T60 data 敏感文件读权限、T61 日志轮转、T62 桌面单实例锁、T63 失败任务重置重跑+MCP 补工具；T54 扩展为「soak + 未验证项验证」。
- 全部按用户要求等谷时（今天 18:00 后）开工；已完成的 44 项不变，生产保持当前版本（服务 pid 55176）。
- 谷时建议顺序：先收 T8/T50/T51 收工点 → T57（强杀可达，高风险优先）→ T58/T59/T60/T61/T62/T63 → T52/T53 → T55 → T56 → T54。

## 2026-12-02 16:0x 计划 v3（70 任务，todo 26）与今晚并行方案

- 新增对标安全批次 T64-T74（CI/签名/服务账号/DPAPI/安全文档 + 发布工程/可观测性/3-2-1 备份/故障注入/WebView 硬化/边界验证）；T63 拆出失败重跑端点、MCP 工具并入 T56。
- 今晚（18:00 后）目标约 10 项，4-5 worker 并行（T57 / T60+T61+T62 / T58+T59 / T51 / T8），合并后 Batch2：T63、T50、T55、T56；同时启动 T54 soak。
- 生产保持 pid 55176 不动；三个已停 worker 工作树保留（backup-enc 可编译点、audit-chain 骨架、pkg-verify 产物+BOM 修复）。

## 2026-12-02 16:1x 谷时自动开工已设定

- 用户要求：全量质量、不砍复审、需要前台的验证排 00:00 后、18:00 自动开始。
- 已建一次性计划任务（本会话 18:00）；今晚 Batch1/Batch2/Batch3 见 PROGRESS；4-5 worker 并行、合并串行、每项独立复审。
- 前台门控：18:00–24:00 仅 headless/服务端；00:00 后做真实桌面/安装器/多会话验证（先查 arbiter available、用户在用则让路）。
- 生产不在中途部署；全部通过后统一 `deploy.ps1` + 验收。

## 2026-12-02 17:2x 并入 lead 审计（T75-T86，计划 81 任务）

- 已复验：CI 被 `.gitignore:38` 忽略（今晚第一件事删行+push 验证）；`GET /api/debts` 405；`ab_compare` 只比 len 掩盖契约回退；`harden-data-acl.ps1:288` 漏 notify-channels.json。
- 新增 T75-T86（P0 T82 契约回退；P1 单写者/panic/参数校验/影子日志/桌面入口/verify/CI；P2 HTTP/探针/导入/service），T64 并入 T86；T52/T57/T60/T69 已补验收项。
- 计划：81 任务，done 44 / todo 38。今晚顺序：CI→T76+T75→T82-A1→原 Batch1→Batch2（T82 剩余/T77/T78/T83/T84）；soak 后台启动。
- 生产保持 pid 55176 不动；18:00 自动开工任务已更新为新优先级。

## 2026-12-02 17:4x 审计三处确认落地（T86/T57/T75）

- T86：ci-probe 临分支探测，成功合入/失败标「需 workflow scope」；记录误判（真因 .gitignore:38）。
- T57：不应用生产 wrapper；%TEMP% 副本 + 最小 diff + 备份路径 + 一条命令回滚 + 验证日志；用户点头后才应用；应用后真实任务观测 /api/processes 200 才算完成。
- T75：默认只读回退；`-allow-local-write` 才可写且必须先拿 DB 锁（pid+启动时间双因子，已死才可接管）；崩溃残留自动识别 + 测试。
- 补强：T84 只读打开 + verify 后无新增文件；T82 字段共存 fixture + routes.go 口径修正 + 先验 v1 消费方；T83 9 个 Go 测试 + 20 JS + 26 harness，顺序 签到/令牌→保护名单→规则DAG→新建任务。
- 计划：81 任务 done 44 / todo 37；18:00 自动任务已同步全部确认。

## 2026-12-02 17:5x 审计止损线并入（T75/T76/T82）+ 终局报告要求

- T75：>200 行或需改 api.New 初始化路径 → block 拆 A/B（B 不硬塞今晚）；锁文件+双因子接管+kill 接管测试+docs。
- T76：先 grep mustJSON 调用点；>10 处先 recover 再改签名。
- T82：A1 返回 {debts,ledger,check} 三件套；A2 先验消费方字段，v1+v2 共存；routes.go 口径修正。
- 明早终局报告：T86/T57/T75 单独状态、门禁+复审、审计不成立写 PENDING-FIXES、部署了什么/没部署什么（默认未部署）。
- 18:00 前保持停工；需用户操作项停下等。

## 2026-12-02 18:3x Git token 全局可用（DPAPI helper）

- token → `%LOCALAPPDATA%\arbiter\git-token.dpapi`（DPAPI）；helper → LOCALAPPDATA；全局 `credential.https://github.com.helper` + `credential.ghAuth=false`。
- 任意目录/会话 `git credential fill` 均可用；`git push` 无交互。轮换：`scripts\setup-git-credentials.ps1`；文档 `docs/GIT-CREDENTIALS.md`。
- gh CLI 需 `read:org`（未加，Git 不受影响）。
- 提交 `084d510`。

## 2026-12-02 19:3x CI 全绿（T86 done）+ T57 生产应用

- CI run #13 三 job 全 green（quality/security/secret-scan）；修复 4 个 CI 自身 bug。
- T57 已按用户批准应用生产 wrapper（备份 wrap-task.ps1.bak-20261202-192620；sha 92A24951；上报脚本已装）；**待下一次真实任务验证 /api/processes 200**。
- 新增 T88/T89（未来自动化任务排期预测/UI），待当前批次后开工。
- 进行中：T51 补链闸门修复、T58+T59 复审、T60+T61+T62 worker。

## 2026-12-02 19:5x T51/T58/T59 已合并，T60-62/T77-78/T79-84 收尾

- main = `7e916a4`：新增审计哈希链、通知事件接线、自动备份调度；A/B 49/0、harness 26/26。
- 待合并：T60+T61+T62（T61 失败路径已修）、T77+T78、T79+T84；T88 未来排期后端进行中。
- T57 补丁已应用生产；CI 连续 success。

## 2026-12-02 21:4x 大批量合并完成（main b78a9db）

- 本轮合并：T50 备份加密、T52 LAN 安全（复审旁路修复）、T53 健壮性、T69 发布工程、T71/T72/T73、T83 桌面入口、T87 只读回退、T88/T89 未来排期、T8 打包、T51/T58/T59/T60-62/T63/T65/T66/T68/T77-81/T82/T84/T86 等。
- 测试时钟 -race 修复（`4bec783`）：`internal/api/testclock_test.go`。
- 并行中：T67 DPAPI、T70 Prometheus/结构化日志、T74 边界、T56 MCP；T54 soak 待部署后。
- **生产仍是旧版本（15:17 二进制），T60 数据 ACL 未在生产执行**；部署计划：00:00 后谷时，先备份+ACL 基线检查，再 `scripts/deploy.ps1`（rebuild service → install desktop → harden ACL → pin → reload → 验证 `/api/health`、`/api/ready`、`/api/metrics`、未来排期端点），保留回滚（旧二进制+旧 data 备份）。

## 2026-12-02 22:17 生产部署完成（v2 首次全量上线）

- 服务 pid 10900（新二进制，ACL 已 T60 收紧：data/backups/.backup-tmp/media 无 Users；check-data-acl 提权 exit 0）；桌面已安装并写 pin（sha 7CE3EA14…），桌面已启动连接。
- 新能力上线：`/api/ready`、`/metrics`（Prometheus）、`/api/schedule/forecast`（未来排期两层预测）、桌面新卡（签到/令牌待还/保护名单/规则DAG/新建任务/未来排期）、通知事件/自动备份/DPAPI 密钥、审计链 verify、verify CLI（T60 后需提权）。
- 验证：health/ready/metrics/forecast/audit-verify 全 ok；DB schema=2 integrity=ok tasks=90；soak-monitor 已采到新 pid/ready=true。
- 回滚：`deploy-artifacts/deploy-20261202-221743`（old-service/old-desktop/pin/data）。
- 后续：CI 等 latest green；T57 下一次真实任务 `/api/processes` 200；T54 soak 继续到明早；PENDING-FIXES「部署后待办」。
- 注意：`-IncludeRepoRoot` 会把仓库变只读（已恢复并改手册）；本地 gate 用 `./cmd/... ./internal/...`（data 收紧后 `./...` 不可遍历）。

## 2026-12-02 22:5x CPU 卡修订 + 部署链修复

- CPU 卡：主行「可调度 · 利用率」，次行「调度槽位 · 单核峰值 · 本机逻辑核 · 前台」+ 槽位 tooltip；JS 22 套 + harness 29/29 绿。
- 快捷方式只保留 task-arbiter；deploy 两个 bug 已修：pin reload 校验 PID 真变化、wails build 需提权（T60 后 data 不可遍历）。
- 服务 pid 11216（新 pin f8464e61）；桌面 pid 69708；CI #55–#58 success。
- 仍待：T57 下一次真实任务 `/api/processes` 200；T54 soak 继续；deploy ldflags/自动备份等 PENDING。

## 2026-12-02 23:4x 资源趋势 v2 上线

- 指标：GPU 每卡(利用率/显存/温度/功耗/频率)、磁盘读写、网络上下行、提交内存/页面文件、各盘可用；CSV v2 + metrics-v1.csv 兼容合并。
- UI：趋势卡「指标」勾选面板（localStorage 记忆）；单图多系列，绝对值按各自峰值缩放、悬停实际值。
- 部署：service+desktop 已更新（desktop sha 34031D8C）；验证采样行 net_rx/tx 等已有值。
- 待办：CPU 频率/温度（需驱动）、iGPU 指标、调度曲线（租约/待批准）可选下一批。

## 2026-12-03 00:0x 设备/历史拆分 + 历史分类上线

- 顶部 Tab 现为 6 个：总览/任务/排期/自动化/设备/历史。
- 历史审计分类 chips（任务/安全/备份与导出/规则与通知/设置/系统）+ 行内徽标；后端 audit kind 支持逗号多模式。
- 部署：service+desktop 已更新（desktop sha BB1FD32A）；Go/JS/harness/A-B 全绿。
- 待办无新增；分类映射如需调整改 AUDIT_CATEGORY_PATTERNS 即可。

## 2026-12-03 00:2x 设备页硬件明细上线

- 设备卡新增硬件明细：逐卡 GPU、各盘容量条、物理/提交内存、磁盘与网络实时速率、网络接口、电源电量条。
- 数据：GetState.devices（实时）+ 最新 metrics 采样点（60s）；明细失败不影响设备卡。
- 部署：desktop sha E8FCDCFC；harness t48 扩到 31 断言、全量 31/31。
- 注意：插入 CSS 需检查换行（曾因缺换行吞掉后续样式）。

## 2026-12-03 00:4x 设备明细并入对应模块

- 设备页布局：GPU/磁盘/内存/电源/网络的「说明 + 可视化明细」合并到同一模块内，不再有独立明细大区。
- deploy-elevated 预检前新增 harden-data-acl（解决 WAL/SHM 重建导致的 ACL 预检误报）。
- 部署：desktop sha 226DE2EC；harness t48 33 断言、全量 31/31。

## 2026-12-03 01:00 过夜任务提前执行

- 完成：T56/T63/T69/T74/T80/T81（清单/证据见 docs/OVERNIGHT-STATUS-20261203.md）。
- 发布物：dist/arbiter-0.0.1-dev-83f8148-win64.zip + .sha256 + dist/sbom.json；NSIS 在 cmd/desktop/build/bin。
- 真实旧 schema 备份恢复演练通过（需重启迁移）；drill 脚本已修 UTF-8/schema 两点。
- 阻塞：T55（需授权改计划任务）、T65（证书决策）、T66（停服务）、T73（桌面重启）。
- planctl 受 hard_stop 限制，state.json 已人工校正并备份。

## 2026-12-03 01:00 T73 完成 / 过夜收尾状态

- T73 已部署（CSP/外链/禁拖放/捏合缩放，desktop sha 63bdb38d），harness t73 8 断言、全量 32/32。
- 最终发布：commit 1abd954，zip sha256 506a8d33…，NSIS+SBOM；生产库外锚 total=21。
- 计划剩余：T54 soak（00:54 起 7h 连续监控）、T55/T65/T66（待用户授权）。
- 早报：docs/MORNING-REPORT-20261203.md；发布：docs/RELEASE-20261203.md；过夜状态：docs/OVERNIGHT-STATUS-20261203.md。

- 2026-12-03 08:20 自动收尾早报：docs/MORNING-REPORT-20261203.md（soak 结论见 docs/SOAK-ANALYSIS-20261203.md）


## 2026-12-03 第二轮通宵（P0–P2 + 运维优化）完成

- 计划：D:\AI\overnight-dev\plan.json（9 任务全部 done；简报/规格见 BRIEF.md/SPEC.md）。
- 发布：dist/arbiter-0.0.1-dev-59aa0b7-win64.zip（sha256 88793ef1…）+ NSIS + SBOM；
  部署 service pid 38248、desktop sha 0809F8A4；support bundle CLI 可用。
- 交付：通知审计/归属/去重、通知历史 UI/静音/关联、ADB 增强/可选准入、页面自检、
  渠道健康/dead-letter、support bundle、孤儿任务清理。
- 早报：docs/MORNING-REPORT-20261203.md（08:20 由后台收尾器自动更新最终 soak 结果）；
  soak 原始分析 docs/SOAK-ANALYSIS-20261203.md，监控/看门狗运行到约 08:27。
- 仍需用户：T55 v1 退役、T65 签名、T66 服务账号。

- 2026-12-03 08:20 自动收尾早报：docs/MORNING-REPORT-20261203.md（soak 结论见 docs/SOAK-ANALYSIS-20261203.md）

## 2026-12-03 09:00 谷时收工

- **上一张卡的两个 P1 已闭环**：部署在 12-02 15:17 跑通，Program Files 迁移也完成 ——
  `C:\Program Files\arbiter\arbiter.exe`（02:14:31）、pin sha256 `0809f8a4…`、服务 pid **38248**
  （uptime 6.8h）、`%LOCALAPPDATA%` 旧路径已不存在。
- 线上端点核过：`/api/devices`、`/api/cpu/placement`、`/api/audit`、`/api/metrics/history` 均 200；
  `/api/processes` 405（仅 POST，符合设计）。
- **soak 复核澄清**：handles 455→605 / 内存 38.5→60MB 是**头 1–2 小时预热**，之后 5 小时稳在
  handles 603–605、WS 57–60MB；PASS 成立，但报告只给 min/avg/max 会误导（已记 PENDING 建议加稳态段）。
- 未验证：U1 24h soak 只有 6.17h ｜ U2 analyzer 无稳态段 ｜ U3 ADB 无真机 ｜ U4 T73 视觉需目视 ｜
  U5 通知 dead-letter 未真发 ｜ U6 恢复旧备份须重启才迁移 ｜ U7 metrics 首采被 ACL 拒。
  清单在 `PROGRESS.md` 09:00 段。
- 仍待用户：T55 v1 退役、T65 签名、T66 服务账号。**本轮未动代码**，未暂停目标（无活动 goal）。

## 2026-12-03 10:35 T55 完成 / T65 待办

- v1 已退役归档：`D:\AI\task-arbiter-v1-archive-20261203`；计划任务 XML 备份在 deploy-artifacts。
- Arbiter-Health 已改 v2 watchdog；Arbiter-Deferred-Resume 已停用（v2 占位）。
- T65 用户暂无采购计划，保持未签名/待办。

## 2026-12-03 12:20 通知闭环 A/B/C 完成

- 完成：渠道连续失败告警（应用内，3 次/30min）、任务/规则通知 taskId/ruleId、普通
  release=failed 的 reportedFailure/lastResult + task_reported_failed、发起方反馈接口
  `GET /api/tasks/{id}/notify-feedback` + MCP `arbiter_task_feedback`、通知历史 taskId 过滤。
- 验证：全量 Go 测试、JS22、harness33、A-B 49/0、BOM/硬编码全绿。
- 部署：service pid 33640，桌面 pid 35896；发布包 `arbiter-0.0.1-dev-2b42025-win64.zip`
  （sha256 2cdba9f8…）。
- 24h soak：12:18 起（deploy-artifacts/soak-24h-20261203-121814），到点后跑 soak-analyze。
- 报告：docs/REPORT-20261203-NOTIFY-CLOSED-LOOP.md；矩阵：docs/NOTIFY-CHANNEL-MATRIX.md。

## 2026-12-03 13:45 失败任务重试闭环完成

- 后端 reset 接受 failed 或 done+reportedFailure；普通 done 仍 400；清 reportedFailure/lastResult；
- 桌面任务页新增失败任务表 + 一键重试（二次确认→App.ResetTask）；建任务表单暴露
  maxAttempts(1-5)/retryDelaySec(30-600)，默认不重试；中英 i18n。
- 验证：全量 Go、JS23、harness33、A-B49/0、BOM/硬编码全绿；生产冒烟 404/400/feedback 200。
- 部署：service pid 37932，桌面 sha B9A0B40A；发布包 `arbiter-0.0.1-dev-0eddb98-win64.zip`
  （sha256 789d55cf…）。
- 24h soak：13:43 起（deploy-artifacts/soak-24h-20261203-134320）。
- 报告：docs/REPORT-20261203-FAILED-RETRY.md。

## 2026-12-03 14:00 谷时收工（含一处 P0 已处置）

- **P0 已修（重要）**：T55 整目录归档把 `D:\AI\task-arbiter\wrap-task.ps1` +
  `scripts\report-process-tree.ps1` 一起搬走了，而 11 条 `E:\tools\bgi-scan\launch\*.vbs` 硬编码调用它
  → 任务会静默不执行（`wrap-20261203.log` 停在 09:10:13，下一批 18:00 后）。已从
  `D:\AI\task-arbiter-v1-archive-20261203` **原样复制回**，`bom-guard.ps1` 两文件 exit 0。
  **长期方案未定**（保留原位 / junction / 改 11 条 VBS），见 PENDING。
- **U1 桌面端落后一个构建**：构建 13:43:08 sha `2A0098CD`（22,731,776 B）未部署；安装位与 pin 仍是
  12:18 的 `B9A0B40A`（22,725,120 B）→ 失败任务 UI/一键重试桌面看不到。谷时 `deploy.ps1` 只换桌面即可。
- **U2 24h soak 13:43 才重启**（约 17 分钟），明天 13:43 后再看；期间勿重启服务。
- 其他未验：U3 重试闭环无真实 failed 实例（生产 104 任务 / failed=0）、U4 通知 dead-letter 未真发、
  U5 `index.html` 头部泄漏修复未目视、U6 wrap 日志中文乱码。清单见 `PROGRESS.md` 14:00 段。
- 已关闭：T66（用户确认单用户保持 LocalSystem）；T65 无采购计划。
- **本轮未改代码**（P0 是还原文物），未暂停目标（无活动 goal）。

## 2026-12-03 17:35 路径债责任归属

- **负责人：lead（task-arbiter 维护者）**；合规层只负责编码/质量门禁，不负责路径改造。
- 当前：`D:\AI\task-arbiter\wrap-task.ps1` 已恢复（18333 B，sha 92A2495…，PS5 parser 0），
  14 个 VBS 可解析；**未修改 E:\tools\bgi-scan**（合规硬约束）。
- **A 已完成（2026-12-03 18:05）**：14 个 launch VBS 迁 `E:\tools\bgi-scan\arbiter-client`；
  8 个关联脚本（daily-audit/enforce/m7a/wuwa/zzz）改为相对路径；v1 目录归档，
  活跃引用=0；VBS UTF-16+BOM、客户端 PS1 BOM/Parser/ bom-guard 全过；见 docs/PATH-DEBT.md。
- 详情/验收/回滚：`.handoff/20261203-173500-path-debt-ownership.md`

## 2026-12-03 18:15 Round5 收口完成

- 路径债：14 VBS + 8 脚本迁 `E:\tools\bgi-scan\arbiter-client`，v1 归档，活跃引用=0；
- 部署硬化（sha/UI 断言、.bak 保留 5）、restore 自动迁移、metrics 重试、daily-health、
  soak 稳态、wrap 日志编码、真实失败链路、全部任务 UI 均完成；
- 服务 pid 4136；桌面 sha FC375189（含 foldAllTasks）；发布包
  `arbiter-0.0.1-dev-6a6aa8a-win64.zip` sha256 f27ddd55…；24h soak 18:13 起；
- 报告：docs/REPORT-20261203-ROUND5.md；路径债：docs/PATH-DEBT.md。
- 2026-12-03 18:47 ADB 真机验证：MuMu 16384 在线，`/api/devices.adb.ok=true`，识别包名/Activity
  （签到工具；游戏映射待游戏前台时复验）；未干扰运行中的 Signin-Evening 租约。

## 最近交接卡（2026-12-04）

- `.handoff/20261204-010000-external-adoption-overnight.md` — Round6 外部自动化纳管（P0 完成，Lumine2 仅 dry-run）

## 最近交接卡（2026-12-04 08:35）

- `.handoff/20261204-083500-foreground-handoff.md` — 真实前台 provider/takeover/handoff（代码完成，待部署）

## 2026-12-04 09:00 谷时收工

- 一夜七轮收口：路径债迁移（14 VBS + 8 脚本 → `arbiter-client`，v1 归档、引用=0）、部署硬化（SHA256/UI 断言、
  `.bak` 保留 5）、restore 自动迁移、metrics 重试、daily-health、soak 稳态段、wrap 日志编码、真实失败链路、
  Round6 外部纳管（`arbiter-run`/`arbiter-adopt`/Job Object）、Round7 竞态修复、**前台 Session1 provider +
  takeover/handoff**（08:42 部署后实机验证：409 code、takeover 200、handoff `leases=1`、adopt 自动 release）。
- 旧账已结：桌面端 `996C898C`=pin；部署备份 5 份 108 MB；wrap 日志中文正常；路径债按选项③落地。
- **新发现 P1：延期队列只写不读** —— `deferred\` 今天 4 条（`社区签到-0705` 07:05 / `Civitai 每日Buzz` 08:05 /
  `Daily-Community-Watch` 08:50 / `CStation-Post` 09:00）**全部没跑**；消费方 `obsolete-deferred.vbs`
  明写「It does nothing」，`daily-health` 也不看该目录。三条修法见 `docs/PENDING-FIXES.md` 09:00 段。
- 观察：`network` cap=1 / `cpu` cap=2，一条 ZZZ manual 租约占满四类资源，导致上面三条被拒 —— 容量配置需复盘。
- 未验证：U1 24h soak 三次被部署重置（从未满 24h）｜U2 Lumine2 `-Execute` 未实现（仅 dry-run）｜
  U3 ADB 游戏映射待前台复验｜U4 overrun 180min 回收只有单测｜U5 `release` 越权只审计不拦截。
  清单在 `PROGRESS.md` 09:00 段。
- **本轮未改代码**，未暂停目标（无活动 goal）。
## 最近交接卡（2026-12-04 14:00）

- `.handoff/20261204-135500-security-roadmap.md` — 安全/观察/B 线统一落实计划（含自动检查点协议）
- `.handoff/20261204-140000-reply-to-game-automation-dispatch.md` — 给游戏自动化调度的回信（5 行回执）
- 自动检查点：`schedule-04e0088c-15ad-42be-b23b-5c2a8e142398`，每日 00:05/12:05/18:05，首次 18:05。
## 最近交接卡（2026-12-04 14:10）

- `.handoff/20261204-141000-reply-strata-migration.md` — 接受复核：Strata 切矩阵 on 前挪到周一 08:40；新增 L6 迁移预检
- 回滚：矩阵仍 shadow；`ARBITER_APPROVAL_MATRIX=off`

## 2026-12-04 14:00 谷时收工

- 本窗口做的是批准/准入语义：`decideApproval` 统一判定（前台 preapproved 在保留时段改回 pending）、
  decision 元数据 + `approvalScope` 绑 `scheduleRevision`（时间表变了旧批准失效）、presence/impact 影子、
  软信任 warning、MCP 建任务去掉 manual/preapproved；三层矩阵 **shadow** 部署；`wrap-task` 改 fail-closed。
- 线上：服务 pid 36644（12:43 起）；当天三次部署 40532 → 39812 → 36644；桌面端未换（这批无前端 diff，正常）。
- **P1 延续**：`deferred\` 仍 4 条、仍无消费端（`obsolete-deferred.vbs` 空转）——已写进 L6 门禁条款但**未修**。
- 未验证：U1 deferred 无消费端 ｜ U2 acquire 侧 shadow 未落盘（G2 无从判定）｜ U3 矩阵仍 shadow/STRICT 关
  ｜ U4 `wrap-task` fail-closed 自 12:00 起零真实执行（今天 11 次全在 09:10 前）｜
  U5 24h soak 又作废（64 采样 5 个 pid，5.25h 重启 4 次）｜ U6 自动检查点 18:05 首跑未验。
  清单在 `PROGRESS.md` 14:00 段。
- **本轮未改代码**，未暂停目标（无活动 goal）。
## 最近交接卡（2026-12-04 16:28）

- `.handoff/20261204-162800-ack-strata-receipt.md` — 确认 Strata 周日 08:40 迁移；deferred 无消费者列为 G1.5 阻塞
## 最近交接卡（2026-12-04 18:10）

- `.handoff/20261204-181000-s1-security-approval.md` — S1：approve 桌面化、MCP 移除 approve、manual/preapproved 可信来源、takeover targetPid 强制
## 最近交接卡（2026-12-04 19:15）

- `.handoff/20261204-191500-runtime-batch-lease-interface.md` — runtime batch 一 batch 一 lease 接口方案（只读设计，未改生产）
## 最近交接卡（2026-12-04 21:15）

- `.handoff/20261204-211500-runtime-batch-lease-implemented.md` — CARD-3 runtime batch lease 已实现（一 batch 一 lease、batchId 幂等、批准状态/审计；未部署）
## 最近交接卡（2026-12-04 21:45）

- `.handoff/20261204-214500-approval-ui-layout.md` — 批准时长下拉/后端TTL + 总览顺序/指标面板调整（待桌面重建）

## 最近交接卡（2026-12-04 22:35）

- `.handoff/20261204-223500-deploy-task-security-note.md` — **ArbiterDeploy 最高权限免 UAC 部署任务**现状、风险、删除命令、发布前复核

## 最近交接卡（2026-12-04 22:50）

- `.handoff/20261204-225000-card8-strata-weekly-registry.md` — CARD-8 Strata-Weekly registry 资源声明修正（无 gpu，未重启）

## 夜间计划（2026-12-05 00:05 起）

- `.handoff/20261204-230500-ui-night-plan.md` — 总览拆卡/日期优先/日历 Phase1-2，按 00:05 检查点推进
## 派发卡（2026-12-04 23:35）

- `.handoff/dispatch-20261204/modules/CARD-9-calendar-date-events.md` — Phase 2 日历按日期事件/月视图，跨 core+calendar API+前端；单 writer 串行 + fresh verifier
## 最近交接卡（2026-12-05 00:05）

- `.handoff/20261205-000500-card13-runtime-batch-registry.md` — CARD-13 Runtime-Batch registry 预批准；非桌面 create approved，lease-56f06eb7；未重启；batchId 待服务升级

## 维护窗口完成（2026-12-05 00:18）

- 用户批准重启；服务重建/重启 oldPid=32128 → newPid=36352，桌面 hash `953aada9...`。
- live 日期 API、Runtime-Batch batchId lease 均已验证；Phase 2 不再 blocked。详见 `.handoff/20261204-230500-ui-night-plan.md`。

## 最近交接卡（2026-12-05 10:25）

- `.handoff/20261205-102500-registry-mode-p0.md` — registry mode 字段 P0 已实现，待维护窗口部署；P1 实际归因待契约
## 最近交接卡（2026-12-05 10:40）

- `.handoff/20261205-104000-registry-mode-deploy-receipt.md` — registry mode P0/P1 已部署（commit 9294bc8，pid 6052，43/43 mode 键）；数据迁移待调度侧
## 最近交接卡（2026-12-05 12:00）

- `.handoff/20261205-120000-health-commit-buildinfo-receipt.md` — deploy-elevated 已注入 buildinfo；临时 CLI 验证 commit=ac779da；live 待下次部署
## 最近交接卡（2026-12-05 12:10）

- `.handoff/20261205-121000-q1q2-audit-review.md` — Q1/Q2 实测复核：Q2 静态基本解决，Q1 未闭合；Lumine2 缺映射；health.commit 待部署
## 最近交接卡（2026-12-05 12:20）

- `.handoff/20261205-122000-card8-signin-no-retry.md` — 卡8 签到被拒/无重试：acquire 四层补 signin 豁免；测试过，待维护窗口部署
## 最近交接卡（2026-12-05 13:05）

- `.handoff/20261205-130500-card9-overcommit-observability.md` — 卡9：state.slots/超占审计/attempts/清理探针；arbiter 未部署 slots
## 最近交接卡（2026-12-05 13:50）

- `.handoff/20261205-135000-network-weight.md` — network 权重制：重 0.9/轻 0.01，409 带持有者+ETA；待维护窗口部署
## 最近交接卡（2026-12-05 14:10）

- `.handoff/20261205-141000-network-slot-phase123.md` — network class/速率预算/CPU短任务/slots 明细；未部署
## 最近交接卡（2026-12-05 14:40）

- `.handoff/20261205-144000-network-speedtest-yield-deploy.md` — 测速+优先级yield 已部署；实测25.7Mbps/预算2572；两路stream通过
## 自动检查点（2026-12-05 18:05）

- live：pid 40884，commit `2281e51`，mode=reserved，leases=0，pending=0。
- network 测速 v3：日校准 + 小时健康检查；当前国内镜像 WAF 418，自动 fallback 到 Cloudflare；国内恢复后小时健康检查会自动补跑校准切回国内。
- 本轮只做构建/定向测试收口，无代码改动、无服务重启。
- roadmap 下一项 U1–U5 grant 尚未开始；弹性租约/resize 方案待用户确认范围（GPU 只做峰值申报，不承诺运行中动态 resize）。
## 最近交接卡（2026-12-05 19:20）

- `.handoff/20261205-192000-gpu-resource-integrity-plan.md` — GPU 不做动态 resize；R0 审计下个维护窗口，R1 峰值准入排 U/S 之后
## 最近交接卡（2026-12-05 19:40）

- `.handoff/20261205-194000-u-grant-implemented.md` — U1–U5 grant 已实现/测试，未部署
## 最近交接卡（2026-12-05 20:00）

- `.handoff/20261205-200000-mobile-pwa-plan.md` — 手机端现状/方案：轻量 PWA + Tailscale HTTPS + 手机配对会话，审批/日程编辑
## 最近交接卡（2026-12-05 20:15）

- `.handoff/20261205-201500-matrix-v2-mobile-m0.md` — 矩阵 v2 结构 + 手机 M0 静态页，未部署；M1 配对/审批下一步
## 最近交接卡（2026-12-05 21:25）

- `.handoff/20261205-212500-mobile-mvp-deployed.md` — 手机端安全 MVP 已合并/部署；Tailscale Serve 待管理台启用

## 2026-12-07 09:00 周末收工（自治循环三天后）

- 三天 **127 个提交**，自动检查点按 00:05/12:05/18:05 在跑，`T0–T8 全部完成`（HEAD `0cca82d`）；
  逐轮记账见 `.handoff/AUTONOMY-DIGEST.md`。
- 主线：network 权重制/测速 v3、签到豁免、**executionToken**（5 分钟一次性、verify 单次消费、
  缺 token 403 `execution_required`、重放 403 `execution_invalid`）、clone `explicit` claim、
  U1–U5 grant + 桌面签发 UI、`GET /api/access` 契约、Office 域 e2e（pptx 36117 B）、音频域 8792 接通、手机端 MVP。
- **本轮修：源码/线上漂移** —— `/api/access` 代码已部署且测试绿，但源码一直没提交（部署用脏树构建）；
  已补提交 `fix(access): …`，并把 6 张积压交接卡入库。`deploy-elevated.ps1.bak-*` 不入库。
- 线上实测：`/api/access` 200（`canRun=true`、`freeUntil=19:00`）、`/api/health` commit `9cef3c4` pid 56372、
  桌面 pin `AB03253B`。
- 未验证：U1 补提交代码未经本窗口编译 ｜ U2 **T4 音频独立 e2e 未做**（T3 只凭音频域自测）｜
  U3 soak 停摆两天（12-05 08:39 后无采样）｜ U4 延期队列仍无自动重试（只是成功时清旧记录）｜
  U5 音频 MCP 参数未重载验证 ｜ U6 **175 个提交未 push**。清单在 `PROGRESS.md` 09:00 段。
- **没有暂停目标**（无活动 goal）。

## 2026-12-07 14:00 谷时收工

- 本窗口 3 个提交：`5bef148`（**access 语义修正**：只有 `canRun=false` 才返回 effective reserved，
  free 覆盖保留段时 `currentReserved=null`）、`0542926`（中午检查点）、`3c04208`（微信云总结显式闸 + 测试）。
- 线上：服务 commit `3c04208`、pid 44988（13:00 重建）；`/api/access` 实测 `canRun=false` / `reason=reserved` /
  `currentReserved=白天与晚上保留 09:00-24:00` / `freeUntil=19:00`，语义符合约定。
  桌面端未重建（两批都无前端 diff），安装位 `AB03253B` = pin。
- **更正一条昨天的判断**：`soak-24h-20261204-084244` 是 **288 采样 / 24.03h / health 失败 0**，看门狗按截止时间正常退出，
  **不是「停摆」**；但 24h 内 **13 个 pid**，只能主张「24h 内无 health 失败」，不能主张「连续 24h 稳定」。
- 未验证：U1 `fix(access)` 无测试覆盖 ｜ U2 T4 音频独立 e2e 仍未做 ｜ U3 soak 13 个 pid 无法证明连续稳定 ｜
  U4 微信云总结闸只验单测 ｜ U5 **180 个提交未 push** ｜ U6 部署脚本 `.bak` 未入 `.gitignore`。
  清单在 `PROGRESS.md` 14:00 段。
- **本轮未改代码**，未暂停目标（无活动 goal）。

## 2026-12-08 09:00 谷时收工

- 这一夜 15 个提交：**access 语义三轮收敛**（不可运行时 `freeUntil` 置空 → 取当前有效 free 窗口 →
  新增 `freeWindows`/`reservedWindows` 先裁决再合并）、**桌面一次性状态覆盖**（`/api/status-overrides`，
  只影响新 acquire、不打断运行中 lease）、**通知配额与渠道**（Server酱每天 5 条持久配额 + SMTP 邮件兜底 +
  QQ 官方机器人 Bot API v2）。
- 线上：服务 `606e5fd`、pid 56116（08:12 起）；`/api/access` 与 `/api/status-overrides` 均 200；
  桌面端 08:11 已替换（sha `3B24D216` = pin）。
- 上次 U1 已结：`access_test.go` 现有 3 条，含 `TestAccessFreePriorityOverridesReserved`。
- 未验证：U1 **QQ 机器人未真发**（要用户凭据/openid）｜ U2 **延期队列仍无消费者，且本次 `reason` 是空串**
  （`Wuwa-Probe-TunerProbeTask` 22:43）｜ U3 每日摘要生成器未实现 ｜ U4 soak 自 12-04 后无新一轮 ｜
  U5 access 缺 `free`/`reserved`/`override` 组合测试 ｜ U6 **198 个提交未 push**。
  清单在 `PROGRESS.md` 09:00 段。
- 本轮未改代码；未暂停目标（无活动 goal）。
## 最近交接卡（2026-12-08 12:50）

- .handoff/20261208-125000-notify-channels.md — 通知渠道变更与现状：Server酱关闭、WxPusher 启用（warn，muteAll）、无 SMTP/QQ 渠道；AppToken 加密位置与验证结果

## 2026-12-08 14:00 谷时收工

- 本窗口 5 个提交：新增 **WxPusher 免费个人微信渠道**（`826bbc5`，含 provider 123 行 + 单测 69 行 + 桌面渠道类型），
  12:15 部署完成；其余为部署记录/检查点/通知现状卡（纯文档）。
- 线上：服务 `826bbc5`、pid 23180（12:15 起）；桌面 12:15:04 已替换（sha `17A8D857` = pin）；
  `/api/state` pending 0 / leases 0 / 任务总数 386。
- **通知渠道现状**（见 12:50 卡）：Server酱 `serverchan-legacy` 关闭、WxPusher `ch-2b81d369` 启用
  （`warn`、`muteAll=true`）；当前无 SMTP / PushPlus / QQ 渠道。**直连 WxPusher 已验证**（`code=1000`、
  `success=true`、UID 匹配 `reject=false`、手机 App 已订阅）。
- 未验证：U1 **arbiter 内部走分发没验过**——渠道「测试」必须桌面身份，**模型不能代点，需用户点一次**；
  U2 **延期队列仍未修**（同一文件 22:43 起原封不动、`reason` 空串、无消费端）｜ U3 QQ 仍未创建/真发 ｜
  U4 每日摘要生成器未实现 ｜ U5 soak 自 12-04 后无新一轮 ｜ U6 `task-15273590` 12:19 批准后仍 approved、
  无租约无结果 ｜ U7 **204 个提交未 push**。清单在 `PROGRESS.md` 14:00 段。
- 本轮未改代码；未暂停目标（无活动 goal）。

## 2026-12-09 09:00 谷时收工（安静一夜）

- 只有 2 个检查点提交（12-08 18:05、12-09 00:05），**无代码/无部署/无验证动作**；
  服务自 12-08 12:15 起未重启（uptime ≈20.7h）；工作树只有部署脚本 `.bak` 未跟踪。
- 两轮检查点都按新口径用 `canRun` 判定（`canRun=true`、`currentReserved` 空、lease=0、pending=0），这点对了。
- **但发现一个盲区**：检查点记「无 ready 任务」并空转，`task-15273590` 却已批准 **21 小时**没人 acquire
  （`approvedAt=12-08 12:19:24`、`lastResult` 空）。需明确 approved 未执行算不算 ready。
- 承接项原样：延期队列（12-07 22:43 起挂 **36h**、`reason` 空串、无消费端）｜ 通知内部分发仍需用户点桌面「测试」
  ｜ QQ 未建渠道 ｜ 每日摘要生成器未实现 ｜ soak 自 12-04 无新一轮 ｜ **207 个提交未 push**。
- 观察：当前 1 个正常租约 `CStation-Post`（09:00:03 起、cpu+network）在跑，调度链路本身是通的。
- 本轮未改代码；未暂停目标（无活动 goal）。

## 2026-12-09 14:00 谷时收工

- 本窗口 6 个提交，核心是 **notify relay**（`248af02`）：别的域通过 arbiter 代发，独立 token/限流/去重，
  **渠道凭据不出服务端**；顺带修三处缺陷（去重只在发送成功后记账、策略跳过改 200 `skipped`、跳过原因优先级），
  并把 `ProgramData` ACL 从 `BUILTIN\Users` 收紧到具体用户（`3292e0e`）。
- 渠道收敛：`serverchan-legacy` **已从配置删除**，`notifyChannels` 只剩 WxPusher `ch-2b81d369`（`warn`、`muteAll`）。
- live 验证：服务 `3292e0e`、pid 5192；info → **200 skipped**、无/错 token → **401**；
  `notify.py --test` / `run-report -DryRun` / `notify-run failed` 三条均 exit 0；`icacls` 里 `BUILTIN\Users` 命中 0。
- **U1 安全未完成**：Server酱旧 SendKey（`48U1` 结尾）**尚未吊销**，要用户扫码登录 `sct.ftqq.com` 重置/删除；
  完成前不要把旧 key 当已失效。
- 其他未验证：U2 bgi-scan 调用方仍把 200 `skipped` 当失败 ｜ U3 relay 限流/去重是内存态 ｜
  U4 ACL 按「活动控制台用户」算，换用户需重算 ｜ U5 其他域 relay token 尚未发放 ｜
  U6 `task-15273590` 挂 26h 仍 approved ｜ U7 延期队列挂 40h ｜ U8 soak 无新一轮 / **214 个提交未 push**。
  清单在 `PROGRESS.md` 14:00 段。
- 本轮未改代码（另把三张 relay 回执卡入库）；未暂停目标（无活动 goal）。

## 2026-12-10 09:00 谷时收工

- 夜间 6 个提交（19:29–21:06），主线是把 **A/B 门禁修成本机可跑**：`ab-run.vbs` 修日志回退、
  显式 `ARBITER_V1_DIR`；`ab_compare.py` 改用 v2 桌面 capability + 自动发现 v1 归档；记录一次 A/B green。
- **服务没动**：`/api/health` 仍 `3292e0e`、pid 5192、uptime ≈20.6h（夜间无部署）。
- **工作树里有并发会话在写 relay 聚合**（08:52 派发卡、08:58 仍在改 `notify_relay.go`、
  新增 `relay_aggregate.go`/测试）——**本轮有意不动**，等它自己提交。
- 核实：`data\lan-token.txt` **未被跟踪**（`.gitignore:34` 忽略 `data/`，`git check-ignore` 命中），
  推 221 个提交不会带上它。
- **A/B 新脚本还没被计划任务跑过**：`Arbiter-AB-Daily` 上次 12-09 13:20（旧脚本 result 0），
  修正提交在 19:29 之后；下一次 **12-10 13:20** 才是首次。
- 其他未验证：U3 Server酱旧 SendKey 仍未吊销（需用户扫码）｜U4 relay token 未发给其他域｜
  U5 `task-15273590` 挂 **45h** 仍 approved｜U6 延期队列挂 **62h**｜U7 **221 个提交未 push**｜
  U8 soak 无新一轮。清单在 `PROGRESS.md` 09:00 段。
- 本轮未改代码；未暂停目标（无活动 goal）。

## 2026-12-10 14:00 谷时收工

- 上午两件遗留都结了：**A/B 新脚本首跑通过**（`Arbiter-AB-Daily` 12-10 13:20:01、`LastTaskResult=0`）；
  **relay 聚合已提交并部署**（`bae6540` + `9bd7761`，回执 `.handoff/20261210-090500-receipt-arbiter-notify-aggregation.md`）。
- 聚合行为：`taskId` 优先/标题兜底、30 分钟窗口内首条发送后续 folded、到期补发摘要、保留 `sent/skipped/failed`。
- **新问题（P1）：13:10 有一次没记录的重启 + 库清理** —— `deploy-elevated.log` 最后是 12:05:12（pid 55136），
  当前 pid **36368**；同分钟出现 `.handoff\arbiter.db.bak-clear-wechat-20261210-131000`（958 KB），
  无提交、无操作日志。需查清谁执行、清了什么。
- **风险**：那份生产库备份放在 **git 跟踪目录 `.handoff/`** 下（`.gitignore` 只忽略 `data/`）；
  本轮**没有 add 它**，建议移到 `deploy-artifacts/` 或加 `*.db.bak*` 忽略。
- 未验证：U3 relay 聚合无真实渠道 E2E｜U4 `notify.py` 未传 `taskId`（标题兜底可能误合并）｜
  U5 聚合状态仅内存｜U6 回执里线上 state 已过期（以 deploy log/health 为准）｜
  U7 **Server酱旧 SendKey 仍未吊销（需用户扫码）**｜U8 `task-15273590` 挂 ~50h｜U9 延期队列挂 62h+｜
  U10 **224 个提交未 push** / soak 无新一轮。清单在 `PROGRESS.md` 14:00 段。
- 本轮未改代码（提交了三份聚合派发/回执卡）；未暂停目标（无活动 goal）。

## 2026-12-11 09:00 谷时收工（安静一夜）

- 只有 2 个检查点提交（12-10 18:05、12-11 00:05），**无代码、无部署**；服务仍 `bae6540`、
  pid **36368**、uptime ≈19.8h（自 12-10 13:12 起）。
- **补记一条之前缺的记录**：12-10 13:10 那次重启 + 库改动，目的已由检查点确认是
  **清 legacy 微信渠道 URL**（18:05「已清且重启后未复活」、00:05「仍为空，仅 WxPusher；方糖未复活」）。
  但仍缺「谁执行、改了哪几行」的正式记录；且 digest 与 deploy log 仍写 `pid 55136`（当前 36368）。
- **新发现：research 两套真相** —— `/api/state.research` = **null**，而 `.handoff/autonomy-state.json` 里
  `lastAt=12-06T21:45 / nextAt=12-09T18:05` + 3 条 topics；检查点按后者判「逾期」，已连续 3 轮只写「下一轮补」。
- 其他未验证：U1 13:10 无正式记录｜U2 research 真相源待定｜U3 research 逾期未补｜
  U4 Wuwa 真机未毕业分类待谷时｜U5 生产库备份仍在 `.handoff/`（跟踪目录）｜
  U6 **SendKey 仍未吊销（需用户扫码）**｜U7 `task-15273590` 挂 ~69h｜U8 延期队列挂 ~82h｜
  U9 **227 个提交未 push** / soak 无新一轮。清单在 `PROGRESS.md` 09:00 段。
- 本轮未改代码；未暂停目标（无活动 goal）。

## 2026-12-11 14:00 谷时收工

- 本窗口 8 个提交：桌面托盘/双击/toast 打开主窗口修复（`f812e73` `a284fb1`，桌面 12:44 已替换，
  sha `5aa7dfc9` = pin）+ **本地模型资源管理 Phase01**（`df070cd` `eece0ec` `154a37a`）。
- 本地模型（LLM）：`internal/modelcatalog` + `config/local-models/` 5 条 + 6 个 API
  （`GET /api/local-models`、`preflight`/`adopt`/`release`/`start`/`stop`）；**独占 GPU 准入**（headroom 0.5）、
  同端口互斥。媒体线只有清单与只读 `GET /api/media-models`（18 个模型），不接运行时。
- 线上：`154a37a`、pid 52532（13:33 起）；`GET /api/local-models` 200（3,344 B）；部署与 HEAD 差 2 个
  （文档+测试，无代码差异）。
- **实测（验收文档）**：手动启动 Basalt 262K → `adopt` 写 task/lease → `release` 移除；
  19.56GB 可用时 262K/128K `fit=false`、小模型 4.2GB `fit=true`；无 grant 调 `start` → **403 `desktop_grant_required`**。
- 未验证：U1 **`grant+start` 无真实大模型 E2E**（18–22GB 要占满显存）｜U2 `stop --stopProcess=true` 未实测｜
  U3 `vramPeakGB` 待校准｜U4 托盘/ toast 未真机点（需用户）｜U5 **research 逾期 ~2.2 天（第 4 轮）**｜
  U6 research 两套真相｜U7 生产库备份在 `.handoff/`｜U8 **SendKey 仍未吊销（需用户）**｜
  U9 `task-15273590` 挂 ~73h / 延期队列 ~86h｜U10 **236 个提交未 push** / soak 无新一轮。
  清单在 `PROGRESS.md` 14:00 段。
- 本轮未改代码；未暂停目标（无活动 goal）。

## 2026-12-14 09:00 周末收工（197 个提交）

- 12-11 14:00 → 12-14 09:00 共 **197 个提交**（12-12 单日 114），221 文件 +7,604/−847。
  主线：自治检查点 49、lint/质量整改 45、质量文档 18、安全修复 8、本地模型 6、日历 5。
- **质量门禁交付**（`.handoff/20261212-143000-quality-gate-delivery.md`）：golangci-lint 全量 699、
  相对 origin 新增 60 → triage 后 **45 条 P2/P3 进台账** `docs/LINT-TRIAGE-20261212.md`；P1 修
  （errcheck 3、errorlint 2、权限 0750/0600、带理由 `//nolint:gosec`）；新增 3 个共享 skill
  （`quality-gate-triage` / `legacy-project-remediation` / `new-project-delivery`，check-skill 全 PASS）；
  CI 去重 gosec（`c31c3ac`）；部署 `63c1362` / `505a83b`。
- **前台锁屏修复**（`8f81a5c`）经 fresh 只读复查**通过无 P0/P1**，reviewer 用 `go test -overlay` 做了
  四组正反例并补 2 条 acquire 级测试（`.handoff/20261213-1445-复查-前台锁屏修复.md`）。
- 线上：`/api/health` → **`4e856ea`**、pid 3408（08:58 重启）；桌面 12-12 20:48、sha `6398f4c6` = pin。
- **两笔旧账已结**：① **未 push = 0**（HEAD == origin/main，之前累计 236）；② `.handoff/` 里的生产库备份已移走。
- 未验证：U1 **HANDOFF/PROGRESS 落后三天**（本轮已补）｜U2 45 条 lint 债未 triage｜
  U3 3 个新 skill 只在 arbiter 试点、未在别的项目实跑｜U4 **daily digest 修复（`4e856ea`）明早 08:30 才验**｜
  U5 `grant+start` 大模型 E2E 仍未做｜U6 前台锁屏 P2-4/P2-5 未改｜U7 research 逾期 ~4.6 天 + 两套真相｜
  U8 延期队列挂 ~6.4 天｜U9 `task-15273590` 挂 ~141h｜U10 **SendKey 仍未吊销（需用户）**｜U11 soak 无新一轮。
  清单在 `PROGRESS.md` 09:00 段。
- 本轮未改代码；未暂停目标（无活动 goal）。

## 2026-12-14 14:00 谷时收工

- 本窗口 8 个提交：**T7 RAR 调研完成**（`e779f4e`，账本 `nextAt` 推到 12-17 12:05；上一轮的 research 逾期已解）+
  lease 生命周期清理（`b012287` 过期租约持有者已死即释放，09:54 已部署；
  `4285c72`/`51208bb` model-safe cleanup + **默认 dry-run**、`0155954` `lease_expired` 只进应用内，**未部署**）。
- **服务落后 7 个提交**：`/api/health` 是 `b012287`（pid 32172，09:54 起），HEAD 是 `0155954`（13:08）；
  `b012287..HEAD` 18 文件 +497/−210。谷时部署后要验 dry-run 不真删、死持有者释放、通知分层。
- **digest 实测**：`daily-digest.state.json` → `lastDigestAt=2026-12-14T14:00:14`（真跑过）；`jsonl` 0 字节
  （无失败事件）→ 聚合/去重/重启不丢**还没有样本可验**。
- 未 push = **0**。
- 未验证：U1 **服务落后 7 提交**（含安全向 dry-run 默认）｜U2 cleanup/dead-holder 只有单测｜
  U3 digest 聚合/去重/重启不丢未验｜U4 research 两套真相（`/api/state.research` 仍 null）｜
  U5 45 条 lint 债｜U6 真实大模型 `grant+start` 未跑｜U7 延期队列 ~7 天 / `task-15273590` ~148h｜
  U8 **SendKey 仍未吊销（需用户）**｜U9 soak 无新一轮。清单在 `PROGRESS.md` 14:00 段。
- 本轮未改代码；未暂停目标（无活动 goal）。

## 2026-12-15 09:00 谷时收工

- 昨天欠的 7 个提交**已部署**：账本 00:15「全量测试/only-new 通过，部署 `5b67016`；**cleanup 预览 matched 5，
  37 个 approved 未删**；health ok」；`c9ffba1`（03:13）加 `ReapDeadHolders`，**实测** `lease-6c3b1494`
  03:14:25 被 `lease_reaped_dead_holder` 回收、`task-bf4315a5` 转 failed、leases=0（回执
  `.handoff/20261215-0315-回执-arbiter-dead-holder-lease.md`）。
- 线上：`/api/health` → `c9ffba1`、pid 18988（03:13 起，uptime ≈5.8h）；未 push = **0**。
- **A-1 架构报告**已落盘：`.handoff/20261215-a1-arbiter-arch-report.md`（468 行），按约定等 Codex 独立审查，
  双方报告齐前不改 Arbiter 代码。
- **digest**：`lastDigestAt=09:00:25`；`daily-digest.jsonl` 现有 1 条 `CStation-Post` 失败（09:00:44，晚于本次 digest）。
- **真实失败**：`CStation-Post` 今天 09:00:03 起跑、09:00:44 **exit 1**（40.4s，result=failed）——原因在
  `D:\qwen-image-2.1\C站发图.ps1` 侧，待查。
- 未验证：U1 **37 个 approved 任务未清理**（cleanup 是 dry-run；`task-15273590` 在内）｜U2 digest 聚合仍只有 1 条样本｜
  U3 `CStation-Post` exit 1 原因未查｜U4 延期队列 2 条（新增 `Wuwa-Weekly-Garden` 02:26）仍无消费端｜
  U5 A-1 报告待 Codex 回｜U6 research 两套真相｜U7 45 条 lint 债 / `grant+start` 未跑｜
  U8 **SendKey 仍未吊销（需用户）**｜U9 soak 无新一轮。清单在 `PROGRESS.md` 09:00 段。
- 本轮未改代码；未暂停目标（无活动 goal）。

## 2026-12-15 14:00 谷时收工

- 本窗口只有 1 个提交（12:05 检查点），服务没重启（仍 `c9ffba1`、pid 18988、uptime ≈10.8h）、未 push = 0。
- **卡在等用户批准**：A-1 报告已交；GPT/Codex R1 审查到 OUTBOX（**25 项，P0=0 / P1=14 / P2=11**）；
  **验证计划 `awaiting_user_approval`（未授权实现）**；当前 reserved/canRun=false，未改码未部署；
  建议先 **R1-02 / R1-01**。按约定「双方报告齐前不改 Arbiter 代码」。
- digest 13:59 再跑，`daily-digest.jsonl` 被清空 → 早上 `CStation-Post` 失败事件已被消费并裁剪
  （「发送成功后才消费」路径通）；仍只有 1 条样本。
- 延期队列 **2 → 1**：`Wuwa-Weekly-Garden`（02:26 被拒）已于 **09:57 成功**（exit 0、2815.9s）并清掉记录；
  老 12-07 那条还在。
- **approved 任务 38 个**仍挂着（早上 37）；leases=1（正常任务）。
- 未验证：U1 **验证计划等用户批准（阻塞）**｜U2 digest 多事件聚合未验｜U3 `CStation-Post` exit 1 仍未查
  （事件已被清，只剩 wrap 日志）｜U4 38 个 approved｜U5 延期 1 条无消费端｜U6 research 两套真相｜
  U7 45 条 lint 债 / `grant+start`｜U8 **SendKey 仍未吊销（需用户）**｜U9 soak 无新一轮。
  清单在 `PROGRESS.md` 14:00 段。
- 本轮未改代码；未暂停目标（无活动 goal）。

## 2026-12-16 09:00 谷时收工

- **验证计划已放行**：这一夜 20 个提交，R1 六批修完五批，每批都过 Codex 复审 / 独立 verifier + CI +
  合并记录 + 部署记录（含回滚）：
  - R1-02/04/01 → 合入 `0977592`，16:10 部署 `2bb9310`
  - R1-07/08 + M1/M2（Codex `ACCEPT_WITH_CHANGES`→修复→关闭）+ R1-09 → `8fe7673`/`d527fc4`，23:58 部署 `9fa4222`
  - R1-11（local-models stop 确认/幂等/启动中保护）→ `6130d07`，00:32 部署 `cd60bd9`
  - R1-03（CPU 短任务槽位豁免，forecast 对齐准入）→ `d17fe7f`，08:47 部署 `e03762e`（pid 54628）
- 代码量 47 文件 +1928/−117，**全后端**；桌面端没动（仍 12-12 的 `6398f4c6`=pin）。未 push = 0。
- **唯一剩下的 R1 项**：`R1-10` 仍 CONFIRMED P1（下一批）；`tmp_*` 清理「不在本次批准范围」。
- **回看 `CStation-Post`**：今早 09:00 exit 0（11.1s）——昨天 exit 1（40.4s）是偶发、已恢复，根因未查。
- 未验证：U1 **R1-10（P1）未做**｜U2 `tmp_*` 清理未做｜U3 **38 个 approved 任务**仍挂着｜
  U4 digest 仍无失败样本（`jsonl` 0 字节）｜U5 CStation 昨天 exit 1 根因｜U6 research 两套真相（明天调研）｜
  U7 45 条 lint 债 / `grant+start` 大模型｜U8 **SendKey 仍未吊销（需用户）**｜U9 soak｜U10 延期 1 条无消费端。
  清单在 `PROGRESS.md` 09:00 段。
- 本轮未改代码；未暂停目标（无活动 goal）。

## 2026-12-16 14:00 谷时收工

- **R1-10 已修并上线**：`5d0931c` → 合并 `8a87aa9` → 10:47 部署 `7089029`。
- **R1-12/13/14 进程安全已提交、未复审/未部署**：14:00 另一会话提交 `a50df8b`（`fix(process): bind explicit
  lease, verify target identity, fail closed on incomplete scan/exit`）；计划 `.handoff/20261216-1450-plan-R1-12-13-14.md`
  （强杀 leaseId 不回退 / Terminate 核创建时间 / 枚举与等待错误不装死）；等 verifier/Codex 复审 → 合并 → 部署。
- **T80 抖动根因定了（只读，未修）**：`TestStateSnapshotConcurrentLoadWritesP95` 不是锁内回归——第 2 轮 delta
  已达标，随后绝对上限 `slow.writeP95>2s` 判 2.817s 病态；共享 runner 负载下单轮可 2.8–10s，重跑即绿。
  3 条修法都只改测试（见 12:05 卡）。（该观察也见 `AUTONOMY-STATE`/plan，属已授权范围，我按已有摘要整理写入，非本轮新决策。）
- **approved=38 只读盘点完成**：`file`13 / `game`12 / `verify`8 / `image`4 / `runtime-batch`1，最老 12-01；
  分「一次性验收可归档」与「每日/重复游戏文件任务」；**未处置**。
- **Codex 未回 NextBatch alignment**（OUTBOX 最新 08:48）；本轮只读。
- 线上：`/api/health` → `7089029`、pid 6608、uptime ≈2.2h → **11:47 左右又一次没记录的重启**
  （部署日志最后 10:47:55、pid 22836）。未 push = 0；approved 仍 38；digest 13:59 跑、`jsonl` 0 字节。
- 未验证：U1 R1-12/13/14 已提交未复审/未部署｜U2 T80 测试稳定性未修｜U3 approved=38 未处置｜U4 `tmp_*` 未清｜
  U5 Codex 未回｜U6 11:47 未记录重启｜U7 digest 0 样本｜U8 research 两套真相（明天到期）/ lint 债 / `grant+start`｜
  U9 **SendKey 仍未吊销（需用户）**｜U10 soak / 延期 1 条。清单在 `PROGRESS.md` 14:00 段。
- 本轮未改代码；未暂停目标（无活动 goal）。

## 2026-12-17 09:00 谷时收工

- 这一夜：R1 全部收口并部署（R1-12/13/14 + R1-05/06 经 Codex 逐步关闭、`27fe16b`）；`exclusive` 线上 P2 acquire
  实测 200（`lease-4ea86957`）；**四项根治**上线 `2a1bf71`（01:43，pid 48472）：T80 delta 中位数、
  W3 审计改 `UpdateWithAudit` 同事务、calendar `ActiveOnDay` Date + `Window` busy 往返、
  **stale approved>7d 自动清理（删 25、38→13、1 skipped active lease）**。
- **S1/S2/C1/C2**（Codex `ACCEPT_WITH_CHANGES` 的修复）已合并 `8ba6471`/`d274eba` → main `6e899d3`，
  CI `49864770681` success，**但未部署**：02:06 被 `Weekly-Artifact-Scan`（至 03:30）挡住；现在 leases=0
  但 `canRun=false`（保留 09:00–24:00）→ **等下一个 free 窗口**。`2a1bf71..main` 共 8 个提交。
- 线上：`2a1bf71`、pid 48472、uptime ≈7.3h；`main`=`77d8b29`；未 push = 0；approved=13；leases=0；pending=0。
- 未验证：U1 **S1/S2/C1/C2 未部署**｜U2 **25 个 approved 被删且无删除前备份（不可恢复）**｜
  U3 stale 自动清理暂降级为仅预览｜U4 T80 `-race` 偶发｜U5 digest 0 样本｜U6 **research 今天 12:05 到期**
  （`/api/state.research` 仍 null）｜U7 11:47 未记录重启｜U8 45 条 lint 债 / soak / 延期 1 条｜
  U9 **SendKey 仍未吊销（需用户）**。清单在 `PROGRESS.md` 09:00 段。
- 本轮未改代码；未暂停目标（无活动 goal）。

## 2026-12-17 14:00 谷时收工

- **12:05 已部署 S1/S2/C1/C2**（门禁 free：leases/pending/running=0 → 备份 `2a1bf71` → live `e29969e`，
  CI `49866997380` success、pid 45604、health ok）；stale dryRun matched 0 未删。
- **12:05 到期调研完成**（`a3729ec`）：PPT/修图模块资源声明（manifest allowed + 请求⊆允许集 + Arbiter 强制；
  MCP annotations 仅提示；参照 K8s requests/limits、systemd 进程外强制）；`nextAt` → 2026-12-24。
- **13:36 R1 收尾增量**（`316e8b4`→合并 `c681890`，CI `49985044566`）：S1-A/B reset/retry 保护 + 过滤、
  C1-A 通用一次性区间、C2-A 文档、cleanup `[]`、T80 **nearest-rank P95**；**13:49 部署 live `07b9d63`**
  （pid 24916；备份 `arbiter-before-r1closure-20261217-1350.exe`）；cleanup dryRun `matched[]/skipped[]`，
  **自动清理仍仅预览**；已出 `RootFixes_Closure_v1` 与 `PlanningSync_v1` 回执，**待 Codex 收尾复核与「那边」口径确认**。
- 线上（14:00）：`/api/health` → `07b9d63`、pid 24916（13:49 起）；未 push = **0**；`canRun=true`（free 到 18:45）；
  `approved=13`；leases=0；digest 08:59 跑过、`jsonl` 0 字节。
- 未验证：U1 R1 收尾待 Codex 复核｜U2 R1 收尾缺独立端到端对照｜U3 25 个 approved 删除不可恢复（清理仅预览）｜
  U4 T80 nearest-rank 未在负载下验过｜U5 **新调研主题待用户拍板**（模块 manifest 落地/Windows 硬配额）｜
  U6 digest 0 样本｜U7 11:47 未记录重启｜U8 45 条 lint 债 / soak / 延期 1 条｜
  U9 **SendKey 仍未吊销（需用户）**。清单在 `PROGRESS.md` 14:00 段。
- 本轮未改代码；未暂停目标（无活动 goal）。

## 2026-12-18 09:00 谷时收工

- **R1 正式关闭**：Codex Closure2 Review（D1/D2 ACCEPT、must_fix=[]）；main `0aeda0a`、live `07b9d63` 运行差异 0（不部署）；CI `50034787203` success；R1→R2 移交、证据增量首批 16 项已交。
- **矩阵 v3 暂停**（用户 21:35 决定）：维持 shadow、正式审批继续；纳入 R2 通用化审查。
- **R3-V2 上线**：用户批准 → 修复 `1e68e4e`（9 FAIL + A1 首版排除 NSIS）→ CI `50121287151` success → 02:33 **部署 live `e1e02cd`**（pid 43992；备份 `deploy-20261218-023254`；health/ready/audit/forecast/verify 通过；tasks 757/leases 0/pending 0；未推广）。
- **R3-V3（C10–C19）全量实现完成待复核**：`d41e1d1`→`f1150c6`→`628be5b`→`67aa8a1` + docs `27f1efc`；干净 HEAD 全量 exit 0（38 包）/vet 0；CI `50139070759` success；zip sha `dde4fd92…`（仅 arbiter.exe+README）；release-checklist PASS-WITH-WARN（唯一 WARN 未签名 T65）；已交 C1 复核，**未部署**（live `e1e02cd`）。
- 线上（09:00）：/api/health → `e1e02cd`、pid 43992、uptime ≈6.4h（02:33 起）；`main`=`27f1efc`；未 push=0；`canRun=false`（保留段 09:00–13:50，下一 free 13:50–16:05）；tasks=777、approved=13、pending=0、leases=0；03:45 后无 error/warn 日志；digest 09:00:05 跑过、`jsonl` 0 字节；`/api/state.research` null；`deferred\` 目录已不存在。
- 未验证：U1 **R3-V3 待 C1 复核+用户决定上线（未部署）**｜U2 R3-V3 缺独立端到端/生产实证｜U3 R3-V3 残留未结项（A5/B7/换机/B6/NSIS 实机/C3 边界/signin 轻量/旧 MCP 进程）｜U4 R3-V2 复核“有限接收”（9 FAIL 未全闭、不放行推广）｜U5 R1 规划侧二期未回｜U6 R2 复核/接续未回｜U7 25 个 approved 删除不可恢复/自动清理仅预览｜U8 T80 `-race` 偶发｜U9 digest 0 样本｜U10 research 两套真相/新主题待用户｜U11 11:47 未记录重启｜U12 45 条 lint 债/soak/大模型 grant+start/桌面 toast/pin 未动/deferred 目录消失｜U13 **SendKey 仍未吊销（需用户）**。清单在 `PROGRESS.md` 09:00 段。
- 本轮未改代码；未暂停目标（无活动 goal）。

## 2026-12-18 14:00 谷时收工

- **C1 复核 R3-V3**：`limited_acceptance`、`deployment_authorized:false`、`promotion_authorized:false`；**12:05 检查点未部署**（C1 不授权 + 用户未另行决定），live 保持 `e1e02cd`；生产快照 canRun=false、leases=0、pending=0、tasks=779。
- **R3-V4 收口**（用户授权：只做隔离验收、不部署生产、不推广、不 R4；live 保持 `e1e02cd`）：`491df76`（C11/C15/C16/C14）+ `4fcadb6`（C10 双失败停写/审计旁路/人工恢复 + C16 yield/renew 白名单）；clean `4fcadb6` 全量 exit 0（38 包）/vet 0；C10 隔离 3 PASS；CI `50222947591`/`50226108902` success；交付 C1 `20261218_Arbiter_A1_R3V4_Delivery_v1.md`；**未部署**。
- 线上（14:00）：/api/health → `e1e02cd`、pid 43992、uptime ≈11.45h（02:33 起未重启）；`main`=`abff1c7`；未 push=0；`canRun=true`（free 到 16:05）；tasks=780、approved=13、pending=0、leases=0；09:30 后无 error/warn；digest 14:00:05 跑过、`jsonl` 0 字节；`/api/state.research` null。
- 未验证：U1 **R3-V4 待 C1 复核+用户裁定上线（未部署）**｜U2 R3-V4 只有隔离验收（C10 跨进程/原子性未证）｜U3 R3-V4 剩余未结项（C17/C18/R3-V4 重打包/signin 轻量/旧客户端旧 MCP/时钟边界/异机/NSIS/部署推广 R4）｜U4 R3-V3 复核 limited_acceptance 未部署｜U5 R1 规划侧二期未回 / R2 复核未回｜U6 25 个 approved 删除不可恢复/自动清理仅预览｜U7 T80 `-race` 偶发｜U8 digest 0 样本｜U9 research 两套真相/新主题待用户｜U10 11:47 未记录重启｜U11 45 条 lint 债/soak/大模型/桌面 toast/pin 未动/deferred 目录消失｜U12 **SendKey 仍未吊销（需用户）**。清单在 `PROGRESS.md` 14:00 段。
- 本轮未改代码；未暂停目标（无活动 goal）。

## 2026-12-21 09:00 谷时收工

- 周末（12-18 晚→12-20）：**R3-V5→V8**、**F1-S1/收尾**、根因调查与设计 v3.2（C1 验收）多轮隔离交付；**R4 候选 Z29→Z31**、**R5 候选 B4** 独立全量复跑通过（隔离范围，未合并/未部署）。
- **唯一上线：GPU 观测显存口径修复 `c88989a`**（12-20 15:23，用户授权；Local Usage 主口径 `localMiB` / Dedicated 改名 `dedicatedCommittedMiB`；首发 `7e73ecc` 的 Get-Counter 无效样本问题修复后重部署；备份 `e1e02cd`/`7e73ecc`；live 3 次 GET `ok=true/partial=true`；未部署桌面端）。
- 12-20 19:33 系统重启（StartMenuExperienceHost，事件 1074；LastBootUpTime 19:34:23）→ 服务自启 pid 7192；非部署，无 error/warn。
- 线上（09:00）：/api/health → `c88989a`、pid 7192、uptime ≈13.4h；`main`=`2dac979`；未 push=0；`c88989a..main` 运行时 diff 0；`canRun=true`（freeUntil 12:45）；tasks=903、approved=19、pending=0、leases=0；digest 08:59:41 跑过、`jsonl` 0 字节；`/api/state.research` null；cleanupPreview matched=4 未删。
- 未验证：U1 **R4 Z31 待 C1/甲方**｜U2 **R5 B4 待 C1/甲方**｜U3 R3 产品线未结（V5–V8 复审 partial、设计 v3.2 已验收、未合并/未部署）｜U4 F1 未闭合（复审 partial、补证 v3）｜U5 **GPU c88989a 验证缺口**（Wails 成品构建被 hardcode/ACL 阻断、GUI 本地模式未做、驱动矩阵未测）｜U6 12-20 19:33 重启已查明｜U7 approved=19/自动清理仅预览（matched=4）｜U8 R2 复核未回｜U9 T80 `-race` 偶发｜U10 digest 0 样本｜U11 research 两套真相/新主题待用户｜U12 11:47 未记录重启｜U13 45 条 lint 债/soak/大模型/桌面 toast/pin 未动｜U14 **SendKey 仍未吊销（需用户）**。清单在 `PROGRESS.md` 09:00 段。
- 本轮未改代码；未暂停目标（无活动 goal）。

## 2026-12-21 14:00 谷时收工

- 12:01 C1 在 R5 PROGRESS 记录 A-1 独立全量回执（`R5-mynp9qc7`，SHA `6F6512FC…BB8D`）为正式回执（取代受限静态结论）→ **R5 B4 复审收口**；无产品改动/合并/部署。
- 12:05 检查点（`cca7f45`）：live c88989a；无新卡；不 acquire/不部署。
- **12:54 C1 新卡 `20261221_Arbiter_C1_R6_CandidateB4_ReviewRequest_v1` 到 OUTBOX**：候选 `R6-960c28c22abc`（基线 R5 B4；manifest `43640d7b…`；review_inputs `a9476cb6…`；`deployment_authorized:false`）；**A-1 尚未领取/未审/未回执**；只读 `%USERPROFILE%\Documents\ChatGPT\C1_arbiter\R6_20261221\`，仅在权限+资源门禁允许时隔离复跑。
- 线上（14:00）：/api/health → `c88989a`、pid 7192、uptime ≈18.4h（12-20 19:34:23 起未重启）；`main`=`cca7f45`；未 push=0；`canRun=false`（保留 09:00–24:00）；tasks=908、approved=19、pending=0、leases=0；09:30 后无 error/warn；digest 13:59:41 跑过、`jsonl` 0 字节；cleanupPreview matched=4 未删。
- 未验证：U1 **R6 B4 复审请求未领取/未审/未回执（NEW）**｜U2 R5 B4 已收口（Firefox 两次超时未复现 P3、原生壳/真机/生产未验）｜U3 R4 Z31 待 C1/甲方｜U4 R3 产品线未结｜U5 F1 未闭合｜U6 GPU c88989a 验证缺口｜U7 approved=19/自动清理仅预览（matched=4）｜U8 R2 复核未回｜U9 T80 `-race` 偶发｜U10 digest 0 样本｜U11 research/新主题待用户｜U12 11:47 未记录重启｜U13 45 条 lint 债/soak/大模型/桌面 toast/pin 未动｜U14 **SendKey 仍未吊销（需用户）**。清单在 `PROGRESS.md` 14:00 段。
- 本轮未改代码；未暂停目标（无活动 goal）。

## 2026-12-22 09:00 谷时收工

- **R6 B4 受限静态复审回交 C1**（18:05）：封存 verify 158/146；相对 R5 改 24 文件；无阻断级静态缺陷；**P3** dependent 示例五 `After=b.Tasks[3]` 指向 fail 示例四，待 C1 确认；当时 reserved → 建 pending `task-ad989661`（未 acquire）；未改 C1/主仓/产品。
- **R6 B4 独立全量复跑通过**（00:05，`task-ad989661` 批准 → `lease-fa0e93e4`，7.4min 已 release）：`R5-lm6iilhi`；verify 158/146；regress 738+168/repeat 0 FAIL/vet/ARM64；suite 六轮浏览器（Edge closure15/reschedule17/revoke13/failure16、Firefox 15、WebKit 15）+ Edge 旧流程 10/10/28 截图；conflict/before/compare 全 exit0；exe `6c208f42…` 与 C1 一致；证据 225 文件/125.1MB；**仅隔离 RERUN，不合并/不部署，等 C1/甲方复核**。
- **12-22 00:46:58 系统重启**（StartMenuExperienceHost 事件 1074；6006 00:47:13；LastBootUpTime 00:47:46）→ 服务自启 **pid 6844**（仍 `c88989a`；部署日志最后 12-20 15:23:17；非部署、无 error/warn）。
- 线上（09:00）：/api/health → `c88989a`、pid 6844、uptime ≈8.2h；`main`=`6cad59f`；未 push=0；运行时 diff 0；`canRun=true`（freeUntil 10:55）；tasks=945、approved=21、pending=0、leases=0；digest 09:00:04 跑过、`jsonl` 0 字节；cleanupPreview matched=4 未删。
- 未验证：U1 **R6 B4 待 C1/甲方复核 + 确认 P3**｜U2 R6 未独立覆盖（R5 全 50×3/1712 未重跑、pagecheck 未跑、真实执行器/原话/认证配对/HTTPS/原生壳/SQLite/旧端/鸿蒙真机/系统计划/生产未验）｜U3 R5 B4 收口 / R4 Z31 待 C1/甲方｜U4 R3 产品线未结｜U5 F1 未闭合｜U6 GPU c88989a 验证缺口｜U7 12-22 00:47 重启已查明｜U8 approved=21/自动清理仅预览（matched=4）｜U9 R2 复核未回｜U10 T80 `-race` 偶发｜U11 digest 0 样本｜U12 research/新主题待用户｜U13 11:47 未记录重启｜U14 45 条 lint 债/soak/大模型/桌面 toast/pin 未动｜U15 **SendKey 仍未吊销（需用户）**。清单在 `PROGRESS.md` 09:00 段。
- 本轮未改代码；未暂停目标（无活动 goal）。

## 2026-12-22 14:00 谷时收工

- 09:35 free 窗口补验 **R6 交付/阅读版 ZIP 与 pagecheck**：ZIP `9db474af…0856`（启动演练.cmd/Arbiter-Studio.exe/R6.html、version 正确）；`pagecheck.cjs` exit0（320/390/1280 无横向溢出，首图 320）；`task-1a893da5` lease released；报告补充件 SHA `B8B9D51A…`；仅临时副本，未改 C1/主仓/产品；R6 结论不变（隔离演练通过、不合并部署）；P3 dependent 仍待 C1。
- 09:38 用户要求今天中午到晚上 free：创建一次性 free `ovr-d844ced6`（12-22 09:00–24:00，priority 90）；canRun=true/freeUntil 12-23 10:55；重复保留段未改。
- 12:05 检查点：health ok c88989a；其他任务 task-709244a1/lease-c67ae4c7 在跑（未触碰）；main 8259393 docs-only、无产品差异，部署跳过；无新卡。
- 14:00：leases=0/running=0（其他任务已结束，本会话未触碰）；tasks=953、approved=21、pending=0；main `9447890`；未 push=0；clean。
- 线上（14:00）：/api/health → `c88989a`、pid 6844、uptime ≈13.2h（00:47:46 起未重启）；canRun=true、freeUntil 2026-12-23 10:55（ovr-d844ced6 生效，12-22 09:00–24:00）；digest 14:00:04 跑过、`jsonl` 0 字节；research null；cleanupPreview matched=4 未删。
- 未验证：U1 R6 B4 待 C1/甲方复核 + 确认 P3｜U2 R6 未独立覆盖（R5 全 50×3/1712 未重跑、真实执行器/原话/认证配对/HTTPS/原生壳/SQLite/旧端/鸿蒙真机/系统计划/生产未验）｜U3 R5 B4 收口 / R4 Z31 待 C1/甲方｜U4 R3 产品线未结｜U5 F1 未闭合｜U6 GPU c88989a 验证缺口｜U7 approved=21/自动清理仅预览（matched=4）｜U8 R2 复核未回｜U9 T80 `-race` 偶发｜U10 digest 0 样本｜U11 research/新主题待用户｜U12 11:47 未记录重启｜U13 45 条 lint 债/soak/大模型/桌面 toast/pin 未动｜U14 SendKey 仍未吊销（需用户）｜U15 free override 一次性，到期回落待观察。清单在 `PROGRESS.md` 14:00 段。
- 本轮未改代码；未暂停目标（无活动 goal）。

## 2026-12-23 09:00 谷时收工

- **GPU 显存显示口径修复**（用户“做”）：`4b1decb`（桌面 `gpu()` + `internal/api/local_models_ui.go` → Local 优先；Dedicated 标 WDDM 记账原值/可能虚高/不计入合计）；Node 渲染断言、`go test ./internal/api` 41.3s、`cmd/desktop` 6.6s PASS；22:42 `deploy.ps1 -SkipDesktop -Force` → 备份 `arbiter-before-gpudisplay-20261222-2242.exe`；live `4b1decb`（pid 48528）。
- **新桌面已构建并安装**：22:45 干净 clone main `6e66f1b`（无 data/）`package.ps1 -SkipHardcodeCheck` → exe 24,241,152B SHA `EB3930C3…`；`deploy.ps1 -SkipServiceRebuild -Force` exit0（desktop-verify/ACL/pin/UI 过）；安装到 `C:\Program Files\arbiter\arbiter.exe`，pin 更新；service-reload-pin → **pid 42148** health `4b1decb`。repo 内 hardcode 112 处/data/backups ACL 门禁未改、未绕过；freeReal/准入未改。
- 00:05 检查点：health ok `4b1decb`；available/freeUntil 10:55；leases/pending/running=0；main `7dd94d8` docs-only；桌面已更新；无新 R6 卡。
- **今早 digest 首次出现事件**：08:59:59 `daily-digest.jsonl` 写入 `task_reported_failed` HSR-Daily-Grind（task-19567646）→ 121B；state lastDigestAt 08:59:51 早于该事件（消费未确认）；08:46:06 另一条 HSR-Daily-Grind 失败 skipped，08:46:52 每日摘要 sent。
- 线上（09:00）：/api/health → `4b1decb`、pid 42148、uptime ≈10.24h（22:45:36 起）；`main`=`ac2968b`；未 push=0；clean；`canRun=true`、freeUntil 10:55（`ovr-d844ced6` 00:00 到期，常规 free，下一段 13:50–17:05）；tasks=993、approved=22、pending=0、leases=0；research null；cleanupPreview matched=4 未删。
- 未验证：U1 **GPU 显示修复验证边界**（新桌面 Wails 端到端视觉未人工确认；hardcode/ACL 门禁仍在；freeReal 未改）｜U2 R6 B4 待 C1/甲方复核 + 确认 P3｜U3 R6 未独立覆盖（R5 全 50×3/1712 未重跑、真实产品/生产等）｜U4 R5 B4 收口 / R4 Z31 待 C1/甲方｜U5 R3 产品线未结｜U6 F1 未闭合｜U7 approved=22/自动清理仅预览（matched=4）｜U8 R2 复核未回｜U9 T80 `-race` 偶发｜U10 digest 首条事件样本（消费/多事件聚合未验）｜U11 research/新主题待用户｜U12 11:47 未记录重启｜U13 45 条 lint 债/soak/大模型/桌面 toast 未手验｜U14 **SendKey 仍未吊销（需用户）**｜U15 HSR-Daily-Grind 失败两次（只观察）。清单在 `PROGRESS.md` 09:00 段。
- 本轮未改代码；未暂停目标（无活动 goal）。

## 2026-12-23 14:00 谷时收工

- 12:05 检查点：health ok `4b1decb`；reserved/canRun=false（override 到期）；leases/pending/running=0；main `d1e4713` docs-only、无产品差异，部署跳过；无新 A-1/R6 卡；只观察记录（`4689ee2`）。
- digest 单事件已消费：08:59:59 `task_reported_failed` HSR-Daily-Grind（task-19567646）→ 09:00:51 每日摘要 sent → 13:59:51 jsonl 清空、state lastDigestAt=13:59:51；**同日 08:46:52 / 09:00:51 两条同 title/bodyHash 摘要 sent，是否重复待查**；多事件聚合仍未验。
- 14:00：canRun=true、freeUntil 17:05；**其他任务活跃租约 `lease-c426b72f`/`task-6ccdd683`（至 15:07，holderPid 52808，未触碰）**；tasks=1001、approved=22、pending=0、leases=1。
- 线上（14:00）：health `4b1decb`、pid 42148、uptime ≈15.2h（22:45:36 起未重启）；main `4689ee2`；未 push=0；clean；cleanupPreview matched=4 未删；research null。
- 未验证：U1 R6 B4 待 C1/甲方复核 + 确认 P3｜U2 R6 未独立覆盖（R5 全 50×3/1712 未重跑、真实产品/生产等）｜U3 GPU 显示修复验证边界（新桌面视觉未人工确认；hardcode/ACL 门禁未改；freeReal 未改）｜U4 R5 B4 收口 / R4 Z31 待 C1/甲方｜U5 R3 产品线未结｜U6 F1 未闭合｜U7 approved=22/自动清理仅预览（matched=4）｜U8 R2 复核未回｜U9 T80 `-race` 偶发｜U10 digest 单事件已消费 + 同日两次摘要待查（多事件聚合未验）｜U11 research/新主题待用户｜U12 11:47 未记录重启｜U13 45 条 lint 债/soak/大模型/桌面 toast 未手验｜U14 **SendKey 仍未吊销（需用户）**｜U15 HSR-Daily-Grind 失败两次（只观察）｜U16 其他任务活跃租约未触碰、结果未跟踪。清单在 `PROGRESS.md` 14:00 段。
- 本轮未改代码；未暂停目标（无活动 goal）。

## 2026-12-24 09:00 谷时收工

- **R6 B5**（18:13–18:20）：新 `R6_20261223` B5（R6-5e00748b7afa，150 源）受限静态复审（160/160 SHA、19 文件 diff、无阻断级缺陷；Agent 只是偏好/提示词）+ 独立全量 RERUN 通过（`lease-767034f6`；build tag R6-5e00748b7afa、exe 626282f9…、九包 go test、TestAgentPreferences×3、prompt 108、三引擎 onboard、Edge closure 15、compare 对 B4 exit0；163 文件/110.2MB；报告 4C3D529D…）；仅隔离，不合并部署。
- **R7 B7**（00:47）：补读并独立全量复审通过（R7-0135a97d157c，177 源；192/192 SHA；build 3.4s、16 JS、TestB[67]、12 包 vet/test、demo、trial 77.1s、caller 16、flows 103/103、Edge onboard/closure 15、report 320/1366 全过；143 文件/43.9MB）；**P3** 根 RERUN/review 仍指旧候选 R7-11dd915f4ebe；B7 仅隔离演练（来源/资源模拟）。
- **R7 B8 一步到位集成需求已发**（00:55，用户“一步到位”“做吧”）：给 C1/R7 `20261224_Arbiter_A1_R7_B8_OneStepIntegrationRequest_v1.md`（SHA 0BC32F59…），基于 main `7e8fa0d` 的完整候选（UI 融合 + 真实 trust 事务/撤销/重启/去重，无模拟 hook 进产品）；G1–G7 合入门禁；等 B8 候选，**不 merge/不部署**；B7 的 177 源中 127 个 main 不存在、trust 仅 JS 模拟。
- 00:05 检查点：health `4b1decb`；available/freeUntil 09:00；leases/pending/running=0；C1 B5 ReviewStatus v2 确认 A-1 独立全量通过（B5 可作 R7 基线）；R7 进行中尚无 A-1 验收请求。
- 线上（09:00）：/api/health → `4b1decb`、pid 42148、uptime ≈34.2h（12-22 22:45:36 起未重启）；`main`=`4763239`；未 push=0；clean；`canRun=false`（reserved 09:00–24:00）；tasks=1037、approved=24、pending=0、leases=1（`lease-c979f8c9`/`task-8f947fc5`，至 09:55，其他任务未触碰）；digest `jsonl` 0 字节；research null（ledger nextAt 今天 12:05）；cleanupPreview matched=4 未删。
- 未验证：U1 **R7 B8 一步到位集成待 C1/R7 交付（G1–G7）**｜U2 R7 B7 复审边界 + P3 根指针漂移｜U3 R6 B5 复审边界（Agent 仅偏好/提示词；B4 P3 dependent 未改未测；未复跑 B4 全矩阵）｜U4 GPU 显示修复验证边界｜U5 其他线待 C1/用户（R5/R4/R3/F1）｜U6 approved=24/自动清理仅预览（matched=4）｜U7 R2 复核未回｜U8 T80 `-race` 偶发｜U9 digest 0 样本/多事件未验/同日两次摘要待查｜U10 **research 今天 12:05 到期**｜U11 11:47 未记录重启｜U12 45 条 lint 债/soak/大模型/桌面 toast 未手验｜U13 **SendKey 仍未吊销（需用户）**｜U14 HSR-Daily-Grind 失败两次（只观察）｜U15 其他任务活跃租约未触碰。清单在 `PROGRESS.md` 09:00 段。
- 本轮未改代码；未暂停目标（无活动 goal）。

## 2026-12-24 14:00 谷时收工

- **research 到期完成**（12-24 12:05）：B8 真实 trust 调研（NIST SP 800-162/207、RFC 9396、IETF Idempotency-Key -09）；nextAt 12-31；`/api/state.research` 仍 null。
- **B8 需求经 AgentLink wake 送达 R7**（12:35；requestId `a1-r7-b8-wake-20261224-1235`；messageId `b3c80618…`；accepted/wake started/replyArmed=true；无回复）。
- **审批矩阵 v3 退役 + 部署 live `fb5f44a`**（12:40–12:45；用户“矩阵没必要再留”）：`retire/approval-matrix-v3` 基于 `6ed39fd`；删矩阵分支/影子字段/acquire shadow 事件；加 `TestApprovalMatrixRetired`；go test ./... 47.8s；ff main fb5f44a；备份 `arbiter-before-retirematrix-20261224-1241.exe`；live pid 10744；binary strings 0；历史审计保留。
- **用户 12:48 授权 R7 B8 候选开发**（AgentLink wake `a1-r7-b8-auth-20261224-1248`；messageId `8b55011b…`）：在 E:\task-arbiter-v2 建集成分支/worktree+提交候选（不合并/不部署/不改 live/配置/ACL），真实 trust 本机来源登记/校验/自动领取 API（仅隔离合成数据），租约内 Wails 构建/隔离冒烟/全量测试；新基线 main `d979e51`（含矩阵退役 fb5f44a）；R7 预计 1–2 工作日。
- R7 12:43 状态：已确认授权并核对；**B8 仅存储层阶段**（`B8/src/internal/store/trust.go` 同 SQLite 事务/代次/扣次/租约回执/审计；TestB8 10 轮；来源仍测试传入；G1 无分支/提交/since-main.diff；G2 只覆盖事务；G3–G7 未做；无 review 包）。
- **12:52 写锁归属纠正**：A-1 误报 DSH 60188 持锁；C0-0 实查无第二对话，12:51 是桌面 Codex（5648）占 R7 writer lock，DSH 60188 未占用；建议电脑切出 R7 对话、稍等手机重试、不要杀进程/删锁；后续 AgentLink 优先 send；锁仍持有、thread 仍停 12:47:13。
- 线上（14:00）：/api/health → `fb5f44a`、pid 10744、uptime ≈1.3h（12:42 起）；`main`=`ead3ee7`；未 push=0；clean；`canRun=true`（freeUntil 18:45）；tasks=1051、approved=23、pending=0、leases=1（`lease-5856b498`/`task-d7184277` 至 14:36，其他任务未触碰）；digest `jsonl` 0 字节；research ledger nextAt 12-31；cleanupPreview matched=4 未删。
- 未验证：U1 **R7 B8 候选未交付（仅存储层；G1/G3–G7 未做；无 review 包）**｜U2 R7 writer lock 桌面 Codex 持锁、手机回复受阻｜U3 矩阵退役未做线上正式审批行为对照 + state.shadowMatrix 旧值｜U4 research nextAt 12-31 / API null｜U5 R7 B7/R6 B5 复审边界｜U6 GPU 显示修复验证边界｜U7 其他线待 C1｜U8 approved=23/清理仅预览｜U9 R2 未回｜U10 T80｜U11 digest 0 样本/多事件未验/同日两次摘要待查｜U12 11:47 未记录重启｜U13 45 条 lint/soak/大模型/桌面 toast｜U14 **SendKey 未吊销**｜U15 HSR-Daily-Grind 两次失败｜U16 其他任务活跃租约未触碰。清单在 `PROGRESS.md` 14:00 段。
- 本轮未改代码；未暂停目标（无活动 goal）。

## 2026-12-25 09:00 谷时收工

- 18:05 检查点（`71e0467`）：health ok fb5f44a；freeUntil 18:45；leases/pending/running=0；R7 B8 文件停 12:47（无新代码/分支/提交/候选）；R7 线程 13:55–13:57 用户谈额度：R7 称 15% 周额度有希望完成 B8 核心/完整候选，周六做不完周日续，不降质量；写锁仍被占，不投递。
- **轻检查交接**：另一会话（session-94de4467→A-1 session-46112e03）接手「非谷时轻检查」，并入其 00:05/12:05/18:05 checkpoint，原 schedule-2301 已删；23:40、00:05 均无新发现；PENDING-FIXES 已由其 append（`2ef5dbf`、`95d0f3f`）。state.lightCheck.owner=A-1。
- **谷时 schedule 归属**：`legacySchedules.fca47af7 = not_taken_keep_for_user_decision`：target session-148feaf7 活跃、不在 duty registry、非其 A-1 target → 它不接不停，等用户或 A-9 决定；本会话仍按该 schedule 提醒做收工。
- 09:00 实测：health fb5f44a、pid 10744、uptime ≈20.3h（12-24 12:42 起未重启）；canRun=false（reserved 09:00–24:00）；tasks=1109、approved=26、pending=0、leases=1（`lease-84628371`/`task-0779bb4e` 至 12:34，其他任务未触碰）；main `24105f6`；未 push=0；clean；E: 160.67GB；service Running、无 panic/ERROR；digest 09:00:54 跑过、`jsonl` 0 字节；research nextAt 12-31；cleanupPreview matched=4 未删。
- 未验证：U1 **R7 B8 未交付**（停 12:47；仅存储层；G1/G3–G7 未做；等 R7 周六/日）｜U2 R7 writer lock 桌面 R7 持锁未投递｜U3 **轻检查交接 + 谷时 schedule 归属待用户/A-9 决定**｜U4 矩阵退役未做线上正式审批行为对照 + state.shadowMatrix 旧值｜U5 research nextAt 12-31｜U6 R7 B7/R6 B5 复审边界｜U7 GPU 显示修复验证边界｜U8 其他线待 C1｜U9 approved=26/清理仅预览｜U10 R2 未回｜U11 T80｜U12 digest 0 样本/多事件未验/同日两次摘要待查｜U13 11:47 未记录重启｜U14 45 条 lint/soak/大模型/桌面 toast｜U15 **SendKey 未吊销**｜U16 HSR-Daily-Grind 两次失败｜U17 其他任务活跃租约未触碰。清单在 `PROGRESS.md` 09:00 段。
- 本轮未改代码；未暂停目标（无活动 goal）。

## 2026-12-25 14:00 谷时收工

- **registry.name 脱敏 bug 修复 + 上线**：B-0 报 `/api/state` 非桌面脱敏把 registry[].name 也遮（48 条中 31 条）→ wrap-task 查不到 Daily-All → 04:10 原神日常 409。A-1 修 `redactStateForExternal`（脱敏前快照/后恢复 registry[].name，title 仍遮）+ 回归 `TestExternalStatePreservesRegistryNames`；`560a36e`；go test ./... 45.2s、vet、build exit0；13:05 部署 live **`1b1902d`** pid 44848（备份 `arbiter-before-registry-redact-20261225-130515.exe`）；state registry 48 / name 被遮 0 / Daily-All 命中 1（title 仍 [redacted]）。
- B-0 13:06 复测通过；**13:50 DryRun wrap-task exit0 无 409**（命中 registry → P1/preapproved/100min/game）；**真补跑 Daily-All `task-5e55ccd4`/`lease-022b2183` running**（预计 ~15:00，至 16:05:22）；等结果与 ZZZ-Daily。
- **C0 Runtime-Batch-Auto 待批刷屏 bug**：早间已清 pending 14→0（11:14 edit 显存不足 832MiB 失败、lease 正常释放）；根因 guard 回退 batchId 按时间；12:50 用户确认归 C-0，A-1 已发报修给 session-6507befa（requestId `a1-c0-guardian-batchid-fix-20261225`）；未修。
- A-9 确认 C-core 仍归 C-0（6507）并加 6 别名（rev9）；12:05 检查点+轻检查无新发现（d10c9e1）。
- 线上（14:00）：/api/health → `1b1902d`、pid 44848、uptime ≈54.7m（13:05 起）；`main`=`9e208af`；未 push=0；clean；canRun=true（freeUntil 16:05）；tasks=1142、approved=49、pending=0、leases=1（`lease-022b2183`/`task-5e55ccd4`，B-0 补跑，至 16:05:22，未触碰）；digest 13:59:20 跑过、`jsonl` 0 字节；research null；cleanupPreview matched=4 未删。
- 未验证：U1 **B-0 Daily-All 补跑结果未回**（`task-5e55ccd4` 至 16:05，预计 ~15:00；ZZZ-Daily 待）｜U2 **C0 batchId 刷屏 bug 未修**（等 C0 回执）｜U3 R7 B8 未交付（停 12-24 12:47；R7 写锁仍被占；B8 须基于 main≥560a36e）｜U4 轻检查交接 + 谷时 schedule 归属待用户/A-9｜U5 矩阵退役后验证边界 + state.shadowMatrix 旧值｜U6 research nextAt 12-31｜U7 R7 B7/R6 B5 复审边界｜U8 GPU 显示修复验证边界｜U9 其他线待 C1｜U10 B-0 两项 P2 待评估｜U11 D-8 下载声明待 D-8｜U12 approved=49/清理仅预览｜U13 R2 未回｜U14 T80｜U15 digest 0 样本/多事件未验/同日两次摘要待查｜U16 11:47 未记录重启｜U17 45 条 lint/soak/大模型/桌面 toast｜U18 **SendKey 未吊销**｜U19 HSR-Daily-Grind 两次失败（只观察）。清单在 `PROGRESS.md` 14:00 段。
- 本轮未改代码；未暂停目标（无活动 goal）。