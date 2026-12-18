# R3-V7 SPEC（C1 R3-V6 复审 §2–5；2026-12-18）

> 授权：用户 2026-12-18 22:3x 回复“**开工**”（R3-V7 范围 `docs/R3-V7-SCOPE.md` / C1 `20261218_Arbiter_R3V6_FixReview_v1.md` SHA256 `19051A5B…371C35`；审 `ff62f6d`）。仅隔离修正/验收；**不部署、不切库/解除冻结、不推广、不 R4**；live `e1e02cd`；F1 独立立项不混入。
> 资源：`canRun=false`；用户桌面批准 `task-1432d6ae`，lease `lease-8c1a5bfd`（到期 00:35）；结束 release。

## 目标（C32–C37）

| ID | 级别 | 目标 | 设计 | 验收 |
|---|---|---|---|---|
| C32 | P1 | 合法归还租约 + 健康原库不误冻 | 新增 `store.VerifyBusinessRelations(st)`（只读、共享）：任务/租约 ID 唯一非空；普通租约 `TaskID∈Tasks`；无同 ID 任务时归还租约仅当 `Debt{ID=Lease.TaskID}` 存在、`State==core.DebtRepaying`、`RestoreLeaseID==Lease.ID` 合法；其他缺失/错回指拒绝；资源容量非负。`VerifyRestoredState` 改用它；**不按前缀/不忽略缺失/不清租约/不删债务/不跳过** | 合法归还租约（`TestRepayStartCreatesLease` 路径）新内容 + 排队写 → 200/未冻结/各一次；健康原库+缺件 → 404 `not_found`/未冻结；坏新内容→回滚到合法 pre → `restore_verification_failed`/rolledBack true/writesFrozen false；真孤儿/错误回指（state 非 repaying / RestoreLeaseID 错 / 债务缺失）→ 拒/留冻；普通任务对照；`VerifyBusinessRelations` 表测 |
| C33 | P2 | 在线/离线一致 | `recover.verifyCandidateState` 复用 `store.VerifyBusinessRelations`（`-expect-task`/标题仍保留） | `RecoverIsolated` 合法归还租约候选成功；孤儿/错误回指候选失败且不宣布可切换；原件不变 |
| C34 | P2 | 诊断合并 + 补证精度 | `endFreezeErr` 分支最后一份 `restore-failure.json` 合并 `firstFailure{phase,error,rolledBack,migrationError}` + `unfreezeError`，不丢最初核验失败；`recover` 探针唯一 `probeId`（UUID/随机）写入事件 detail + `RecoverResult.ProbeID`，重开后按该 ID 确认（不按最近 50 条）；work1 候选/暂存摘要重比；失败路径原件/key 摘要 | `TestR3V7_C34_MergedFaultAndUniqueProbe`：坏新内容核验失败+回滚通过+解除失败 → 响应/故障文件合并阶段；合法 recover 两次→probeId 唯一且重开确认；C27 测试保存/重比 work1 候选与暂存摘要、失败路径摘要 |
| C35 | P2 | C27 目录保护边界/身份不明即停 | 源在 `...\backups\` 时保护其父（数据根），work-dir 不得在数据根系；work-dir 父链含 reparse（symlink/junction）即拒绝（fail-stop，Windows 属性检查；非 Windows `ModeSymlink`）；文档限定独立私有写区/受控保存；不要求本机 symlink 权限 | `data/backups/<src>` + work-dir `data/other` → 拒；work-dir 在数据根外 → 允许；可注入 reparse 测试（若平台支持）或代码/文档核对；原现场不动 |
| C36 | P3 | 状态可读性措辞 | health 冻结说明区分“连接可应答（`Healthy`/SELECT 1）”与“业务状态可读（安全只读 Load/核验）”；health 字段（只增）如 `stateReadable`/`stateDecodable`；保持“未证明所有写入口 503”；测试断言非空/语义 | `TestR3V7_C36_HealthReadabilityWording`：冻结 health detail 含连接/业务区分；stateDecodable 与只读 Load 结果一致（坏 JSON 时 false）；非空 |
| C37 | 保留 | C28 URI/C30/C31/其他 | 文档/测试；C31 独立 Windows 演练仍开放；不部署/不切库/不解除/不推广/R4；live e1e02cd | 边界如实；不声称普通用户可独立停机恢复 |

## 边界/停止条件

- 单进程/单写者/现有调用路径；不证明任意交错/跨进程/所有读/审计完全原子；C35 不声称覆盖所有并发/别名路径，身份不明即停。
- 不按字符串前缀放行、不忽略全部缺失任务、不以清租约/删债务/跳过核验修复；不改变过期回收/执行器策略。
- 证据完整逐例输出与退出码（不只用包级/空日志）；临时 DB/httptest；不注入生产故障；fresh verifier + 全量 `cmd+internal` + vet + CI；不部署/不混 R3-V6/F1。
- 停止：健康状态误冻、损坏状态误放、排队写早放、坏回滚放写、原件/既有副本变化、身份不明仍写、接触生产/授权不足 → 停并保留现场。
