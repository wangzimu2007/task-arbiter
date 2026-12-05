# health.commit / buildinfo 注入回执

> 2026-12-05 12:00；task-arbiter v2
> 来源：`.handoff/20261205-105900-health-commit-buildinfo.md`

## 处理

已改 `scripts/deploy-elevated.ps1` 的服务构建段：

- 复用 `scripts/release-lib.ps1::Get-GoLdflags`；
- 注入 `Version/Commit/BuildTime` 到 `internal/buildinfo`；
- helper 失败时回退裸 `go build`，不阻塞部署；
- 只改部署脚本，未部署、未重启 live 服务。

## 验证

- `check-bom.ps1`：OK，BOM/Parser 全过；
- `go test ./cmd/arbiter -run TestBuildInfoLdflagsInjection`：PASS；
- 用同一 helper 临时构建 CLI 并跑 `version -json`：
  - `commit=ac779da`
  - `buildTime=2026-12-05T03:56:50Z`
  - `version=0.0.1-dev`
- 当前 live `GET /api/health` 仍是 `commit=unknown`；下一次维护部署后才变。

## 回滚

- 部署脚本备份：`scripts\deploy-elevated.ps1.bak-20261205-115641`
- 或回滚该提交；不影响现有 service/registry。

## 2 行回执

````
【回执】20261205-105900-health-commit-buildinfo
1 处理：已加入 deploy-elevated.ps1：复用 Get-GoLdflags 注入 Version/Commit/BuildTime，失败回退裸构建；未部署、未重启
2 验收：check-bom/parser OK；TestBuildInfoLdflagsInjection PASS；临时 CLI version -json 显示 commit=ac779da/buildTime=2026-12-05T03:56:50Z/version=0.0.1-dev；live health.commit 要等下一次部署
````
