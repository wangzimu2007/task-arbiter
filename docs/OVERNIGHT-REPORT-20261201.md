# 隔夜报告 · 20261201

> 自动生成于 2026-12-01 07:29，数据源：v1 日志 + 并行采样 + git

## 1. 并行观察（v1 8787 vs v2 8788）

判定口径：时间表派生字段**必须一致**；活动派生字段在重导快照后会分叉，属正常。

```
并行观察小结：E:\task-arbiter-v2\logs\parallel-20261130.csv
  采样点：55 个，2026-11-30 22:42:29 → 2026-12-01 07:27:09

  【必须一致】时间表派生

字段          一致    百分比 次数
--          --    --- --
mode        55/55 100  0
calendar    55/55 100  0
reserved    55/55 100  0
currentWeek 55/55 100  0



  【预期分叉】活动派生（v2 不跑任务，数量本就不同）

字段     一致     百分比 次数
--     --     --- --
tasks  29/55 52.7 26
leases 43/55 78.2 12
debts  55/55  100  0



  vramFree 抖动：平均 0.02 GB，最大 0.24 GB（两边采样时刻不同，属正常）

  刷新事件：8 次，最近一次 2026-12-01 07:17:09
  刷新后采样 1 个，其中 tasks/leases 完全一致 0 个

结论：时间表派生字段全程一致（切换前的核心判据）。

  最后一个采样点：
    v1: mode=available tasks=16 leases=0 week=15
    v2: mode=available tasks=15 leases=0 week=15
```

## 2. 夜间任务结果

| 任务 | 首次 | 最后 | 结果 | 错误 | 关键信息 |
|---|---|---|---|---|---|
| Daily-All | 2026-12-01 04:10:01 | 2026-12-01 05:19:34 | ok | 0 |  |
| M7A-Main | 2026-12-01 06:24:40 | 2026-12-01 06:42:57 | ok | 0 |  |
| M7A-Relic | 2026-12-01 04:30:02 | 2026-12-01 04:30:07 | ok | 0 |  |
| Purge-Guard | 2026-12-01 03:50:02 | 2026-12-01 03:50:07 | ok | 0 |  |
| Salvage | 2026-12-01 05:50:02 | 2026-12-01 05:50:07 | ok | 0 |  |
| Signin-Morning | 2026-12-01 07:20:02 | 2026-12-01 07:20:12 | ok | 0 |  |
| ZZZ-Stop | 2026-12-01 05:30:02 | 2026-12-01 05:30:07 | ok | 0 |  |

### 当前 state

- mode: **available**  week=15  tasks=16  leases=0  debts=0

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

延期记录：**0** 条

## 3. 今夜提交

