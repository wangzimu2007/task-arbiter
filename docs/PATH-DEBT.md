# 路径债收口（2026-12-03 18:00）

## 最终结构

- 自动化客户端：`E:\tools\bgi-scan\arbiter-client\`
  - `wrap-task.ps1`（从 v1 迁入，根路径 = `$PSScriptRoot`）
  - `arbiter.ps1`（兼容 CLI，HTTP 8787）
  - `scripts\report-process-tree.ps1`
  - `logs\` / `deferred\` / `backup\`
- 14 个 `E:\tools\bgi-scan\launch\*.vbs` 从自身位置推导 `bgiRoot`，调用
  `bgiRoot\arbiter-client\wrap-task.ps1`；UTF-16LE+BOM。
- v1 目录 `D:\AI\task-arbiter` 已移入
  `D:\AI\task-arbiter-v1-archive-20261203\restored-20261203-1800`（保留回滚）。

## 关联脚本

- `daily-audit.ps1`、`enforce-silent-launch.ps1`、`m7a-*.ps1`、`zzz-weekly.ps1`、
  `wuwa-echo\scripts\run-cultivation.ps1`、`_deprecated\stageA-midnight.ps1` 全部改为
  `arbiter-client` 相对路径。
- 活跃引用 `D:\AI\task-arbiter` = 0（E:\tools / repo scripts/docs 扫描）。

## 验证

- 14 VBS：UTF-16LE+BOM、client 路径、无 v1 引用；
- 11 个外部/客户端 PS1：BOM=True、PS5 Parser 0 错；
- `bom-guard` client 3 脚本 exit 0；
- VBS + wrapper `-DryRun` 冒烟成功（租约申请/释放正常，不执行目标脚本）；
- `arbiter.ps1 status` 可读 v2 服务。

## 回滚

- VBS/v1 备份：`deploy-artifacts\path-debt-backup-20261203-180018\`
- v1 目录归档：`D:\AI\task-arbiter-v1-archive-20261203\restored-20261203-1800`
