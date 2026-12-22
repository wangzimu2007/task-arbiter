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

- `GET /api/local-models/gpu-processes` 读 Windows `GPU Process Memory` 的 Local/Dedicated/Shared 计数器（单位 **MiB**，保留 2 位小数）；按 **PID + LUID + 物理节点 + 计数器** 对齐，同一实例名去重，先按原始字节汇总（跨卡/多实例），最后再舍入。每个 PID 一行，`adapters[]` 附分卡明细（LUID、physicalNode、分项 MiB；缺项为 null）。
- **字段语义（不夸大）**：`localMiB` = Local Usage 本地段进程计数，**优先参考**，不保证所有驱动下精确等于物理驻留；`dedicatedUsageMiB` = Dedicated Usage **WDDM 每进程预约/记账原值，可能虚高且不可相加**，不能当物理占用或可释放显存（微软 KB 4490156 记录 Windows 10 1709+ 的 GPU Process Memory / 任务管理器“详细信息→专用 GPU 内存”计数可能错误/虚增；整卡物理用量看 `nvidia-smi memory.used` 或 `GPU Adapter Memory\Dedicated Usage`）；`sharedMiB` = Shared Usage 原计数（系统内存共享，不是 dedicated VRAM）。`localStatus`/`dedicatedUsageStatus`/`sharedStatus` 取 `ok|partial|unknown`：真实 0 是 0 + `ok`；缺项是 `null` + `unknown`/`partial`，不伪造整卡值。
- **迁移兼容（至少保留一个周期）**：`dedicatedMiB` 是旧字段名，始终与 `dedicatedUsageMiB`/Dedicated 原读数同值，绝不指向 Local；脚本与 HTTP 都会补齐。旧脚本只给 `dedicatedMiB` 仍可读，新脚本也保留该别名。下游（如 A7）改读 `localMiB`，缺值显示未知，**不得回退用 Dedicated 当实占**；确认迁移完成后再按版本移除旧字段。`dedicatedCommittedMiB` 不再作为规范字段；若旧响应含它，HTTP 归一化为 `dedicatedUsageMiB`。
- **降级/失败**：三项计数器分项读取；某项缺失/不可用只把该分项置 null 并标 `partial`/`unknown`，其余有效分项保留；缺项不等于实测 0。全部不可用脚本退出 2、HTTP 503；成功但空枚举 `processes:[]` 表示“未返回记录”，不表示零占用。HTTP 对无效 200 内容（非对象、缺/非数组 processes、ok=false、非法数值等）校验后返回 503 `gpu_counters_invalid`。当前只保证本机实测的 PowerShell 5.1 计数器路径；未声称覆盖所有 Windows 语言/驱动/机型。
- **排序/页面**：Local 有值（含真实 0）的行优先、Local 降序，随后 Dedicated Usage 降序、PID 升序；Local 未知的行排在已知/0 之后。桌面 Wails 的“GPU 进程显存”与服务页都按结构化文本显示（不再原样 `JSON.stringify` 响应）：Local 为主，Dedicated 标注“WDDM 记账原值，可能虚高，不计入合计”，并提示整卡用量/可申请余量看 nvidia-smi；旧响应无 Local 时明确显示“Local 不可用，按 Dedicated Usage 记账原值（可能虚高）排序”；异常结构/失败显示采样失败，不伪装为空列表；说明文字可换行。
- **容量/告警**：本版去掉同步 `nvidia-smi` 调用与首卡容量比较；`adapterTotalMiB`/`commitWarning` 均为 **null**，不做跨卡/多进程合计的动态超限告警。`dedicatedUsageTotalMiB` 仅在 Dedicated 分项完整且各进程均有有效值时给出（否则 null），仅作原计数汇总、不得据此推算物理占用或超卖。
- 实测 `NVIDIA Overlay` 的 Dedicated 原计数约 3200.50 + 265.40 MiB = **3465.90 MiB（约 3.38 GiB）**，同刻 Local 约 102 MB；`dwm` 等实例会报出超过整卡容量的值（另见过 4.15GB 主进程 + 311MB 子进程，而 Local 仅 76.7+25.8MiB）。这些是 WDDM 每进程预约/记账原值，**可能虚高且不可相加**，不能直接说成物理占用/可释放显存；整卡实际用量以 `nvidia-smi memory.used` 或适配器级 `GPU Adapter Memory(*)\Dedicated Usage` 为准，可申请余量以 `nvidia-smi memory.free` 为保守参考；也不是共享显存。
- 结论：只能用于观测/告警/辅助排查；实际总量看 `nvidia-smi` / `GPU Adapter Memory`。不能替代 `nvidia-smi` 总空闲账本，也不能强制关闭 NVIDIA sysmem fallback；**不是准入/调度 gate**。
- **partial 的行值与顶层标志**：某行指标在若干适配器/实例有效、但同一 PID 的其他适配器或带 `#N` 编号的实例缺该计数器样本（或该 PID 的该计数器有无效样本）时，返回**可用小计 + `partial`**；`partial` 不是完整值，不能用于跨卡/整机比较或宣称完整。该指标没有任何有效样本则是 `null + unknown`（未知不等于真实 0）；真实 0 保留 `0 + ok`（若其他实例缺失则仍标 `partial`）。**顶层 `partial` 汇总**：任一计数器不可用、invalid/ignored>0，或任一行的 Local/Dedicated/Shared 状态为 partial/unknown 时为 true；全部计数器正常且成功返回空 `processes:[]` 时单独保持 `partial:false`。行状态与顶层不再互相矛盾。
- **无效样本**：PowerShell 脚本只接受 `Status` 为 PDH valid/new data（0 或 1）的样本；`RawValue`/`CookedValue` 为 null、空字符串、非数值、NaN/Inf 或负值时**不进入合计**，计入该计数器 `invalid` 及对应 PID 的无效计数，并使该行/顶层 `partial`。正常分项仍保留；`Dedicated` 不完整不会产生 `dedicatedUsageTotalMiB`。采集层忽略无效 PID 实例（`pid_0` 等）并计入 `ignored`；HTTP 仍拒绝非正 PID 的响应。此为合成故障注入边界，不代表所有实机计数器会透传坏样本。
- **便携/受控安装（仅 exe 旁可信路径，无 cwd 回退）**：`scripts/package.ps1` 把 `scripts\gpu-process-memory.ps1` 放入便携 zip 的 `scripts\` 子目录；服务部署（`scripts/deploy-elevated.ps1` 重建 `bin\arbiter.exe`）把它复制到 `bin\scripts\gpu-process-memory.ps1`。handler 只接受“可执行文件所在目录\scripts\gpu-process-memory.ps1”；**不读取当前工作目录的脚本**（避免无关/可写 cwd 注入 PowerShell）；缺失或非普通文件返回 503 `gpu_script_unavailable`。干净解压目录 + 无关 cwd 应使用 exe 旁脚本；部署前仍需核对实际启动目录/脚本与程序摘要、目录写权限；正式分发限定受控安装路径，回退成对恢复并复验；未授权不部署。

迁移样例（字段名与空值）：

```json
{
  "ok": true,
  "partial": true,
  "dedicatedUsageTotalMiB": null,
  "adapterTotalMiB": null,
  "commitWarning": null,
  "counters": {
    "local": {"available": true, "error": null, "samples": 2, "invalid": 0, "ignored": 0},
    "dedicated": {"available": true, "error": null, "samples": 2, "invalid": 0, "ignored": 0},
    "shared": {"available": false, "error": "counter unavailable", "samples": 0, "invalid": 0, "ignored": 0}
  },
  "processes": [{
    "pid": 15624, "process": "NVIDIA Overlay",
    "localMiB": 76.74, "localStatus": "ok",
    "dedicatedUsageMiB": 3200.5, "dedicatedUsageStatus": "partial",
    "dedicatedMiB": 3200.5,
    "sharedMiB": null, "sharedStatus": "unknown",
    "adapters": [{"luid": "0x00000000:0x00012f69", "physicalNode": 0, "localMiB": 76.74, "dedicatedUsageMiB": 3200.5, "sharedMiB": null}]
  }]
}
```

旧调用方读 `dedicatedMiB` 时仍是 Dedicated 原计数（上例 3200.5），不会读到 Local（76.74）；新调用方读 `localMiB` 作优先参考，缺值时显示未知而不是拿 Dedicated 回退。迁移一轮确认旧调用方已升级后，再按 API 版本移除 `dedicatedMiB`。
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
