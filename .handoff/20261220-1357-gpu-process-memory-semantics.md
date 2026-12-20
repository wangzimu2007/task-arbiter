# 建议卡：GPU 进程显存口径应改读 Local Usage（Dedicated 是 WDDM 预约量）

- 时间：2026-12-20 13:57
- 类型：用户反馈 / 观测口径建议（不改调度准入）
- 提出人：lead（用户会话）
- 相关文件：`scripts/gpu-process-memory.ps1`、`internal/api/local_models_gpu.go`、`docs/LOCAL-MODELS.md` §12

## 现象

用户看到 A7 的报告说 **`NVIDIA Overlay.exe` 占了 3.5G 显存**。追到 `/api/local-models/gpu-processes`：

- pid 15624 `NVIDIA Overlay`：`dedicatedMiB = 3200.50`，`sharedMiB = 0.27`
- pid 20752 `NVIDIA Overlay`（GPU 子进程）：`dedicatedMiB = 265.40`，`sharedMiB = 0.70`
- 两个一加正好 ≈3.47GB → 被当成了“实占显存”。

## 实测：Dedicated 是预约量，不是驻留

同一时刻在 Windows 上读 `GPU Process Memory` 计数器：

| 计数器 | NVIDIA Overlay 主+子 | 说明 |
|---|---|---|
| `Dedicated Usage` | **3,200.5 + 265.4 MB = 3,465.9 MB** | WDDM **commit（预约）量**，可超卖 |
| `Local Usage` | **76.7 + 25.7 MB = 102.4 MB** | 真正驻留在物理 VRAM 的量 |
| `Shared Usage` | 0.27 + 0.70 MB ≈ 1 MB | 共享系统内存，**没算进 Dedicated** |

旁证：

- 同一时刻**所有进程 Dedicated 合计 33,942 MB**，而显卡物理显存仅 **24,463 MiB**；`dwm` 单个进程报 **27,238 MB**（超过整卡，不可能）。
- 全卡真实总占用：`nvidia-smi memory.used = 3,458–3,607 MiB`；`GPU Adapter Memory\Dedicated Usage = 3,491 MB`（和 nvidia-smi 对得上）。
- 所以 Dedicated 超物理 = WDDM overcommit 的“幽灵数字”，**不是共享显存**；Shared Usage 另计且只有约 1 MB。

## 代码/文档哪里造成误读

- `scripts/gpu-process-memory.ps1:20-23` 只取 `Dedicated Usage` + `Shared Usage` 两个计数器，**没有 `Local Usage`**。
- `:35` 字段名是 `dedicatedMiB`（读起来像“占用”），`:51` 还按 `dedicatedMiB` 降序排 → 榜首就是预约量最大的（NVIDIA Overlay）。
- `docs/LOCAL-MODELS.md` §12 已写明“dwm 等会报出超过整卡容量的值…高估…只能观测/告警”，**但 API/字段/展示没有把这个语义带出来**，下游照 `dedicatedMiB` 就误报了。

定性：**不是调度/准入 bug**（注释与文档都说它不是 gate、准入用 nvidia-smi 总账本）；**是观测指标的命名/口径缺陷**。

## 建议改法

1. `scripts/gpu-process-memory.ps1` 增加读 `\GPU Process Memory(*)\Local Usage` → 字段 `localMiB`；**主口径用 localMiB**。
2. `dedicatedMiB` 改名或加标注：`dedicatedCommittedMiB`（“预约/commit，可能超过整卡，非实占”）。
3. 排序、UI（`local_models_ui.go` 的 GPU 进程页）以 `localMiB` 为主展示；Dedicated 只作补充。
4. 做个 sanity 提示：当 Σ dedicated > 适配器总量时，标注“commit 量高估”；总占用继续用 nvidia-smi / `GPU Adapter Memory`。
5. 可选：`note` 明确写 “Dedicated=commit 预约量；Local=实际驻留；Shared=共享系统内存”。

## 复现

```
GET http://127.0.0.1:8787/api/local-models/gpu-processes
→ processes[]：pid 15624 dedicatedMiB 3200.50 / sharedMiB 0.27（无 local 字段）

Get-Counter '\GPU Process Memory(*)\Local Usage' | 按 pid_15624_ 过滤 → 76.7 MB
Get-Counter '\GPU Process Memory(*)\Dedicated Usage' → 合计 33,942 MB（> 24,463 MiB 物理）
nvidia-smi --query-gpu=memory.used,memory.total --format=csv → 3607 MiB / 24463 MiB
```

（以上为 2026-12-20 13:5x 本机快照；仅提出建议，未改 arbiter 代码。）

## A-1 处理（2026-12-20）

- 已按建议修改：`scripts/gpu-process-memory.ps1` 增加 `\GPU Process Memory(*)\Local Usage` → `localMiB`（主口径，按它排序）；`Dedicated Usage` 改字段 `dedicatedCommittedMiB` 并标注为 WDDM commit/预约量；`Shared Usage` 保留；增加 `commitTotalMiB`、`adapterTotalMiB`（仅 nvidia-smi 可用时）、`commitWarning`（ΣDedicated commit > 适配器总量时提示高估）。
- `internal/api/local_models_gpu.go` 注释、`internal/api/local_models_ui.go` GPU 进程展示（按 localMiB 排序，Local 主展示，Dedicated commit/Shared 补充）、`docs/LOCAL-MODELS.md` §12 同步；`docs/PENDING-FIXES.md` 对应 P2 已勾选并记录验证。
- 实测：Windows PowerShell 5.1 运行脚本 exit 0、ok=true、47 进程；NVIDIA Overlay `localMiB=76.74`、`dedicatedCommittedMiB=3200.5`；当前 commit 合计 5590.85 MiB < 适配器 24463 MiB（warning 为空，超限逻辑已保留）；Go 包编译 `go test ./internal/api -run '^$'` 通过；内嵌 JS `node --check` 通过。未跑真实浏览器 UI/全量回归（保留时段，待谷时）；未部署、未切服务。
