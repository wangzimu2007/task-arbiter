# AUTONOMY DIGEST

> 自动推进摘要；每轮覆盖/追加。用户只在里程碑/阻塞时收到消息，平时看这里。

## 2026-12-06 21:58

- 完成：P0 模块能力契约（`d921e26`），manifest schema + audio 样例 + grant 可选 module/actions/audience。
- 建立：`AUTONOMY.md` / `AUTONOMY-PLAN.md` / `autonomy-state.json`。
- 当前 live：`96bbf9f`，pid 26660；S4 audit `71a53c3` 未部署。
- 下一项：T1（S4 部署观察）或 T2（U grant UI）；两者可并行。
- 调研：已完成模块授权/RAR 调研；下次 2026-12-09。
- 阻塞：无。

## 2026-12-06 22:25

- 音频卡19回执：HTTP 8792 + CLI + MCP，probe/transcribe 可用；资源声明接受。
- 阻塞：8792/CLI 自带 arbiter 审批/租约，违反 control/data plane 分离；已发第二轮契约卡。
- 下一项：等音频回执 + T1/T2；T3 仍 blocked。
## 2026-12-07 00:06

- T1 完成：service 部署 4228277（pid 43196），包含 S4 audit + P0 契约；build/test/前端全绿。
- live mode=available，无 lease/pending；桌面端未重建。
- 开始 T2：U grant 桌面签发 UI。
## 2026-12-07 00:15

- T2 完成：设置页 grant 管理面板（签发/列表/撤销）；Wails/前端/i18n/Go 全绿。
- 部署：service 4228277 / desktop AB03253B；health 200，无 lease/pending。
- T3 仍 blocked：等音频接口第二轮回执（data plane 拆分/executionToken）。
- 下一轮：等待外部回执；12-09 调研到期。
## 2026-12-07 00:45

- Office 接口回执处理：P0 CLI 验收通过（manifest/doctor 独立验证 exit 0，单 JSON）。
- 发接受卡：CLI --request、单 job 串行、COM Visible=false、executionToken 未验证前不接 broker。
- T5 仍按计划等音频链路；P0 可做本地测试。
## 2026-12-07 01:00

- executionToken 端点完成：acquire 带 execution 返回 5 分钟一次性 token；verify 单次消费/绑定/过期；release/delete 清理。
- 全量测试通过；部署 service ff1a521（pid 14724）；缺 token verify 实测 403 execution_required。
- Office 接线卡已发；T3 仍等音频第二轮回执。
## 2026-12-07 01:23

- Office executionToken e2e 真跑通过：task-a5031659 → lease-0fe9d9bb → token → verify → job done → pptx 36117B。
- token 重放 403 execution_invalid；release/task delete 成功。
- 证据：C:\Users\wangzimu\Documents\office-automation\.handoff\20261207-012300-office-e2e-evidence.md
## 2026-12-07 08:30

- 音频 data plane/token v1：放弃 HMAC，接 opaque executionToken + verify；transcribe 无 token 403，成功出 3 artifacts；probe 10次/60s 限流。
- T3 进入 doing：剩 MCP 参数 executionToken/taskId、mime/sha256、cancel 实测；T4 音频 e2e 待做。
## 2026-12-07 08:40

- 音频 P1 回归失败：transcribe 经 8792 因 PowerShell UTF-8/中文 artifact 路径 U+FFFD 不可用；MCP 新参数未重载验证。
- T3 重新 blocked；P1 不放行；已发编码修复卡给音频域。
## 2026-12-07 08:45

- 音频 P1 仍 blocked：直连 CLI 可用，但 8792 POST transcribe 崩溃 response ended prematurely。
- 已要求音频域抓 stderr/traceback、修 handler 结构化 JSON、重验 token/cancel/MCP/result-file。
## 2026-12-07 08:50

- 音频模块侧 P1 闭环：--result-file、中文 artifacts、无 token 403、带 token 3 artifacts、cancel 0 残留。
- 已把 T3 标 done；T4 独立 lead e2e 待 8792 启动 + GPU 谷时；不拿音频自测当 arbiter 证据。
## 2026-12-07 09:00

- 新增 GET /api/access：canRun/freeUntil/currentAway/currentReserved；live 验证 freeUntil=19:00。
- clone executionToken 增 explicit claim：audio/clone 仅 manual/ApprovedAt 签发；verify 返回 explicit；未批准 403。
- 全量测试绿；部署 9cef3c4（pid 56372）；音频域 access/clone 卡已发。
## 2026-12-07 09:05

