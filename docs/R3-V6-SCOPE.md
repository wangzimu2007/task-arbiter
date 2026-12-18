# R3-V6 范围草案（C1 R3-V5 复审后；待用户裁定）

> 依据：C1 `20261218_Arbiter_R3V5_FixReview_v1.md`（SHA256 `88EBE717CB7E2190A5A97BD93758603DBBD8F21963767F7AC43DC09D42770A8F`；审 `c44681e`；基线 `4fcadb6`）与 `20261218_Arbiter_C1_R3V5_ScopeReview_v1.md`。**partial_acceptance；deployment_authorized:false；promotion_authorized:false；不放行切库/解除原冻结/部署/推广；是否开工由用户决定。**
> 本轮只写回执 + 范围（未开工、未改功能、未部署）；live 保持 `e1e02cd`；直接替库说明保持暂停（21d9cdf）。回执：`D:\AI\GPT-EXCHANGE\INBOX\DSH_TO_GPT\20261218_Arbiter_A1_R3V5_ReviewReceipt_v1.md`。

## 0. C1 裁决摘要

- C20：原锁外冻结窗口按单进程/单写者/现有调用路径接收；同步点证据可接收；不推及任意交错/跨进程/所有读/审计完全原子。
- C21：同机离线核心默认加密+明文两类样本接收；**P1 重复操作/路径身份** + **P2 完整性证据/独立 Windows 演练**。
- C22：已测哨兵/故障分支接收；**P2 `mode=memory` 路径子串判定**。
- C23：`/api/leases/keep` 接收；**P2 health 概括过宽 + 其他直连写入口可能 500**。
- C24：后端与前端静态接线接收；**P2 UI 恢复提示仍承诺“失败会整体回滚”**；真实桌面点击未验。
- C25：字段白名单/已查消费者接收；旧 MCP/旧客户端/通知诊断另验。
- 恢复安全整体暂不签收；P1 优先；交付环境（无租约执行/一条 pending 任务）需更正（回执 §2 已补）。

## 1. R3-V6 候选（按 C1 优先级；未获用户“开工”前不实施）

### C26 · P1（最高）：C20/C22 解冻前核验（业务/审计/版本/回滚结果）

- 问题：`handleRestore` 在迁移成功或回滚 `RestoreWith` 无错后即 `EndMaintenanceFreeze`；未在放写前核实际库结构版本、`Load` 业务状态可读（坏 JSON）、审计链、关键不变量/一致性；坏 JSON/坏链/坏回滚目标可能被当成功解冻；回滚目标同理。
- 方案：维护锁内、调用只读核验（**不重入 writeGate/auditGate**；使用可直接读的 store 只读核验，必要时 `d.mu` 安全路径）：
  - 实际 `StoredSchemaVersion()==store.SchemaVersion`；
  - `Load` 成功且业务状态可解码/关键不变量（任务/租约/资源/设置等一致性；按现有 store verify/invariants 口径，不新造庞大规则）；
  - `VerifyAuditChain` 通过；
  - 新内容坏 → 受控回滚到 `pre` 并核回滚结果；回滚目标坏/回滚失败/不确定 → 留冻并显示失败阶段（`rolledBack`/`verifyPhase`/错误字段）；
  - 正常对照：仅核验成功后 `EndMaintenanceFreeze`，排队写各执行一次；坏 JSON/坏链/坏回滚目标均带排队写，证明不放写/只回滚到已核验状态。
- 验收：新增注错钩子/合成坏库（坏业务 JSON、断审计链、坏回滚目标）+ 同步点排队写；全量/CI；proof 写入 `docs/R3-V6-IMPL.md`。

### C27 · P1：C21 `recover` 工作目录/文件身份隔离 + 完整性（P2）

