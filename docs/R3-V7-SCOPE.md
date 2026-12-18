# R3-V7 范围草案（C1 R3-V6 复审后；待用户裁定）

> 依据：C1 `20261218_Arbiter_R3V6_FixReview_v1.md`（SHA256 `19051A5B0F37F7E9C3A391EF07DA78A10216E3A2B8D8E9D326EE140A2D371C35`；审 `ff62f6d`，`head_observed 7fdf915`；`partial_acceptance`；`implementation_authorized:false`/`deployment_authorized:false`/`promotion_authorized:false`）。**仅回交意见；后续开工由用户裁定；不授权切库/解除原冻结/部署/推广。**
> 本轮只写回执+范围：**未开工、未改代码、未跑测试、未部署**；live `e1e02cd`；直接替库说明保持暂停（21d9cdf）；F1 独立立项不受影响（等 C1 F1 审核）；不启动 R4。
> 回执：`D:\AI\GPT-EXCHANGE\INBOX\DSH_TO_GPT\20261218_Arbiter_A1_R3V6_ReviewReceipt_v1.md`。

## 0. C1 裁决摘要

- 接收 V5 两项 P1 原触发条件的修正、C26 三结果补证、C27 独占目录/身份/完整性、C28 磁盘 `mode=memory`、C29 指定入口、C30 文案静态；C31 独立 Windows 演练仍开放；恢复整体暂不签收。
- **新 P1**：合法资源归还租约（`Lease.TaskID=债务 ID`，`Debt.State=repaying`，`Debt.RestoreLeaseID=Lease.ID`，无同 ID 任务）被 `VerifyRestoredState` 当孤儿；导致新内容误拒、健康原库在缺件时误报 `restore_failed_state` 并持续停写、含合法归还租约的 pre 回滚目标被误判 `rollback_target`。
- C27 P2：在线/离线核验口径不一致；目录保护边界（源在数据根 `backups` 时兄弟目录、指向源下更深子目录的 junction）；补证精度（work1 候选/暂存摘要、失败路径摘要、探针唯一关联）。
- C29 P3：health 仍称“状态可读”，但 `Healthy` 仅 `SELECT 1`；C28 URI 未外推；C30 真实桌面未验；C31 开放；C17/C18/C12/C13/C16 等保留。
- C1 建议下轮**只优先 §2 + 直接相关的在线/离线一致性**；证据/日志局限（63B 回归日志、空 vet 日志不能独证）接受并改进。

## 1. 候选（按优先级；未获用户“开工”前不实施）

### C32 · P1（最高）：合法归还租约关系 + 健康原库不被误冻

- 契约（已核对 `internal/api/debts/repay.go:120-156`、`mutate5_test.go:20-48`）：`repay-start` 建 `Lease{TaskID: debt.ID, Resources:{gpu:1}}`，债务 `State=repaying`、`RestoreLeaseID=lease.ID`，不建同 ID 任务。
- 方案：抽共享**无写入**业务关系检查 `VerifyBusinessRelations(st)`（名称实施时定），至少：
  1. 任务/租约 ID 唯一非空（现有）；
  2. 普通租约：`TaskID` 存在于 `Tasks`；
  3. 归还租约：无同 ID 任务时，`Lease.TaskID` 对应 `Debt.ID`、`Debt.State == core.DebtRepaying`、`Debt.RestoreLeaseID == Lease.ID` 三者一致才合法；普通任务引用优先；
  4. 资源容量非负（现有）；不新增过度业务规则。
- **禁止**：按字符串前缀（如 `debt-`）放行、忽略租约缺失任务、清租约/删债务/跳过核验；其他历史组合先用已有生成路径/样本确认。
- `handleRestore` 各分支复用（恢复自身失败核原状态、迁移/回滚核验）；健康原库+缺件应正常返回 404 并解除临时冻结；合法新内容/合法回滚目标核验通过后解冻；真孤儿/错误回指继续拒绝/留冻。
- 验收（C1 §5）：用 `TestRepayStartCreatesLease` 同路径生成真实合法关系（临时库），记录最终版本、内容标记、阶段、冻结/重启保护、排队写结果、事件次数：
  1. 合法新内容（含归还租约）→ 200/未冻结、排队写一次；
  2. 当前库含合法归还租约 + 请求文件不存在 → 404 `not_found`、未冻结、原库不变；
  3. 坏新内容 → 回滚到含合法归还租约的 pre → 回滚核验通过/解冻；
  4. 真孤儿（任务/债务都不存在）、错误回指（state 非 repaying / RestoreLeaseID 不匹配 / 债务不存在）→ 拒绝/留冻；
  5. 普通任务租约对照不变；
  6. 候选重开（`recover`）同组合法/孤儿样本（见 C33）。
- 停止：出现健康状态误冻、损坏状态误放、排队写早放、坏回滚放写、原件变化即停并保留现场。

