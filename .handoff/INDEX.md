| 2026-12-11 14:25 | 20261211-142500 | 更正 | 术语更正：DeepSeek API 谷时 vs arbiter free/reserved | lead | done |
- **2026-12-11 18:20**：本地模型资源管理最终报告（20261211-181500）：LM-3/4/5/6 完成；262K/128K/Inkling/Ollama 实测；模型全部停止，leases=0。
- **2026-12-11 18:30**：本地模型 Phase3 收口——运行时 CRUD、Ollama 托管、并发边界、最终报告更新；全量 modelcatalog/core/api 测试绿。

- **2026-12-14 09:00**：周末收工卡（20261214-0900-wrapup）：197 提交/质量门禁+老项目修复/前台锁屏复查通过；未 push=0、库备份已移走；真实大模型 grant+start 与 daily digest 仍待验。

- **2026-12-14 14:00**：谷时收工卡（20261214-1400-wrapup）：T7 RAR 调研完成/research 逾期解；digest 14:00 真跑（0 失败事件）；服务落后 7 提交（含 cleanup 默认 dry-run 未上线）。

- **2026-12-15 09:00**：谷时收工卡（20261215-0900-wrapup）：7 提交已部署（cleanup 预览 5/37 approved 未删、dead-holder 回收实测）；37 个 approved 未清理；digest 1 条样本；CStation-Post exit 1 待查；A-1 报告待 Codex。

- **2026-12-15 14:00**：谷时收工卡（20261215-1400-wrapup）：等用户批准 R1 验证计划（25 项 P0=0/P1=14/P2=11，先 R1-02/R1-01）；digest 已消费并清空；Wuwa-Weekly-Garden 09:57 成功；approved 38；未改码。

- **2026-12-16 09:00**：谷时收工卡（20261216-0900-wrapup）：验证计划已放行，R1 五批上线（2bb9310/9fa4222/cd60bd9/e03762e）；R1-10 仍 P1、tmp_* 未清；approved 38；digest 0 样本；CStation 今早 exit 0。

- **2026-12-16 14:00**：谷时收工卡（20261216-1400-wrapup）：R1-10 已上线 7089029；R1-12/13/14 已提交 a50df8b（未复审/未部署）；T80 根因/approved38 只读结论；11:47 未记录重启待查。

- **2026-12-17 09:00**：谷时收工卡（20261217-0900-wrapup）：R1 全收口已部署；四项根治上线 2a1bf71（T80/W3/calendar/approved 7d 删 25→13）；S1/S2/C1/C2 已合 main 未部署（等 free 窗口）；research 12:05 到期。

- **2026-12-17 14:00**：谷时收工卡（20261217-1400-wrapup）：12:05 部署 S1/S2/C1/C2（e29969e）、到期调研完成（nextAt 12-24）、13:49 R1 收尾上线 07b9d63（cleanup []、T80 nearest-rank）；待 Codex 收尾复核；自动清理仅预览。

- **2026-12-18 09:00**：谷时收工卡（20261218-0900-wrapup）：R1 正式关闭；矩阵 v3 暂停入 R2；R3-V2 上线 e1e02cd；R3-V3 全量实现完成 CI 绿 checklist PASS-WITH-WARN，待 C1 复核+用户决定部署（live 仍 e1e02cd）。

- **2026-12-18 14:00**：谷时收工卡（20261218-1400-wrapup）：C1 复核 R3-V3 为 limited_acceptance（12:05 未部署，live e1e02cd）；R3-V4 收口 491df76+4fcadb6（C11/C15/C16/C10+C14）CI 均绿、C10 隔离 3 PASS，已交 C1 复核；等用户裁定。

- **2026-12-21 09:00**：谷时收工卡（20261221-0900-wrapup）：周末 R3-V5→V8/F1/R4 Z31/R5 B4 多轮隔离交付；唯一上线 GPU 观测 c88989a（12-20 15:23）；12-20 19:34 系统重启后自启 pid 7192；R4 Z31/R5 B4 待 C1/甲方；live..main 运行时 diff 0。

