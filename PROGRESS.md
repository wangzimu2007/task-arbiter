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
- [x] **`internal/core`**：types / window / lease / policy / compat
  - 时间块（busy/free，默认 free，跨零点、前后缓冲、周次）
  - 租约（容量、TTL、过期、宽限、overrun、续租）
  - 准入 `Admit`（Probes 接口 + fail-closed；槽位→前台→显存+算力→内存+CPU）
  - 优先级让路（PriorityRank / IsYieldable / CanPreempt / Blockers）
  - v1 兼容映射（calendar→free 块、reserved→busy 块，课表排前）
- [x] **`internal/core/time.go 里的 Time`**：v1 的时间戳是"无时区本地时间"，
  自定义 `Time` 类型收发（收 RFC3339 也兼容，出固定 `2006-01-02T15:04:05`）
- [x] **`internal/store`**：SQLite（`modernc.org/sqlite`，纯 Go 免 cgo）
  - WAL + `schemaVersion`；表：meta/settings/resources/blocks/registry/protected/windows/tasks/leases/debts/events
  - `Save` 单事务全量替换；`Load` 还原（块按 rowid 保序，课表在前）
  - `StateFromLegacy` / `ImportLegacyInto`：v1 state.json → 时间块 + 各实体
  - 关键列（id/status/holder/expires_at…）单列，完整对象存 data JSON
- [x] 测试：**20 个测试函数**（core 93.7%、store 72%），`go build` / `go vet` / `go test` 全绿
- [x] 依赖管理：`go mod tidy` 需 `GOSUMDB=off` + 本机代理，否则卡 sum.golang.org（IPv6 不通）

## 下一步

1. `internal/adapters`：Windows 探针（nvidia-smi / GetSystemTimes / tasklist / PID 存活），实现 `core.Probes`
2. `internal/api`：HTTP 层，先 `/api/health`、`/api/state`（字段对齐 `docs/API-v1.md`）
3. `cmd/arbiter`：`serve` 子命令（读 SQLite，监听 127.0.0.1:8788 用于对拍）
4. 对拍：同一份 state.json，v1（8787）与 v2（8788）的 `/api/state` 逐字段比较

## 已知坑

- **GitHub 推送**：仓库已配代理 `http://127.0.0.1:7890`（iKuuu）；VPN 断了 push 失败，本地提交不丢
- **CI 文件**：`.github/workflows/ci.yml` 需要 token 有 `workflow` scope，否则推送被拒（`refusing to allow a PAT to create or update workflow`）
- **go.mod 的 go 版本**是 `1.27.4`（本机 go1.27.4），CI 里用 `1.27.x`
- **gofmt**：写文件时容易留 CRLF/空格，提交前跑 `gofmt -w .`
