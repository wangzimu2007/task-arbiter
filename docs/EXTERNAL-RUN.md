# 外部程序托管启动：`arbiter-run.ps1`

## 用途

给“不由 DSH/MCP 启动”的外部程序补一条租约：先建 manual 任务、acquire，再启动命令，退出时 release。适用于模型、下载器、一次性游戏工具等。

## 示例

```powershell
# 只预览，不创建任务
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\arbiter-run.ps1 `
  -Title "我的实验" -Command "C:\path\app.exe" -Resources gpu,cpu -DurationMin 60 -DryRun

# 托管启动（退出后自动 release）
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\arbiter-run.ps1 `
  -Title "我的实验" -Command "C:\path\app.exe --flag" -Resources gpu,cpu -DurationMin 60
```

## 参数

- `-Title`：任务标题。
- `-Command`：交给 `cmd.exe /c` 的命令；复杂参数自行加引号。
- `-Resources`：默认 `cpu`；可传 `foreground,gpu,cpu`。
- `-DurationMin`：预估分钟，默认 60。
- `-TtlMin`：租约 TTL，默认 `min(DurationMin,240)`。
- `-WorkingDirectory`：子进程工作目录。
- `-RunStatusPath`：可选，只记录字符串，不读取文件。
- `-DryRun`：只打印计划。
- `-KeepTask`：release 后保留任务（默认删除任务，history 仍保留）。

## 行为与退出码

- 任务未批准/acquire 失败：不启动命令，退出 1。
- 子进程正常/异常退出：退出码原样透传；`exitCode=0` 时 release `result=ok`，否则 `result=failed`。
- release 时带 `durationSec`、`exitCode`、可选 `runStatusPath`，写入 `/api/history`。
- Ctrl+C/异常：finally 会尝试 `taskkill /T /F` 并 release；但 `$proc.WaitForExit()` 是托管阻塞调用，Ctrl+C 不会立即打断它；若子进程忽略 Ctrl+C，租约要等子进程退出或 TTL 清理。

## 非目标

- 不自动替用户点游戏 UI。
- 不读 `runStatusPath` 指向的文件。
- 不管理提权/显式脱离 job 的子进程（UAC/AppInfo、`CREATE_BREAKAWAY_FROM_JOB` 不受本 job 约束）。

## Job Object 与回退

- 默认优先使用 `scripts/lib/arbiter-job.ps1` 创建 `KILL_ON_JOB_CLOSE` Job Object，把子进程树绑进去；输出 `保护模式=job|taskkill`。
- 子进程/父脚本异常退出时，关闭 job handle 会回收整棵树。
- helper 缺失、创建/绑定失败时明确告警并回退 `taskkill /T /F`。
- Job Object 路径现在是 **`CREATE_SUSPENDED → AssignProcessToJobObject → ResumeThread`**，子进程在 resume 前就进入 job，消除了“先启动后绑定”的竞态；`arbiter-job-selftest` 也走这条路径。
- 若 helper 不可用、回退到普通 `taskkill /T` 路径，则只剩 taskkill 的能力边界（不是所有后代都能保证被清）。
- `-NoJobObject` 可显式关闭该加固。
- 自测：`powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\arbiter-job-selftest.ps1`（父进程退出 + job 关闭后子进程树回收）。