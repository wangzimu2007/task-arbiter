# 已有进程领养：`arbiter-adopt.ps1`

## 用途

把一个已经在运行的外部进程补进 arbiter：建 manual 任务/租约，持续 renew，目标进程退出后自动 release。**不杀、不改目标进程。**

## 示例

```powershell
# 按 PID 领养
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\arbiter-adopt.ps1 `
  -ProcessId 12345 -Title "手动实验" -Resources gpu,cpu -DurationMin 60

# 按唯一进程名领养
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\arbiter-adopt.ps1 `
  -ProcessName MyApp -Title "手动实验" -Resources cpu

# 只检查，不建任务
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\arbiter-adopt.ps1 `
  -ProcessId 12345 -DryRun
```

## 安全规则

- 拒绝系统进程（PID ≤ 4）、当前 PowerShell、保护名单（RustDesk/ToDesk/Tailscale）。
- 拒绝已经持有租约的 PID（避免重复领养）。
- 只读目标进程；不发送按键、不结束进程。
- holder 是 watcher 进程；watcher 崩溃时租约靠 TTL/overrun 回收。

## 退出码

- 0：目标退出且 release 成功。
- 1：参数/API/进程检查失败。
- 2：受保护或已被纳管。
- 130：脚本中断（尽力 release，不杀目标）。

## 非目标

- 不自动领养：必须用户给 PID/进程名。
- 不接管进程树；子进程需要用户另行确认。
