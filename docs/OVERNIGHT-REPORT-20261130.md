# 隔夜报告 · 20261130

> 自动生成于 2026-11-30 23:27，数据源：v1 日志 + 并行采样 + git

## 1. 并行观察（v1 8787 vs v2 8788）

判定口径：时间表派生字段**必须一致**；活动派生字段在重导快照后会分叉，属正常。

```
并行观察小结：E:\task-arbiter-v2\logs\parallel-20261130.csv
  采样点：7 个，2026-11-30 22:42:29 → 2026-11-30 23:25:37

  【必须一致】时间表派生

字段          一致  百分比 次数
--          --  --- --
mode        7/7 100  0
calendar    7/7 100  0
reserved    7/7 100  0
currentWeek 7/7 100  0



  【预期分叉】活动派生（v2 不跑任务，数量本就不同）

字段     一致   百分比 次数
--     --   --- --
tasks  6/7 85.7  1
leases 7/7  100  0
debts  7/7  100  0



  vramFree 抖动：平均 0.09 GB，最大 0.24 GB（两边采样时刻不同，属正常）

结论：时间表派生字段全程一致（切换前的核心判据）。

  最后一个采样点：
    v1: mode=reserved tasks=4 leases=1 week=15
    v2: mode=reserved tasks=4 leases=1 week=15
```

## 2. 夜间任务结果

（日志存在，但 04:00–09:00 窗口内没有任务记录：D:\AI\task-arbiter\logs\wrap-20261130.log）

### 当前 state

- mode: **reserved**  week=15  tasks=4  leases=1  debts=0

| 任务 | 状态 | 类型 | 创建 | 原因 |
|---|---|---|---|---|
| GameTools-Update | done | network | 2026-11-30T22:30:02 | 预批准 |
| ??-???????? | done |  | 2026-11-30T23:03:02 | 手动任务：直接放行 |
| 崩铁-货币战争+差分宇宙冲级 | done |  | 2026-11-30T23:06:49 | 手动任务：直接放行 |
| 崩铁-货币战争+差分宇宙冲级 | running |  | 2026-11-30T23:13:01 | 手动任务：直接放行 |

| 租约 | 任务 | 到期 | 过期 |
|---|---|---|---|
| lease-1e3b56c9 | 崩铁-货币战争+差分宇宙冲级 | 2026-12-01T03:43:02 |  |

延期记录：**0** 条

## 3. 今夜提交

```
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
f3167e9 docs: 今晚总账与明早建议
2dd9fbb feat: policy 全量字段 + 优雅退出（SIGINT 收尾 5 秒再退）
e7b9a3b docs: 状态字段补全与事故记录
97b2591 fix(test): awayWindows 在 8 天窗口里周一会出现两次，修正断言（上一提交带了红测试）
c72f5c9 feat(state): awayWindows/pending/expiredLeases 字段；A/B 37 步全一致（含空 weeks 语义）
b223bda feat(migrate): state.json → SQLite 迁移脚本（预览/备份/数量验收/自动回滚）+ arbiter verify
7ba5a80 docs: 当前时段字段与 A/B 加深对比
e4e9fa2 feat(state): currentAway/currentReserved 字段；A/B 的 state 对比加深到当前时段
273b760 feat(registry): 登记表增删 + /api/health 改用轻量探活；对拍 36 步全一致
a75383b docs: A/B 34 步全一致；记录销账未释放还原租约的真 bug
9b007b7 fix(debts): 销账时释放还原租约（A/B 发现的白占 gpu）；对拍扩到 34 步全一致
72e1070 feat(debts): due/take/repay-start/request-repay（归还下限 VRAM 0.5/RAM 2，幂等复用租约）
342e74e feat(signin): signinLog 表 + /api/signin/done,/reset；签完的窗口当天不再拦人（含 result=signed 自动标记）
0fc3504 docs: A/B 扩到 25 步全链路一致；记录 3 处错误码/幂等语义
0873150 test(ab): 对拍扩到 25 步全链路；按 v1 源码对齐 not approved 文案、幂等 release、pending 原因
8bc6512 test: A/B 对拍脚本（v1 进程内 + v2 临时库），17 项全部一致；按 v1 源码修正保留时段规则与响应形状
b065cfd feat(api): protected/signin/debts/free-slots 接口；50 个测试
77c8608 fix(store): 读-改-写全程加锁（Update/UpdateIf/UpdateAlways），修过期清理与 API 的丢更新
fa31b10 feat(api): 课表/保留段/让路查询/设置接口 + 过期清理定时器；42 个测试
ed2fff5 feat(api): 写接口（tasks/approve/acquire/release/renew）+ 让路与签到窗口语义；37 个测试
3bf298b docs: 记录对拍结果与两处真实数据差异（weeks 数组、x/sys 缺 API）
0fc957c feat(adapters+api): Windows 探针 / HTTP 层 / serve 命令；对拍 v1 十项全一致
ae7b314 chore: go mod tidy（sqlite 提为直接依赖，离线只读构建可过）
773b5cb feat(store): SQLite 持久化 + v1 state.json 导入（含本地时间类型，20 个测试）
bef3db6 feat(core): 准入策略 + v1 兼容映射（calendar/reserved → 时间块，覆盖 94.5%）
5263453 feat(core): 时间块与租约核心（types/window/lease，覆盖 95.9%）
b88ff88 chore: Go 骨架（cmd/internal 分层；CI 待 workflow scope 后补）
d740c2a docs: 增加 UX 调研强制步骤（参考成熟软件，带来源）
3ac0bba docs: 时间块配色定为绿=可用/红=保留，补无障碍要求
1a37498 docs: 时间块模型定为 v2 核心（保留/可用两档，默认可用）
8fdd323 docs: 学期管理改为可选模块，核心不假设课表存在
7fdf1b1 docs: 补充学期管理 backlog 与时间表维护规范
5ea03af docs: 补充保留时段批准语义（approvedAt 60 分钟内放行）
e2cbc4b fix: LICENSE 恢复标准换行格式
162a60c chore: 初始化仓库（README / LICENSE / API 契约 / v2 规划）
```

## 4. 验证结果

| 项 | 结果 |
|---|---|
| 便携包 | `arbiter-0.0.1-dev-2d3bc25-win64.zip`（6.5 MB，11-30 23:19） |
| 最近 A/B（手动/对拍） | 2026-11-30 23:27:09 steps=46 diffs=0 result=OK |

## 5. 未闭环项

1. NSIS 安装包：缺 `makensis`；`wails build -nsis` 会假成功（退出码 0 无产物），`package.ps1` 已加检测
2. 桌面壳写操作只覆盖 批准/释放/删除；改课表、改保留段仍靠 API
3. 切换尚未进行：按 `docs/SWITCHOVER-PLAN.md` 走只读并行 → 写路径影子 → 切换

## 6. 建议

- 机器空闲时跑一次 `switchover` 阶段 0/1
- 需要安装包时先装 NSIS，再 `.\scripts\package.ps1 -Nsis`
- 长期观察可把 `sample-parallel.ps1` 做成计划任务
