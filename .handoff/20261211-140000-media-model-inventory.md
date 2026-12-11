# 媒体类本地模型清单与资源分类（调研稿）

- 日期：2026-12-11 13:25–14:00（Asia/Shanghai）
- 调研者：`media-model-inventory`（task-arbiter 本地模型资源计划 · 媒体模型调研子代理）
- 性质：**只读调研**。未启动/停止任何引擎，未改 `E:\task-arbiter-v2` 源码，未改 `D:\qwen-image-2.1`，未读取/输出任何 token 或密钥。
- 用途：给 task-arbiter 的模型 manifest 提供可直接落库的资料；**本次不实现媒体运行时**（边界见 §7）。
- 唯一产出：本文件。

## 0. 结论先行（TL;DR）

1. **本机媒体侧真正的大头在 ComfyUI 模型库，不在 `D:\qwen-image-2.1\models`**：桌面版安装目录模型约 **460GB**（diffusion 221.8GB / TE 98.1GB / LoRA 89.5GB 等），其中大量与 `ComfyUI-Shared` **硬链接去重**（2026-11-27 迁移说明：105 个唯一文件以硬链接并入）。`D:\qwen-image-2.1\models` 只有约 **68GB**（Qwen-2512/Edit/Anima/faceswap 等）。→ manifest 必须带 `hardlinkGroup`，否则"删除模型释放空间"会算错。
2. **24GB 卡上，媒体模型几乎全部应标 `exclusiveGpu=true`**。本机实测档案里只有**极小模型（Anima 2B、CLIP interrogator、embedding）**和**≤5GB 轻 LLM** 存在共存窗口；视频（Wan 5B/14B、Hunyuan 1.5、Wan Animate）与超分（SeedVR2、FlashVSR+）峰值 16–25GB，必须整卡独占。
3. **峰值显存 / 权重文件倍数不是常数**：图像约 **1.0–1.6×**（TE 常驻时），视频常驻约 **1.0–1.3×** 但激活/解码峰值可到 **1.5–2×**，**超分最高（SeedVR2 3B 3.63GB 文件 → 15.9GB 峰值 ≈ 4.4×；1080p 不分块 25.2GB ≈ 6.9×，直接 OOM）**。这就是"按权重文件大小做准入"必然误判的原因。
4. **WDDM + NVIDIA sysmem fallback 是本机最大的隐性风险**：驱动 ≥536.40 会在显存将满时自动回退系统内存（546.01+ 可关），表现为"不崩但慢 5–10 倍"、RAM/页面文件暴涨、任务假活。本机 `_vram.ps1` 已有对应注释；arbiter 的准入必须留 headroom、并单独观测 shared memory，不能只信 `nvidia-smi free`。
5. **VoiceStudio（OmniVoice TTS）按 5GB/任务、最多 4 worker 开 GPU 池**（日志：22.6GB free / 5.0GB per job / cap 4），即单开 TTS 就可能吃 20GB；且它当前 **不 yield**（媒体引擎 `preemptible=false`），只能整卡独占或由队列先让路。

## 1. 本机事实基线

### 1.1 硬件与驱动（本会话只读查询，2026-12-11）

| 项 | 值 | 来源/置信度 |
|---|---|---|
| GPU | NVIDIA GeForce RTX 5090 **Laptop** GPU，24463 MiB（≈23.9GiB） | `nvidia-smi` 只读查询 [A] |
| 驱动 | 617.42（含 sysmem fallback 策略分支） | `nvidia-smi` [A] |
| 当前已用显存 | 4433 MiB（桌面/浏览器/Overlay 等环境占用，非媒体任务） | `nvidia-smi` [A] |
| 内存 | 63.4 GB 物理 | `Win32_ComputerSystem` [A] |
| 机型 | ROG Strix SCAR 18 G835LXG | 同上 [A] |
| 历史空闲显存 | 21.0–21.6 GB（2026-12-05/06 出图前日志，环境占用仍在） | `.jobs\显存快照.log` [A，历史非本次实测] |

> 结论：**可分配给单个媒体任务的"安全预算"约 18–21GB**（24GB − 环境 2–4GB − 驱动/Overlay 波动 − 1.5–2.5GB headroom），不是 24GB 全额。

### 1.2 媒体模型库位置与体量（只读统计）