- **2026-12-20 13:57**：建议卡（20261220-1357-gpu-process-memory-semantics）：GPU 进程显存只读 Dedicated Usage（WDDM commit 预约量）当实占 → 建议加读 Local Usage 作主口径、dedicatedMiB 改名 committed 并标注，排序/UI 换 localMiB。观测口径，不是调度准入 bug。

- **2026-12-21 14:00**：谷时收工卡（20261221-1400-wrapup）：R5 B4 回执收口（C1 12:01 记录正式回执）；12:54 新卡 R6 B4 复审（候选 R6-960c28c22abc）待领取；live c88989a 未重启、canRun=false；approved=19、cleanup matched=4 仅预览。

- **2026-12-22 09:00**：谷时收工卡（20261222-0900-wrapup）：R6 B4 受限静态复审 + 独立全量复跑通过（R5-lm6iilhi，隔离 RERUN；P3 dependent 示例待 C1 确认）；12-22 00:47 系统重启后服务自启 pid 6844（c88989a）；approved=21、cleanup matched=4 仅预览。

- **2026-12-22 14:00**：谷时收工卡（20261222-1400-wrapup）：R6 交付/阅读版 ZIP 与 pagecheck 补验通过（临时副本，09:35）；free override ovr-d844ced6（12-22 09:00–24:00）生效 canRun=true；12:05 其他任务在跑→14:00 已结束（leases=0/running=0）；live c88989a pid 6844；approved=21、cleanup matched=4 仅预览。

- **2026-12-23 09:00**：谷时收工卡（20261223-0900-wrapup）：GPU 显示口径修复上线 4b1decb（服务）+ 6e66f1b 构建新桌面已装（SHA EB3930C3…，pid 42148）；daily-digest 首条事件（HSR-Daily-Grind 08:59:59）；R6 仍待 C1；override 已到期，canRun=true 到 10:55；approved=22、cleanup matched=4 仅预览。

- **2026-12-23 14:00**：谷时收工卡（20261223-1400-wrapup）：12:05 检查点 reserved/无新卡（4689ee2）；digest 单事件已消费（09:00:51 每日摘要 sent，13:59:51 jsonl 清空），同日两次同 hash 摘要待查；14:00 其他任务租约 lease-c426b72f/task-6ccdd683（至 15:07）；live 4b1decb pid 42148；approved=22、cleanup matched=4 仅预览。

- **2026-12-24 09:00**：谷时收工卡（20261224-0900-wrapup）：R6 B5 静态+独立全量复审通过；R7 B7 独立全量复审通过（P3 根指针旧候选）；已发 R7 B8 一步到位集成需求+G1–G7；live 4b1decb pid 42148 reserved；approved=24、leases=1（其他任务）；research 今天 12:05 到期。

- **2026-12-24 14:00**：谷时收工卡（20261224-1400-wrapup）：审批矩阵 v3 退役上线 fb5f44a（pid 10744；历史审计保留）；research 到期完成（B8 trust，nextAt 12-31）；B8 需求经 AgentLink wake 送达 R7；用户授权 R7 B8 候选开发（R7 已确认，仅存储层）；12:52 纠正 R7 写锁归桌面 Codex；free 到 18:45；approved=23、leases=1（其他任务）。

- **2026-12-25 09:00**：谷时收工卡（20261225-0900-wrapup）：无新码/部署；R7 B8 停 12-24 12:47（等周日续）；轻检查已交另一会话 A-1（session-46112e03），本会话谷时 schedule 记 legacySchedules 待用户/A-9 定；live fb5f44a pid 10744 reserved；tasks=1109 approved=26 leases=1 其他任务；E: 160.67GB。

- **2026-12-25 14:00**：谷时收工卡（20261225-1400-wrapup）：registry.name 脱敏修复 560a36e → 13:05 上线 1b1902d（pid 44848；registry 48/name 被遮 0/Daily-All 命中 1）；B-0 DryRun exit0 无 409、真补跑 task-5e55ccd4 running；C0 batchId 刷屏待修；R7 B8 停 12:47；tasks=1142 approved=49。
