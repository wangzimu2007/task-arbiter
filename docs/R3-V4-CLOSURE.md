# R3-V4 收口记录（2026-12-18 12:30）

> 对象：C1 `20261218_Arbiter_R3V3_FixReview_v1`（2026-12-18 10:28；`limited_acceptance`，`deployment_authorized:false`，`promotion_authorized:false`；审 `67aa8a1`）后的直接收口。
> 完整回执/剩余范围：`D:\AI\GPT-EXCHANGE\INBOX\DSH_TO_GPT\20261218_Arbiter_A1_R3V3_ReviewReceipt_v1.md`；交接：`.handoff/20261218-1235-R3-V3复核接收与R3-V4收口.md`。
> **未部署**：live 仍 `e1e02cd`（R3-V2）；R3-V4 候选 `491df76` 仅 main；回滚材料 `deploy-artifacts/deploy-20261218-023254` 未动；未推广/R4；R1 关闭、矩阵暂停、自动清理仅预览不变。

## 1. 12:05 检查点

- 读 AUTONOMY/state/plan/09:00 wrapup/交换区：C1 R3-V3 复审 10:28 已到；无用户新部署指令；wrapup `1c57787`。
- 生产：`health ok commit=e1e02cd pid=43992 uptime~34327s`；`canRun=false`（保留段）、leases=0、pending=0、tasks=779、signinDone=1、currentSignin 空；无异常。C1 明确“当前不部署、用户另行决定”；AUTONOMY 自动部署门禁不满足（C1 不授权 + 用户未批准；不把“未合入/复审中候选”自动上线）→ **跳过部署**，未备份/未重启；只做收口/测试/回执。

## 2. 本轮修复（`491df76`，基于 C1 所审 `67aa8a1` 的增量）

| C1 项 | 修复 | 测试 |
|---|---|---|
| C11 升级遗留 `approved+失效标记+ApprovedAt=nil` | `invalidateStaleApproval` 归一化→pending；`pendingTasks` 归一化前也纳入（旧桌面 pending 可见）；`approve.go` 仅允许“ApprovedAt 空的旧组合”重批，审计真实前态（from=approved/pending）+reapproval；回拨不复活 | `TestR3V4_C11_LegacyComboAndReauth/legacy_combo_*` |
| C11 grant/前台授权重建批准 | acquire 消费 grant 重建 `ApprovedAt` 时清 `ApprovalInvalidatedAt`；`foreground_grant` 同清；重批条件加 `ApprovedAt==nil`，重建后再次批准 409 `bad_state` | `.../grant_clears_invalidation_marker_duplicate_rejected`、`.../foreground_grant_clears_invalidation_marker` |
| C15 规则自动挑选让路 | `pickLowestYieldable` 读 `SigninTitleCompat`， `IsYieldableWith` + `priority.Context.SigninTitleCompat`；开/关、仅标题、显式 kind、普通标题；显式 `Action.TaskID` 保留另一分支 | `TestPickLowestYieldableSigninCompat`（ruleengine） |
| C14 速率模式单请求超总预算 | `rateMode`、非轻量、`networkKBps > rateBudget` → 先 409 `resource_busy`+`overBudget:true`，不发让路；轻量 burst 保留；释放后能满足对照 | `TestR3V4_C14_RateOverBudgetNoYield` |
| C16 `/api/yield`、`/api/renew` 外部字段 | 两个 handler 对非受信桌面走 `RedactingResponseWriter`；`RedactTitlesDeep` 升级两遍：收集标题值 → 遮蔽 title/label/*Title → 对其它字符串（preemptReason/preemptedBy/reason/detail）做原标题包含替换，防拼接泄漏；受信桌面保留原文 | `TestR3V4_C16_YieldRenewExternalRedaction` |
| C16 MCP 混用旧服务 | 新客户端读旧服务（`cpuTopology.redacted=true` 且 `gpuCards=[]`）→ `visibility=unknown`（不误报无卡）；新服务 redacted 对象→not_disclosed；真实空数组→none；缺字段→unavailable | `TestStateSubsetRedactedVsNoHardware`（含 oldService） |

- 全量：clean HEAD `491df76`：`go test ./cmd/... ./internal/...` **exit 0（38 包）**、`go vet` **0**；证据 `E:\task-arbiter-r3-v1\evidence\raw\r3v4-full-tests.log`、`r3v4-vet.log`。
- 新 CI：**`50222947591`（`491df76`）success**（quality/security/secret-scan 全绿）；文档提交 `d3596d1` 后另有 docs-only CI（不影响代码结论）；记录见 state/digest。

## 3. 剩余（R3-V4 / 首版 / 产品裁定；不冒称闭合）

- **C10 双故障/停写（高优先）**：回滚再次 RestoreWith 失败（空间不足等）后“立即停写保全副本”的方案与隔离演练；`AppendEvent` 旁路审计与事件表替换；跨进程/读/审计原子性证据。本轮未改（需设计；不在生产注入故障）。
- **C11 边界**：两次请求间未观察的时钟变化不可检测（C1 接受为边界）；真实旧桌面 UI 重批入口未手验（API/state 已保证 pending 可见）。
- **C12/C13**：显式 `kind=signin` 轻量边界/第三方首版是否开放该例外（产品裁定）；按卡/速率/零容量/前台 effective 已实现；第三方承诺按 C1 保留条件说明。
- **C16**：旧客户端（不认 `{redacted:true}` 对象）与新服务混用；旧 `arbiter-mcp` 常驻进程 53288 未重启/实际 MCP 组合；通知/诊断包字段审计与“先审计后定”；其它接口按调用者白名单再核。
- **C17**：Save+清 initialized 两步（第二步失败提示/中断对照）→ 单事务或明确部分完成提示；首版服务来源/版本对应/无开发环境首次启动/升级回退/卸载保留数据。
- **C18**：首版完整发行证据与签名（或用户明确接受未签名渠道风险）；`release-checklist` 的 67aa8a1 候选包不含 R3-V4 代码，R3-V4 需重新打包/清单；NSIS 首版排除可收。
- **既有未结项**：A5 成套升级、B7 五分钟审批跨刷新/详情、C1 真换机/活跃租约重核、B6 完整 forecast、NSIS 实机、R4/推广。

## 4. 部署/用户裁定

- C1 `deployment_authorized:false`、`promotion_authorized:false`；A-1 不部署 R3-V3/R3-V4；live 保持 `e1e02cd` + 回滚材料。
- 用户裁定：①（A-1 建议）先隔离验收/继续 R3-V4（C10 双故障/停写 + 首版配套）后再定上线；② 保持 live 等 C1 复核收口；③ 明确要求现在上线（需接受 C1 所列未闭合项；按门禁备份/部署/验证/失败回滚；C1 当前不授权）。
- 未获明确指令前不自动部署；若用户明确“部署”，按 `deploy.ps1 -SkipDesktop -Force` 门禁执行并写部署/回滚记录（上线目标需先解决/声明 C10 双故障停写与首版配套边界）。