| 位置 | 体量 | 内容 | 置信度 |
|---|---:|---|---|
| `D:\qwen-image-2.1\models` | **约 68GB** | `qwen-2512` 25.65GB（Q4_K_M 12.34 + Q5_K_S 13.32）；`qwen-image-edit` 18.19GB（diffusion 12.34 + TE 4.36 + mmproj 1.26 + VAE 0.24）；`text_encoders` 8.11GB；`diffusion_models` 6.25GB（Qwen-2.1-Turbo-AD-Q6_K）；`loras` 6.85GB/36 个；`faceswap` 1.01GB；`vae` 0.63GB | [A] 逐目录求和 + `HANDOFF.md` |
| `D:\Comfy-Desktop\ComfyUI-Installs\ComfyUI (1)\ComfyUI\models` | **≈460GB（含硬链接重复名）** | diffusion_models 221.79GB/33；text_encoders 98.07GB/19；loras 89.49GB/**424 个**；checkpoints 31.96GB/11；model_patches 6.98GB；vae 6.17GB；controlnet 2.33GB；clip_vision 1.98GB；clip_interrogator 0.67GB | [A] 逐文件求和（硬链接会重复计数） |
| `D:\Comfy-Desktop\ComfyUI-Shared\models` | 175GB+（硬链接源之一） | diffusion_models 103.08/14；text_encoders 41.80/9；models 18.32/18；vae 5.54/7；model_patches 2.89/1 | [A] |
| `D:\ComfyUI`（自建版，保留作回滚） | 1.84GB | 已迁桌面版；秋叶版继续作视频模型库 | [A] 迁移说明 2026-11-27 |
| `D:\AI\voicestudio\cache`（HF） | **9.13GB** | `models--k2-fsa--OmniVoice` 8.38GB/38 文件；`models--eustlb--higgs-audio-v2-tokenizer` 0.75GB | [A] |
| `D:\software\BetterGI` | 引擎本体 ≈262MB（Exe 114.87 + 依赖） | **游戏自动化，不是媒体**；ONNX Runtime + **DirectML** + OpenCV；Assets 内 `slim.onnx` 20.2/15.8/12.8MB、`model_training.onnx` 14.9MB、`bgi_fish.onnx` 12.2MB；实际版本 **0.67.0** | [A] 文件版本信息 |

> 与 2026-11-04 盘点（87 个 ≥500MB 文件 / **403GB**、271 个桌面 LoRA）对比：LoRA 已增到 424 个。媒体模型总量仍在增长，manifest 必须能增量扫描而不是手写死。

### 1.3 媒体引擎与既有运行契约

| 引擎 | 端口 | 角色 | 现状与约束 | 置信度 |
|---|---:|---|---|---|
| ComfyUI 桌面版 | 18188 | media | 主力出图/出视频；`readyTimeoutSec=120`；`preemptible=false` | [A] `backends.json` |
| ComfyUI 自建版 | 8188 | media | 迁移后保留；**与秋叶 8189 同一时间只能开一个** | [A] `local-env-archive.md` |
| ComfyUI 秋叶版 | 8189 | media | 视频模型库 | [A] 同上 |
| sd.cpp / sd-cli | 1234（`sdserver`） | media | 仅状态显示，不保活；`sd-cli` 曾出现 CUDA 侧故障（需重启 Windows 清 GPU 状态） | [A] `backends.json` + 档案 |
| VoiceStudio（OmniVoice） | 本地 Electron+Python | media | 0.5.8；torch 2.10.0+cu128；GPU 自检 passed；TTS 模型 `k2-fsa/OmniVoice`；ASR 未安装；45 个模型登记在 `models.yaml` | [A] 日志 2026-12-06 |
| 本地媒体运行时 | 队列 `.jobs` + 作业守护；Runtime API 8791 | 执行面 | **唯一引擎管理者 / 唯一 VRAM 管理者 / 唯一持久队列**（工作台契约）；当前 Runtime API 未监听 | [A] `工作台-运行时分工与接口契约.md`、`HANDOFF.md` |

**既有显存口径（可直接复用）**：

- `_vram.ps1::Ensure-VramForImage` 默认 **`NeedMiB=14000`**（出图准入）；`Start-VramPrep` / `Wait-VramFree` 默认 **17000 MiB**；不足时快照并卸载 chat 后端、出图后恢复，并登记"显存借出"令牌（`New-ArbiterDebt`）。
- `_vram.ps1` 原文注释：**"验证聊天模型是否真的卸载了；卸不掉会导致后续生成慢 5~10 倍（驱动回退系统内存）"** —— 本机对 sysmem fallback 的一手记录 [A]。
- `backends.json` v2：`role=chat` 保活/可抢占；`role=media` **按需启动、用完即关、不参与 Keeper 保活**；全部挂 `exclusiveGroup=gpu-24g`。
- LLM 侧模型粒度字段：`llm-policy.json` 每模型 `id / backend / ctx / vision / tools / quality / latency / estVramMiB / memClass / note`；本清单的 `vramPeakGB` 即其 `estVramMiB` 的 GB 版本。

## 2. 五类媒体模型盘点

> 置信度标记：**[A]** 本机文件/日志/档案（历史实测，非本次新测）；**[B]** 官方文档/模型卡；**[C]** 估算，待校准。
> 显存口径统一为 **峰值**（任务全程 p95，含加载/预热/解码），不是常驻。

### 2.1 图像生成 / 编辑

| 模型 | 本地文件（GB） | 显存峰值口径 | 独占 | 可共存 | 失败/降级模式 | 置信度 |
|---|---|---:|---|---|---|---|
| Qwen-Image-2512 **Q4_K_M** | 12.34（另有 Q5_K_S 13.32） | **≈19–22GB**（权重 12.3 + TE 8.11 + VAE 0.63 同驻；ComfyUI 可先编码后卸 TE） | 是 | 办公/浏览器/下载；≤4GB LLM 勉强 | 分辨率降档；换 Q3_K_M(9.93GB)；VAE 分块；offload（慢） | 文件 [A]，峰值 [C] |
| Qwen-Image-Edit-2511 **Q4_K_M** | 12.34 + TE `Qwen2.5-VL-7B-Q4` 4.36 + `mmproj` 1.26 + VAE 0.24 = **18.2** | **≈20–22GB**（官方 bf16 版要求 min 16GB / rec 24GB） | 是 | 仅办公/浏览器 | 同上；官方建议 24GB | 文件 [A]，官方 [B] |
| Qwen-Image-2.1-Turbo（int8_convrot） | 6.76 + TE 5.88 + VAE 0.63 = 13.3 | **≈14GB** | 是 | ≤5GB 轻 LLM（需 headroom） | 降分辨率；换 GGUF Q6 6.25 | [C] |
| MOSS Image SFT int8 / PornMaster / Moody | 5.04 + TE 9.08 + VAE 0.31 ≈ 14.4 | **≈15–17GB** | 是 | 仅办公/浏览器 | 换 TE 变体；int8 与 bf16 两档 | 文件 [A]，峰值 [C] |
| FLUX.1 Kontext dev fp8（编辑） | 11.09 + clip_l 0.25 + t5xxl fp8 4.56 + VAE 0.31 = 16.2 | **≈17–19GB** | 是 | 仅办公/浏览器 | 降档/换 Qwen-Edit；**dev 许可非商用** | 文件 [A]，许可 [B] |
| Krea2 Turbo nvfp4 | 7.15 + TE `qwen3vl_4b` 4.88 = 12.0 | **≈13GB** | 是 | ≤4GB LLM | 换 Z-Image；LoRA 不可跨底模 | [C] |
| Illustrious / SDXL checkpoint | 6.46（单文件含 CLIP） | **≈14GB**（脚本默认 `NeedMiB=14000`） | 是 | 办公/浏览器 | 降分辨率；SD1.5 替代 | [A] 脚本默认值 |
| Anima Turbo/Aesthetic 2B | 4.18 + TE qwen3_0.6b 1.19 = 5.4 | **≈6–7GB** | 否（可共享） | **≤9GB LLM + 办公/浏览器** | 低配首选；非商用许可 | 文件 [A]，峰值 [C] |
| SeedVR2 3B（图像/视频超分） | 3.16 + VAE 0.47 = 3.63 | **15.9GB 实测**（1248×720/121 帧）；**1080p 不分块 25.2GB 直接崩**，开 VAE 分块后 11.6GB | 是 | 无 | 必须 VAE tiling + batch 13；降分辨率 | [A] 本机实测 |
| FlashVSR+（超分） | 5.4 + LQ 1.1 + decoder 0.18 + VAE 0.24 ≈ 6.9 | **23.5GB 实测**（1664×896）；1280×720 档 22.8GB 且 16 秒/帧 | 是 | 无 | 处理分辨率上限 512×288（v1.0）；plus 模式吃满卡 | [A] 本机实测 |
| Faceswap ONNX（inswapper/codeformer/arcface/scrfd） | 1.01 | **≈2–3GB** | 否 | 可共享 | CPU 回退很慢 | [C] |

### 2.2 视频生成 / 编辑

| 模型 | 本地文件（GB） | 显存峰值口径 | 独占 | 可共存 | 失败/降级模式 | 置信度 |
|---|---|---:|---|---|---|---|
| Wan 2.2 TI2V 5B | 9.31 + umt5 fp8 6.27 + VAE 1.31 = 16.9 | **≈16GB 实测**（832×480×121 帧，125.3s） | 是 | 无（≤1GB 任务都不建议） | 降分辨率/帧数；分段生成再拼 | [A] 本机实测 |
| Wan 2.2 I2V 14B（high+low Q4） | 8.99×2 + TE 6.27 + VAE 1.31 | **≈17–19GB**（单阶段常驻约 14GB + TE） | 是 | 无 | 双模型分阶段加载；显存不足直接 offload 变慢 | [A] 体积 [C] 峰值 |
| Wan Animate 2 14B Turbo Q5 | 11.87 + umt5 6.74 + clip_vision 1.26 + VAE 0.25 + lightx2v 0.74 ≈ 20.9 | **≈21–23GB**（贴顶） | 是 | 无 | 曾因 Ollama 27B 占 20.8GB、仅剩 311MB → **卡 10 分钟** | [A] 本机档案 |
| HunyuanVideo 1.5 720p I2V | 7.76 + TE qwen2.5-vl 8.74 + VAE 2.35 + byt5 0.41 + sigclip 0.86 = 20.4 | **≈21GB**（官方：8.3B 模型，24GB 消费卡可跑 720p） | 是 | 无 | 降 640×368/49 帧已冒烟；1080p SR 需再 +15.52GB 权重 → 必须 offload | 文件 [A]，官方 [B] |
| MiniMax H3（带音频） | diffusion int8 20.97 + TE `qwen3vl_32b` 15.69 + VAEs ≈ 38–40 | **≥36GB 驻留，24GB 必须重度 offload** | **强独占** | 无 | 降到 NVFP4/更短片段仍不现实；官方走数据中心 GPU | [A] 调研档案 [B] 官方部署页 |
| 视频超分（SeedVR2/FlashVSR+） | 见 2.1 | 15.9–23.5GB | 是 | 无 | VAE 分块、降目标分辨率、分段 | [A] |
| AceStep 1.5 XL Turbo（音乐/音频生成） | 待核实（未定位文件大小） | **待校准** | 是（推测） | 待校准 | 降采样率/时长 | [C] |
| LTX 2.3 | 仅 5.44GB 分块，**未完成** | — | — | — | 不可用 | [A] |

### 2.3 语音 / ASR / TTS

| 模型/引擎 | 本地文件（GB） | 显存/内存口径 | 独占 | 可共存 | 失败/降级模式 | 置信度 |
|---|---|---:|---|---|---|---|
| **VoiceStudio / OmniVoice TTS**（k2-fsa/OmniVoice，600+ 语言，零样本克隆） | HF 缓存 **8.38GB**/38 文件（catalog 标称 `size_gb: 2.4`，**不一致，待校准**） | **5.0GB/任务**，GPU 池 cap **4** → **最大 20GB** | **是**（>1 worker 时） | 仅办公/浏览器；≤1GB 任务 | 降 worker 数到 1（5GB）可显著改善；ASR 按需加载 | [A] 日志 + catalog；[B] 模型卡 |
| OmniVoice 水印 AudioSeal | 随 TTS 加载 | 小 | 否 | — | — | [A] 日志 |
| faster-whisper large-v3（ASR） | **3.13GB**（官方卡） | **≈3–4GB** | 否 | 可与小模型共存 | CPU 回退；small/medium 降档 | [B] HF 卡；本机**未安装** [A] |
| audio.cpp Breeze-TTS-2 + Sortformer（TTS/说话人分离） | 4.98GB（catalog） | ≈6GB（估） | 是（推测） | 待校准 | 未安装 | [C] |
| dots.tts SOAR Q8 | 2.96GB（catalog） | ≈4GB（估） | 否（推测） | 待校准 | 未安装 | [C] |
| PyTorch Whisper（VoiceStudio 可选 ASR 路径） | 按所选模型 | 按模型 | 否 | 是 | 未安装 | [A] |

