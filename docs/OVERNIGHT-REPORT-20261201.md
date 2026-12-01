# 隔夜报告 · 20261201

> 自动生成于 2026-12-01 08:12，数据源：v1 日志 + 并行采样 + git

## 摘要

- **并行观察**：时间表四项 236/236 一致（100%）
- **夜间任务**：8 条，其中 ok 8 条
- **结论**：v2 与 v1 在时间表判定上完全一致，夜间任务全部正常执行

## 1. 并行观察（v1 8787 vs v2 8788）

判定口径：时间表派生字段**必须一致**；活动派生字段在重导快照后会分叉，属正常。

```
并行观察小结：E:\task-arbiter-v2\logs\parallel-20261130.csv
  采样点：59 个，2026-11-30 22:42:29 → 2026-12-01 08:07:14

  【必须一致】时间表派生

字段          一致    百分比 次数
--          --    --- --
mode        59/59 100  0
calendar    59/59 100  0
reserved    59/59 100  0
currentWeek 59/59 100  0



  【预期分叉】活动派生（v2 不跑任务，数量本就不同）

字段     一致     百分比 次数
--     --     --- --
tasks  29/59 49.2 30
leases 43/59 72.9 16
debts  59/59  100  0



  vramFree 抖动：平均 0.02 GB，最大 0.24 GB（两边采样时刻不同，属正常）

  刷新事件：8 次，最近一次 2026-12-01 07:17:09
  刷新后采样 5 个，其中 tasks/leases 完全一致 0 个

结论：时间表派生字段全程一致（切换前的核心判据）。

  最后一个采样点：
    v1: mode=available tasks=19 leases=1 week=15
    v2: mode=available tasks=15 leases=0 week=15
```

## 2. 夜间任务结果

| 任务 | 首次 | 最后 | 结果 | 错误 | 关键信息 |
|---|---|---|---|---|---|
| Daily-All | 2026-12-01 04:10:01 | 2026-12-01 05:19:34 | ok | 0 |  |
| M7A-Main | 2026-12-01 06:24:40 | 2026-12-01 06:42:57 | ok | 0 |  |
| M7A-Relic | 2026-12-01 04:30:02 | 2026-12-01 04:30:07 | ok | 0 |  |
| MuMu-Close | 2026-12-01 08:05:02 | 2026-12-01 08:05:12 | ok | 0 |  |
| Purge-Guard | 2026-12-01 03:50:02 | 2026-12-01 03:50:07 | ok | 0 |  |
| Salvage | 2026-12-01 05:50:02 | 2026-12-01 05:50:07 | ok | 0 |  |
| Signin-Morning | 2026-12-01 07:20:02 | 2026-12-01 07:20:12 | ok | 0 |  |
| ZZZ-Stop | 2026-12-01 05:30:02 | 2026-12-01 05:30:07 | ok | 0 |  |

### 当前 state

- mode: **available**  week=15  tasks=20  leases=1  debts=0

| 任务 | 状态 | 类型 | 创建 | 原因 |
|---|---|---|---|---|
| GameTools-Update | done | network | 2026-11-30T22:30:02 | 预批准 |
| ??-???????? | done |  | 2026-11-30T23:03:02 | 手动任务：直接放行 |
| 崩铁-货币战争+差分宇宙冲级 | done |  | 2026-11-30T23:06:49 | 手动任务：直接放行 |
| 崩铁-货币战争+差分宇宙冲级 | done |  | 2026-11-30T23:13:01 | 手动任务：直接放行 |
| ??-??????(??) | done |  | 2026-11-30T23:55:00 | 手动任务：直接放行 |
| ??-??????(??) | done |  | 2026-11-30T23:57:50 | 手动任务：直接放行 |
| ??-??????(??) | done |  | 2026-12-01T00:00:03 | 手动任务：直接放行 |
| 鸣潮-声骸强化校准(探针) | done |  | 2026-12-01T00:07:23 | 手动任务：直接放行 |
| 原神换装UI校准 | done |  | 2026-12-01T01:00:34 | 预批准 |
| Purge-Guard | done | file | 2026-12-01T03:50:02 | 预批准 |
| Daily-All | done | game | 2026-12-01T04:10:01 | 预批准 |
| M7A-Relic | done | file | 2026-12-01T04:30:02 | 预批准 |
| ZZZ-Stop | done | file | 2026-12-01T05:30:02 | 预批准 |
| Salvage | done | game | 2026-12-01T05:50:02 | 预批准 |
| M7A-Main | done | game | 2026-12-01T06:24:40 | 预批准 |
| Signin-Morning | done | signin | 2026-12-01T07:20:02 | 签到类：不拦截 |
| 鸣潮-莉莉声骸现有库存最优优化(B) | approved | game | 2026-12-01T07:35:48 | 手动任务：直接放行 |
| 鸣潮-莉莉声骸优化B | done | game | 2026-12-01T07:35:50 | 手动任务：直接放行 |
| MuMu-Close | done | file | 2026-12-01T08:05:02 | 预批准 |
| 鸣潮-莉莉声骸装配收尾 | running | game | 2026-12-01T08:11:10 | 手动任务：直接放行 |

