# registry mode P0/P1 部署回执

> 2026-12-05 10:40；task-arbiter v2
> 对应：`20261205-102200-registry-mode-migration.md`、`20261205-102500-registry-mode-p0.md`

## 部署事实

- 代码 commit：`9294bc8`
- 部署时间：`2026-12-05T10:36:58+08:00`
- 部署方式：`ArbiterDeploy` 任务，`deploy.ps1 -Force`（服务重建+重启，桌面替换）
- 服务：`health.ok=true`、`pid=6052`、`version=0.0.1-dev`、`health.commit=unknown`（buildinfo 未注入 commit）
- 部署前快照：`arbiter-20261205-103639.db`
- 部署前：`leases=0`、`pending=6`；部署后：`leases=0`、`pending=6`，任务状态未丢
- `/api/state.registry`：43/43 条都有 `mode` 键（旧值为空串），调度侧前置探测可通过
- **未迁移任何 registry 数据**；`mode` 实际值仍待调度侧迁移
- 部署后 `mode=reserved`（时间表状态，不是 registry mode）

## 验证

- `go build ./cmd/... ./internal/...` 通过
- `go test -p 1 ./cmd/... ./internal/...` 通过
- `TestRegistryModeField`、`TestLeaseOwnsForeground`、`TestRecordDurationOptionalFields` 通过
- 桌面 hash `953aada9...`；服务 pid `6052`
- 未运行 scheduler 的 migrate/checker（由调度侧执行）

## 回滚

- DB 快照：`arbiter-20261205-103639.db`
- 代码回滚到部署前 commit；服务用旧二进制重启
- registry 数据尚未迁移，无需回滚 mode 数据

## 5 行回执

````
【回执】registry-mode-P0P1-deploy
1 改了什么：registry.mode + API 校验/兼容/state 始终输出 mode；history 增加 foregroundSeen/foregroundProcess 并按 lease 进程树归因；代码 commit 9294bc8
2 怎么验的：go build + go test -p1 ./cmd/... ./internal/... 全过；部署后 health.ok=true pid=6052；/api/state.registry 43/43 含 mode 键；leases=0 pending=6；ArbiterDeploy Last Result=0
3 备份/回滚：部署前 DB 快照 arbiter-20261205-103639.db；代码/旧二进制可回滚；未迁移 registry 数据
4 未做项：未执行 43 条 mode 数据迁移；未切 checker 数据源；health.commit 仍为 unknown（buildinfo 未注入）
5 风险提示：live 服务已接受 mode 但旧条目值为空；调度侧迁移前需确认 registry 数据；重启未丢 pending=6
````
