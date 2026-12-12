# Go 静态门禁（golangci-lint v2）

状态：2026-12-12 接入；**只卡新增**，历史债可见但不阻断。

## 一条命令（干净 clone / CI）

```bash
golangci-lint run --config .golangci.yml --new-from-rev origin/main ./cmd/... ./internal/...
```

本地已有运行数据目录（`data\backups` ACL 可能拒绝遍历）时也用这条；它等价于只检查代码包，不扫运行数据。
本地预提交（只检查未提交改动）可用：

```bash
golangci-lint run --config .golangci.yml --new-from-rev HEAD ./cmd/... ./internal/...
```

## 基线

- golangci-lint：2.16.0
- 配置：`.golangci.yml`（`standard` + `gosec/bodyclose/errorlint/nilerr`）
- 首次全量：**699** 条（历史债，不阻断）
- 相对 `origin/main` 的新增：**60** 条（接入时的存量新增，修完即可让门禁清零）
- 历史约：**639** 条

首跑新增前 5 条：

1. `internal/adapters/foreground_windows.go:43:33` errcheck：`fgGetWindowThreadProcessID.Call` 返回值未检查
2. `internal/adapters/foreground_windows.go:82:21` errcheck：`fgCloseDesktop.Call` 未检查
3. `internal/adapters/foreground_windows.go:91:27` errcheck：`windows.CloseHandle` 未检查
4. `internal/api/calendar/schoolcal.go:86:6` errorlint：用 `==` 比较包装错误，应 `errors.Is`
5. `internal/api/lease_keep.go:77:3` errorlint：对 error 做 switch，应 `errors.Is`

## 规则

- 不修历史问题；新代码不得引入新问题。
- 紧急例外：`//nolint:<linter> // 理由`，提交信息必须写明原因。
- 不要为了清零而全量 `//nolint`；历史债按模块逐步修。

## 参考

- https://golangci-lint.run/docs/welcome/faq/ （大项目只卡新增：`--new-from-rev` / `--new-from-merge-base`）
- https://golangci-lint.run/docs/configuration/file/