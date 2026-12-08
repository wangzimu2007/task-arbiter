# task-arbiter v2 审查史：11 轮独立审查的结论与未修项

> 来源：合并 11 条历史会话（全部只读审查/验收，**无一条改过代码**）
> 判定：保留 → 本卡为落盘载体　状态：**草稿**
> 还原方式：`tools\session-digest.ps1` 三路抽样；`L####` 为会话事件行号
> 编号说明：本卡用卡 32 的主题编号 `R-A1…R-A11`；括号内 `R-xx` 是本域 digest §3 的编号。**两套编号并存，以 sessionId 为准。**

## 一、现状

11 轮审查覆盖 2026-12-01 → 12-05，围绕四条线：BOM/编码整改、桌面壳与 UI、部署 Gate、安全与功能完整性。
结论分布：**PASS 3 轮 / PASS-WITH-NITS 5 轮 / FAIL→PASS 1 轮 / NO-GO 1 轮 / 只读调研 1 轮**。

分水岭是 12-02：同一天「功能完整性」判「不能算完整版」、「部署前 Gate」判 NO-GO；其余轮次多为通过但留 nit。
一句话：**流程面（BOM/编码/守卫/写入闸）已经稳，产品面（令牌契约、强杀链路、桌面壳入口、数据面校验、部署链）没过。**

## 二、已完成（逐条）

### R-A1 计划评审（`4bc20b4d` 2026-12-05 12:19，L384）〔digest R-01〕
`PASS-WITH-FINDINGS`：v2 已补齐上一轮 3 个阻塞项（BRIEF 正式允许 `internal/apibase/access.go` 仅加 mobile lane、`cmd/desktop/**` 加最小配对入口）；放行前须改 `plan.json` 两处高优先项。

### R-A2 Phase 1 UI 验收（`38b4e7c8` 2026-12-04 15:16，L550 / 基线 L541）〔digest R-03〕
`PASS`：HEAD `6d9b401`（仅 3 文件：`index.html` +9/−3、`scenarios.mjs` 1 行、handoff 文档），`git status` 干净。
基线 `2c70f9c` 与 HEAD **完全同集**（`boot` 2 项旧断言 + `t47-cpu-topology` 1 项位置断言，PASS=31/FAIL=2）→ 夹具更新未引入新失败。

### R-A3 管道 ACL / 会话校验调研（`99db1318` 2026-12-04 00:12，L257）〔digest R-07〕
只读调研完成：通读缺陷卡 + 6 个指定源码文件（另核 `foreground.go`、`adb_windows.go`、`win_sys_windows.go`、`ruleengine`、`wrap-task.ps1`、API 文档与桌面身份机制），并对齐微软官方文档与 Chromium 锁屏/管道校验两个生产实现，产出修复建议。

### R-A4 BOM 整改复核（`3f049385` 2026-12-03 16:45，L191）〔digest R-08〕
`PASS`：B1/B2 关闭——三文件 BOM=True、CRLF 全量、`check-bom` exit 0、Parser 0 错；M1 已明确文档化；残留均 P2/P3，不阻塞。

### R-A5 VBS 守卫验收（`fb75daf0` 2026-12-03 05:19，L310）〔digest R-09〕
`PASS-WITH-NITS`：40 个 VBS 的守卫改造 **40/40 正确**，守卫脚本与端到端行为符合规格；NITS 落在文档措辞、守卫自身 fail-closed 风险、与本次无关的既有断链，**不需要回滚**。
附带事实：`wrap-task.ps1` 已被归档到 `D:\AI\task-arbiter-v1-archive-2026…`。

### R-A6 写入闸验收（`382444f9` 2026-12-03 04:41，L446）〔digest R-10〕
`PASS-WITH-NITS`：A 写入闸通过——`E:\tools\wuwa-echo\tools\elev-run.ps1:58` 的 `git diff --no-index --numstat` = 1 insertion / 1 deletion，唯一 hunk 就是 `Set-Content ... -Encoding UTF8`。
另发现：C 的第 2 个 Fix 根指向**已迁移失效**的 `D:\AI\task-arbiter`（live 在 `E:\task-arbiter-v2`）。

### R-A7 部署前 Gate（`3c43cc3a` 2026-12-02 14:18，L623）〔digest R-11〕
`NO-GO`：UI harness 29/29 PASS、代码与安全面抽查全过，但发现 **1 个可复现的 P1 部署链矛盾**（按新 runbook 执行必失败）且 HEAD CI 未变绿 → 修完才可 GO。

