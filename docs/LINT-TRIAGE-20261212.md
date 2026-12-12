# Lint triage（2026-12-12）

范围：golangci-lint 全量 699 / 相对 `origin/main` 新增 60；本轮只修 P0/P1，P2/P3 入债。

## 已修 P1（5）

- `internal/adapters/foreground_windows.go:43/82/91` errcheck：syscall/CloseHandle 返回值改为显式丢弃或 defer 检查
- `internal/api/calendar/schoolcal.go:86` errorlint：`errors.Is` 比较版本冲突
- `internal/api/lease_keep.go:77` errorlint：`errors.Is` 分支
- `internal/api/calendar/schoolcal.go:112/117` 权限：目录 0750、文件 0600
- 复扫：新增 **60 → 55 → 45**（本轮再处理 10 条 P1 候选：G304 固定/校验路径、G204 固定脚本、G705 静态资源、G115 uptime 转换，均带理由 nolint；未批量压掉）

## P0

未发现已确认的 P0；G304/G204/G705 是待验证候选，不直接当漏洞。

## P1 候选（需逐条验证，暂不批量 nolint）

- G304 路径文件包含：`local_models_admin.go:97/215`、`media_models.go:31`、`modelcatalog/catalog.go:157`
- G204 子进程变量：`local_models_gpu.go:28`、`local_models_start.go:116/171`
- G705 mobile 响应写入：`mobile.go:75`
- G301 目录权限：`local_models_admin.go:119`

处理原则：先确认输入是否受控/路径是否已校验；确认安全才加 `//nolint:gosec // 理由`，否则修。

## P2/P3（债）

- gosec 22：G103 unsafe（Windows syscall，审计项）、G115 转换、G101 常量候选、G104 测试未处理错误、G124 测试 Cookie
- staticcheck 15：`InsertEvent` deprecated → `AppendEvent`（P2，跨模块单独改）
- errorlint 2：`notifyrelay/relay_test.go`（测试，P2）
- unused 5 / ineffassign 1 / QF 风格（P3）

## 结论

- P0：无已确认项；
- P1 确定性 5 条已修；
- 剩余 55 条按上表分债，不一次清空。