### C33 · P2（与 C32 共用）：在线/离线业务关系一致

- `recover.verifyCandidateState`（`internal/backup/recover.go:124-181`）复用同一 `VerifyBusinessRelations`（不复制旧误拒规则）；候选重开前/后都校验；合法归还租约候选通过、孤儿/错误回指候选拒绝；`-expect-task`/标题仍保留。
- 测试：合法归还租约样本 `RecoverIsolated` 成功；孤儿样本失败且不宣布可切换；在线 `VerifyRestoredState` 与离线同结果；记录 `integrityOk/auditOk` 等。

### C34 · P2：诊断合并 + C27 补证精度

- 回滚核验通过但最终解冻失败时：`endFreezeErr` 分支优先返回解除失败；`WriteFaultRecord`/`restore-failure.json` 不得覆盖丢失最初核验失败阶段与原因——最后一份记录合并（初核验阶段/错误 + 最终解除失败阶段/错误 + rolledBack/writesFrozen/restartProtected）。
- `recover` 探针加唯一关联标识（如 UUID/nonce 写入事件 detail/结果），重开后按该标识确认本次探针，不按“最近 50 条同类”推断；排除继承旧探针。
- 测试精度：保存 work1 候选/暂存摘要，重试/异源后重比；失败路径也复核原件/key 摘要；既有正例不推翻。
- `H:390-393,432-456`、`freeze.go:346-363` 阅读后实施；测试覆盖初核验失败→回滚通过→解除失败（合并记录）与唯一探针。

### C35 · P2：C27 目录保护边界/身份不明即停

- 源在数据根 `backups` 子目录时，保护数据根（其父目录）不被 work-dir/out 写入；不能只排除源目录本身。
- 目录联接/junction/symlink 指向源下更深子目录时，字面父链不足；对 work-dir 父链与源目录做**真实路径/目录身份**检查（实施时评估 Windows `GetFinalPathNameByHandle`/reparse 属性，或可注入路径解析的 fail-stop）；检查错误/身份不明即拒绝并保留受控材料，不删/不覆盖。
- 文档明确“独立私有写区”；失败材料提示受控保存；无需更改本机 symlink 权限；测试使用可注入路径解析/负例，不以 SKIP 代替全部别名覆盖；不声称覆盖所有并发/别名路径。
- 停止：身份不明仍继续写、触及原现场/既有副本即停。

### C36 · P3：C29 状态可读性措辞

- `server.go` 冻结说明区分“连接可应答”（`Healthy`/`SELECT 1`）与“业务状态可读”（安全只读 `Load`/核验）；health 返回可含 `stateReadable`/`stateDecodable` 等字段（只增）；未证明所有写入口 503 的表述保持收窄；测试拒绝空文案/断言字段语义。
- 不扩大为所有写入口统一 503。

### C37 · 保留/后续

- C28：补 SQLite URI 写法（`file::memory:`、`file:x?mode=memory` 等）测试/文档，不扩大断电承诺。
- C30：真实桌面弹窗/点击未验；保留。
- C31：独立 Windows 环境停机演练（默认加密+明文合成样本；双失败、完全退出、原库重开拒绝、候选离线重开、前后摘要；口令迁移成功/拒绝样本）保留；未做前不称可独立停机恢复。
- C24/C17/C18/C12/C13/C16 旧消费端/A5/B7/C1 异机/B6/NSIS 实机等维持原状态；不部署/不切库/不解除冻结/不推广/R4；不重新打包；live `e1e02cd`。
- F1（外部进程检测误报）独立立项，等 C1 F1 ScopeReview，不混入本轮。

## 2. 顺序/门禁/证据

- 顺序：**C32 → C33（同一关系检查）→ C34/C35/C36**（C1 建议先 §2 + 在线/离线一致）；C31 独立环境另列。
- 资源：开工前查 `/api/access`；`canRun=false` 时按已有授权协调（桌面批准/可用窗口），不旁路、不无租约执行；结束 release。
- 门禁：long-task-dev SPEC/plan；全量 `cmd+internal`、vet、CI、fresh verifier 只读复核；证据保存完整逐例输出与退出码（不只用 63B/空日志）；临时 DB/httptest，不注入生产故障、不碰生产；独立 verifier/CI 记录如实。
- C1 证据 SHA：review `19051A5B…371C35`；`ff62f6d`/`7fdf915`；C1 未运行/未联网核验生产；本回执不推定生产变化。
- **开工授权**：用户裁定；C1 此件不授权实施/部署。

## 3. 待用户裁定

1. **开工 R3-V7**：C32/C33 优先，再 C34/C35/C36；隔离修正+补证；不部署/不切库/不解除冻结/不推广/R4——建议；
2. 只做 C32/C33；
3. 先补 C31 独立 Windows 演练/其他；
4. 暂停。
