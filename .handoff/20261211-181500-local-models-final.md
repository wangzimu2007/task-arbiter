# 本地模型资源管理｜最终交付报告（LM-6）

日期：2026-12-11
范围：LLM 本地模型管理 + 媒体模型清单；媒体运行时按用户要求**不在本范围**。

## 1. 原始目标

用户原始要求（摘要）：

1. 本地模型要分大小，考虑显存/内存同时占用的特殊情况；
2. 小模型运行时，仍能干别的任务；
3. 重模型要有预设/独占处理；
4. 轻微占用、云游戏等情况要考虑，不能“模型一跑其他全停”；
5. 要完整实现计划，可扩展（增加/删除/替换本地模型）；
6. 边界情况和实际使用体验要考虑；
7. 媒体相关模型也按同样思路调研，但媒体运行时单独一条线，不在本范围；
8. 后续补充：云端对话不占本地资源、不走 arbiter free；本地重活看 canRun；用户明确要求下载可直接下；
9. 最终要汇报“实现了什么、怎么实现、与最初语意是否一致、不一致为什么”。

## 2. 实现了什么（分层）

### 代码/服务

- `internal/modelcatalog`：manifest 加载、校验、class/context 查询。
- `internal/api/local_models.go`：清单、preflight。
- `internal/api/local_models_adopt.go`：external holder 收养/释放。
- `internal/api/local_models_start.go`：grant 启动、stop、同端口互斥。
- `internal/api/local_models_keeper.go`：每 5 分钟续期/失联过期回收，不杀进程。
- `internal/core`：`Task.ExclusiveGPU` 独占准入；独占 headroom 0.5GB；普通任务仍 2GB。
- `internal/api/tasks/mutate.go`：任务支持 exclusiveGpu。
- `internal/api/media_models.go`：媒体模型只读清单。
- `scripts/local-models.ps1`：CLI（list/preflight/adopt/release/start/stop/status）。

### 配置

`config/local-models/` 5 条：

- qwen4-abliterated-262k（heavy/独占，22.7GB）
- qwen4-abliterated-128k（heavy/独占，19.8GB）
- inkling-2-mini（heavy/独占，18.6GB）
- ollama-qwen3.8-27b-abliterated（heavy，managed=false）
- ollama-qwen3.5-4b-memory-v2-q4（small，共享）

`config/media-models-manifests.json`：18 条媒体模型清单（独立线，不接运行时）。

### 文档

- `docs/LOCAL-MODELS.md`：API/CLI/实测表/边界。
- `.handoff/20261211-140000-local-models-phase01.md`：阶段验收卡。
- `.handoff/20261211-140000-media-model-inventory.md`：媒体调研。
- `.handoff/20261211-142500-terminology-offpeak-vs-access.md`：谷时/free 术语更正。

## 3. 怎么实现

1. **模型清单**：JSON 声明 class、exclusiveGpu、vramPeakGB/ramPeakGB、contexts、允许/禁止共任务、启动/停止脚本、health。
2. **预检**：读 `/api/state` 的 `ledger.vram.freeRealGB`/`ram.freeRealGB`，和 profile 峰值 + headroom 比较，返回 fit 与备选 context。
3. **独占**：任务带 `ExclusiveGPU`；准入时独占任务要求无其他 GPU 租约；普通 GPU 任务遇到独占 holder 被拒；CPU/网络/云游戏不因 GPU 独占被拦。
4. **手动收养**：用户手动启动模型后 `/adopt` 写入 task+lease，资源账本不再把 GPU 当空闲。
5. **对话启动**：`/start` 必须带桌面 grantId；创建 task→acquire→执行 startScript→health；失败 release/delete。
6. **维护**：keeper 对 local-model holder 近过期续 4h；health 失联且租约过期才回收（不杀进程）。
7. **媒体线**：只读清单 API，不启动/停止 ComfyUI/图像/视频/语音运行时。

## 4. 与原始语意逐条对齐

| 原始目标 | 实现 | 判定 | 证据 |
|---|---|---|---|
| 本地模型分大小、显存+内存 | class/exclusive/vramPeak/ramPeak + preflight | 一致 | 5 条 manifest、preflight live |
| 小模型可干别的 | small 档非独占；普通 GPU 任务在余量够时可跑；CPU/网络不受 GPU 独占影响 | 部分一致 | 小模型 4B 预检 fit；但没有“小模型+图像任务”真机并发压测 |
| 重模型预设/独占 | 262K/128K/Inkling 均 heavy/exclusive；独占租约 | 一致 | 三条 manifest、core 测试 |
| 轻任务/云游戏不整体停 | 准入只按资源；GPU 独占不拦 CPU/网络任务 | 部分一致 | 代码规则；没有云游戏真机并发测试 |
| 可扩展增删替换 | 文件式 manifest；新增/替换需改文件并重启/重载 | 部分一致 | manifest 5+18；没有运行时 add/remove/replace API/UI |
| 边界/体验 | 预检、收养、续期、失联回收、同端口互斥、CLI、错误提示 | 部分一致 | 单测/实测；GUI 未做 |
| 媒体模型调研 | 18 条媒体清单 + 只读 API | 一致（调研） | media 文件/API |
| 媒体运行时不纳入 | 明确未接 ComfyUI/图像/视频/语音运行时 | 按要求不做 | 文档/边界 |
| 云端对话不通 free | AGENTS/skill 已分账；云端对话不查 free | 一致 | AGENTS/skill 修正 |
| 下载半静默 | 明确下载视为授权，不逐次问；例外仍确认 | 一致 | network-policy/task-arbiter |
| 最终汇报 | 本报告 + delivery-report 结构 | 一致 | 本文件 |