> 关键：VoiceStudio 的 GPU 池是**按空闲显存自动定价**的（日志：`GPU pool sized to 4 worker(s) — 22.6 GB free / 5.0 GB per job (cap 4)`）。所以"先开 LLM 再开 TTS"不会报错，而是**静默把 4 个 worker 都排上、吃掉 20GB**——必须在 manifest 里把 TTS 标 `exclusiveGpu=true` + `allowedCoTasks` 限死。

### 2.4 视觉理解 / OCR

| 模型 | 本地文件（GB） | 显存口径 | 独占 | 可共存 | 失败/降级 | 置信度 |
|---|---|---:|---|---|---|---|
| `qwen3-vl-8b`（Ollama，local_vision 默认） | 按 Ollama blob（<3GB 量级） | **7.5GB**（`llm-policy.json` estVramMiB=7500） | 否（属 LLM 共享池） | 可与 ≤9GB 模型共存 | 换 4B；CPU 极慢 | [A] policy |
| `qwen2.5-vl-7b` fp8（ComfyUI TE 兼视觉） | 8.74 | 作为 TE 常驻 ≈9GB | 否* | 出图时算在图像峰值内 | — | [A] 文件 |
| `qwen3vl_4b` fp8 | 4.88 | ≈5GB | 否 | 可与小任务共存 | — | [C] |
| CLIP Interrogator（ViT-B-32） | 0.58 + embeds 0.11 | **≈2GB** | 否 | 可共享 | CPU 回退 | [A] 文件 [C] 峰值 |
| WD14 反推 | **未定位独立文件**（可能在 interrogator/ONNX 目录或随工作流下载） | ≈1–2GB（估） | 否 | 可共享 | — | [C] 待核实 |
| SAM 2.1 Hiera-Large | 0.90（秋叶版 `models\sams`，路径待核实） | ≈2GB | 否 | 可共享 | — | [A] `模型清单.md` |
| BetterGI ONNX（游戏视觉/OCR） | 0.02–0.08（slim.onnx 等） | **DirectML，常驻几百 MB–1GB** | 否 | 但占前台/GPU | 非媒体，**不在本清单范围** | [A] 文件 |

> OCR 现状：本机没有独立 OCR 服务，中文 OCR 主要走 **LLM 侧视觉模型**（`qwen3-vl-8b`，7.5GB）；BetterGI 内部有自己的小 ONNX 视觉链（游戏回环，不参与媒体 manifest）。

### 2.5 Embedding / Rerank

| 模型 | 本地文件 | 显存口径 | 独占 | 可共存 | 失败/降级 | 置信度 |
|---|---|---:|---|---|---|---|
| `qwen3-embedding:4b`（Ollama，`local_embed` 默认） | blob ≈2.52GB（同名 manifest 已见） | **3.0GB**（estVramMiB=3000） | 否 | **最适合与媒体共存**（3GB 级） | 换 0.6B；Ollama 未起则不可用 | [A] policy + blobs |
| Rerank（Qwen3-Reranker 0.6B/4B） | **未安装** | 0.6B≈1–2GB / 4B≈3–4GB（估） | 否 | 可共存 | 无 | [C] 未安装 |

## 3. 重点问题

### 3.1 哪些媒体模型适合共存，哪些必须独占 GPU

**可直接共存（不独占）**：Anima 2B（≈6–7GB）、Embedding 4B（3GB）、CLIP interrogator（2GB）、Faceswap（2–3GB）、SAM2（2GB）、WD14（≤2GB）。它们合计仍应受 `min_free_vram` 约束。

**必须独占（`exclusiveGpu=true`）**：
- 全部视频生成（Wan 5B 16GB / 14B 18GB / Wan Animate 22GB / Hunyuan 21GB / H3 ≥36GB）；
- 全部视频超分与 1080p 图像超分（15.9–25.2GB）；
- 大图像链：Qwen-Image-2512/Edit、MOSS、FLUX Kontext（14–22GB）、SDXL/Illustrious（14GB）、Krea2（13GB）、Qwen-2.1-Turbo（14GB）；
- **VoiceStudio TTS（>1 worker 时）**。

**共存矩阵（24GB − 环境 2–4GB ≈ 20GB 可分）**：

| 媒体任务 | + ≤5GB 轻 LLM | + 9GB LLM | + 17–21GB 大 LLM | + 云游戏（流媒体） | + 办公/浏览器 | + 另一媒体引擎 |
|---|---|---|---|---|---|---|
| Anima 2B（7GB） | ✅ ~12GB | ⚠️ ~16GB（可，需 headroom） | ❌ 28GB+ | ✅ | ✅ | ❌ |
| Embedding（3GB） | ✅ | ⚠️ | ❌ | ✅ | ✅ | ❌ |
| 图像 Qwen/MOSS/FLUX（19–22GB） | ❌（已贴顶） | ❌ | ❌ | ⚠️ 仅当解码走 GPU 时可共 0.3–1GB，需实测 | ✅ | ❌ |
| Wan 5B / 14B（16–19GB） | ⚠️ 16+4.2=20.2GB 贴顶，风险高 | ❌ | ❌ | ⚠️ | ✅ | ❌ |
| 视频超分 / Wan Animate（21–23.5GB） | ❌ | ❌ | ❌ | ❌ | ⚠️ 环境占用可能触发 fallback | ❌ |
| VoiceStudio TTS 1 worker（≈5–8GB） | ✅ | ⚠️ 5+9=14GB 可 | ❌ 5+17=22GB 贴顶 | ✅ | ✅ | ❌ |
| VoiceStudio TTS 4 workers（≈20GB） | ❌ | ❌ | ❌ | ❌ | ⚠️ | ❌ |

**本机已有反例**（可写进准入规则的证据）：
- "同时开两个 8188 引擎 + Ollama 27B 会占满 24GB（只剩 311MB），Wan Animate 卡 10 分钟"（`模型清单.md` 2026-10-30）。
- "Z-Image 与 Qwen-Image 二选一占用显存；和 Ollama 27B（20.8GB）也不能同时开"（`local-env-archive.md`）。
- "两套 ComfyUI 并存，同一时间只能开一个"（同上）。

**规则建议**：`exclusiveGroup` 沿用 `gpu-24g`；媒体模型默认 `preemptible=false`（与现状一致），因此**只能靠 LLM 侧让路**（`_vram.ps1` 的 快照→卸载→恢复 + `New-ArbiterDebt` 借出记账），不能让媒体模型"等 LLM"。

### 3.2 图像/视频模型峰值显存通常比权重文件大多少

**口径公式**：

```text
vramPeak ≈ 主干权重(GB)
         + Σ 同时驻留的文本编码器/视觉塔(GB) × α   # α=1 常驻；α≈0 编码后释放
         + VAE 解码峰值(GB)                        # 可达成 2–4× 权重，分辨率驱动
         + 激活/注意力工作集(GB)                    # 视频按 token 数平方增长，长视频最凶
         + headroom(1.5–2.5GB)                     # 见 3.3
```

**本机实测/可折算样本**（全部来自既有档案，非本次新测）：

| 栈 | 文件合计 | 峰值 | 倍数 | 说明 |
|---|---:|---:|---:|---|
| Z-Image nvfp4 | 14.95 | **14.1** | 0.94× | 编码器在采样前释放（去噪 4.2 + 编码器 7.5 + VAE） |
| Wan 2.2 TI2V 5B | 16.89 | **≈16** | 0.95× | 编码器释放后采样 |
| SDXL/Illustrious | 6.46 | **≈14**（脚本准入默认） | **2.2×** | 峰值在采样+后处理 |
| **SeedVR2 3B** | **3.63** | **15.9** | **4.4×** | 121 帧；1080p 不分块 **25.2GB ≈ 6.9× → 崩** |
| **FlashVSR+** | **6.92** | **23.5** | **3.4×** | 1664×896 输出 |
| Wan Animate 14B Q5 | 20.86 | ≈22 | 1.05× | 贴顶；外部占用即翻车 |
| HunyuanVideo 1.5 720p | 20.4 | ≈21 | 1.03× | 1080p SR 权重 +15.52 → 必然 offload |