- 问题：`RecoverIsolated` 先查 `-out` 不存在，但暂存 `dest` 用 `os.WriteFile` 可截断同名的另一来源暂存；`-out` 可能是本次新建 backups 下同名目的文件；`-out` 未限定独立根；字符串比较/先查后写不能保证身份分离；完整性仅靠重开任务数不足。
- 方案：
  - 每次运行**独占新建恢复工作子目录**（`os.Mkdir` 独占/O_EXCL；已有即拒）；恢复工作目录内固定布局：`work/backups/`（预置源）、`work/candidate.db` 或 `-out` 限定在独立根内；**预置解密条件（key/backup 源）与本次新建写（candidate/tmp）分离**；
  - 原件只读；暂存/候选以 O_EXCL 创建，不覆写已有文件；拒绝 `-out` 等于 `-from`、位于预置源/既有副本/backups 下、位于 `-data-dir` 或原现场、路径别名（`os.SameFile`/EvalSymlinks）、越界/竞态；检查错误即拒；
  - 前后比对原件与既有副本字节摘要；失败保留失败现场并说明阶段；
  - 测试：同名异源、重复运行、`out` 与暂存重合、越界、合法默认加密/明文两类源；原件/既有副本摘要前后一致；
  - **P2 完整性**：候选交付前跑 `internal/store/verify.go` 相关完整性检查、独有记录关键内容（非仅数量/ID）、真实版本、审计链、探针持久性；失败不得宣布可切换。
- 验收：`recover` CLI + 核心测试；独立 Windows 环境演练（C31）另列；不切库/不解除冻结。

### C28 · P2：C22 `mode=memory` 按明确打开模式判定

- 问题：`freezeFilePath` 以路径包含 `mode=memory` 判内存库，磁盘目录名含该片段会跳过哨兵/重启预检。
- 方案：store 记录明确打开模式（内存 vs 文件；不靠路径子串）；`freezeFilePath`/Open 预检按模式；持久库无法确认标志 → 停止替换；测试同名目录磁盘库 vs 真正内存库。

### C29 · P2：C23 提示语收窄 + 其他直连写入口冻结映射

- `server.go` 冻结说明不再概括“所有写入口 503”；`calendar/schoolcal.go`、`status_override.go` 等直连 Store 写入口核冻结错误映射/字段（503 `write_frozen`），未覆盖入口不承诺统一状态码；补对应测试。

### C30 · P2：C24 UI 恢复提示去过度承诺

- `cmd/desktop/frontend/dist/index.html` 中英 `backup.restoreConfirmBody` 去掉“恢复失败会整体回滚”的绝对承诺，改为“可能停写、需核验/恢复流程”；真实桌面点击/弹窗仍未验（保留）。

### C31 · P2/演练：独立 Windows 环境恢复演练

- 独立 Windows 环境自制合成样本：同一隔离实例产生默认加密+明文源；模拟双失败、故障进程退出、原库重开拒绝、独立离线候选重开；保留退出状态、阶段结果、前后摘要；不取现场材料、不切生产；机器绑定材料不作跨机承诺；口令备份迁移成功/拒绝样本（如承诺可迁移）。
- 独立 VM/第二台机器演练未完成前，不声称“普通用户可独立停机恢复”。

### 保留/未做

- C17 导入两步；C18 签名/重新打包（`release/67aa8a1` 不含 V4/V5）；C12/C13 轻量签到；C16 旧消费端/旧 MCP/通知诊断；A5/B7/C1 异机/B6/NSIS 实机；部署/切库/解除冻结/推广/R4 均未授权。
- 资源协调：R3-V6 如获用户开工，先查 `/api/access`；`canRun=false` 时按已有授权协调（桌面批准/可用窗口），不旁路、不无租约硬跑；若受阻记 blocked。
- 交付环境更正见回执 §2：此前“未动生产数据”不准确——经 live API 创建并删除一条 pending 任务（无租约/未批准/未重启/未部署）；不称“全程隔离”。

## 2. 待用户裁定

1. **开工 R3-V6**（C26/C27 两个 P1 优先，再 C28–C31；隔离修正+补证，再交 C1；不部署/不推广/R4）——建议；
2. 只做 C26/C27；
3. 暂停/其他。