## 5. 偏差与原因

1. **GUI 未做，改为 CLI**：剩余时间/风险考虑；CLI 覆盖 list/preflight/adopt/release/start/stop/status。属于体验层偏差，不影响 API 能力。
2. **真实 Basalt managed start + grant 未实跑**：只做了临时模型/健康端点的 E2E 测试；真实 262K 会占 22GB，避免反复占卡。手动启动→adopt 已真机验证。
3. **媒体运行时未接**：用户明确要求单独线，按“不做”处理。
4. **Ollama 没有托管启停**：本机没有独立启停脚本；manifest `managed:false`，只做实测/手工启动。
5. **没有自动杀未知 GPU 进程**：安全边界，按设计只拒绝/建议，不越权清理。
6. **没有精确 per-process VRAM**：Windows WDDM 下 `nvidia-smi` 按进程常为 N/A；只用总空闲+进程名，不假装精确。
7. **可扩展是文件式，不是运行时 API/UI**：新增模型可加 JSON，但还没有热加载/增删 UI。

## 6. 验证证据

- 服务：`http://127.0.0.1:8787/api/health` = true；commit 5dcbe04（keeper 部署）。
- 清单：`/api/local-models` = 5；`/api/media-models` = 18。
- LM-4 实测（18:05–18:08）：
  - 262K：全卡 22,936 MiB，health 262K；
  - 128K：23,021 MiB，health max_context=131072；
  - Inkling：22,766 MiB，health 64K；
  - Ollama 27B 32K：22,517 MiB，`ollama ps` 18GB/100% GPU；
  - 全部停止后 GPU 回 4GB 级，leases=0。
- 手动启动→自动 adopt：实测 `task-1b5c7b0e/lease-7228fd1e`，release 后 removed=1。
- 无 grant 调 start = 403 `desktop_grant_required`；带 grant 的 fake E2E 测试通过。
- 单测：modelcatalog/core/local model API/keeper 通过。
- 已知 flake：全量 API 的 `TestRuntimeBatchDifferentIDs` 在 TempDir 清理阶段偶发失败（不是逻辑断言失败）。

## 7. 未完成/风险

- GUI；运行时模型增删/替换 API；
- 小模型+图像/云游戏真机并发压测；
- 真实 Basalt managed start + 桌面 grant 全链；
- Ollama 托管启停；
- 精确 per-process VRAM/WDDM sysmem fallback 强制；
- 全量测试仍有 TempDir cleanup flake 需单独修。

## 8. 验收命令

```powershell
Invoke-RestMethod http://127.0.0.1:8787/api/local-models
Invoke-RestMethod http://127.0.0.1:8787/api/media-models
.\scripts\local-models.ps1 -Action list
.\scripts\local-models.ps1 -Action preflight -Model qwen4-abliterated-262k -Context 262k
.\scripts\local-models.ps1 -Action status
```
## 9. 追加完成（2026-12-11 18:30）

- **LM-9 运行时 CRUD**：`POST/DELETE /api/local-models/models`、`POST /api/local-models/reload`；仅桌面身份；支持直接 manifest/包装体、重复 id、id 不一致、Windows 保留名、路径穿越、原子写+权限保留、active 拒绝；测试全绿。
- **LM-8 Ollama 托管**：`healthKind=ollama` 读 `/api/ps`；32K start/stop 脚本；实测 start→adopt→release→stop，GPU 回 4GB 级。
- **LM-7 并发边界**：独占拒绝普通 GPU、云游戏 cpu/network 放行、小模型 free 够/不够两边界、双独占互斥；8 个子用例通过。
- **旧测试修正**：`TestExclusiveGPUAdmission` 的 GPU 槽位从 1 改 2，避免先撞槽位、未真正覆盖独占分支。

## 10. 修订后的未完成（截至 18:30）

1. **GUI/桌面模型管理页未做**：CLI + API 可用；桌面端目前只有通用的“临时授权”表单，没有本地模型列表/预检/收养页。
2. **真实桌面 grant + Basalt start 未在无头会话完成**：普通 shell 被 `desktop_identity_mismatch` 拒绝，这是安全设计；grant 表单需用户手势，之后可用 CLI `start -GrantId`。
3. **WDDM 精确 per-process VRAM / sysmem fallback 强制未做**：仍用总空闲+manifest 峰值。
4. **媒体运行时不接**：按要求独立线。
5. **全量测试**：本次 modelcatalog/core/api 全绿；历史上 TempDir cleanup flake 仍可能复现（测试基础设施，不是业务断言）。
## 11. 三项缺口的落地结果（2026-12-11 18:45）

1. **GUI**：已实现桌面 Wails 原生「本地模型」tab（清单/预检/收养/一键 grant 启动/停止/持有者/GPU 进程）；另保留服务端 Web UI `http://127.0.0.1:8787/local-models/ui`。
2. **桌面 grant**：Wails tab 的「一键授权并启动」由桌面进程调用 `IssueApprovalGrant` 后调 `/start`，用户只需点一次；普通 shell 仍不能代签（安全边界保留）。真实模型启动仍需要一个桌面点击。
3. **WDDM per-process**：已实现 `/api/local-models/gpu-processes`，读 Windows GPU Process Memory；实测能列进程但会高估（dwm 25GB），标注 best-effort，不用于准入，也不能强制关闭 sysmem fallback。
