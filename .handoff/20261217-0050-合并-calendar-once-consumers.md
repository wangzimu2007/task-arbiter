# 合并记录 · calendar 一次性块消费方根治（2026-12-17 01:00）

## 范围
- main 基线 `2a804e4`；分支 `fix/calendar-oneoff-window` / `023ff89`；合并提交 `__MERGE__`。
- 根因：`Block.ActiveOnDay` 只按 `Days/Weeks` 判断、不读 `Date`；而 `PolicyAt/ActiveAt` 已读 Date。ICS（`api/ics.go`）、forecast（`schedule/forecast.go`）、`awayWindows`/`free-slots`（`apibase/access_windows.go`、`current.go`）都经 `ActiveOnDay` 按天展开 → 一次性 free/busy 全部漏掉。另 `Window` 无 `Date`、`BlocksToLegacy`/`TimetableFromLegacy` busy 往返丢 date。
- 修复：
  - `internal/core/window.go::ActiveOnDay`：`Date` 非空时只看具体日期（`day.Format("2006-01-02")==Date`），不参与 Days/Weeks；与 `ActiveAt/PolicyAt` 同口径（`ActiveAt` 也改 TrimSpace 比较）。
  - `internal/core/types.go::Window` 加 `Date string json:"date,omitempty"`；`compat.go`：`BlocksToLegacy` busy 拷 `b.Date`、`TimetableFromLegacy` reserved 回填 `w.Date`；循环块/旧 v1 字节不变。
  - 测试 `internal/core/window_date_test.go`：一次性 free/busy 的 ActiveOnDay（含“带不匹配 Weeks 仍按 Date”）、PolicyAt 命中、busy Window 往返 + JSON omitempty/旧形状不变。
- 影响：服务端 ICS、forecast/fixed、awayWindows、free-slots 一次性块全部生效；`state.reservedLegacy[]` 一次性 busy 带 `date`；`state.calendar[]`（前批已修）不变；准入/PolicyAt 不变。
- 未做（另卡）：桌面周/日/议程前端若仍只读 days；`state.reserved[]` 兼容别名（仍 `st.Reserved`）不扩；签到窗口不涉及 Date。

## 证据（四类）
- **全量测试**：`go test -mod=readonly -p 1 -count=1 -timeout=900s ./cmd/... ./internal/...` → **exit 0**（`calendar-once-full.log`）；定向 core 5 项 + 相关 API/schedule/apibase 全 PASS（`calendar-once-targeted.log`/`calendar-once-related.log`）。
- **vet/build/CI**：`go vet` 0、`go build` 0；gofmt 空、diff-check 0；CI push 后补。
- **独立复核**：ActiveOnDay 与 PolicyAt 同口径对照测试（含“Date + 不匹配 Weeks”）、往返/JSON 测试；既有 calendar date / ICS / forecast / away/free-slots 回归通过；敬请 Codex 静态复核。
- **回滚**：未部署前 `git reset --hard 2a804e4`；部署后备份旧二进制；revert 合并提交；无 schema/数据变更。
