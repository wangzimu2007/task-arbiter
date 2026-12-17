# task-arbiter 自主推进协议（AUTONOMY）

> 2026-12-06 建立；用户授权：按计划自动开工，不再每天询问是否开始。
> 目标：模块能力授权（P0→P1→P2）+ 必要的 S4/U/音频接口前置，按状态机推进。
> 本文件是每轮自检的**唯一入口**；状态在 `autonomy-state.json`，计划在 `AUTONOMY-PLAN.md`。
> 协议 skill：`autonomy-loop`（周期 tick/状态机/动态计划/云端谷时与本地资源窗口/调研）


## 1. 每轮流程（顺序固定）

1. 读 `AUTONOMY.md`、`autonomy-state.json`、`AUTONOMY-PLAN.md`；
2. 读最新 `.handoff` 回执/失败记录；查 `http://127.0.0.1:8787/api/health` 与 `/api/state`；
3. 先收口上次未提交/失败测试/未验证项；
4. 按 state 的 `nextTaskId` 取任务：
   - 依赖满足、无 blocked → 执行；
   - 依赖未满足 → 找同阶段 ready 任务，否则记 waiting；
   - 外部验证未到 → 记 waitingUntil，不做空转；
5. 执行（代码/测试/文档/调研），保持 `write_scope` 不越界；
6. 跑门禁：build/test/BOM/硬编码/相关前端测试；
7. 成功 → commit（显式路径），更新 state + digest；失败 → 修复，最多 2 次，仍失败记 blocked；
8. 评估：
   - 可加速：同轮继续下一个 ≤30 分钟 ready 任务；
   - 需等待：写 `waitingUntil` 与验证条件；
   - 需修改：记 root cause 与 plan 调整；
9. 只有里程碑/阻塞/用户决策/连续 3 轮失败才发消息；否则静默推进。

## 2. 自动权限边界

### 可自动做（不再问）

- 读代码/文档/状态；写文档与交接卡；
- 改代码、测试、提交（不碰生产数据）；
- 在 `AUTONOMY-PLAN.md` 范围内创建/修改 manifest、grant 可选字段、UI、适配器；
- 跑 build/test/前端测试（资源占用按 task-arbiter 规则）；
- 按 §3 自动部署：**自动检查点（00:05/12:05/18:05）门禁满足时直接部署，不再逐次等用户确认**（用户 2026-12-16 明确授权）；成功写部署/回滚记录并更新 state/digest；失败立即回滚并写 blocked；
- 定期外部调研并记录来源。

### 必须暂停问用户（stop_conditions）

- 删除/覆盖生产数据、数据库迁移/恢复；
- 账号、密钥、令牌、权限、UAC；
- 付费、对外发消息、发布、合并到外部仓库；
- 两个互斥架构方向、验收标准本身不清；
- 安全边界放宽（foreground grant、模型自批、绕过 S1）；
- 连续 3 轮同一阻塞无法自解。

### 部署规则（自动但有闸）

允许自动部署 service/desktop **仅当全部满足**：

- 改动在计划范围内、已合入 main 且有 CI 绿（或本轮全量+vet+build 通过）；
- build + 全量 test + 相关前端测试通过；
- 有明确回滚（commit/revert/备份）；
- 无 active lease、无 pending 任务、当前不在签到窗口；
- 部署不应破坏正在运行的游戏/自动化；有则等待；
- 部署后 health 200 且 commit 匹配；失败立即回滚并写 blocked。

**自动检查点部署（2026-12-16 用户授权）**：00:05/12:05/18:05 检查点**必须**先比对 `main` 与 live `/api/health.commit`：

- 若 main 相对 live 只有 `docs/`、`.handoff/`、README/注释等**非运行时文件**变更（`git diff --name-only <live>..main -- internal cmd scripts` 为空）→ 视为已部署，不重启服务；只更新 state/digest 记录并说明原因。
- 有“已合入 main + CI 绿”的未部署**运行时**改动且上述门禁全满足 → **直接部署，不再等用户确认**：备份 `bin\arbiter.exe` → `scripts\deploy.ps1 -SkipDesktop -Force` → `health.ok=true` 且 `commit` 匹配 → `/api/state` 复验 → 写 `.handoff/<yyyyMMdd-HHmm>-部署-<短名>.md` → 更新 `autonomy-state.json` + `AUTONOMY-DIGEST.md`；成功属里程碑，可简报 2–3 行。
- live 已最新 / 只有未合并候选 / 门禁不满足 → 跳过并在 state/digest 记原因，不强行重启。
- 保留时段（canRun=false）也可做这种**只重启服务**的部署（前提：无 lease/pending/游戏/自动化/签到）；重型测试仍优先 free 窗口。
- 失败（deploy 非 0、health 不匹配、state 异常）→ 立即还原备份并重启，写 blocked/回滚记录，不重复盲试。
- 未合入 main 的候选（如 Codex 复审中/待用户裁决）不得自动部署。

