# R3-V8 实施记录（C1 R3-V7 复审 §2.1–2.2；2026-12-19）

> 授权：用户 2026-12-19 12:30 对 C1 R3-V7 复审（`20261218_Arbiter_C1_R3V7_FixReview_v1.md`，`partial_acceptance`）回复“都开”；按复审 §2.1 优先补合成对照/归属校验，并处理 §2.2 人工清除路径；仅隔离修正/验收；**不部署/不切库/未解冻/不推广/R4**；C37 保留；live `e1e02cd`。F1-S1 收尾分开进行、不混改动。

## 1. §2.1 错绑另一有效租约（P1 影响）

- `store.VerifyBusinessRelations` 增加**反向核对**：债务 `RestoreLeaseID` 若能找到租约，该租约必须属于本债务（`Lease.TaskID == Debt.ID` 且不存在同 ID 任务）；错指普通任务租约、两债务错指同租约、同 ID 任务使目标成为普通租约 → 拒绝；目标已过期/消失（历史债务）仍允许（不要求所有历史债务仍持租）。正向归还租约规则不变。
- `debts` 复用/释放前核对归属（`ownership.go`）：`leaseOwnedByDebt` 要求 `Debt.State=repaying`、`RestoreLeaseID=Lease.ID`、`Lease.TaskID=Debt.ID` 且无同 ID 任务。`repay-start` 幂等复用时若目标租约不属本债务 → 409 `debt_lease_mismatch`，不改动租约；`debts/done` 释放租约前同样校验，拒绝误删普通任务租约/别的债务租约。
- 测试 `internal/api/r3_v8_test.go`：`TestR3V8_C32_ReverseLeaseOwnershipTable`（正常/正确回指/错指普通任务/两债务同租约/**目标缺失** + **归属本债务的过期租约允许** + **错指已过期普通任务租约拒绝**/同 ID 任务/open 债务/两份正确归还）；`TestR3V8_DebtRepayReuseAndDoneRejectMismatchedLease`（合成错绑 → repay-start/done 均 409，普通任务租约与债务均保留）。

## 2. §2.2 人工清除与未到期租约

- 合成确认旧行为：归还中（`repaying`/还原租约仍在）只删债务会留下真实孤儿租约（共享校验拒绝孤儿合理）。
- 处理：`POST /api/debts/delete` 在债务 `State=repaying` 或 `RestoreLeaseID` 仍指向现存租约时返回 409 `debt_repaying`（未删除债务/租约）；普通非归还债务仍可删除（保留原行为）。不靠恢复时跳过孤儿检查解决。
- 测试 `TestR3V8_DebtDeleteDuringRepayRejected`：真实 `repay-start` → delete 409 `debt_repaying`；state 仍为合法归还关系；`VerifyBusinessRelations` 通过；再备份成功；合成旧清除（只删债务）→ 共享校验拒绝；普通债务 delete 仍 200。**边界**：归还完成后用 `/api/debts/done`；归还中拒绝清除属于新策略，待 C1/用户复核。

## 3. 验证

- Go：`TestR3V8_` 定向 **3 PASS**（r3v8-isolated.log）；R3-V5/V6/V7 回归通过（r3v8-regression.log）；全量 `go test -mod=readonly -p 1 -count=1 -timeout=900s ./cmd/... ./internal/...` **38 包 exit0**；vet **0**（r3v8-full-tests.log / r3v8-vet.log / r3v8-vet-exit.txt）。
- 独立 verifier `verifier-r3v8`（fresh、只读）：**ACCEPT_WITH_CONCERNS（必须修 0 项）**；独立运行 R3-V8 3 PASS、V5/V6/V7 29 PASS+1 SKIP、全量 38 包、vet0、build0；overlay 验证真正过期租约（归属允许/错指普通任务拒绝）、错绑 repay-start/done Chain 不变、反向-only 错绑在线恢复回滚合法 pre 且离线 recover 拒绝、open 债务边界、目标租约仍在时 delete 409/done 409 的 fail-closed。非阻塞 concern：公开文档（已补 API-v1/OPERATIONS）、过期测试夹具（已补）、`open+现存 RestoreLeaseID` 损坏态边界与 `repay-start` 对过期自有租约复用为既有行为、`done` 先追加 Chain 后校验（当前依赖 4xx 不落盘，overlay 证实不变）、两线代码同在 `4f1f4c0`（路径独立、非 commit 级隔离）、`8ee7369` 仅 docs/plan。
- CI：待 push 后；未部署；live e1e02cd。
- 未改 F1 文件；未改 C37 保留项；live `e1e02cd`。
