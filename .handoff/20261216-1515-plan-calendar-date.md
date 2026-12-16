# 计划 · calendar[] 一次性 date 修复（2026-12-16 15:15）

- 方案 A（已调研，见 `20261216_Arbiter_A1_LegacyCalendarDate_FixProposal_v1.md`）：
  - `internal/core/compat.go`：`LegacyCalendarEvent.Date string json:"date,omitempty"`；`BlocksToLegacy` 拷 `Date: b.Date`；`TimetableFromLegacy` 回填 `Date: ev.Date`。
  - 测试：`internal/core` 一次性块往返（`Date` 保留、循环块不输出 date、`Days/Weeks` 仍 null）；`internal/api` `/api/state` calendar[] 一次性块带 date、循环块无 date；`access` 不变。
  - 文档：`docs/API-v1.md` 说明一次性块可选 `date`、以 `timetable.blocks` 为准、老数据不回填。
- 边界：只改上述 3 处+测试；不改 `Timetable`/准入/现有日历条目、不做历史回填、不合并/部署（待用户确认）。
- 验收：定向 + 全量 `go test`、`go vet`、`go build ./cmd/... ./internal/...`；独立 verifier；合并记录/CI/备份部署按既有门禁（用户批准后）。
- 回滚：独立分支；revert 提交；无 schema/数据变更。
