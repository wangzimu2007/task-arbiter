# 00:05 检查点 · exclusive 线上验证 + 部署核对 + stale 卡核对（2026-12-17 00:05）

## 1. 部署核对（新自动规则）
- main `cc51ee7`；live `27fe16b`；`git diff --name-only 27fe16b..main -- internal cmd scripts` = 空（仅 docs/.handoff）→ 按“仅非运行时变更不重启”规则：**不重启**，只记录；00:05 无新运行时改动待部署。
- 部署/回滚状态沿用：live `27fe16b`（pid 23744；备份 `arbiter-before-r1-12-13-postfix-20261216-2355.exe`）。

## 2. exclusiveGpu 线上 P2 acquire 实测（free 窗口，canRun=true）
- 环境：`access.canRun=true/mode=available`；`ledger.vram.freeRealGB=21.01`（used 2.88/total 23.89）；leases=0、pending=0。
- **exclusive 探针**：`POST /api/tasks`（`kind=image, resources=[gpu,cpu], exclusiveGpu=true, priority=P2`）→ 200 `task-75b5a06d` approved；`POST /api/acquire` → **200**，`lease.id=lease-4ea86957`、`gpuCard=gpu`、`task.status=running`；`POST /api/release` → 200；`POST /api/tasks/delete` → 200；审计有 `approval_matrix_acquire_shadow`（`impact=gpu-exclusive, presence=free`）与 task_created/deleted。
- **非独占对照**：同条件 `exclusiveGpu=false` → `task-9387c527`；`POST /api/acquire` → **409 `resource_busy`**，detail=`gpu（NVIDIA GeForce RTX 5090 Laptop GPU）显存不足：真可用 21.0GB < 需 20.0+2.0GB`（仍按 2.0 余量，不放宽普通任务）。
- 收尾：两次探针任务均删除；`leases=0`、`pending=0`、无 probe 残留；未启动模型。
- 结论：**exclusive 20.0+0.5=20.5 放行、非独占 20.0+2.0 拒绝** 在真实 P2 路径验证通过；此前 17:00 后 `reserved_now` 的未验证项关闭。

## 3. 旧卡 stale-lease 核对（Codex 建议，只读）
- 卡 `task/20261214-arbiter-stale-lease`（原 workspace `E:\Tools\bgi-scan`，A-1 pending）：四个面。
- 已有覆盖（state）：`LEASE-1`（b012287；MarkExpired 已过期+死 holder 立即释放；lease-9975f237 09:55 已由 task_orphaned 清理，task-30d6a888 failed）；`LEASE-2`（live 5b67016；死 holder release、模型清理、动态宽限、通知分档、清理接口 dryRun）；00:05 检查：leases=0。
- 剩余：**37 个 approved 从未 acquire 的滞留任务**（本轮 state：approved=__APPR__/running=__RUN__）仍待用户决定清理口径；`POST /api/tasks/cleanup` 已存在（dryRun 先看）。
- 建议：旧卡可按“已覆盖（LEASE-1/2）+ 仅 37 approved 待用户决策”收口/归档；不自行清理任务（边界）。

## 4. 等待/下一步
- 等 Codex 增量复审（R1-12 集成关闭 + R1-13 同秒方案）；无 Codex 新回执。
- 下一次检查点 12:05；期间无 ready 代码任务（T80 `-race`/W3 outbox/calendar 同族/37 approved 均待用户/优先级）。
