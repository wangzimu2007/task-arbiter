# P7 质量与稳定性长任务报告（DRAFT）

- 日期：2026-12-12
- 范围：E:\task-arbiter-v2
- 状态：完成；CI `b04ba6f` 全绿；最终部署 `560f01e`

## 1. CI 稳定性
- 复现 `cmd/desktop` TempDir 清理竞态（10 轮出现 1 次）
- 根因：通知审计异步写 DataDir/logs，测试清理时未结束
- 修复：desktop / api 测试 helper 把 NotifyLogPath 指向 NUL
- `cmd/desktop` 重复 10 轮通过；`internal/api` 全包通过

## 2. P2/P3 降债
- 全量 lint：532 → **486**
- 权限类生产项：G301/G302/G306 基本清零，目录 0750、文件 0600
- 生产 G101 候选：逐条确认是请求头/文件名/公开端点/环境变量前缀，加理由 nolint
- 新增门禁：**0**
- 剩余：gosec 441、staticcheck 28、nilerr 10、errcheck 5、unused 2

## 3. Skill dogfood
- `repeat-test.ps1`：重复跑包测试抓 flake，BOM/Parser 通过，schoolcal 3/3 通过
- `new-project-delivery` 升 v1.1

## 4. CI 证据
- `6acc3ce` main CI：quality/security/secret-scan 全绿
- `b04ba6f`（G101 说明）：运行中，未定稿

## 5. 未完成/风险
- 剩余 493 条 P2/P3 历史债，按 docs/QUALITY-DEBT-OWNER.md 管理
- `b04ba6f` main CI 已全绿（2026-12-12 18:06）
- 未改安全策略/生产数据/ACL