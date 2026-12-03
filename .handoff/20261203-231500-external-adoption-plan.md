# 外部自动化纳管：今晚计划（未执行）

- 计划正文：`docs/PLAN-20261203-EXTERNAL-AUTOMATION.md`
- 状态：**plan only**，未改业务代码，未启动模型/游戏
- 产品决策：托管启动为主；已有进程仅在用户确认后领养；未纳管只观测，不自动建租约/不杀进程
- 技术选型参考：Windows Job Objects、Process Lasso、NSSM/WinSW/Servy、AKS GPU、NVIDIA MIG、systemd cgroup v2
- 今晚 P0：S1 `arbiter-run`（托管启动）→ S2 `arbiter-adopt`（已有进程补租约）
- 今晚 P1：S3 Lumine2 复合 runbook（一个任务同开 server/game/client，32K）→ 文档/Gates
- 边界：不改 `E:\tools\bgi-scan`，不改 Lumine2 安装目录；只落在 `E:\task-arbiter-v2`
- 前置事实：CARD-2 的 exitCode/durationSec/runStatusPath 已上线；租约 overrun 180 分钟硬回收已上线（commit `99c02d8`）
- 当前活跃租约：`Lumine2 18000 端口端到端验证`（另一会话，23:31 到期），S1/S2 测试不会使用 GPU
