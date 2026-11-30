# 明早执行清单（2026-12-01 08:30）

> 一夜的数据都落在文件里，按这三步看。

## 1. 出报告

```powershell
cd E:\task-arbiter-v2
powershell -NoProfile -ExecutionPolicy Bypass -File scripts\build-overnight-report.ps1
```

产出 `docs/OVERNIGHT-REPORT-20261201.md`，六节：并行观察 / 夜间任务结果 / 今夜提交 / 验证结果 / 未闭环项 / 建议。

## 2. 看两个判据

| 看什么 | 期望 | 不正常时 |
|---|---|---|
| 并行观察的「必须一致」四项（mode/calendar/reserved/week） | **100%** | 差 1 个点也要查：先看 `logs/parallel-20261130.csv` 那一行两边的原始值 |
| 六条夜间任务的结果 | 全 `ok` 或 `signed` | 失败看 `scripts\overnight-digest.ps1` 输出的「关键信息」列，再翻 `wrap-20261201.log` |

活动字段（tasks/leases/debts）允许分叉——v2 的观察实例不跑任务。

## 3. 决定下一步

| 情况 | 动作 |
|---|---|
| 全绿 | 跑 `.\scripts\ab_compare.py` 再确认一次 → 可以聊切换 |
| 有失败但已自愈（延期续跑成功） | 记录，继续观察 |
| 有失败且没自愈 | 先看 `docs/OPERATIONS.md` 的故障码表；不动 v1，先写结论 |

## 附：证据在哪

| 内容 | 路径 |
|---|---|
| 采样 CSV | `logs\parallel-20261130.csv` |
| 刷新事件 | `logs\parallel-events.log` |
| 刷新/自愈日志 | `logs\parallel-refresh.log` |
| A/B 汇总 | `logs\ab-summary.log` |
| v1 任务日志 | `D:\AI\task-arbiter\logs\wrap-20261201.log` |
| 延期记录 | `D:\AI\task-arbiter\deferred\` |

## 提醒

- `dist\arbiter-0.0.1-dev-2d3bc25-win64.zip` 是当次打包的便携版（含今晚所有修复）
- 改过 `.ps1` 一定要跑 `scripts\check-bom.ps1`（今夜踩过 BOM 的坑）