### R-A8 功能完整性（`0b56b3f0` 2026-12-02 09:14，L750）〔digest R-12〕
「**不能算完整版**」，差四块：
- **A 令牌 API 契约回退**：`GET /api/debts` 405、`due` 元素结构变、`state.debts` 丢三字段（A/B 46/0 抓不到）
- **B 强杀链路实际不可达**
- **C 桌面壳缺 6 类入口**（其中 4 类 v1 前端有）
- **D 数据面校验假阳性**
`PROGRESS.md` 自述 70 任务 done 44 / todo 26，与 `docs/V2-COMPLETE…` 的「完整版」口径矛盾。

### R-A9 安全审计（`fb9f0fec` 2026-12-02 09:10，L270）〔digest R-13〕
总体 **中风险**：没有可从网络直接利用的 RCE 或 SQL 注入，`/api/*` 的鉴权/脱敏/路径校验整体扎实；真实问题集中在**本机信任边界**：
1. 密钥文件对所有本机用户可读
2. 准入闸可被单字段绕过（`vramGB` 负值等）
3. 拓宽暴露面的开关没有身份闸
4. 双进程写同一 SQLite 会静默丢更新

### R-A10 桌面壳分支 B（`2fdaae63` 2026-12-01 05:24，L398 / L545）〔digest R-14〕
首轮 **FAIL**：横向换天会改坏 `days` 并落库成重复课程（其余 10 条为 NIT）。
复验 **PASS-WITH-NITS**：`d390891` 上三套闸门全绿（build/vet/test 6 包、desktop 11 测试、A/B 46/0、calmath 51/0），上轮 1 FAIL + 10 NIT 全部核实修好，复验新发现/残留 5 条 NIT 不阻塞合并。

### R-A11 代码审查（`52d0363b` 2026-12-01 04:31，L493）〔digest R-15〕
`PASS-WITH-NITS`：复验 `ea97740`（`5be3ba0..ea97740`），8 条 NIT **全部按声明修好**，原两个证据场景消失；复验期间工作区被并发编辑弄脏，用 `git archive ea97740` 导出干净检出后复跑。

## 三、遗留（**从没修的**，下次别再重审一遍）

1. **令牌 API 契约回退（A）**：12-02 指出，至今无修复记录
2. **强杀链路实际不可达（B）**
3. **桌面壳缺 6 类入口（C）**，其中 4 类 v1 有
4. **数据面校验假阳性（D）**
5. **部署 Gate 的 P1 runbook 矛盾**：12-02 判 NO-GO，未见回执
6. **安全审计四项**：密钥可读 / 准入单字段绕过 / 暴露面开关无身份闸 / 双进程 SQLite 丢更新
7. **VBS 守卫 fail-closed 误拦**（库加载失败时 exit 1）
8. **`plan.json` 两处高优先项**（R-A1 要求放行前改）

## 四、被否决的方案

| 被否决 | 谁否决 | 依据 |
|---|---|---|
| 放行部署 | R-A7 部署前 Gate | P1 runbook 矛盾 + CI 未绿（L623） |
| 把 V2 当「完整版」交付 | R-A8 功能完整性 | 四块缺口 + PROGRESS 自述 44/70（L750） |
| 横向换天的原始实现 | R-A10 首轮 | 会改坏 `days` 落库成重复课程（L398） |
| 「单字段可绕过准入」按可接受风险处理 | R-A9 安全审计 | 未见到接受记录，按必须修处理（L270） |
| 直接对工作区跑复验 | R-A11 | 并发编辑会污染结论，改 `git archive` 干净检出（L493） |

> 另有多条 NIT 被判「可接受」（P2/P3 残留、5 条新 NIT）——**这属于「审了、没让过、也没修」的灰区**，是否接受需合规层确认，不能默认当已关闭。

## 五、关键数字

- 11 轮：PASS **3** / PASS-WITH-NITS **5** / FAIL→PASS **1** / NO-GO **1** / 只读调研 **1**
- HEAD 演进：`d390891` → `ea97740` → `6d9b401`；部署 Gate 审查 `8166242`（开始 `232c245`）
- 闸门规模：build/vet/test **6 包**、desktop **11 测试**、A/B **46/0**、calmath **51/0**、UI harness **29/29**
- VBS 守卫：**40/40**
- 功能进度自述：**70 任务 done 44 / todo 26**

## 六、下一步 / 建议并入位置

- 建议并入 `E:\task-arbiter-v2\docs\`（新增「审查史」）或 `HANDOFF.md` 的四节之一；本卡已写在 `.handoff`，可直接消费
- 优先级：P1 runbook 矛盾 → 令牌契约回退 → 安全审计四项；其余按 P2
- 复审前先看第三节，否则会把已判过的问题再审一遍（这正是本卡要避免的浪费）