**经验倍数（用来做初始估算，标 [C]）**：
- 图像生成：**1.3–1.8×**（大 TE 常驻时；若引擎能编码后释放可降到 ~1.0×）；
- 图像编辑（Edit/Kontext）：**1.1–1.4×** 文件合计；
- 视频生成：**1.0–1.3×** 文件合计，但长帧/高分辨率激活可额外 +20–50%；
- 视频超分：**3–7×**（**这是最容易被"权重 3.6GB"骗过去的类别**）；
- TTS：**5GB/并发任务**固定池 + 模型权重（VoiceStudio 口径）。

**结论**：manifest 的 `vramPeakGB` 不能由 `weightGB × 常数` 推，必须按类给默认倍数 + 允许实测覆盖；`vramPeakBasis` 字段区分 `measured/official/estimate`。

### 3.3 Windows WDDM 共享显存 / NVIDIA sysmem fallback 的风险

**机制**（官方口径）：
- WDDM 的"可用图形内存"（TAG） = **专用显存 + 专用系统内存 + 共享系统内存**；共享系统内存 ≈ `MAX(系统内存/2, 64MB)`（微软：*Calculating Graphics Memory*）。本机 63.4GB RAM → 共享可报 ~31.7GB，**TAG 会显示约 56GB"可用"**，与真实可用的 23.9GB 专用显存完全不是一回事。
- NVIDIA 从 **驱动 536.40** 起引入 *System Memory Fallback*：显存接近耗尽的程序自动改用共享内存继续跑（**"albeit at lower speeds"**）；**546.01+** 提供开关可关闭（NVIDIA 支持文 #5490，2023-10-31 更新）。本机驱动 617.42 属于该策略生效版本。

**对本机媒体模型的具体风险**：

1. **准入误判**：只看 `nvidia-smi memory.free` 会以为还有空间；实际上进程已在往系统内存溢出。必须有 `headroom=1.5–2.5GB`，并单独统计 shared。
2. **"不崩但慢 5–10 倍"**：`_vram.ps1` 已把该现象写进注释（聊天模型卸不掉时）。超分/视频这类长任务会从 2 分钟变 20 分钟，**表现为"任务假活"**，而不是 OOM——这会让 arbiter 的 ETA 与超时判定集体失效。
3. **RAM/页面文件被吃掉**：回退走系统内存会推高 pagefile（本机历史出现过"恢复超时、页面文件暴涨"的记录），并挤压宿主侧模型（Strata `memClass=host`，78GB 权重靠 mmap/页缓存）。
4. **叠加环境占用**：本机 `NVIDIA Overlay` 常态 2.2–2.4GB 专用显存、浏览器 0.9GB、explorer 0.5GB（历史日志）。**24GB 卡实际留给媒体的只有 ~19–21GB**。
5. **多引擎同开**：两个 ComfyUI/一个 TTS 池同时申请专用显存 → 触发 fallback 竞争，WDDM 调度抖动；本机规则"同一时间只能开一个"正是因此。
6. **崩溃/OOM 反而"更少"**：媒体引擎通常不是干净地 OOM 退出，而是悄悄变慢；`resource_busy` 409 类的确定性拒绝比"跑一半变慢"更可取 → **宁可 fail-fast，也不要靠 fallback 硬扛**。

**建议的工程做法**（写入 manifest `contexts` + arbiter 探针）：
- 准入用 `minFreeVramGB = vramPeakGB + headroomGB`，headroom 取 2.0–2.5GB；
- 观测 shared：`Get-Counter '\GPU Process Memory(*)\Shared Usage'`（或 DXGI `QueryVideoMemoryInfo`，arbiter `DEVICES.md` 已列为待实现），并与 `nvidia-smi` 专用显存交叉校验；
- 对长任务（超分/视频）在 manifest 记 `sysmemFallbackSensitive: true`，超时按"最坏 fallback 时长"给，或直接设置 per-app"Prefer No Sysmem Fallback"让 OOM 显性化（需实测验证，不能凭猜改全局设置）；
- `ramPeakGB` 必须包含"可能 spill 的量"（建议 ≥ 权重 ×0.5 的余量，视频/超分类 ≥ 权重 ×1.0）。

### 3.4 媒体模型替换 / 删除 / 版本升级的 manifest 字段建议

在用户给定的 8 个核心字段之外，媒体侧必须补以下字段（否则会重演"删了名字不释放空间""升级后工作流缺节点"）：

| 字段 | 用途 | 本机为什么必须有 |
|---|---|---|
| `files[] {path,sizeGB,sha256,fileId?}` | 多文件模型（主干+TE+VAE+LoRA）逐一登记 | Qwen-Edit 是 4 文件、SeedVR2 是 2 文件、H3 是 6+ 文件 |
| `hardlinkGroup` / `aliasOf` | 标记硬链接/别名，同组只算一份空间 | 2026-11-27 迁移：105 个文件以硬链接并入；`hunyuanvideo1.5_720p_i2v_fp16` 是 fp8 的别名 |
| `baseModelFamily` | LoRA/ControlNet 兼容族 | 本机明确"SDXL/SD1.5/MOSS/Krea2 不可混接" |
| `workflowRefs[]` | 哪些工作流 JSON 引用它 | Wan Animate 引用的 int8 双模型本地缺失，只有 GGUF → 工作流不可用 |
| `engineMinVersion` | 引擎最低版本 | H3 需 ComfyUI ≥0.30.0；本机同时有 0.43.0 / 0.42.1 / 0.30.2 |
| `license {name,commercialUse}` | 商用/非商用 | Anima、FLUX dev/Kontext 均非商用 |
| `source {repo,revision,url,verifiedByLfs}` | 可复现/可回滚 | Hunyuan SR 两文件 SHA 已与 HF 官方 LFS 一致 |
| `diskRefs {path, volume, freeGBAtInstall}` | 落盘位置与余量 | D 盘曾只剩 64GB；运行时约定 D<20GB 禁下载 |
| `refCount` / `inUseBy` | 任务/LoRA/工作流引用计数 | 删除前必须 queue idle + 引擎停 + 无引用 |
| `upgradePolicy` / `rollback` | 升级窗口、保留上一版 | 现状 `manual-only`；引擎锁 + 模型不可热换 |
| `lastVerifiedAt` / `calibration` | 实测时间与原始日志 | 把 [C] 估算逐步升为 [A] |
| `confidence` / `vramPeakBasis` | 数据可信度 | 与 §4 一致，供 API 透传 |

**删除判定顺序（建议）**：`队列 idle` → `持有引擎已停` → `无 lease/job 引用` → `无同 FileID 硬链接（fsutil hardlink list / FileID 比对）` → `工作流引用清零或同步改` → 才允许删；删后回填 `diskRefs` 与"实际释放 GB"。

**升级判定顺序**：`source.revision 固定` → `SHA 校验` → `工作流节点/引擎版本兼容` → `3 次基准（帧数/分辨率固定）对比 vramPeak/耗时` → `保留上一版权重 + 旧工作流` → `谷时窗口 + 无 lease` → 才切换 `active`。

## 4. manifest JSON 草案（与 LLM 同 schema）

> 与 LLM 侧对齐：`id / backend` 同 `llm-policy.json`；`exclusiveGroup=gpu-24g` 同 `backends.json`；`vramPeakGB` 即 `estVramMiB/1024`；`contexts` 是媒体侧新增的"运行上下文要求"对象；`allowedCoTasks/forbiddenCoTasks` 用统一任务词表。
> 所有 `vramPeakBasis: "estimate"` 的数字都是**待校准**，不可当实测引用。

