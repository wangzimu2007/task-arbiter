# AUTONOMY DIGEST

- 2026-12-14 12:05：通知策略/每日摘要 `0c29d07..4e856ea`，CI 修复 `d7a42a6`；摘要改为落盘 + 至少一个渠道成功才消费。
- 2026-12-14 12:05：过期租约死进程快速释放 `b012287`；`lease-9975f237` 已释放，`task-30d6a888` 转 failed；边界矩阵/API 状态图同步。
- 验证：全量测试通过，only-new=0；CI `b012287` success；live health ok。
- 下一项：T7 调研（RAR/capability 本地多模块适配）；当前有他人活跃租约，不动。

- 2026-12-14 12:10：T7 逾期调研完成（RAR/capability 本地适配），结论 `.handoff/20261214-1205-调研-模块授权RAR.md`；nextAt=2026-12-17。
- 2026-12-14 13:00：生命周期收尾 `4285c72`：死 holder release、模型 cleanup 端点、宽限按 TTL、lease_expired 只进应用内；定向测试过，reserved 窗口不跑全量/不部署，等 00:00。
- 2026-12-14 18:05：CI `0155954` success；live `b012287` 未部署；reserved 到 00:00，LEASE-2 等全量/部署。HEAD 含他人 14:00 wrapup `05044c3`，部署前核对。
- 2026-12-15 00:15：LEASE-2 收口：全量测试/only-new 通过，部署 5b67016；cleanup 预览 matched 5，37 个 approved 未删；health ok。
- 2026-12-15 12:05：A-1 报告已交；GPT/Codex R1 审查到 OUTBOX（25 项，P0=0/P1=14/P2=11），验证计划 awaiting_user_approval（未授权实现）；当前 reserved/canRun=false，未改码未部署；等用户决定是否批准验证计划（建议先 R1-02/R1-01）。
- 2026-12-15 16:00：R1-02/04/01 合入 main `0977592`（R1-09 跳过）；全量测试 exit0、go vet exit0、CI 49490141297 success；独立 diff/test 复核通过；未部署（live c9ffba1），R1-07/08 下一批。
- 2026-12-15 16:10：R1-02/04/01 已部署 live `2bb9310`（代码 `0977592`，pid 40456，health ok）；leases=0/pending=0；旧二进制备份 deploy-artifacts；未动桌面端；下一批 R1-07/08。
- 2026-12-15 18:32：R1-07/08 完成并合入 main `31b1c9b`（PID 三态+活根保护；记录/CI `49517628542` success；独立 verifier 可合并）；未部署（live `2bb9310`）；R1-09 未含；下一步等用户定 Codex 复审/部署，R1-11/10/03。
- 2026-12-15 23:25：R1-09 合入 main `d527fc4`（新登记 LeaseID + 旧 manual 兜底 + 无租约孤儿清理/审计；CI `49572928707` success；verifier 可合并）；未部署（live `2bb9310`）；R1-07/08 待 Codex 复审/部署授权。
- 2026-12-15 23:45：Codex R1-07/08 复审 ACCEPT_WITH_CHANGES；M1/M2 文案按 Codex 修复（不把未知写成仍在运行/不承诺宽限后必释放）合入 main `8fe7673`；CI `49576634797` success；R1-09 已在 main `d527fc4`；两批均未部署（live `2bb9310`）；待 Codex M1/M2 确认/部署授权。
- 2026-12-15 23:58：Codex 对 R1-07/08 复审 ACCEPT_WITH_CHANGES；M1/M2 修复并获 Codex ACCEPT 关闭；R1-07/08+M1/M2+R1-09 已部署 live `9fa4222`（pid 38524，health ok）；旧二进制备份；leases=0/pending=0；未动桌面端。
- 2026-12-16 00:32：R1-11 修完（stop 先确认再释放/幂等/启动中保护；verifier 两轮 must-fix 关闭）→ 合入 main `6130d07` → 部署 live `cd60bd9`（health ok；leases=0/pending=0；旧二进制备份）；下一步 R1-10/R1-03。
- 2026-12-16 08:47：R1-03 双方复审 ACCEPT（M1 forecast/M2 docs 关闭）→ 合并 `d17fe7f` → 全量/vet/build/CI 绿 → 部署 live `e03762e`（pid 54628，health ok）；R1-10 仍 P1；tmp_* 未删。
- 2026-12-16 10:52：R1-10 复审 ACCEPT → 合并 `8a87aa9` → 全量/vet/build 0 → CI `49700734136` 重跑 success（首次 T80 压测 flake）→ 部署 live `7089029`（pid 22836，health ok）；R1-03/R1-11 保留；tmp_* 未删。
- 2026-12-16 12:12：检查点只读：T80 失败=绝对上限 2s 在共享 runner 负载下触发（delta 已达标、非探针锁内回归；重跑绿）；approved=38 盘点（file13/game12/verify8/image4/rt1；1–15d；建议一次性实验归档/重复任务去重/近期保留，待用户决定）；等 Codex 对齐回执与用户 tmp_*/T80 决定；未改代码/未部署。
- 2026-12-16 15:42：calendar[] 一次性 date 修复（方案 A）A-1 直接实现、verifier 可合并 → 合并 `9927883` → 全量/vet/build 0 → CI `49743494971` success → 部署 live `8b9ccb6`（pid 40032，health ok）；验证 `ovr-e76250b2__0` 在 `state.calendar[]` 带 `date=2026-12-16`（calendar=23/with_date=9；循环块无 date）；`access` 仍 available；旧二进制备份；pending `task-729a64df` 未动。
- 2026-12-16 16:05：T80 test-only 合并 `b69c84b` → 全量/vet/build 0 → CI `49747225480` success；main `6ce1399`；live 仍 `8b9ccb6`（不单独部署）；R1-12/13/14/R1-05/06 等 Codex 回执后合。
- 2026-12-16 16:50：Codex calendar 复审 ACCEPT（无 must-fix）；P2（docs/free override/显式 null/JSON 解码往返/旧格式）补于 `6c1e888`，全量/vet/build 0，CI `49754205427` success；live 仍 `8b9ccb6`；T80 合并 `b69c84b`；R1-12/13/14 与 R1-05/06 仍等 Codex。
- 2026-12-16 17:45：exclusiveGpu 卡模式余量修复（Resolve 可选 exclusive 用 0.5/非独占 2.0；API 传 t.ExclusiveGPU）→ 全量/vet/build 0 → CI 首跑 T80 flake 重跑 success → 部署 live `3396f9b`（pid 41040，备份旧 `8b9ccb6`）；17:20 起 reserved_now，线上 acquire 待窗口；`TestGPUExclusiveHeadroomCardMode` PASS（`3fba9df` 仅测试）；探针已删、leases=0。
- 2026-12-16 18:10：18:05 检查点——无 ready 代码任务；live `3396f9b`、main `dee9845`、CI 绿、leases/pending=0、reserved；已发 Codex 催办（R1-12/13/14 关闭 + R1-05/06 W1/W2/W3）；T80 `-race` delta 偶发记入 `docs/PENDING-FIXES.md`；`waitingUntil=2026-12-17T00:05`（free 窗口跑 exclusive 线上探针 + 等回执后合并 R1 两批）。
- 2026-12-16 22:20：Codex Closure——R1-14 ACCEPT；R1-12 P2/R1-13 P1 修于 `cc2cd97`；fix/r1-12-13-14 全量/vet/build 0；合并入 main（合并记录）；下一步集成 R1-05/06（W2 文档）+ 全量/CI；未部署。
- 2026-12-16 22:05：R1-12/13/14（`0571697`）+ R1-05/06（`301222c`，冲突解 UpdateIf+forceKillForAlready、W2 文档、`t.ExclusiveGPU` 保留）合并 main `fb2e4ae`；全量/vet/build 0；CI `49811094247` success；main `d51dce0`；live 仍 `3396f9b` 待部署确认。
- 2026-12-16 22:50：W3 提前回收审计 P2 独立复审 **ACCEPT**、无 must-fix（最新 main `564b0c4` 红/绿、联合 15/0、回归 37/0、vet 0；`w3-verifier` 同结论）；候选 `a9e2d48` 未合并/未部署；R1 合并 `fb2e4ae`/`564b0c4` 部署仍待用户。
