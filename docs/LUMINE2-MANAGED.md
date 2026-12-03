# Lumine2 模型+游戏托管 runbook

## 结论

Lumine2 必须和游戏一起作为**一个复合任务**申请 `foreground,gpu,cpu`；不能拆成两个任务（GPU 卡槽容量 1，会互相挡）。服务端必须用 `-MaxLen 32768`，否则 131072 会占约 20.6GB，游戏同卡会 OOM。

## Dry-run

```powershell
$env:LUMINE2_ROOT = 'C:\lumine2'
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\run-lumine2-managed.ps1 `
  -Game genshin_impact_cn -ProcessName YuanShen.exe `
  -GamePath 'E:\原神\Genshin Impact Game\YuanShen.exe' `
  -MaxLen 32768 -DryRun
```

输出一个 `foreground,gpu,cpu` 的 manual 任务，以及：

1. `lumine2.ps1 -Action serve-start -MaxLen 32768`；
2. 等待 8000 就绪（约 1.5–3 分钟）；
3. 游戏必须在可操作画面（需要用户确认）；
4. `lumine2.ps1 -Action client -Game ... -ProcessName ... -Instruction ...`；
5. 停止顺序：client →（可选）游戏 → `serve-stop`（释放显存）→ release。

## 边界

- 本轮脚本默认 dry-run；`-Execute` 安全拒绝，不自动点游戏 UI。
- 不自动登录、不自动切前台、不自动点击开始/继续。
- 游戏路径由 `-GamePath` 提供，不写死在脚本里。
- 只在用户确认游戏可操作后执行实际启动；需要 task-arbiter 租约。

## 为什么必须一个任务

`foreground`/`gpu` 卡槽是独占资源。模型服务器和游戏各自建任务时，第二个会 `resource_busy` 或 `blocked_by_non_yieldable`；一个任务同时申请三者才是正确语义。