| 租约 | 任务 | 到期 | 过期 |
|---|---|---|---|
| lease-6df8027c | 鸣潮-莉莉声骸装配收尾 | 2026-12-01T10:11:10 |  |

延期记录：**0** 条

## 3. 今夜提交

共 **72** 个提交。以下是最近 15 条（完整列表：`git log --oneline --since="2026-11-30 22:00"`）：

```
918e88d fix(report): digest 时间窗前移到 03:30（覆盖 Purge-Guard）、告警列去掉'查让路'噪音
7361a33 docs(observe): Salvage 未等待 / M7A-Main ok / Signin-Morning 签到豁免生效
4919537 docs(progress): 05:45 检查点——夜间段完成，无待编译项，build/test 绿
37ceb50 docs(observe): Daily-All ok（69.5分钟）+ ZZZ-Stop ok
5e58ab3 docs(observe): M7A-Relic ok + 长短任务并发持租观察
4e3173e docs(observe): 夜间任务执行记录（Purge-Guard ok / Daily-All 启动）
a921e72 docs(progress): 02:30 检查点（无可推进项，保持值守）
49e7909 docs(progress): 夜间任务开跑前第二次基线验证（vet/测试/A-B 全绿）
df9e925 docs(observe): 记录 01:16 第二次自动重导（可重复性 + 租约归零同步）
65e0000 docs(testing): -race 缺口写明真实条件（本机 CGO_ENABLED=0、无 gcc/clang）
1d5cca7 docs(progress): 00:30 检查点记录（无可推进项，保持值守）
8c4a4ce docs(observe): 记录 00:15 首次自动重导全链路成功 + 午夜模式切换
d0715c7 docs(observe): 定位乱码标题根因（stageA-midnight.ps1 缺 charset）+ 修复方案
dba0a2f docs(observe): 记录 v1 第二条乱码标题任务（外部调用方编码问题，非 arbiter）
83050c7 docs(progress): 值守交接（已交付/在跑/等待点/失联兜底）
```

按主题归类：

| 主题 | 条数 |
|---|---|
| 桌面与 UI | 9 |
| 观察工具链 | 21 |
| 测试与修复 | 22 |
| 文档 | 38 |
| 打包 | 3 |

## 4. 验证结果

| 项 | 结果 |
|---|---|
| 便携包 | `arbiter-0.0.1-dev-2d3bc25-win64.zip`（6.5 MB，11-30 23:19） |
| 最近 A/B（手动/对拍） | 2026-12-01 08:12:22 steps=46 diffs=0 result=OK |

## 5. 未闭环项

1. **NSIS 安装包**：本机缺 `makensis`；`wails build -nsis` 会假成功（退出码 0 无产物），`package.ps1` 已加检测并明确提示
2. **`-race` 跑不了**：Windows 的 race detector 需要 cgo，本机 `CGO_ENABLED=0` 且无 gcc/clang；只能在 CI 的 Linux runner 上跑
3. **CI 未入库**：`.github/workflows/ci.yml` 已写好，但推它需要 token 的 `workflow` scope
4. **v1 侧乱码标题**：`wuwa-echo` 的 `stageA-midnight.ps1` 用 `-ContentType 'application/json'` 不带 charset，中文变 `?`；需两处（D:/E:）同步修
5. **桌面壳写操作**只覆盖 批准/释放/删除；改课表、改保留段仍靠 API
6. **切换未进行**：按 `docs/SWITCHOVER-PLAN.md` 走只读并行 → 写路径影子 → 切换

## 6. 建议

- 机器空闲时跑一次 `switchover` 阶段 0/1
- 需要安装包时先装 NSIS，再 `.\scripts\package.ps1 -Nsis`
- **把重导间隔从 1 小时缩到 15 分钟**：今夜观察到 v1 任务结束后，v2 的 `leases` 最长滞后约 50 分钟才归零（05:19 释放 → 06:16 重导），缩短间隔能让活动字段更可信
- 长期观察可把 `sample-parallel.ps1` 做成计划任务