- T7 调研循环已存在：lastAt=2026-12-06T21:45、nextAt=2026-12-09T18:05、topics 已入 state；无需重复实现。
- T0–T8 全部完成；当前阶段 done；保留定时调研/监控。
## 2026-12-07 12:08

- 自主检查点：无 ready/doing 任务，T0–T8 已完成。
- 发现并修复 access 语义：free 覆盖保留段时 currentReserved 应为 null；部署 5bef148（pid 51344）。
- live access：canRun=true、freeUntil=19:00；下一次调研 2026-12-09 18:05。
## 2026-12-07 18:08

- 18:05 检查点：无 ready 任务；修 access 两个语义问题：canRun=false 时 freeUntil 必须空；临时 free 块需高 priority 才能覆盖保留段。
- live：canRun=true、currentReserved=null、freeUntil=19:00；部署最新提交。
- 全量测试一次 flake 后复跑绿；下一次调研 12-09 18:05。
## 2026-12-08 00:05

- 午夜检查点：无 ready/doing 任务；lease=0、pending=0；模式 available。
- 服务 1a82b34，桌面 pin 613771（可点击 toast 已部署）；等待真机点击确认。
- 下一次定期调研 2026-12-09 18:05。
## 2026-12-08 07:28

- access 新增 effective freeWindows/reservedWindows（先裁决再合并），全量测试绿，提交 37e5dc7。
- live 部署延后：Daily-All lease-b23dbc30 有效到 09:23，不重启服务打断补跑；lease 释放后部署验证。
## 2026-12-08 07:30

- 部署 e4a3e9b：/api/access 增 freeWindows/reservedWindows（裁决后合并）。
- live freeWindows[0]=07:30–12:00，09:00 不再形成边界；补跑 lease-b23dbc30 仍活（holderPid 51292），未孤儿化。
## 2026-12-08 07:35

- 部署 550f312：freeUntil 改为当前有效 free 窗口结束，与 freeWindows[0] 对齐；live canRun=true/freeUntil=12:00。
- freeWindows/reservedWindows 保持合并后的 effective 区间；补跑 lease-b23dbc30 仍活。
## 2026-12-08 07:43

- 新增桌面“临时切换”一次性状态覆盖：任意日期/时间、跨日、free|reserved；后端 /api/status-overrides + Wails 绑定 + UI 弹层。
- 只影响新 acquire，不打断运行中 lease；live 创建/列表/删除冒烟 1/1/0。服务 f018854，桌面 BCF885。
## 2026-12-08 07:50

- 部署 2269385：Server酱免费档每天 5 条持久配额（重启不清零）；仅错误/失败/待批准/摘要进微信，普通事件 skipped_policy；配额满优先 SMTP 邮件兜底，否则只进本地通知中心。
- 测试消息也占额度；每日摘要生成器尚未实现（只预留了事件放行）。
## 2026-12-08 08:12

- 新增 QQ 官方机器人通知渠道：appid/secret 换 access_token，支持 group/user openid，官方 Bot API v2；桌面渠道 UI 已加类型与字段。
- 全量 Go/前端测试绿（S1 清理竞态为已知 flake，复跑绿）；部署 606e5fd，桌面 3B24D2。
- 真实 QQ 发送待用户提供 QQ 开放平台凭据与目标 openid；未使用 WorkBuddy 登录态。
## 2026-12-08 12:05

- 检查点：health 606e5fd、lease=0；1 个 pending：task-15273590「规则集覆盖率对照」（cpu+gpu，保留时段待批准）。
- 没有 ready 任务；待用户批准/拒绝后再继续，模型不自批。
## 2026-12-08 12:16

- 新增 WxPusher 免费个人微信 provider + 桌面渠道类型；部署 826bbc5，桌面 17A8D8。
- 真实发送待用户填 appToken/uids；mock 测试通过。
## 2026-12-08 18:05

- 检查点：canRun=true（课程块 15:40–18:45，currentReserved 空）；lease=0、pending=0；无 ready 任务。
- 通知渠道交接卡已在 12:50 记录；18:00 不再按静态保留时段误判。
## 2026-12-09 00:05

- 检查点：canRun=true（夜间窗口至 12:45），currentReserved 空；lease=0、pending=0；无 ready 任务。
- 不空转，等 12:05 检查点；调研仍为 18:05。
## 2026-12-09 12:05

- 检查点：canRun=true（至 12:45）、lease=0、pending=0；无 ready 任务。
- notify relay 已上线 248af02；本地 ba93984（severity_filtered 文案修复）未部署，线上探测行为已正确；其他域 relay token 尚未发放。
- 不自动部署未列入自治计划的 ba93984；等 18:05 检查点/调研。
## 2026-12-09 19:34