```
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
9733bd5 docs: 明早执行清单（三步走 + 判据 + 证据路径）
fea4e1b refactor(observe): 抽出 Invoke-Refresh 并去重（同一次迭代不再连刷两次）；烟测通过
b0f871a docs: 04:10 前夜间任务体检（六条全部 Ready、脚本齐全）
25c51b2 docs(progress): 明早报告路径空跑验证通过
154c976 feat(report): ab_compare 写 ab-summary.log，报告优先读它（手动运行也留痕）
000cb16 fix(report): 去掉 digest 重复标题；A/B 日志按 UTF-8 读（之前乱码）
669cd30 docs(progress): 夜间基线验证（vet/测试/A-B 全绿），供明早回归对比
51a94a0 feat(observe): 采样器自愈——8788 连续两次取不到就重导重启，保证整夜观察不断
ac546b2 docs(progress): 今夜 fuzz 覆盖与 BOM 事故记录
c30cd7b docs: OPERATIONS 补 check-bom 说明（并修正标题与代码块之间的空行）
572d95a fix(scripts): parallel-report 丢 BOM 导致 PS5.1 乱码；新增 check-bom.ps1 防复发
644dffa test(core): FuzzAdmit（放行/拒绝原因不变式 + 探针降级必拒），10 秒无异常
0a58270 test(store): FuzzStateFromLegacy（坏 JSON/错类型时间戳不 panic），10 秒无异常
bcab288 test(core): 三个 fuzzer（时钟解析/周次 JSON/块判定），各跑 8 秒无 panic；TESTING 同步
aeaabb9 docs(arch): 并行观察工具链与刷新语义
617dc32 docs: TESTING.md（三层测试 + 行为对拍方法 + 已知缺口 + CI 现状）
00a552b feat(observe): 刷新时写事件日志，报告按刷新点切分统计活动字段
0e8c589 chore: 记录 dist 已用 2d3bc25 重打
2d3bc25 docs(progress): 今夜工具链、A/B 46 步覆盖、观察口径与下一步
f656a27 test(ab): 补 debts/take 场景，46 步全一致（v2 的 taken 字段属契约允许的只增）
7e2342b test(ab): 扩到 45 步（登记同名更新 / 保护名单大小写 / 删除）；全一致
448348d fix(api): calendar 响应按 v1 形状返回 title/type/allowAutomation；A/B 扩到 42 步全一致
cffe5ec feat(report): build-overnight-report.ps1 一键拼装报告（并行统计+夜间任务+提交+验证）；删手写骨架
662d2f6 feat(report): overnight-digest.ps1 自动生成夜间任务结果表（时间窗 04:00-09:00，关键信息去重）
e642b5e docs: 隔夜报告填改动清单与验证结果；运维手册补 refresh-parallel 与判定口径
b94080f feat(observe): 采样器每 6 个点自动重导 v1 快照（默认每小时），并记录刷新日志
41adac1 feat(observe): refresh-parallel.ps1 定期重导 v1 快照，使 tasks/leases 可比（只读 v1、只重建 parallel.db）
e46ef11 test(core): 跨零点 SpanOn / 未知 kind 回退 / 纯网络任务不受降级影响 / 无学期基准的周次（81 个函数）
b71b992 docs: 并行汇总按口径分组（必须一致/预期分叉）+ 隔夜报告框架
fa3e064 test: 补 5 个用例并全部跑通（77 个函数）；重新打包便携 zip
6973ebf test(api): 补课表更新顺序/停用保留段/settings 边界/签到手工 id 四组用例（待空闲窗口验证）
63a69ec docs: 已知限制表（含并行观察口径）+ 整夜值守计划
a35e198 test(desktop): 删除按钮真实点击验证（弹窗→确定→任务与租约一起清掉）
1c9565c style(desktop): 用应用内确认框替代原生 confirm（对齐 Primer/M3/APG）；错误提示改用 toast
dcd7cf0 test(desktop): 真实点击验证批准与释放（截图留证）；agent-desktop 状态目录指到 LOCALAPPDATA
ca09ffa test(ab): serve 增加 -probe fake；A/B 用固定探针，排除真实 GPU 占用对行为判定的干扰
23239bc docs: 第 7 轮（运维手册 + 四条主线收尾状态）
3481398 docs: 运维手册（日常检查/故障码表/备份恢复/并行观察）
38fc6c5 docs: 第 6 轮（README 现状对齐；游戏占用期间只写不编译）
b433925 docs(readme): 更新 v2 现状（对齐/桌面/迁移/打包/观察）+ 修正技术栈（静态 HTML 非 Svelte）
e15ab9e feat(observe): parallel-report.ps1 汇总 v1/v2 逐列一致率与 vram 抖动
03d6a61 docs: 第 4 轮（桌面写操作测试 + 24:00 显示）
888a8ef test(desktop): App 三个写操作 + GetState 的测试；前端 24:00 显示修正
56b5fbc docs: 第 3 轮（NSIS 假成功原因 + 打包脚本修复）
59a7dce fix(pkg): 重写 package.ps1（here-string 结束符被编辑破坏）；NSIS 缺 makensis 时明确跳过
68d432e feat(desktop): 待批准表加删除按钮；package.ps1 显式检测 makensis（wails 缺 NSIS 时假成功）
a9bc387 docs: 今夜第 2 轮（打包实测 + NSIS 待查）
65666f1 feat(pkg): package.ps1 产出便携 zip（实测解压即用）；docs: ARCHITECTURE 分层与兼容策略
efb3261 feat(desktop): 批准/释放/删除下沉为 api.Server 方法；桌面壳接写操作（前端按钮 + confirm）
1274f29 docs: 托盘与关窗行为记录
103b2ad feat(desktop): 托盘（绿/红随 mode）+ 关窗只隐藏不退出；托盘就绪写日志取证
d67c2e3 docs: 桌面外壳与定时对拍记录
d52e766 feat(schedule): 每日 A/B 对拍计划任务（静默 VBS + UTF-8 日志）；忽略 logs/
8e86838 feat(desktop): Wails 桌面外壳（状态/账本/租约/待批准/今日时段）+ 修 CPU 探针 FILETIME 溢出
e0ffb23 docs: 22:00 检查点补记（policy 复核 + 死配置 + 切换要点）
2414928 docs: 切换演练方案（4 阶段 + 回滚 + 已知差异）
4f95972 test(core): 钉住 v1 POLICY 的 12 类预算与阈值；确认两个死配置键未实现
```

## 4. 验证结果

| 项 | 结果 |
|---|---|
| 便携包 | `arbiter-0.0.1-dev-2d3bc25-win64.zip`（6.5 MB，11-30 23:19） |
| 最近 A/B（手动/对拍） | 2026-12-01 02:17:37 steps=46 diffs=0 result=OK |

## 5. 未闭环项

1. NSIS 安装包：缺 `makensis`；`wails build -nsis` 会假成功（退出码 0 无产物），`package.ps1` 已加检测
2. 桌面壳写操作只覆盖 批准/释放/删除；改课表、改保留段仍靠 API
3. 切换尚未进行：按 `docs/SWITCHOVER-PLAN.md` 走只读并行 → 写路径影子 → 切换

## 6. 建议

- 机器空闲时跑一次 `switchover` 阶段 0/1
- 需要安装包时先装 NSIS，再 `.\scripts\package.ps1 -Nsis`
- 长期观察可把 `sample-parallel.ps1` 做成计划任务
