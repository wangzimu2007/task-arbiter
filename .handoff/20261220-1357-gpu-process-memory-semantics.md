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

## C1 复核后的修订（2026-12-20）

- C1 回执 `20261220_Arbiter_C1_GPUProcessMemorySemantics_Review_v1.md`：`accept_with_changes`，暂缓部署 077abd3；5 项必改：按适配器对齐/同实例去重/原字节汇总、改读 Local 优先；去掉同步 nvidia-smi/首卡容量比较；未知/零/失败分开；字段释义与旧 `dedicatedMiB` 兼容（新 canonical `dedicatedUsageMiB`）；页面诚实降级；另要求真实 PS5.1/GET/原页面点击/打包入口复验。
- A-1 修订提交 `835f708`（相对 dae9085；6 文件 +500/−85）：脚本按 PID+LUID+phys+counter 汇总并给 `adapters[]`，分项读三个计数器，缺项 null/unknown/partial、真实 0 保留、全部失败 exit2；`adapterTotalMiB/commitWarning=null`，无 nvidia-smi；HTTP 校验结构并兼容旧 `dedicatedMiB`（同 Dedicated，绝不指向 Local），`dedicatedCommittedMiB` 归一化为 `dedicatedUsageMiB`；UI 诚实显示失败/空/未知/旧响应；新增 `local_models_gpu_test.go` 5 项（通过）；文档 §12/迁移样例/PENDING 状态（修订中）更新。
- 已跑：Go 定向 5 项通过；PS5.1 真实脚本 exit0/48 进程/多适配器明细；合成计数器 base/swap/duplicate/missinglocal/zerolocal/missingdedicated/empty/allfail 通过（allfail 退出 2）；JS 语法/gofmt 通过。
- **未跑**：真实 PS5.1→Go GET→Edge 原页面点击、打包路径、完整 `internal/api`、全仓/真实驱动超时/语言驱动矩阵；`task-8cbae39e` 仍 pending（保留时段，需桌面批准）。实际打包现状：`scripts/package.ps1` 便携 zip 仅含 `arbiter.exe+README.txt`，未复制 `scripts\gpu-process-memory.ps1`；handler 按 cwd 解析，部署前必须核对/成对恢复，本轮未改路径、未部署。
- 修订回执：`D:\\AI\\GPT-EXCHANGE\\INBOX\\DSH_TO_GPT\\20261220_Arbiter_A1_GPUProcessMemorySemantics_Revision_v1.md`；diff `..._RevisionDiff_v1.patch`（22A1E736…A59F）。等 C1 复核 + 用户批准 `task-8cbae39e` 后补真实 UI/GET 与完整回归。

## C1 修订本地复验完成（2026-12-20）

