# 隔夜报告 · 2026-12-01

> 自动生成框架，数据在夜间滚动填充。生成时间：2026-11-30 23:2x

## 1. 并行观察（v1 8787 vs v2 8788）

- 数据源：`logs/parallel-20261130.csv`
- 汇总命令：`powershell -NoProfile -File scripts/parallel-report.ps1`
- 采样间隔：10 分钟

**判定口径**：

| 类别 | 字段 | 期望 |
|---|---|---|
| 时间表派生 | `mode` / `calendar` / `reserved` / `currentWeek` | **必须全程一致** |
| 活动派生 | `tasks` / `leases` / `debts` | v2 不跑任务，**允许分叉** |
| 探针 | `vramFree` | 允许零点几 GB 抖动（采样时刻不同） |

**统计**（待填充）：

| 项 | 值 |
|---|---|
| 采样点数 | |
| 时间表字段一致率 | |
| 活动字段分叉次数 | |
| vram 抖动（平均/最大） | |

## 2. v1 夜间任务结果

| 任务 | 计划时间 | 实际开始 | 结束 | 结果 | 备注 |
|---|---|---|---|---|---|
| Daily-All | 04:10 | | | | |
| M7A-Relic | 04:30 | | | | |
| ZZZ-Stop | 05:30 | | | | |
| Salvage | 05:50 | | | | |
| Signin-Morning | 07:20 | | | | |
| MuMu-Close | 08:05 | | | | |

数据源：`D:\AI\task-arbiter\logs\wrap-20261201.log`、`GET 8787/api/state`、各工具自身日志。

## 3. 今夜 v2 改动

| commit | 说明 |
|---|---|
| | |

（`git log --oneline --since="2026-11-30 22:00"` 填充）

## 4. 验证结果

| 项 | 结果 |
|---|---|
| `go test ./...` | |
| `ab_compare.py` | |
| 便携包 | `dist\arbiter-*.zip` |

## 5. 未闭环项

1. NSIS 安装包：缺 `makensis`，`wails build -nsis` 会**假成功**（退出码 0 无产物），`package.ps1` 已加检测
2. 桌面壳写操作只覆盖「批准 / 释放 / 删除」；改课表、改保留段仍靠 API
3. 并行观察的活动派生字段无法直接对比（见口径），若要严格对比需要周期性重导 v1 快照
4. 切换尚未进行：需按 `docs/SWITCHOVER-PLAN.md` 走只读并行 → 写路径影子 → 切换

## 6. 建议

- 机器空闲时段跑一次完整 `switchover` 阶段 0/1
- 需要安装包时先装 NSIS
- 若要长期观察，建议把采样做成计划任务（现在是一次性后台循环）