```json
{
  "_schema": "media-model-manifest/v1",
  "_meta": {
    "generatedAt": "2026-12-11",
    "machine": "RTX 5090 Laptop 24GB / RAM 63.4GB / driver 617.42",
    "gpuTotalGB": 23.89,
    "ambientVramGB": 3.0,
    "defaultHeadroomGB": 2.0,
    "defaultExclusiveGroup": "gpu-24g",
    "mediaRuntimes": ["comfyui:18188", "comfyui-aki:8189", "comfyui-build:8188", "sdcpp:1234", "voicestudio"],
    "note": "media 引擎现状 preemptible=false；让路由 chat 侧 _vram.ps1 快照/卸载/恢复完成。本次不实现媒体运行时。"
  },
  "coTaskVocabulary": ["office", "browser", "download", "cloud-game", "llm-small:<=5GB", "llm-medium:9GB", "llm-large:17-21GB", "llm-chat", "game-automation", "another-media-engine", "video-gen", "video-upscale"],
  "models": [
    {
      "id": "qwen-image-2512-q4_k_m",
      "display": "Qwen-Image-2512 Q4_K_M",
      "backend": "comfyui",
      "enginePort": 18188,
      "class": "image_gen",
      "exclusiveGpu": true,
      "exclusiveGroup": "gpu-24g",
      "preemptible": false,
      "weightGB": 12.34,
      "vramPeakGB": 21.0,
      "vramPeakBasis": "estimate",
      "vramPeakRef": "12.34 + TE 8.11 + VAE 0.63 ≈ 21.1；待 nvidia-smi p95 校准",
      "ramPeakGB": 8.0,
      "ramPeakBasis": "estimate",
      "contexts": {
        "startMode": "on-demand",
        "engineStartSec": 120,
        "idleReleaseSec": 300,
        "maxConcurrentModels": 1,
        "requiresForegroundFree": false,
        "minFreeVramGB": 23.0,
        "allowedAmbientVramGB": 2.5,
        "sysmemFallbackSensitive": true
      },
      "allowedCoTasks": ["office", "browser", "download"],
      "forbiddenCoTasks": ["llm-chat", "llm-medium:9GB", "llm-large:17-21GB", "game-automation", "another-media-engine", "video-gen", "video-upscale"],
      "degradeModes": ["lower-quant:q3_k_m", "lower-resolution", "vae-tiling", "cpu-offload"],
      "files": [
        {"path": "D:\\Comfy-Desktop\\ComfyUI-Shared\\models\\diffusion_models\\qwen-image-2512-Q4_K_M.gguf", "sizeGB": 12.34, "hardlinkGroup": "comfy-shared-20261127"},
        {"path": "D:\\qwen-image-2.1\\models\\text_encoders\\Qwen-Image-2.1-Turbo-Uncensored-Q8_0.gguf", "sizeGB": 8.11},
        {"path": "D:\\qwen-image-2.1\\models\\vae\\qwen_image_2.1_vae_bf16.safetensors", "sizeGB": 0.63}
      ],
      "license": {"name": "Apache-2.0", "commercialUse": "yes"},
      "source": {"repo": "unsloth/Qwen-Image-2512-GGUF", "revision": "main", "url": "https://huggingface.co/unsloth/Qwen-Image-2512-GGUF", "verifiedByLfs": false},
      "workflowRefs": ["画图.ps1", "编辑.ps1"],
      "engineMinVersion": "0.42.1",
      "installedAt": "2026-10-24",
      "lastVerifiedAt": null,
      "confidence": "C",
      "calibration": {"status": "pending", "method": "nvidia-smi dmon 1s p95 + torch.cuda.max_memory_allocated", "measuredAt": null, "rawLog": null}
    },
    {
      "id": "qwen-image-edit-2511-q4_k_m",
      "backend": "comfyui",
      "class": "image_edit",
      "exclusiveGpu": true,
      "exclusiveGroup": "gpu-24g",
      "weightGB": 18.2,
      "vramPeakGB": 21.5,
      "vramPeakBasis": "estimate",
      "vramPeakRef": "官方 bf16 版 min 16GB / rec 24GB；本地 Q4 四件套 18.2GB",
      "ramPeakGB": 8.0,
      "ramPeakBasis": "estimate",
      "contexts": {"startMode": "on-demand", "engineStartSec": 120, "maxConcurrentModels": 1, "minFreeVramGB": 23.5, "sysmemFallbackSensitive": true},
      "allowedCoTasks": ["office", "browser"],
      "forbiddenCoTasks": ["llm-chat", "llm-medium:9GB", "llm-large:17-21GB", "game-automation", "another-media-engine", "video-gen"],
      "degradeModes": ["vae-tiling", "lower-resolution"],
      "confidence": "C",
      "license": {"name": "Apache-2.0", "commercialUse": "yes"},
      "source": {"repo": "Qwen/Qwen-Image-Edit-2511", "url": "https://huggingface.co/Qwen/Qwen-Image-Edit-2511"}
    },
    {
      "id": "anima-turbo-v1.1",
      "backend": "comfyui",
      "class": "image_gen",
      "exclusiveGpu": false,
      "exclusiveGroup": "gpu-24g",
      "weightGB": 5.4,
      "vramPeakGB": 7.0,
      "vramPeakBasis": "estimate",
      "ramPeakGB": 4.0,
      "ramPeakBasis": "estimate",
      "contexts": {"startMode": "on-demand", "engineStartSec": 120, "maxConcurrentModels": 1, "minFreeVramGB": 9.0},
      "allowedCoTasks": ["office", "browser", "download", "cloud-game", "llm-small:<=5GB"],
      "forbiddenCoTasks": ["llm-large:17-21GB", "another-media-engine", "video-gen"],
      "degradeModes": ["lower-resolution"],
      "confidence": "C",
      "license": {"name": "CircleStone-Labs-NonCommercial", "commercialUse": "no"}
    },
    {
      "id": "illustrious-sdxl-wai-v170",
      "backend": "comfyui",
      "class": "image_gen",
      "exclusiveGpu": true,
      "exclusiveGroup": "gpu-24g",
      "weightGB": 6.46,
      "vramPeakGB": 14.0,
      "vramPeakBasis": "official",
      "vramPeakRef": "本机出图脚本 Ensure-VramForImage 默认 NeedMiB=14000",
      "ramPeakGB": 6.0,
      "ramPeakBasis": "estimate",
      "contexts": {"startMode": "on-demand", "engineStartSec": 120, "maxConcurrentModels": 1, "minFreeVramGB": 16.0},
      "allowedCoTasks": ["office", "browser", "download"],
      "forbiddenCoTasks": ["llm-chat", "llm-medium:9GB", "llm-large:17-21GB", "game-automation", "another-media-engine"],
      "degradeModes": ["lower-resolution"],
      "confidence": "A",
      "license": {"name": "CreativeML-OpenRAIL-M", "commercialUse": "varies"}
    },
    {
      "id": "krea2-turbo-nvfp4",
      "backend": "comfyui",
      "class": "image_gen",
      "exclusiveGpu": true,
      "exclusiveGroup": "gpu-24g",
      "weightGB": 12.0,
      "vramPeakGB": 13.0,
      "vramPeakBasis": "estimate",
      "ramPeakGB": 6.0,
      "ramPeakBasis": "estimate",
      "contexts": {"startMode": "on-demand", "engineStartSec": 120, "minFreeVramGB": 15.0},
      "allowedCoTasks": ["office", "browser"],
      "forbiddenCoTasks": ["llm-chat", "llm-large:17-21GB", "another-media-engine"],
      "degradeModes": ["lower-resolution"],
      "confidence": "C"
    },
    {
      "id": "moss-image-sft-int8",
      "backend": "comfyui",
      "class": "image_gen",
      "exclusiveGpu": true,
      "exclusiveGroup": "gpu-24g",
      "weightGB": 14.4,
      "vramPeakGB": 16.5,
      "vramPeakBasis": "estimate",
      "ramPeakGB": 6.0,
      "ramPeakBasis": "estimate",
      "contexts": {"startMode": "on-demand", "engineStartSec": 120, "minFreeVramGB": 18.5},
      "allowedCoTasks": ["office", "browser"],
      "forbiddenCoTasks": ["llm-chat", "llm-medium:9GB", "llm-large:17-21GB", "another-media-engine"],
      "degradeModes": ["lower-quant", "lower-resolution"],
      "confidence": "C"
    },
    {
      "id": "flux1-kontext-dev-fp8",
      "backend": "comfyui",
      "class": "image_edit",
      "exclusiveGpu": true,
      "exclusiveGroup": "gpu-24g",
      "weightGB": 16.2,
      "vramPeakGB": 18.0,
      "vramPeakBasis": "estimate",
      "ramPeakGB": 8.0,
      "ramPeakBasis": "estimate",
      "contexts": {"startMode": "on-demand", "engineStartSec": 120, "minFreeVramGB": 20.0},
      "allowedCoTasks": ["office", "browser"],
      "forbiddenCoTasks": ["llm-chat", "llm-medium:9GB", "llm-large:17-21GB", "another-media-engine"],
      "degradeModes": ["lower-resolution"],
      "confidence": "C",
      "license": {"name": "FLUX.1-[dev]-NonCommercial", "commercialUse": "no"}
    },
    {
      "id": "seedvr2-3b-fp8",
      "backend": "sdcpp-or-comfyui",
      "class": "video_upscale",
      "exclusiveGpu": true,
      "exclusiveGroup": "gpu-24g",
      "weightGB": 3.63,
      "vramPeakGB": 15.9,
      "vramPeakBasis": "measured",
      "vramPeakRef": "本机 2026-10-24 实测：832×480→1248×720 / 121 帧 / 103s / 15.85GB；1080p 不分块 25.2GB 崩，开 tiling 11.6GB",
      "ramPeakGB": 12.0,
      "ramPeakBasis": "estimate",
      "contexts": {"startMode": "on-demand", "engineStartSec": 120, "minFreeVramGB": 18.0, "sysmemFallbackSensitive": true},
      "allowedCoTasks": ["office"],
      "forbiddenCoTasks": ["llm-chat", "llm-small:<=5GB", "llm-medium:9GB", "llm-large:17-21GB", "game-automation", "another-media-engine", "video-gen"],
      "degradeModes": ["vae-tiling", "lower-target-resolution", "lower-batch(4n+1)"],
      "confidence": "A",
      "license": {"name": "Apache-2.0", "commercialUse": "yes"}
    },
    {
      "id": "flashvsr-plus",
      "backend": "comfyui",
      "class": "video_upscale",
      "exclusiveGpu": true,
      "exclusiveGroup": "gpu-24g",
      "weightGB": 6.92,
      "vramPeakGB": 23.5,
      "vramPeakBasis": "measured",
      "vramPeakRef": "本机 2026-10-24 实测：832×480×2 → 1664×896 / 164s / 23.5GB；1280×720 档 22.8GB、≈16 秒/帧",
      "ramPeakGB": 16.0,
      "ramPeakBasis": "estimate",
      "contexts": {"startMode": "on-demand", "engineStartSec": 120, "minFreeVramGB": 23.8, "sysmemFallbackSensitive": true},
      "allowedCoTasks": [],
      "forbiddenCoTasks": ["office", "browser", "download", "cloud-game", "llm-chat", "llm-small:<=5GB", "llm-medium:9GB", "llm-large:17-21GB", "game-automation", "another-media-engine", "video-gen"],
      "degradeModes": ["lower-scale", "lower-resolution"],
      "confidence": "A"
    },
    {
      "id": "wan2.2-ti2v-5b-fp16",
      "backend": "comfyui",
      "class": "video_gen",
      "exclusiveGpu": true,
      "exclusiveGroup": "gpu-24g",
      "weightGB": 16.9,
      "vramPeakGB": 16.0,
      "vramPeakBasis": "measured",
      "vramPeakRef": "本机 2026-10-24 实测：832×480×121 帧 / 20 步 / 125.3s / 约 16GB",
      "ramPeakGB": 10.0,
      "ramPeakBasis": "estimate",
      "contexts": {"startMode": "on-demand", "engineStartSec": 120, "minFreeVramGB": 18.5, "sysmemFallbackSensitive": true},
      "allowedCoTasks": ["office"],
      "forbiddenCoTasks": ["llm-chat", "llm-medium:9GB", "llm-large:17-21GB", "game-automation", "another-media-engine", "video-gen"],
      "degradeModes": ["lower-resolution", "lower-frames", "segment-and-join"],
      "confidence": "A",
      "license": {"name": "Apache-2.0", "commercialUse": "yes"}
    },
    {
      "id": "wan2.2-i2v-14b-q4",
      "backend": "comfyui",
      "class": "video_gen",
      "exclusiveGpu": true,
      "exclusiveGroup": "gpu-24g",
      "weightGB": 18.0,
      "vramPeakGB": 18.5,
      "vramPeakBasis": "estimate",
      "ramPeakGB": 12.0,
      "ramPeakBasis": "estimate",
      "contexts": {"startMode": "on-demand", "engineStartSec": 120, "minFreeVramGB": 21.0},
      "allowedCoTasks": ["office"],
      "forbiddenCoTasks": ["llm-chat", "llm-small:<=5GB", "llm-medium:9GB", "llm-large:17-21GB", "game-automation", "another-media-engine", "video-gen"],
      "degradeModes": ["lower-resolution", "segment-and-join"],
      "confidence": "C"
    },
    {
      "id": "wan-animate-2-14b-turbo-q5",
      "backend": "comfyui",
      "class": "video_gen",
      "exclusiveGpu": true,
      "exclusiveGroup": "gpu-24g",
      "weightGB": 20.86,
      "vramPeakGB": 22.5,
      "vramPeakBasis": "estimate",
      "ramPeakGB": 14.0,
      "ramPeakBasis": "estimate",
      "contexts": {"startMode": "on-demand", "engineStartSec": 120, "minFreeVramGB": 23.9, "sysmemFallbackSensitive": true},
      "allowedCoTasks": [],
      "forbiddenCoTasks": ["office", "browser", "download", "cloud-game", "llm-chat", "llm-small:<=5GB", "llm-medium:9GB", "llm-large:17-21GB", "game-automation", "another-media-engine", "video-gen"],
      "degradeModes": ["lower-frames", "lower-resolution"],
      "confidence": "C",
      "note": "历史反例：Ollama 27B 占 20.8GB 时仅剩 311MB，Wan Animate 卡 10 分钟"
    },
    {
      "id": "hunyuanvideo-1.5-720p-i2v",
      "backend": "comfyui",
      "class": "video_gen",
      "exclusiveGpu": true,
      "exclusiveGroup": "gpu-24g",
      "weightGB": 20.4,
      "vramPeakGB": 21.0,
      "vramPeakBasis": "estimate",
      "vramPeakRef": "官方：8.3B 模型，24GB 消费卡可跑 720p；本机 640×368/49 帧冒烟 90s",
      "ramPeakGB": 14.0,
      "ramPeakBasis": "estimate",
      "contexts": {"startMode": "on-demand", "engineStartSec": 120, "minFreeVramGB": 23.5, "sysmemFallbackSensitive": true},
      "allowedCoTasks": [],
      "forbiddenCoTasks": ["llm-chat", "llm-medium:9GB", "llm-large:17-21GB", "game-automation", "another-media-engine", "video-gen"],
      "degradeModes": ["lower-resolution", "skip-sr", "lower-frames"],
      "confidence": "C",
      "license": {"name": "Tencent-Hunyuan-Community", "commercialUse": "varies"}
    },
    {
      "id": "minimax-h3",
      "backend": "comfyui",
      "class": "video_gen",
      "exclusiveGpu": true,
      "exclusiveGroup": "gpu-24g",
      "weightGB": 38.0,
      "vramPeakGB": 40.0,
      "vramPeakBasis": "estimate",
      "vramPeakRef": "int8 diffusion 20.97 + TE 15.69 + VAEs；24GB 必须重度 offload",
      "ramPeakGB": 32.0,
      "ramPeakBasis": "estimate",
      "contexts": {"startMode": "on-demand", "engineStartSec": 120, "minFreeVramGB": 999.0, "sysmemFallbackSensitive": true},
      "allowedCoTasks": [],
      "forbiddenCoTasks": ["office", "browser", "download", "cloud-game", "llm-chat", "llm-small:<=5GB", "llm-medium:9GB", "llm-large:17-21GB", "game-automation", "another-media-engine", "video-gen"],
      "degradeModes": ["nvfp4-components", "short-duration", "not-recommended-on-24gb"],
      "confidence": "C",
      "note": "本机结论：不建议在 24GB 卡上跑；官方自托管建议数据中心 GPU"
    },
    {
      "id": "voicestudio-omnivoice-tts",
      "backend": "voicestudio",
      "class": "tts",
      "exclusiveGpu": true,
      "exclusiveGroup": "gpu-24g",
      "weightGB": 8.38,
      "vramPeakGB": 5.0,
      "vramPeakBasis": "official",
      "vramPeakRef": "VoiceStudio 日志：5.0GB/job，pool cap 4 → 最大 20GB；catalog size_gb 2.4 与缓存 8.38GB 不一致，待校准",
      "ramPeakGB": 4.0,
      "ramPeakBasis": "estimate",
      "contexts": {"startMode": "on-demand", "engineStartSec": 30, "maxWorkers": 4, "workersVramGB": 5.0, "minFreeVramGB": 7.5, "requiresForegroundFree": false},
      "allowedCoTasks": ["office", "browser", "cloud-game"],
      "forbiddenCoTasks": ["llm-large:17-21GB", "another-media-engine", "video-gen", "video-upscale", "game-automation"],
      "degradeModes": ["workers=1", "smaller-tts-engine"],
      "confidence": "A",
      "license": {"name": "check-model-license", "commercialUse": "unknown"}
    },
    {
      "id": "faster-whisper-large-v3",
      "backend": "voicestudio",
      "class": "asr",
      "exclusiveGpu": false,
      "exclusiveGroup": "gpu-24g",
      "weightGB": 3.13,
      "vramPeakGB": 4.0,
      "vramPeakBasis": "estimate",
      "ramPeakGB": 4.0,
      "ramPeakBasis": "estimate",
      "contexts": {"startMode": "on-demand", "engineStartSec": 10, "minFreeVramGB": 6.0},
      "allowedCoTasks": ["office", "browser", "download", "cloud-game", "llm-small:<=5GB", "llm-medium:9GB"],
      "forbiddenCoTasks": ["llm-large:17-21GB", "game-automation", "video-upscale"],
      "degradeModes": ["small/medium", "cpu-int8"],
      "confidence": "C",
      "note": "本机 VoiceStudio 未安装（日志：no ASR model installed）"
    },
    {
      "id": "qwen3-vl-8b",
      "backend": "ollama",
      "class": "vision",
      "exclusiveGpu": false,
      "exclusiveGroup": "gpu-24g",
      "weightGB": 5.0,
      "vramPeakGB": 7.5,
      "vramPeakBasis": "official",
      "vramPeakRef": "llm-policy.json estVramMiB=7500；local_vision 默认模型",
      "ramPeakGB": 2.0,
      "ramPeakBasis": "estimate",
      "contexts": {"startMode": "on-demand", "engineStartSec": 20, "minFreeVramGB": 9.0},
      "allowedCoTasks": ["office", "browser", "download", "cloud-game", "llm-small:<=5GB", "image_gen:small"],
      "forbiddenCoTasks": ["llm-large:17-21GB", "video-gen", "video-upscale", "another-media-engine"],
      "degradeModes": ["4B", "cpu"],
      "confidence": "A"
    },
    {
      "id": "qwen3-embedding-4b",
      "backend": "ollama",
      "class": "embed",
      "exclusiveGpu": false,
      "exclusiveGroup": "gpu-24g",
      "weightGB": 2.52,
      "vramPeakGB": 3.0,
      "vramPeakBasis": "official",
      "vramPeakRef": "llm-policy.json estVramMiB=3000",
      "ramPeakGB": 2.0,
      "ramPeakBasis": "estimate",
      "contexts": {"startMode": "on-demand", "engineStartSec": 20, "minFreeVramGB": 4.5},
      "allowedCoTasks": ["office", "browser", "download", "cloud-game", "llm-small:<=5GB", "llm-medium:9GB", "image_gen:small"],
      "forbiddenCoTasks": ["llm-large:17-21GB", "video-upscale"],
      "degradeModes": ["0.6B", "cpu"],
      "confidence": "A"
    }
  ]
}
```