- 修订提交 835f708 + UTF-8 stdout 修复（脚本 [Console]::OutputEncoding=UTF8，解决 PS5.1 重定向中文 note 乱码；已提交）。
- 验证全部通过：`go test ./internal/api -run '^TestGPUProcesses'` 5 项；完整 `go test ./internal/api -count=1` ok 40.460s；`go vet ./internal/api` exit0；真实 PS5.1 脚本 48 进程/三计数器63样本/UTF-8；合成双卡换序/重复/缺Local/缺Dedicated/真实0/空/全失败 exit2；真实 Go 探针 GET 4022ms、48 进程、首进程 local 687.19/dedicatedUsage 27620.23/legacy 同值/3 adapters、中文 note 正常、adapterTotalMiB/commitWarning=null；无头 Edge 原页面真实 GET + 旧响应/缺项/0/partial/空/无效200/503/超时场景 allOk，pageErrors=[]。
- 证据 `E:\task-arbiter-r3-v1\evidence\raw\gpu-observability-c1-revision\`（gpu-ui-probe.out.json、gpu-real-get-summary.json、gpu-api-revision-test.log、gpu-memory-synthetic.ps1）。租约 task-539ae743/lease-ea625c16 已 release（2min）。
- 仍未做/仍待：C1 复核；真实驱动挂死/语言机型矩阵；打包 zip 不含 scripts 且 handler cwd 解析（部署前必须处理）；未部署 live e1e02cd。

## C1 第二次复审（RevisionReview）收尾与本地复验（2026-12-20）

- C1 `RevisionReview_v1`（14:54，accept_with_changes）提出两项收尾：行/顶层 partial 一致（含实例编号完整性）、拒绝无效 Status/空 Raw/Cooked；以及便携包脚本/可信定位。
- 已完成：脚本只接受 Status 0/1 且 Raw/Cooked 非空有限非负；无效样本计 invalid/按 PID 传递 partial，不进入合计；顶层 partial 汇总计数器与各行状态；实例键含 `#N` 完整性；顶层 total 仅 Dedicated 完整时；UI 在具体不完整指标旁标 `（部分）`。打包：`package.ps1` 随包复制 `scripts/gpu-process-memory.ps1`；handler 先找 exe 旁 scripts 再 cwd 回退，找不到返回 503 `gpu_script_unavailable`。
- 本地实测通过：Go 定向 6 项（含 findGPUProcessScript exe优先/cwd回退/缺失失败）；完整 internal/api 45.953s + vet；真实 PS5.1→GET→Edge（真实+合成 10 场景 allOk，pageErrors=[]）；合成 14 场景（case1 top partial true、case2 local 0/partial top true、invalidstatus/nullraw rejected、Status=1 accepted、suffix `#1` partial）；干净目录 exe 旁 scripts + 无关 cwd GET 200；移走脚本后 GET 503 gpu_script_unavailable；package.ps1 BOM/解析 0 error。
- 证据 `E:\task-arbiter-r3-v1\evidence\raw\gpu-observability-c1-revision2\`；租约 task-8014fc29/lease-b365fa7b 待 release。仍未部署；真实 Wails 便携 zip 完整构建/解压运行、真实驱动/语言矩阵未验；不宣称可发布。

## C1 Revision2Review 接受（2026-12-20 15:14:52）

- C1 回执 `20261220_Arbiter_C1_GPUProcessMemorySemantics_Revision2Review_v1.md`：**decision accept**，两项代码整改通过，范围内无剩余必改；建议 P2 记为“**代码复验通过，未部署**”；无需同版本重复定向交审；**deployment_authorized=false**。C1 独立：PS7.6.9 合成 32 组、Go 假命令/httptest 6+36、Edge 39 次点击；打包组装语句抽取/占位 ZIP 验证脚本随包与同源哈希；未验证实际 Wails 成品。
- 剩余发布前事项（非本次代码必改）：实际交付物/受控安装环境（实际 Wails 成品、干净解压+其他 cwd、程序/脚本摘要与目录写权限）；正式分发建议限定可信安装路径或禁用 cwd 回退；受控服务核对真实启动目录；真实驱动挂死/跨机型矩阵；回退成对恢复并复验。未部署，live e1e02cd。

## 发布前收尾（用户批准部署前，2026-12-20）

- 按 C1 建议禁用 cwd 回退：`findGPUProcessScript` 只接受 exeDir\scripts\gpu-process-memory.ps1；`deploy-elevated.ps1` 重建 bin\arbiter.exe 后复制脚本到 bin\scripts；`package.ps1` 随包携带。
- 完整 `go test ./internal/api -count=1` ok 42.828s；`go vet ./internal/api` exit0；脚本 BOM/解析通过。
- 真实 Wails 测试构建阻断：`scripts/package.ps1` hardcode 门禁 112 处预存命中；Wails 生成 bindings/compile 时 `data/backups` ACL 拒绝；未修改 ACL/未绕过；真实便携成品仍未验证。用户已说该 bug 修完可以部署；待提交后按 deploy 门禁执行。
