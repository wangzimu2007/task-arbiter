# S1 安全回执：关闭自批 / takeover 入口

> 2026-12-04 18:10；main `04ae7dc`
> 模式：matrix 仍 shadow；S1 为授权入口修复

## 已完成

- `/api/approve` 仅桌面 capability；非桌面（含 readwrite/LAN）403。
- MCP 移除 `arbiter_approve` 工具（26→25）。
- 非桌面任务请求：
  - `manual` 一律忽略，写 warning；
  - `preapproved` 只从 registry 按标题派生，不再接受请求体自报；
- takeover：
  - 必须 `targetPid>0`；
  - provider 必须已知且 `foregroundPID == targetPid`；
  - 删除 `targetPid=0` 静默 bypass；
  - handoff 可从旧租约取 targetPid，但仍需上述校验。
- 回归测试：`TestS1NonDesktopManualIgnored`、`TestS1RegistryPreapprovedDerived`、`TestS1TakeoverRequiresKnownTarget`；全量 build/test/BOM/硬编码通过。

## 兼容性变化（重要）

- **`arbiter-run` / 普通脚本创建 manual 任务不再生效**：非桌面来源会被忽略，任务可能 pending；manual 只允许桌面端（后续 B3 提供显式用户审批路径）。
- **`wrap-task` 的 takeover 自报 manual 不再生效**：会被 `takeover_approval_required` 拒绝；不能再用模型自建 manual 抢前台。
- **registry preapproved 的定时任务仍可工作**：wrap-task 按标题派生 preapproved。
- 已批准任务、正在运行任务不受影响。

## 未做/下一步

- S2 provider 身份、S3 策略写权限、S4 holder proof；
- G1.5 的 deferred 消费端仍阻塞；
- 真实游戏验收仍需用户在。
## 部署与实机验收（18:10）

- 部署成功：ok=true，服务 pid 34760；`leases=0`。
- 非桌面 manual 任务：`status=pending`，warning「非桌面来源自报 manual 已忽略；manual 只允许桌面端」。
- 非桌面 approve：HTTP 403 `desktop_capability_required`。
- registry 派生：`Strata-Weekly` 无 manual/preapproved 请求字段 → `status=approved`，warning「preapproved 来自 registry: Strata-Weekly」。
- 验收任务已删除，未切 matrix；下一步 S2。