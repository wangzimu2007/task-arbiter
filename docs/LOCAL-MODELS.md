# 本地模型资源管理（Phase 0/1）

> 媒体运行时（ComfyUI/出图/视频/语音引擎）是**独立线**，本文件只定义模型清单与资源准入接口；媒体模型清单见 `config/media-models-manifests.json`，不在本文件接管范围。

## 1. 清单

目录：`config/local-models/*.json`（可用 `ARBITER_LOCAL_MODELS_DIR` 覆盖）。
每个模型声明：

- `class`：`tiny/small/medium/heavy`（按实测峰值分档，不按参数量）
- `exclusiveGpu`：是否要求整卡独占
- `vramPeakGB` / `ramPeakGB`
- `contexts[]`：上下文档、KV 估算、峰值显存
- `allowedCoTasks` / `forbiddenCoTasks`：例如 heavy LLM 允许 `cloud-game`（CPU+网络）但不允许其他 GPU 任务
- `managed`、`startScript`、`stopScript`、`healthUrl`（`managed=false` 只能手动启动后 adopt）

校验规则：id/displayName/backend/class 必填；contexts 至少一档；context 峰值不能超过模型级峰值；tiny 不得声明独占。

## 2. API

- `GET /api/local-models`：清单（只读）
- `POST /api/local-models/preflight`：`{"model":"...","context":"..."}`，返回 `fit/fitVram/fitRam/required/available/options/nextAction`
- `POST /api/local-models/adopt`：`{"model":"...","context":"..."}`，登记已经在运行的模型为 **external holder**；只登记资源、不启动进程，要求 health `loaded=true`
- `POST /api/local-models/release`：`{"model":"..."}`，释放 external holder，**不杀进程**
- `POST /api/local-models/start`：`{"model":"...","context":"...","grantId":"..."}`；消费桌面 grant，创建任务、acquire 独占租约、执行 startScript、等待 health；失败自动 release/delete
- `POST /api/local-models/stop`：`{"model":"...","stopProcess":false}`；默认只释放租约（`stopped=false`）；`stopProcess=true` 先执行 stopScript，再查 health：脚本失败、health 仍 loaded/不匹配/超时/5xx/无 healthUrl（有限重试后）都返回 `stop_failed` 并保留租约/任务；只有 health **明确未 loaded** 或**连接拒绝（脚本成功且非启动中，真实 Basalt 已关服务）**才确认停止并 release/delete（`stopped=true`）。启动中调用返回 409 `model_starting`；无托管脚本返回 409 `stop_not_supported`，不释放；holder 已不存在时幂等 200 `alreadyGone=true`；release 失败不删任务，delete 404 视为已清。

`preflight/start` 是 POST，受 `aiAccessMode` 写权限约束；`GET` 与 state 同权限。

## 3. 准入

- `ExclusiveGPU` 任务只允许没有其他 GPU 租约时 acquire；
- 普通 GPU 任务遇到独占持有者时拒绝；
- 独占任务使用 `ExclusiveVramHeadroomGB=0.5`（全局普通任务仍是 2GB）；
- 云端游戏/CPU/网络任务不检查 GPU 独占，只按 CPU/RAM/网络预算；
- 显存不足返回 `vram_short` 类提示（后续 S2 subcode），不静默 OOM。

## 4. 手动 vs 对话

- 手动：用户自己启动脚本，再 `POST /api/local-models/adopt` 登记；不需要桌面批准，但不能绕过 health/资源登记。
- 对话：必须先由桌面签发 grant（`scope=gpu`、`module=local-llm`、`action=<model>`、`vramGB`、`maxUses`、`ttl`），再 `POST /api/local-models/start`；聊天文本本身不能自批。
- 没有 grant → `desktop_grant_required`；一次桌面授权可覆盖多次（受 maxUses/ttl 限制）。

## 5. 当前边界（Phase 0/1）

- 已实现：清单加载、预检、exclusive 准入、external holder 收养/释放、managed start/stop、grant 必填。
- 待校准：Inkling/128K/Ollama 等模型的 `vramPeakGB`；媒体清单只作为独立线资料，不接媒体运行时。
- WDDM/NVIDIA sysmem fallback：准入按峰值 + headroom，建议关闭 CUDA 系统内存回退；不能把共享内存当显存。

## 6. holder 维护（LM-3）

- 服务每 5 分钟巡检 BatchID 为 local-model:* 的持有者；
- 租约剩余 <1 小时自动续到 4 小时；
- health 失联且租约已过期才回收，不杀用户进程；
- 手动 adopt 的 holder 24 小时，过期同样回收。
## 7. LM-4 实测（2026-12-11 18:05–18:08）

| 模型 | 上下文 | health 实测 | 全卡 used | 系统基线 | 结论 |
|---|---|---|---|---|---|
| qwen4-abliterated-262k | 262K | model=qwen4-abliterated-262k | 22,936 MiB | 4,181 MiB | manifest 22.7 可用，独占 |
| qwen4-abliterated-128k | 128K | model=qwen4-abliterated | 23,021 MiB | 4,181 MiB | manifest 19.8 可用，独占 |
| inkling-2-mini | 64K | model=Inkling-2-Mini-Unbound | 22,766 MiB | 4,222 MiB | manifest 18.6 可用，独占 |
| ollama-qwen3.8-27b-abliterated | 32K | ollama ps 18GB/100% GPU | 22,517 MiB | 3,978 MiB | 32K 实测；默认 98K 在 24GB 卡不可用 |
| ollama-qwen3.5-4b-memory-v2-q4 | 32K | 未实跑 | — | — | 小模型档，估算 4.2GB |

