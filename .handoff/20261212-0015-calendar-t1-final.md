# 最终交付：T1 + 校历全阶段（完整版）

- 日期：2026-12-12 00:15
- 项目：E:\task-arbiter-v2
- live：`2a0339b`，health ok

## 交付内容

### T1：非 holder 写操作 enforce
- release/renew/delete：桌面身份豁免；有效 per-lease `reportToken` 放行；否则 holderPid/PID 校验。
- callerPID 不可得时不再 fail-open：无有效 token → 403 `not_lease_holder`。
- 审计：`*_by_nonholder_rejected`。
- commit `21d0e4c` / `773ab55`；定向与负向测试通过。

### 校历 P0
- timezone 校验与查询解析、inclusive 日期口径、term 重叠/teaching 范围/重复 override 校验、PUT If-Match、legacyWeek。
- 边界矩阵覆盖教学首末日、元旦、停课考试、寒假、春季首日、周末/调休事实。
- commit `3bb2da4` / `bd9b183`。

### 校历 P1
- `GET /api/calendar?from=&to=`、`GET /api/calendar/meta`。
- 临时 free 从课表块迁到 `/api/status-overrides`（生产 `ovr-6d014199`），旧块已删。
- override 创建/删除审计事件；窗口到期由时间窗口自动失效；列表/删除已有。
- commit `13fdb1d` / `2a0339b`。

### P2
- 可验收 defer：生产只有一套 Calendar，无第二学校/工作周期使用方；不写无验收对象的抽象。证据写入 `docs/SCHOOL-CALENDAR-PLAN.md`。

## 验证
- `go test ./internal/... -count=1 -timeout=600s`：exit 0。
- health commit `2a0339b`。
- `/api/calendar/meta` configured/timezone/version 正常。
- `/api/state` currentWeek/legacyWeek/schoolCalendar 正常。
- 工作区干净。

## 残余/注意
- 桌面端仍是旧构建（本轮未改桌面，无需重建）。
- 当前校历 `version=0` 是首版数据早于版本字段；下次 PUT 会递增。
- P2 不是实现，是带证据的 defer；出现第二个 Calendar 需求时再开。