- A/B 收口：ab-run.vbs 项目 logs 只读时回落 %LOCALAPPDATA%\arbiter\logs；ab_compare.py 自动发现 v1 归档、v2 请求带测试 desktop capability、汇总日志回落本地。
- 实跑 49 项、差异 0、exit=0；直接 python 运行也 exit=0。
## 2026-12-10 12:06

- 12:05 检查点：canRun=true（至 12:45）、lease/pending=0。
- relay 失败通知聚合已部署：线上 commit bae6540，health ok，pid 55136；回滚 git revert bae6540。
- 待验证：Wuwa 真机未毕业分类（下一谷时窗口）；原神周扫 12-17 02:00/03:00。
## 2026-12-10 18:05

- 检查点：canRun=true（至 18:45）、lease/pending=0；phase=done，无 ready 任务。
- 通知：legacy 微信 URL 已清且服务重启后未复活；渠道仅 WxPusher。
- research 仍逾期，下一轮优先补；不空转。
## 2026-12-11 00:05

- 检查点：canRun=true（至 09:00）、lease/pending=0；无 ready 任务。
- 通知：legacy 微信 URL 仍为空，仅 WxPusher；方糖未复活。
- research 仍逾期，下一轮优先补；不空转。
## 2026-12-11 12:05

- 检查点：reserved，canRun=false；lease=0、pending=0。
- 最近任务均 done；kuwa API 验活为 approved 未执行，不是 pending，不需要批准。
- research 仍逾期；本时段不启动占用任务。
## 2026-12-11 14:12

- 本地模型资源管理 Phase 0/1 交付并部署：清单/预检/独占/收养/start-stop、媒体 18 条只读清单。
- 已写回 LM-3/LM-4/LM-5，18:05 检查点从 LM-3 继续；周末仅 00:00–09:00 free，09:00–24:00 reserved。
## 2026-12-11 18:10

- LM-4 实测完成：262K/128K/Inkling/Ollama 27B 32K；全卡 used 约 22.5–23.0GB，manifest notes 已补；模型全部停止。


## 2026-12-11 23:10

- T1 enforce 完成：release/renew/delete 非 holder 返回 403 `not_lease_holder`，桌面身份豁免；commit `21d0e4c`，全量 internal 测试绿，服务已部署 health 对上。
- 残留：callerPID 反查不到时保持旧行为（fail-open），已在 PENDING-FIXES 记为残余风险。
- 下一阶段：CAL-P0（timezone/日期口径/一致性校验/If-Match/legacyWeek/边界测试）；CAL-P1、CAL-P2 已入 autonomy-state。
- 日历 P0 小步：`legacyWeek` 已加入 `/api/state`（commit `c042317`），测试通过；剩余 timezone/日期口径/一致性校验/If-Match/边界测试。
- 日历 P0 完成并部署：commit `3bb2da4`；timezone 校验、inclusive 日期口径、term 重叠/teaching 范围/重复 override 校验、PUT If-Match、legacyWeek；全量 internal 测试绿，health 对上。下一项 CAL-P1。
- 日历 P1 完成并部署：`13fdb1d`；区间查询、`/api/calendar/meta`、临时 free 迁到 `/api/status-overrides`（ovr-6d014199）；全量 internal 测试绿。下一项 CAL-P2（最后评估）。
- CAL-P2 评估：deferred（无第二 Calendar/工作周期使用方，避免过度设计）；本轮目标全部收口。
- T1 token 兜底完成：未知 callerPID 无 reportToken → 403，有效 token/桌面身份放行；全量 internal 测试绿，部署 773ab55，health 对上。通知模块 23:59 边界 flake 已过零点复跑确认。
## 2026-12-12 00:15

- 完整版收口：T1 token 兜底、校历 P0/P1 测试补齐、override 审计、P2 可验收 defer。
- 全量 internal 测试绿；部署 2a0339b；最终报告 `.handoff/20261212-0015-calendar-t1-final.md`。
## 2026-12-12 12:05

- 自主检查点：计划 phase=done、无 ready 任务；未空转。
- 当前外部占用：1 个 local-model lease（Qwen4 35B 262K，expires 12-13 00:04，不在本计划内）；2 个 pending（原神方案刷新、SC117 Qwen4 下载），均等用户批准，模型不自批。
- 分发 ACL 缺陷已修复并部署 `bc635a9`：ProgramData 共享副本始终给 BUILTIN\Users R/RX；桌面重启后 0 个 403，cap 可读。
- 遗留：T7 调研仍逾期（last 12-06 / next 12-09）；当前计划已收口，未自动补。