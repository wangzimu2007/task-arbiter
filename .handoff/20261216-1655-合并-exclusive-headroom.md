# 合并记录 · exclusiveGpu 卡模式余量修复（2026-12-16 16:55）

## 范围
- 问题：卡模式 `gpucards.Resolve` 只按 `VramHeadroomGB=2.0` 判显存，忽略 `exclusiveGpu` 的 `ExclusiveVramHeadroomGB=0.5`，P2（需 20.0GB，freeReal 21.11GB）被误拒。
- 改动（仅卡模式准入+测试）：
  - `internal/gpucards/cards.go`：`Config` 增 `ExclusiveVramHeadroomGB`（`ConfigOf` 从 `core.AdmitConfig` 透传，单一事实源）；`Resolve(..., exclusiveGPU ...bool)` 可选接收 exclusive；`judgeCard` 对 exclusive 用 `ExclusiveVramHeadroomGB`（>0 时）否则仍 `VramHeadroomGB`；错误文案显示实际余量（`20.0+0.5`/`20.0+2.0`）。
  - `internal/api/tasks/mutate.go:834`：卡模式调用传入 `t.ExclusiveGPU`。
  - `internal/gpucards/cards_test.go`：新增 `TestResolveExclusiveHeadroom`：freeReal 21.2、need 20.0 → exclusive 20.0+0.5 放行；非独占/缺省仍按 20.0+2.0 拒绝；同卡槽位互斥；20.8+0.5 边界拒绝。
- 未改：`core.Admit` 既有 exclusive 逻辑/阈值、其他策略、其他域、P2 任务/数据；不降低普通任务 2.0GB 安全垫。

## 证据（四类）
- **全量测试**：`go test -mod=readonly -p 1 -count=1 -timeout=900s ./cmd/... ./internal/...` → **exit 0**；定向 gpucards 11 项 PASS（`TestResolveExclusiveHeadroom` + 既有）；`gofmt -l` 空、`git diff --check` 0（`exclusive-headroom-*.log`）。
- **vet/build/CI**：`go vet` 0；`go build ./cmd/... ./internal/...` 0；CI 待补（push 后）。
- **独立复核**：待做/见回执；`TestResolveExclusiveHeadroom` 直接断言 0.5/2.0 分支与槽位。
- **回滚**：未部署前 `git reset --hard cbb418d`；部署后旧二进制备份 `deploy-artifacts\arbiter-before-exclusive-headroom-*.exe`；revert 合并提交；无 schema/数据变更。
- 当前 live 证据（修复前 `8b9ccb6`）：`ledger.vram.freeRealGB=21.11`；P2 需 20.0；`gpucards` 按 22 判拒（卡片实测 `21.2 < 20.0+2.0`）。

## 部署与线上复验
- 计划：合并 `55a0367` → CI 绿 → 备份 `deploy-artifacts` → `deploy.ps1 -SkipDesktop -Force` → health/state → 真实 `exclusiveGpu=true,kind=image` 任务 acquire（freeReal≈21.1 应成功）→ 立即 release/删除；非独占同条件应仍 `resource_busy`；记录回执。
- 说明：17:00 后 free 结束可能回 reserved；若 live acquire 被 reserved/审批挡，改用已批准任务或如实记录“单测+全量已验，线上 acquire 待窗口”。
