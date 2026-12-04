# 提权部署任务记录（ArbiterDeploy）

> 2026-12-04 22:35；task-arbiter v2
> 用户明确选择“固定部署计划任务”，用于以后免 UAC 部署桌面端。

## 现状

- 任务名：`ArbiterDeploy`
- 权限：**最高权限**（`/rl highest`）
- 触发：无自动触发器，仅手动 `schtasks /run`
- 动作：`powershell.exe -NoProfile -ExecutionPolicy Bypass -File "E:\task-arbiter-v2\scripts\deploy-elevated.ps1"`
- 部署入口：`scripts\deploy.ps1` 检测到该任务后直接 `schtasks /run`，不再请求 UAC
- 本次验证：
  - `Last Result = 0`
  - 安装位 SHA256 = `0900d9ef7d40c920fe18b09ceeedee164039c97d5e244b0cca4864a68f59a947e`
  - 服务重启加载新 pin：oldPid=34760 → newPid=35504

## 必须记住的风险

该任务指向 **用户可写目录** 下的 `scripts\deploy-elevated.ps1`。也就是说：

- 任何能修改该脚本的本机进程，理论上都能借任务获得最高权限；
- 这与仓库里“生产不常驻提权任务”的既定安全设计相反，是一次**明确接受的例外**；
- 保留任务 = 接受这个常驻提权入口。

## 删除方式

不需要免 UAC 部署时，用管理员 PowerShell 执行：

```powershell
schtasks /delete /tn ArbiterDeploy /f
```

删除后：

- `deploy.ps1` 会回退到 UAC 提权路径；
- 下次部署需要管理员确认；
- 不再保留常驻提权入口。

## 发布前复核

发布检查单必须回答一次：

- [ ] 保留 `ArbiterDeploy`（接受提权风险，换取免 UAC）
- [ ] 删除 `ArbiterDeploy`（恢复 UAC，发布更安全）

不要默认忘记；这是用户明确要求记录的事项。
