# 进度

更新时间：2026-11-30 21:40

## 目标

把 v1（Python）的 task-arbiter 移植成 Go + Wails 桌面应用，**API v1 逐字节兼容**（13 条计划任务在用）。
契约见 `D:\AI\task-arbiter\docs\API-FREEZE.md`；架构见 `docs/V2-PLAN.md`。

## 三条纪律（每轮必守）

1. **只用 E 盘**：仓库 `E:\task-arbiter-v2`、`GOCACHE=E:\Go\cache`、`GOMODCACHE=E:\Go\mod`
2. **限量并发**：`go build -p 2 ./...`、`GOMAXPROCS=2 go test ./...`
3. **有游戏只写不编译**：编译前查 `GET http://127.0.0.1:8787/api/state`，`ledger.foreground.busy` 为真就只写代码
4. **绝不修改 `D:\AI\task-arbiter`** 的运行时代码与 `state.json`

## 已完成

- [x] 仓库骨架（cmd/internal/{core,store,adapters,api}、web、docs）
- [x] CI 已写好但**暂未入库**：token 缺 `workflow` scope，`.github/workflows/ci.yml` 在本地且被 .gitignore 忽略；补权限后 `git add -f` 收编
- [x] **`internal/core/types.go`**：State / Task / Lease / Debt / Block / Timetable / Policy / Registry / Protected / Window
- [x] **`internal/core/window.go`**：时间块判定
  - `ParseClock`（支持 `24:00`）、`WeekOf`（学期第几周）、`WeekMatches`（`1-16` / `单周` / `双周` / 逗号列表）
  - `Block.ActiveAt`：星期 + 时段 + **跨零点** + 前后缓冲 + 周次
  - `Timetable.PolicyAt`：先定义者优先（课表块排在保留段之前即可复现 v1 的"课表优先"）；未命中用 `DefaultPolicy`（默认 free）
  - `ModeAt`：映射回 v1 的 `available` / `reserved`
- [x] **`internal/core/lease.go`**：`Usage` / `Allocate` / `MarkExpired` / `Renew` / `HolderLease`
  - `MarkExpired` 实现 v1 语义：过期先标 `expired` 仍占槽 → 宽限后持有进程**存活则保留并标 overrun**，进程已死才释放
- [x] 单元测试：**10 个测试函数（表驱动共 40+ 用例）**，`go test -cover` = **95.9%**
- [x] `go build` / `go vet` / `go test` 全绿

## 下一步

1. `internal/core/policy.go`：把 v1 的准入判定搬过来（GPU 显存/算力、RAM、CPU、前台探测的**接口化**；平台相关走 adapters）
2. v1 兼容映射：`calendar[]` → `Block{Policy:free}`、`reserved[]` → `Block{Policy:busy}`，以及 `Task/Lease/Debt` 的 JSON 字段对齐 `docs/API-v1.md`
3. `internal/store`：SQLite 建表 + 从 `state.json` 导入
4. `internal/api`：HTTP 层（先 `/api/health`、`/api/state`）

## 已知坑

- **GitHub 推送**：仓库已配代理 `http://127.0.0.1:7890`（iKuuu）；VPN 断了 push 失败，本地提交不丢
- **CI 文件**：`.github/workflows/ci.yml` 需要 token 有 `workflow` scope，否则推送被拒（`refusing to allow a PAT to create or update workflow`）
- **go.mod 的 go 版本**是 `1.27.4`（本机 go1.27.4），CI 里用 `1.27.x`
- **gofmt**：写文件时容易留 CRLF/空格，提交前跑 `gofmt -w .`
