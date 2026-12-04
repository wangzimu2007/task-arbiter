# CARD-9：日历按日期事件 + 月视图（跨模块）

> 2026-12-04 23:35；task-arbiter v2
> 状态：Lead 自做（不转交）；Phase 1 已完成，Phase 2 进行中
> 上游计划：`.handoff/20261204-230500-ui-night-plan.md`
> 接收方：task-arbiter v2 Lead 自做；后端切片已完成，UI/月视图继续；fresh verifier 复核

## 为什么跨模块

Phase 2 需要同时改：

- `internal/core`：`Block` 增加按日期事件，`PolicyAt`/`ActiveAt` 识别日期；
- `internal/api/calendar`：保存/校验/回显按日期事件；
- `cmd/desktop/frontend/dist/index.html`：排期页月视图、按日期事件编辑；
- 前端 headless 夹具与 Go 测试。

因此**不能开两个 writer 同时改同一个 `index.html`**；也不能让前端先猜后端接口。

## 调度编排（建议）

| 顺序 | 角色 | 写入范围 | 是否可并行 |
|---|---|---|---|
| 1 | backend implementer | `internal/core/**`、`internal/api/calendar/**`、对应 `*_test.go`、docs | 不并行写前端 |
| 2 | UI implementer（接口冻结后） | `cmd/desktop/frontend/dist/index.html`、`cmd/desktop/frontend/tools/scenarios.mjs` | 不并行写后端/同一文件 |
| 3 | verifier（fresh、只读） | 无 | 最后一棒，独立跑测试 |

若只有一个可派 agent：**一个 implementer 串行做 1→2，再 fresh verifier**，不要硬拆团队。

## 目标与接口（先冻结，再写代码）

### 1. Block 增加日期事件

在 `core.Block` 增加：

```go
// Date 是 YYYY-MM-DD 的一次性事件日期；非空时只在这一天生效，忽略 Days/Weeks。
Date string `json:"date,omitempty"`
```

规则：

- `Date == ""`：保持现有每周/周次行为，旧数据字节不变；
- `Date != ""`：只按日期匹配；`Days` / `Weeks` 不再参与；
- `Date` 校验：`time.ParseInLocation("2006-01-02")`，合法日期；
- 旧 API/旧客户端不传 `Date`，行为不变；
- 一次性事件可没有 `Days`；API 校验改为“Date 非空 **或** Days 合法”。

### 2. API 契约

`internal/api/calendar/validate.go` 的 `BlockReq` 增加 `Date string`；`mutate.go` 保存/回显；`/api/state.timetable.blocks` 自动带出。

### 3. 判定

`internal/core/window.go`：

- `ActiveAt`：`Date` 非空时只在 `t` 的本地日期等于 `Date` 时通过；
- `PolicyAt`/`AdmissionAt` 复用 `ActiveAt`，重叠裁决仍走现有 `blockWins`；
- `Weeks` 只在 `Date == ""` 时生效。

### 4. 前端

- 排期页新增**月视图**（复用现有 `state.timetable.blocks`，不要新增第二套队列/状态）；
- 无 `termStart`：日历完全可用，按日期显示事件，不显示第 N 周；
- 有 `termStart`：月视图叠加第 N 周与日期范围；按周课程仍按原逻辑；
- 一次性特殊日程用 `Date` 保存，不依赖学期；
- 保留现有周/日/议程视图，不破坏拖拽/编辑/ICS。

## 验收

```text
go test ./internal/core ./internal/api/calendar ./internal/api
node cmd/desktop/frontend/{i18n,ui,metrics,devices}.test.js
powershell -File scripts/ui-headless-test.ps1 -Scenario boot
```

必须覆盖：

- 日期事件只命中指定日期，前后一天不命中；
- 日期事件与每周重叠时按既有 `blockWins` 裁决；
- 无 termStart 时事件/月视图正常，不出现“未设置学期”错误态；
- 旧 blocks（无 date）行为不变；
- 空日期/非法日期 400；
- 月视图/周视图切换、点击日期、编辑一次性事件；
- Phase 1 的六卡、前台分类、时间卡不回归。

## 边界 / 禁止

- 只改 `E:\task-arbiter-v2`；
- 不碰 `D:\AI\task-arbiter` v1；
- 不碰 Strata 计划任务/VBS/wrap-task/Strata 周检；
- **后端服务改动不要自行重启生产服务**；需要重启时先报维护窗口；
- UI 部署可走 `ArbiterDeploy`（Last Result 必须 0），不要手工替换；
- 后端/前端同一文件同一时间只一个 writer；
- 不把 Phase 2 塞进 Phase 1 的提交历史。

## 回滚

- `Date` 字段可选，旧数据/旧客户端不受影响；
- 回滚后端：恢复旧二进制；新日期事件可保留但旧代码忽略 `Date`；
- 回滚前端：回退 `index.html` 到 Phase 1 commit；
- 改前备份 `data/arbiter.db`（只读备份，不迁移）。

## 5 行回执（必须）

````
【回执】CARD-9-calendar-date-events
1 改了什么：
2 怎么验的：
3 备份/回滚：
4 未做项：
5 风险提示：
````
