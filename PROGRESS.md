# 进度

更新时间：2026-11-30 18:05

## 目标

把 v1（Python）的 task-arbiter 移植成 Go + Wails 桌面应用，**API v1 逐字节兼容**（13 条计划任务在用）。

## 三条纪律（每轮必守）

1. **只用 E 盘**：仓库 `E:\task-arbiter-v2`、`GOCACHE=E:\Go\cache`、`GOMODCACHE=E:\Go\mod`；不往 D 盘写
2. **限量并发**：构建 `go build -p 2 ./...`，测试 `GOMAXPROCS=2 go test ./...`
3. **有游戏只写不编译**：编译或跑测试前先查 `GET http://127.0.0.1:8787/api/state`，有 `kind=game` 租约或游戏进程在跑就只写代码

## 已完成

- [x] 仓库初始化（README / LICENSE / docs，已推送）
- [x] Go 1.27.4（E:\Go，零 UAC，PATH/GOCACHE/GOMODCACHE 已配）
- [x] 目录骨架：`cmd/arbiter`、`internal/{core,store,adapters,api}`、`web`、`.github/workflows`
- [x] `go mod init github.com/wangzimu2007/task-arbiter`
- [x] `go build ./...` / `go vet ./...` 通过，`go run ./cmd/arbiter` 输出正常
- [x] CI 三平台矩阵（build / vet / test）

## 下一步（20:30）

1. `internal/core/types.go`：State / Task / Lease / Debt / **Block / Timetable / Policy**
   - 时间块模型以 `docs/V2-PLAN.md` 第十三节为准：两档 `busy`/`free`，默认 `free`
   - `calendar`/`reserved` 都是 Block 的兼容映射，**不要建两套结构**
2. 时间窗判定：覆盖当前时刻的块用其 Policy，否则 DefaultPolicy
3. 同时派 `ux-research` 子代理调研 UI 参考（见 V2-PLAN 第十四节）

## 待决问题

- 无

## 已知坑

- GitHub 推送需要走代理：仓库已配 `http.proxy=http://127.0.0.1:7890`（iKuuu）；VPN 断了 push 会失败，本地提交不丢
- SKILL.md 不能用编辑工具改，必须整文件重写且无 BOM