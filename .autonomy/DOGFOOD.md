# Legacy Skill Dogfood（2026-12-12）

模块：
- `internal/store`：4 处 `defer tx.Rollback()` 改为显式 `_ =`，避免 errcheck 未检查；P2 债下降。
- `cmd/desktop`：errorlint `%v` → `%w`（notify/ui_prefs/notify_channels），恢复 errors.Is/As 链；P2 债下降。

流程卡点：
- 小模块用完整 legacy 流程偏重；实际只需基线+扫描+修+回归。
- P2 修复不需要 security-audit。
- 批量替换必须按 line 验证，不能全文件正则。
- `defer Rollback` 显式忽略是合理约定，应在共享门禁里说明。

结论：legacy skill 可用，但需把“小改动走轻量分支”写进 skill v1。