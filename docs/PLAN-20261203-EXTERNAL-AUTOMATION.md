# 外部自动化纳管补计划（2026-12-03 夜）

> 产品定位：**凡是要和别的任务抢资源的运行，都应该有租约；但不是所有程序都该被 arbiter 自动接管。**
> 本文只规划，不改代码。默认范围 `E:\task-arbiter-v2`；不修改 `E:\tools\bgi-scan` 和 Lumine2 安装目录。

## 1. 研究结论（成熟方案借鉴）

| 方案 | 可借鉴点 | 不照搬 |
|---|---|---|
| Windows Job Object（[KILL_ON_JOB_CLOSE/进程树实践](https://zenodo.org/records/22279487)） | 进程树所有权、父进程异常退出时整棵树回收；graceful stop 与强杀分开 | 不把 Job Object 当资源调度器；GPU 显存不能靠它隔离 |
| Process Lasso（[官网](https://bitsum.com/)、[文档](https://bitsum.com/processlasso-docs/)） | CPU affinity、优先级、规则、ProBalance 式响应性保护 | 不自动替用户改所有进程；不把“优化”当准入 |
| Servy / NSSM / WinSW（[对比](https://github.com/aelassas/servy/wiki/Comparison-with-Alternatives)） | 托管启动、存活监控、重启预算、进程树清理的产品形态 | 不引入常驻服务包装器；arbiter 已有任务/租约生命周期 |
| AKS GPU 最佳实践（[文档](https://learn.microsoft.com/fil-ph/azure/aks/best-practices-gpu)） | 整 GPU 设备作为可调度资源、配额/请求、健康检查 | 不在单机笔记本上引入 K8s/设备插件复杂度 |
| NVIDIA MIG（[官方指南](https://docs.nvidia.com/datacenter/tesla/mig-user-guide/620/pdf/MIG_User_Guide.pdf)） | 真正按分区隔离显存/算力 | MIG 是数据中心卡能力；RTX 5090 Laptop 不支持；MPS 也不是显存隔离开关 |
| systemd cgroup v2（[delegation](https://systemd.io/CGROUP_DELEGATION/)） | 进程组资源边界、内外层所有权 | Windows 上没有等价 cgroup；用 Job Object + 租约做“软边界” |

## 2. 产品决策

### 做

1. **托管启动（首选）**：给外部程序一个 `arbiter-run` 入口：建 manual 任务 → acquire → 启动进程 → 等待 → release；退出码/耗时/runStatusPath 走 CARD-2 已支持字段。
2. **选择性领养（可选）**：对已经在跑的外部进程，用户确认后补一个 TTL 租约，进程退出自动 release；默认不自动领养。
3. **未纳管观测**：`/api/foreign-processes` 和桌面“外部占用检测”保留，只提示“未纳管”，不自动建租约、不自动杀进程。
4. **复合任务**：模型+游戏这种必须一个任务同时申请 `foreground,gpu,cpu`，不要拆成两个任务（GPU 卡槽容量 1）。
5. **失败兜底**：Job Object `KILL_ON_JOB_CLOSE`（P1）或 `taskkill /T`（P0）；租约过期宽限 60 分钟、overrun 硬上限 180 分钟已实现。

### 不做

- 不做“全机进程自动纳管”；
- 不自动杀未知外部进程；
- 不做 per-process GPU VRAM 硬限额（GeForce/Windows 没有可靠用户态方案）；
- 不为了覆盖率引入内核驱动、ETW 全家桶或 K8s。

## 3. 今晚任务与排期

| 时段 | 任务 | 产出/验收 |
|---|---|---|
| 23:20–23:40 | S0 方案冻结 | 本文 + `.handoff` 卡；确认不自动接管 |
| 23:40–00:40 | S1 `arbiter-run`（P0） | 脚本/命令：manual 任务→acquire→拉起命令→等待→release；退出码/耗时写 history；子进程用 `taskkill /T` 兜底；不启动真实模型 |
| 00:40–01:30 | S2 `arbiter-adopt`（P0） | 给已有 PID 补租约；进程退出自动 release；拒绝系统/保护名单/已纳管进程；dry-run；测试 |
| 01:30–02:20 | S3 Lumine2 复合 runbook（P1） | 一个任务同时申请 foreground/gpu/cpu；服务端 `-MaxLen 32768`；游戏+客户端启动/停止顺序；不自动点游戏 UI |
| 02:20–03:00 | S4 观测/UI 方案（P1，先文档） | 外部进程标记“未纳管”；“纳管本次”入口设计；不实现自动操作 |
| 03:00–03:30 | S5 门禁/部署/报告 | build/vet/test；脚本 BOM/Parser；部署服务；重启 24h soak；写报告 |

> 若时间不够，P0（S1/S2）优先；S3 只做 runbook 与 dry-run；S4 只出设计不写 UI。

## 4. 验收标准

- `arbiter-run` 启动一个短命令：
  - task 出现 approved→running→done；
  - release 后 leases=0；
  - `/api/history` 有 exitCode/durationSec/runStatusPath；
  - Ctrl+C/脚本异常时 finally release，不留下租约。
- `arbiter-adopt`：
  - 外部 notepad/短进程可补租约；进程退出后自动 release；
  - 已纳管/保护名单/自身进程拒绝；
  - 不杀进程，只记录。
- Lumine2 dry-run：
  - 服务器+游戏+客户端只创建一个任务；
  - 32K 上下文启动参数正确；
  - 停止时先停客户端/游戏，再停服务端并 release；
  - 不实际跑游戏主线（需要用户在游戏内可操作画面）。
- 门禁：`go build/vet/test` 显式包路径全绿；脚本 BOM/PS5 Parser 全绿；不产生未提交文件。

## 5. 风险与回滚

- 外部程序可能自行 spawn 子进程，P0 的 `taskkill /T` 是 best-effort；P1 再上 Job Object。
- 领养已有进程无法保证“它真的是用户想纳管的”，必须人工确认；进程退出检测有轮询延迟。
- 游戏/账号操作有前台/键鼠风险，Lumine2 只做启动编排和资源租约，不自动点 UI；需要用户在场。
- 回滚：脚本/文档独立，删除脚本 + 回滚文档即可；服务端已有 overrun 回收不会因本计划改变。

## 6. 下一步

等你确认后从 S1 开始；S1/S2 不需要启动真实模型或游戏，只做短进程和 dry-run；Lumine2 真机在用户确认游戏可操作后再跑。
