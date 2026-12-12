# BRIEF：lint-triage 小工具

## 目标
把 golangci-lint 文本输出汇总成 Markdown：按 linter 计数、列前 N 条，供 triage 使用。

## 验收
- `scripts/lint-triage.ps1 -LogPath <file>` 输出 Markdown 表格；
- 计数与输入匹配；
- 无硬编码仓库路径；
- PowerShell 5.1 Parser + UTF-8 BOM 通过；
- 用现有 `golangci` 日志跑一次通过。

## 不做
不改 lint 配置、不自动修代码、不联网。
