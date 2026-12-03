# 交接卡：Round6 外部自动化纳管

> 生成：2026-12-04 01:00
> 状态：P0 完成；P1 Lumine2 仅 dry-run

## 目标

给不经 DSH/MCP 启动的外部程序提供托管启动/确认领养；未纳管只观测，不自动接管/不杀进程。

## 已完成

- `scripts/arbiter-run.ps1`：manual 租约托管启动，release 带 CARD-2 三字段；
- `scripts/arbiter-adopt.ps1`：已有 PID 补租约，退出自动 release，不杀；
- `scripts/lib/arbiter-job.ps1` + selftest：Job Object `KILL_ON_JOB_CLOSE`，回退 taskkill；
- `scripts/run-lumine2-managed.ps1`：Lumine2 单任务 dry-run（32K）；
- docs：`EXTERNAL-RUN.md`、`EXTERNAL-ADOPT.md`、`LUMINE2-MANAGED.md`、`MORNING-REPORT-ROUND6.md`；
- commits：`31c63d6`、`ba94593`；HEAD 以 git 为准。

## 关键命令

```powershell
cd E:\task-arbiter-v2
powershell -NoProfile -File .\scripts\arbiter-run.ps1 -Title "test" -Command "cmd /c exit 0" -Resources cpu -DurationMin 5
powershell -NoProfile -File .\scripts\arbiter-adopt.ps1 -ProcessId <pid> -Resources cpu -DryRun
powershell -NoProfile -File .\scripts\run-lumine2-managed.ps1 -LumineRoot C:\lumine2 -DryRun
```

## 坑

- `.ps1` 必须 UTF-8 BOM + CRLF；`lib` 曾缺 BOM 被 check-bom 拦住。
- `arbiter-run` 的 Job 绑定存在“先启动后绑定”的极小竞态，已写进 docs。
- `-Execute` Lumine2 未实现，避免无人值守误启动游戏。

## 下一步

1. 真实外部程序用 `arbiter-run` 实跑（用户给命令）；
2. 用户确认游戏可操作后实现 Lumine2 执行器；
3. 可选：CREATE_SUSPENDED、jobMode 入 history/审计。

## 不要再做

- 不自动领养未知进程；不自动杀；不 per-process VRAM 限额。