**检查点清理（approved 未开始，7 天）——当前仅预览；启用自动删除的前置（全部满足才可）**：
现状（2026-12-17）：每轮 00:05/12:05/18:05 只做 **dryRun 预览**并写记录，**不自动删除**。Codex 增量复核（S1/S2/C1/C2）建议自动清理继续仅预览；人工接口已带 S1 保护与 S2 同事务审计。
启用前置（全部满足后才可改为自动 `dryRun:false`）：
1. Codex 对 S1-A/B（执行带原筛选+固定 ID；保护刚重置/重新排队/未消费重试）、C1-A、C2-A 复核通过；
2. **删前备份（必须）**：先 `POST /api/backup` 生成快照 → `GET /api/backups`（或审计 `backup_*`）确认新增备份文件并记录名称/大小/时间；备份失败/无新文件 → 中止，不删除；不得无备份删除；
3. 预览：`POST /api/tasks/cleanup {"status":"approved","olderThanMin":10080,"dryRun":true,"limit":200}`；响应 `matched` 必须是**非空 JSON 数组**（`null`/缺键/空数组/含空白/非法 ID → 停止，不降级宽筛选）；
4. 执行（S1-A）：同一筛选 + 固定 IDs：`{"status":"approved","olderThanMin":10080,"limit":200,"ids":[...matched],"dryRun":false}`；执行后核对 `deleted` 与预览 `matched` 差异（`skipped` 允许：保护/状态变化）；
5. 核对审计：本次成功删除只新增 1 条 `task_cleanup`（S2 同事务）；任务/`approved` 计数变化与 `deleted` 一致；
6. 写 `.handoff/<时间>-清理-approved7d.md` + state/digest；任何异常停止并记录（不重复盲试）。
7. 仍保护 active lease/running；7 天内 approved 保留；`failed/expired/preempted` 不自动清。

禁止自动：schema 迁移、删数据、改 ACL/权限、切矩阵 enforce、改生产账号、安全边界放宽。

## 3. 资源与时间窗\n\n- **纯云端 API 对话不占本地资源，不走 arbiter `free`**；只有它触发的本地工具/下载/生成/模型/测试才走本地准入。

- 00:05 / 12:05 / 18:05 三次检查点；**每次检查点都包含“部署核对”**（main/CI 绿 vs live；门禁满足即自动部署，见 §2 部署规则）；
- **DeepSeek API 谷时**（北京时间工作日 09:00–12:00、14:00–18:00 为峰，其余含周末/法定节假日为谷）只影响**云端 API 成本**，不是本地资源准入；
- 本地重测试优先 **arbiter free/低占用窗口（canRun=true）**；保留时段内只做代码/文档/轻测试；服务部署（只重启、无 lease/pending/游戏）在检查点门禁满足时即可执行；
- 占 CPU/GPU 的测试先查 `/api/state`，必要时 task/lease，finally release；
- 有 active lease/游戏链时不重启、不抢前台。

## 4. 定期调研

- `research.nextAt` 到期时做一次外部调研（默认每 3 天）；
- 主题队列在 state `research.topics`；
- 每个结论必须有来源链接、适用版本、置信度；
- 调研结果写 `.handoff/`，不重复已有结论；
- 调研后更新 `research.lastAt/nextAt`，不把调研变成每天空转。

## 5. 汇报与节奏

- 默认静默；里程碑/阻塞/决策才发；
- 每天更新 `AUTONOMY-DIGEST.md`：完成、下一项、阻塞、调研；
- 周日晚 22:30 周回顾时读 digest，可把 3 件事压进周计划；
- 加速只在本轮剩余预算内，不跨轮硬撑；等待验证就停，不刷空转。

## 6. 当前阶段

- P0 契约已完成（d921e26）；
- 当前 live `96bbf9f`；S4 audit `71a53c3` 未部署；
- 下一阶段：S4 部署/观察 + U grant UI + 音频 probe/transcribe 接入；
- 然后第二模块（PPT 或修图）、多模块 authorization_details。