**schema 说明**：
- `contexts` 建议固定为：`startMode / engineStartSec / idleReleaseSec / maxConcurrentModels / maxWorkers / workersVramGB / requiresForegroundFree / minFreeVramGB / allowedAmbientVramGB / sysmemFallbackSensitive`。`minFreeVramGB` 已含 headroom，可直接与 `ledger.freeReal` 比较。
- `class` 枚举：`image_gen | image_edit | video_gen | video_edit | video_upscale | tts | asr | vision | ocr | embed | rerank | face`。
- `backend` 枚举：`comfyui | comfyui-aki | comfyui-build | sdcpp | voicestudio | ollama | onnxruntime`。
- `vramPeakBasis`：`measured | official | estimate`；只有 `measured` 可参与精确准入，`estimate` 应加安全余量。
- 任务级对接：arbiter `POST /api/tasks` 的 `vramGB/ramGB` 由 manifest 预填（`vramPeakGB/ramPeakGB` 四舍五入），不再由模型每次手填；`exclusiveGpu=true` 时应同时声明 `resources:["gpu"]` 并禁止同组并发。

## 5. 用这份清单改进 task-arbiter 的准入（只给建议，本次不实现）

1. **preflight 增加模型选择**：`POST /api/tasks` 可带 `modelId`，arbiter 读 manifest 得到 `vramPeakGB/ramPeakGB/exclusiveGpu/contexts`，与 `ledger.freeReal`、`pending/leases` 比对，不足直接 409 `resource_busy`（带 detail：需要 X GB、当前 Y GB、被谁占用）。
2. **独占语义复用 `exclusiveGroup`**：媒体与 LLM 同组 `gpu-24g`，天然互斥；`preemptible=false` 表示媒体不会让路，必须先让 LLM 侧让路（现有 `_vram.ps1` 链路已具备快照/恢复/借出记账）。
3. **共存过滤**：任务声明 `resources` 之外再带 `coTasks`（如 `"llm-small:<=5GB"`），arbiter 用 `allowedCoTasks/forbiddenCoTasks` 做交集校验；不匹配则拒绝并给出可替换的降级模型（`degradeModes`）。
4. **探针补 shared memory**：`ledger.vram` 之外增加 `sharedUsedGB`/`pagefilePeakMB`，避免 sysmem fallback 造成"假空闲/假成功"。
5. **模型清单 API**：`GET /api/models` 返回本 manifest 投影（`id/class/exclusiveGpu/vramPeakGB/ramPeakGB`），供前端选模型与预填任务；与现有 `backends.json` 的 `role=media` 条目关联 `enginePort`。