> “全卡 used”包含 Windows/桌面基线，不等于模型单独占用；准入按 manifest 峰值+headroom。

## 8. CLI（LM-5）

```powershell
.\scripts\local-models.ps1 -Action list
.\scripts\local-models.ps1 -Action preflight -Model qwen4-abliterated-262k -Context 262k
.\scripts\local-models.ps1 -Action adopt -Model qwen4-abliterated-262k -Context 262k
.\scripts\local-models.ps1 -Action release -Model qwen4-abliterated-262k
.\scripts\local-models.ps1 -Action start -Model qwen4-abliterated-262k -GrantId <grant-id>
.\scripts\local-models.ps1 -Action stop -Model qwen4-abliterated-262k -StopProcess
.\scripts\local-models.ps1 -Action status
```

GUI 未实现；CLI/API 是当前验收入口。
## 9. 桌面签发 grant（现有入口）

桌面端「临时授权（grant）」表单可直接用于本地模型：

1. scope = `batch`
2. batchId = `local-model:<模型 id>`（例：`local-model:inkling-2-mini`）
3. ttl / maxUses 按需填；foreground 不允许
4. 点签发，复制 grant id
5. CLI：`.\scripts\local-models.ps1 -Action start -Model <id> -GrantId <grant-id>`

边界：普通 shell / 无桌面身份的会话签发会被 `desktop_identity_mismatch` 拒绝，这是安全设计；必须由桌面端用户手势签发。真实 Basalt start 因此需要桌面端操作一次，不能由无头会话代替。
## 10. 运行时模型注册/更新/删除（LM-9）

仅桌面身份可用（`RequireDesktopCapability`；普通 shell 调会被桌面身份链拒绝）：

- `POST /api/local-models/models`：body `{"model":{...},"overwrite":true}` 或直接 manifest；`<id>.json` 原子写，保留原权限。
- `DELETE /api/local-models/models`：body `{"id":"..."}` 或 `{"model":"..."}`；active holder 拒绝（`model_in_use`）。
- `POST /api/local-models/reload`：重读并校验目录，坏清单 503 `catalog_unavailable`。

错误码：`model_exists` / `duplicate_model_id` / `model_id_mismatch` / `model_in_use` / `invalid_id`。
## 11. Web UI（LM-10，桌面可指向）

- `http://127.0.0.1:8787/local-models/ui`
- 功能：模型清单、预检、收养、grant 启动、停止/释放、持有者、GPU 进程显存。
- 它不是 Wails 主界面的一部分；桌面端可把它作为内嵌/外部入口。grant 仍需桌面端“临时授权”表单签发，或由桌面一键入口签。

## 12. GPU per-process best-effort

- `GET /api/local-models/gpu-processes` 读 Windows `GPU Process Memory` 的 **Local（物理驻留，主口径）**、Dedicated（WDDM commit/预约量，不是实占）与 Shared（共享系统内存）计数器。
- 响应字段：`localMiB`（Local Usage；排序/展示主口径）、`dedicatedCommittedMiB`（Dedicated Usage；**预约/commit 量，可超过整卡，不是实占**）、`sharedMiB`。旧字段 `dedicatedMiB` 已改名；下游不得再把 Dedicated 当实际占用。响应另含 `commitTotalMiB`/`adapterTotalMiB`/`commitWarning`：当 Σ Dedicated commit 超过适配器总量时提示高估。
- 实测 `NVIDIA Overlay` 的 Dedicated 预约约 3.47 GB，而实际 Local 驻留约 102 MB；`dwm` 等实例会报出超过整卡容量的值；这是 WDDM overcommit/计数器语义造成的**假高**，不是共享显存。
- 结论：只能用于观测/告警/辅助排查；实际总量看 `nvidia-smi` / `GPU Adapter Memory`。不能替代 `nvidia-smi` 总空闲账本，也不能强制关闭 NVIDIA sysmem fallback。
## 13. Generic holder（manual-engine）

接口：

- `POST /api/holders`：登记 manual-engine holder（必须声明 `gpu`、`vramGB > 0`）；返回 holderId/leaseId/expiresAt。
- `GET /api/holders`：返回 queue-batch / local-model / manual-engine 三类 holder；local-model 带 `preemptible`/`ownerDomain`。
- `POST /api/holders/{id}/release`：幂等；只释放 manual-engine holder，不杀进程。
- 任务关联（R1-09）：`POST /api/holders` 创建任务时写 `LeaseID`；旧记录缺 `LeaseID` 的，tick 按 released 租约的 `TaskID` 兜底；已无活跃租约的旧 manual 孤儿由 `ReconcileLegacyManualHolders` 标 failed 并写 `task_orphaned`（reason 为 `LegacyManualHolderReason`），不再永久阻塞 `engine_owned_by_manual`；只清账本，不杀进程。

冲突码：

- `engine_owned_by_manual`：队列批 acquire 时存在 manual-engine holder；
- `queue_active`：登记 manual-engine 时存在活跃 queue-batch lease；
- `external_model_holder`：队列批遇到 local-model holder；
- `resource_busy` / `blocked_by_arbiter_approval` / `signin_window` 继续沿用。

本轮不做自动抢占/yield；manual-engine TTL 到期只回收账本，不杀进程。
