# 路径债责任与状态（2026-12-03 17:35）

## 归属

- **负责人：lead（task-arbiter 维护者）**
- 负责范围：追踪、方案设计、修改 launcher/client、验证、归档 v1、回滚。
- 合规层（另一会话）只负责编码/质量门禁；**不负责也不允许在本轮改 `E:\tools\bgi-scan`**。

## 当前状态

- `D:\AI\task-arbiter\wrap-task.ps1` 已恢复：存在，18333 B，sha256 前缀 `92A2495162379F53`，PS5 parser 0 错。
- 14 个 `E:\tools\bgi-scan\launch\*.vbs` 仍解析到该 v1 兼容路径，当前可运行。
- **未修改 `E:\tools\bgi-scan`**（遵守合规硬约束）。
- 路径债的“彻底解决”方案已定：`arbiter-client` + VBS 自推导路径 + 归档 v1；因需要动 `E:\tools`，暂停等待用户授权。

## 用户选择（已确定）

- **A（彻底）已授权并执行完成**：2026-12-03 17:38，允许修改 `E:\tools\bgi-scan\launch\*.vbs`、迁 `arbiter-client`、清零 v1 引用并归档 v1。
- 执行：2026-12-03 18:00 完成；14 VBS 已迁 `arbiter-client`、8 个关联脚本更新、v1 归档、零引用。

## 备选（未采用）

- **A（彻底）**：授权修改 `E:\tools\bgi-scan\launch\*.vbs`，迁到 `arbiter-client`，清零 v1 引用并归档 v1；
- **B（不碰 E:\tools）**：保留当前恢复的兼容路径，或仅做 repo/服务侧兼容 shim（junction）。
- 未回复默认按 **B/暂不外部改造**，不碰 `E:\tools`。

## 验收标准（授权后）

- 14 个 VBS 全部自推导路径、UTF-16LE+BOM、bom-guard/Parser 通过；
- `D:\AI\task-arbiter` 活跃引用=0，v1 目录移入归档；
- wrapper `-DryRun` 冒烟通过，无游戏任务被打断；
- 回滚：VBS 备份 + v1 归档可还原。

## 证据

- 合规回执：analyzer 0 findings、PS5 parser 0、工作区 0 未提交、wrap 18333 B/14 VBS。
- 本卡路径：`E:\task-arbiter-v2\.handoff\20261203-173500-path-debt-ownership.md`