## 6. 本次调研未覆盖 / 待补

| 项 | 说明 | 建议下一步 |
|---|---|---|
| MOSS / WD14 / SAM2 / AceStep 的确切文件与峰值 | 本机存在但路径/体积分散，未逐一核到文件 | 用扫描脚本按 SHA/体积入库，补 [A] |
| VoiceStudio 45 个 catalog 模型的显存 | 只看主 TTS；ASR/翻译/分离未装 | 按需装一个再实测 |
| `models.yaml` 的 `size_gb: 2.4` vs 缓存 8.38GB | 可能多 revision/多包 | 查 HF revision 与 `allow_patterns` |
| 本地 rerank 模型 | 未安装 | 需要时再评估 0.6B/4B |
| LTX 2.3 | 只有 5.44GB 分块 | 不纳入 manifest |
| 图像/视频任务的 p95 峰值实测 | 本次禁止启动引擎，全部为既有档案/估算 | 校准时按 §7 方法补测 |

## 7. 校准方法（把 [C] 估算变成 [A] 实测）

1. **统一采集**：任务开始前记录基线（`nvidia-smi --query-gpu=memory.used` + `Get-Counter '\GPU Process Memory(*)\Dedicated Usage'` + `Shared Usage` + `Win32_PageFileUsage.PeakUsage`）；运行中 1s 采样，取 p95 作为 `vramPeakGB`。
2. **引擎内证据**：ComfyUI 看加载/卸载日志与 `--reserve-vram` 行为；PyTorch 引擎用 `torch.cuda.max_memory_allocated()/max_memory_reserved()`；sd.cpp 用其 verbose 显存打印；VoiceStudio 日志里已有 `GPU pool ... GB free / GB per job`。
3. **每次 3 连跑**：固定 prompt/分辨率/帧数/seed，记录第 1 次（含加载）与第 2–3 次（稳态），避免把冷启动当峰值。
4. **回填 manifest**：`calibration.status=done`、`vramPeakBasis=measured`、`measuredAt`、`rawLog` 指向 `.jobs\显存快照.log` 或新日志；`confidence` 从 C→A。
5. **复校触发**：换驱动、换引擎版本（ComfyUI/torch）、换量化档、换分辨率档、换 VAE 分块策略时，`lastVerifiedAt` 失效，重新校准。
6. **回归对比**：同一模型升级前后各跑 3 次，比较 `vramPeakGB/耗时/输出 SHA`，作为"是否保留"的判据。

## 8. 边界说明：本次不实现媒体运行时

