# 目标文本（供 create_goal 复用）

> 用途：谷时开工时若当前没有 goal，用下面这段原文调用 `create_goal`。
> 保持与用户确认过的组织方式一致；改动请同步改本文件。

---

把 task-arbiter v2 推到「能替代 v1 的完整版」，用**并行智能体团队 + 独立 review**推进，最后出验收报告。

工作目录 E:\task-arbiter-v2。**绝不修改 D:\AI\task-arbiter 的代码与 state.json；不在 8787 上做写操作**（用户明确批准除外）。实验一律用副本库 data\*.db。

## 时间纪律（用户指定）
谷时 = 工作日 **12:00–14:00** 与 **18:00–次日 09:00**；**周末从周五 18:00 连续到周一 09:00（不打断）**。
- 谷时内：可编译、测试、A/B、开桌面壳、装服务。
- 非谷时（工作日 09:00–12:00、14:00–18:00）：只读代码、写文档、写不编译的代码、commit。
- 每轮开头先判断是否谷时；定时任务（12:00/18:00 开工、09:00/14:00 收工）会提醒。
- **不要自己 pause 本目标**：pause 之后模型无法 resume，会把自己锁死；结束时只降速，不做 pause。

## 组织方式：并行团队 + 独立 review

**分支 A｜服务化收尾**（own: cmd/arbiter/**）
验证未编译的改动（main.go/service.go 签名、shadow、addr、路径环境变量）；产出 docs/SERVICE.md。

**分支 B｜桌面功能**（own: cmd/desktop/**、cmd/desktop/frontend/dist/index.html）
补课表/保留段/设置的读写（前端 + App 绑定 + Go 测试）；设计见 docs/DESIGN-B-DESKTOP.md；产出截图 + docs/DESKTOP.md。

**分支 C｜duration-stats API**（own: 新建 internal/api/durationstats*.go）
`GET /api/duration-stats` 聚合 logs/durations.csv；设计见 docs/DESIGN-C-DURATION-STATS.md；契约只增不改。

**Review 角色（独立，不写业务代码）**
每个分支完工后启动一个 fresh subagent 做 reviewer：只读 diff、独立跑 go build / go vet / go test / ab_compare.py，按 docs/REVIEW-BRIEF.md 的格式输出问题。由 lead 修，修完复验一次；两次通过才合并。

**并行规则**
同一文件只由一个分支改；公共改动（api 类型等）由 lead 串行做。合并前 lead 自己再跑 build + test + A/B（46 步必须 0 差异）。

## P0 / P1
P0-1 服务化（A）；P0-2 切换演练（阶段 2 影子 → 阶段 3 wrapper 演练 → 阶段 4 回滚演练，**切换本身必须先问用户**）；P0-3 安装包（makensis 缺则文档说明 + 便携 zip 可用）。
P1 至少两项：桌面课表编辑（B）、duration-stats（C）、CI 入库（token 缺 workflow scope 则记录）。

## 工程纪律
每块：代码 → build/test 绿 → commit → push → 更新 PROGRESS.md；修 bug：先复现 → 写测试 → 修 → 验证；改 .ps1 后必须跑 scripts\check-bom.ps1。

## 轮次与接续
120 轮。**若轮次用尽但工作未完成，新建接续目标**（读 PROGRESS.md + 本完成标准继续）。

## 完成标准
P0 三项全绿 + P1 至少两项 + docs/V2-COMPLETE-REPORT.md（做了什么/证据/未闭环/切换建议/回滚步骤）。