- 本文件**只提供事实与 manifest 草案**。不新增/修改 `E:\task-arbiter-v2` 任何代码，不新增媒体端点，不实现引擎启停、队列、显存回收。
- 媒体运行时是**独立一条线**，现有职责归属（`工作台-运行时分工与接口契约.md`）：本地媒体运行时是唯一引擎管理者、唯一 VRAM 管理者、唯一持久队列；task-arbiter 只做"资源准入/租约/让路"这一层。
- 本次不启动任何引擎（ComfyUI / sd.cpp / VoiceStudio / 视频/音频引擎），不跑任何推理；所有显存数字来自既有本机档案/日志或官方文档，未实测的均已标 `estimate` 并给出校准方法。
- 媒体是否要纳入 arbiter 的 `ensure/unload`（像 LLM 那样按需加载）**不在本次范围**；现状是媒体任务由 `提交作业.ps1` + `作业守护.ps1` 驱动，arbiter 只发任务级租约。
- 不读取/输出 token、API key、cookie 或任何凭据；不访问 `D:\software\BetterGI` 的游戏运行时配置与存档。

## 9. 来源清单

**官方文档/模型卡（[B]）**

1. NVIDIA Support #5490《System Memory Fallback for Stable Diffusion》，更新 2023-10-31（驱动 536.40 引入共享内存回退；546.01+ 增加开关）— <https://nvidia.custhelp.com/app/answers/detail/a_id/5490>
2. Microsoft Learn《Calculating Graphics Memory》（2024-06-25；WDDM TAG = 专用 + 专用系统 + 共享系统，共享系统 = MAX(系统内存/2, 64MB)）— <https://learn.microsoft.com/en-us/windows-hardware/drivers/display/calculating-graphics-memory>
3. NVIDIA 516.25 Release Notes（WDDM TAG 定义，辅助佐证）— <https://us.download.nvidia.com/Windows/Quadro_Certified/516.25/516.25-winserver-nvidia-rtx-release-notes.pdf>
4. ComfyUI 官方《Startup Flags: Command-Line Reference》（`--reserve-vram` / `--lowvram` / `--cache-none` 等；页面 2026-12-06 更新）— <https://docs.comfy.org/development/comfyui-server/startup-flags>
5. ComfyUI Blog《HunyuanVideo 1.5 Native Support》（2025-11-25；8.3B 参数、24GB 消费卡可跑 720p）— <https://blog.comfy.org/p/hunyuanvideo-15-native-support>
6. MiniMax 开放平台《本地运行与自托管部署 MiniMax H3》（文档基线 2026-08-26；ComfyUI ≥0.30.0、Comfy-Org/MiniMax-H3 INT8/NVFP4）— <https://platform.minimax.cn/docs/guides/local-deploy-h3>
7. Hugging Face `unsloth/Qwen-Image-2512-GGUF`（GGUF 各量化档体积）— <https://huggingface.co/unsloth/Qwen-Image-2512-GGUF>
8. Unsloth Docs《How to Run Qwen-Image-2512 Locally in ComfyUI》（2026-01-14；Q4_K_M 13.1GB、RAM+VRAM 需大于 GGUF 体积）— <https://unsloth.ai/docs/models/tutorials/qwen-image-2512>
9. Hugging Face `Qwen/Qwen-Image-Edit-2511` 官方模型卡 — <https://huggingface.co/Qwen/Qwen-Image-Edit-2511>
10. NVIDIA `NVIDIA-GenAI-Creator-Toolkit` Targeted Inpainting README（Qwen Image Edit 2511：VRAM 最低 16GB / 推荐 24GB，bf16 约 41GB）— <https://github.com/NVIDIA/NVIDIA-GenAI-Creator-Toolkit>
11. GitHub `numz/ComfyUI-SeedVR2_VideoUpscaler` README（3B 版至少 18GB 显存；BlockSwap/VAE Tiling）— <https://github.com/numz/ComfyUI-SeedVR2_VideoUpscaler>
12. Hugging Face `Systran/faster-whisper-large-v3`（文件 3.13GB，MIT）— <https://huggingface.co/Systran/faster-whisper-large-v3>
13. Hugging Face `k2-fsa/OmniVoice`（600+ 语言零样本 TTS，RTF 0.025）— <https://huggingface.co/k2-fsa/OmniVoice>
14. Hugging Face `Qwen/Qwen3-VL-8B-Instruct` — <https://huggingface.co/Qwen/Qwen3-VL-8B-Instruct>
15. Hugging Face `Qwen/Qwen3-Embedding-4B`（2025-06-04）— <https://huggingface.co/Qwen/Qwen3-Embedding-4B>
16. InvokeAI 文档《FLUX.1》（FLUX.1 dev / Kontext dev 为非商用许可）— <https://github.com/invoke-ai/invokeai/blob/main/docs/src/content/docs/Users%20Guide/03.Models/Local%20Models/flux-1.mdx>
17. Hugging Face `ovedrive/Qwen-Image-2512-4bit`（第三方 NF4 量化：20GB 显存可跑、16GB 可降级；仅作参考）— <https://huggingface.co/ovedrive/Qwen-Image-2512-4bit>

**本机资料（[A]，只读引用）**

1. `D:\qwen-image-2.1\models` 全目录文件体积（本会话只读统计）
2. `D:\Comfy-Desktop\ComfyUI-Installs\ComfyUI (1)\ComfyUI\models` 与 `D:\Comfy-Desktop\ComfyUI-Shared\models` 体积（同上）
3. `D:\qwen-image-2.1\模型清单.md`（2026-10-30：模型体积、Wan Animate 卡 10 分钟反例、两引擎+Ollama 占满显存）
4. `D:\qwen-image-2.1\docs\图像视频模型与工作流清单-20261104.md`（87 文件/403GB、LoRA 数量、超分/视频模型）
5. `D:\qwen-image-2.1\docs\现有模型-工作流分类-20261122.md`（底模与 LoRA 家族、互斥规则）
6. `D:\qwen-image-2.1\docs\视频工作流清单-20261105.md`（Hunyuan SHA、H3/Wan 可用状态、Wan Animate GGUF 不匹配）
7. `D:\qwen-image-2.1\_vram.ps1`（`NeedMiB=14000` / 17000；"卸不掉→慢 5~10 倍（驱动回退系统内存）"；`gpu-hold.json`；借出令牌）
8. `D:\qwen-image-2.1\backends.json`（2026-12-09：role=media、`preemptible=false`、端口 18188/1234）
9. `D:\qwen-image-2.1\scripts\llm\llm-policy.json`（2026-12-04：`estVramMiB/memClass/exclusiveGroup`，媒体 manifest 的 schema 基准）
10. `D:\qwen-image-2.1\HANDOFF.md`（2026-12-07：本地媒体运行时定位、Runtime API 8791 未监听；2026-12-11 仍为交接基线）
11. `D:\qwen-image-2.1\docs\工作台-运行时分工与接口契约.md`（v0.1：唯一引擎管理者/唯一 VRAM 管理者/唯一队列）
12. `D:\qwen-image-2.1\docs\LLM-管理域-runtime-接入约定.md`（2026-12-04：`exclusiveGroup=gpu-24g`、D 盘 <20GB 禁下载、模型注册字段）
13. `C:\Users\wangzimu\Documents\deepseek-harness\default-workspace\docs\local-env-archive.md`（RTX 5090 Laptop 24GB 逐模型实测：Z-Image 14.1GB、SeedVR2 15.9/25.2GB、FlashVSR+ 23.5GB、Wan 5B 16GB、两套 ComfyUI 互斥、H3 体积调研）
14. `D:\qwen-image-2.1\.jobs\显存快照.log`（2026-12-05/06：出图前"需要 14000 MiB，可用 21081–21604 MiB"及环境占用明细）
15. `D:\AI\voicestudio\data\omnivoice.log`（2026-12-06：torch 加载 cuda、`5.0 GB per job (cap 4)`、ASR 未安装、模型 catalog 45 条）
16. `C:\Users\wangzimu\AppData\Roaming\VoiceStudio\runtime\project\backend\config\models.yaml`（45 个模型 catalog：`repo_id/role/size_gb`，含 OmniVoice、faster-whisper、audio.cpp、dots.tts）
17. `D:\software\BetterGI\BetterGI.exe` 文件版本 0.67.0 与 `Assets\*.onnx` 体积（只读；游戏视觉，非媒体）
18. `E:\task-arbiter-v2\docs\API-v1.md`、`DEVICES.md`、`GPU-CARDS.md`（`vramGB/ramGB` 任务字段、DXGI `dedicatedVramGB/sharedVramGB`、`QueryVideoMemoryInfo` 未实现、按卡账本）

---

**一句话**：媒体模型可以照 LLM 的方式进 manifest，但必须承认它是"峰值远超权重、默认整卡独占、几乎不让路"的一类；准入要按 `vramPeakGB + headroom` 而不是文件大小，并且要把 WDDM 共享显存/驱动回退当成"假可用显存"来防。
