# 模块化拆分计划（给下一轮/新会话照着派单）

> 原则：**每批独立分支、独立 review**；重构类必须附"行为未变"证据（A/B 46 项 0 差异 + 全量测试）。
> 优先级按 成本 / 收益 排，不按"看起来整齐"排。

## 批次 1（今晚 18:00，约半天）桌面层依赖接口

**为什么先做这个**：成本最低、风险最小、收益立刻可见——桌面层可纯单测。

| 项 | 内容 |
|---|---|
| 目标 | `cmd/desktop` 不再直接持有 `*api.Server`，改为依赖一个接口 |
| 允许改 | `cmd/desktop/main.go`、`cmd/desktop/app_test.go` |
| 禁止改 | `internal/**`（一旦要改 api，说明接口设计不对，回来重新评估） |
| 接口草案 | `type arbiterAPI interface { GetState() (map[string]any, error); ApproveTask(string) (map[string]any, int); … HandleJSON(method, path string, body []byte) (map[string]any, int) }` |
| 验收 | `go build ./...`、`go vet ./...`、`go test ./cmd/desktop -v` 全绿、`ab_compare` 46/0、桌面壳能启动且状态/租约/课表三块正常渲染 |
| 风险 | 接口方法数量（GetState/Approve/Delete/Release/Save×5/HandleJSON）；别把 `*api.Server` 的具体类型写进接口签名 |
| 派单要点 | subagent 只改这两个文件；改完自跑验收命令并贴数字 |

## 批次 2（✅ 已完成 2026-12-01 19:1x–19:3x）api 按领域拆子包

**为什么排第二**：收益最大但风险最高（29 个文件、4042 行、所有 handler 换接收者）。

| 项 | 内容 |
|---|---|
| 目标 | `internal/api` 拆成：`api`（共享基座）+ `api/tasks` + `api/calendar` + `api/admin`（settings/protected/registry/signin/debts） |
| 先决 | 先把 `mutate*.go` 里的共享设施抽成导出基座：`Server`、`withState`、`decode`、`errBody`、`HandleJSON`、`currentBlockInfo` |
| 分步 | ① 抽基座（行为不变，A/B 回归）→ ② 迁一个领域（如 calendar，最小）→ ③ 迁 tasks → ④ 迁 admin → ⑤ 路由集中注册 |
| 验收 | 每步后都要 `ab_compare` 46/0 + 全量测试；`go list` 确认无循环依赖 |
| 风险 | ① 基座抽太厚=白拆；② 子包互相 import；③ 路由表散落（应集中在 `api/routes.go`） |
| 判据 | 如果拆完基座超过 800 行，说明耦合没降，**停下来重新设计** |

**完成情况（2026-12-01 19:1x–19:3x，五步各自独立 worktree + 合并门禁）**

| 步 | 内容 | 提交（worker → merge） | 门禁（19:3x 在该步合并提交上重跑复核） |
|---|---|---|---|
| ① | 抽共享基座 `internal/apibase`（316 行基线） | `c144eb7` → merge `ac3c1cc` | gofmt 干净 / build 0 / vet 0 / test **7 包全绿**（6 ok + 1 无测试）/ AB **46 项 0 差异** |
| ② | 课表域迁 `internal/api/calendar`（4 路由） | `14960ac` → merge `24579e6` | 同上，**8 包**（6 ok + 2 无测试）/ AB 46/0 |
| ③ | 任务域迁 `internal/api/tasks`（7 路由） | `deab735` → merge `1adca66` | 同上，**9 包**（6 ok + 3 无测试）/ AB 46/0 |
| ④ | 管理/债务域迁 `internal/api/{admin,debts}`（10+8 路由） | `306f4d8` → merge `00b748d` | 同上，**11 包**（6 ok + 5 无测试）/ AB 46/0 |
| ⑤ | 路由集中 `api/routes.go` + 死代码清理 + 文档回写 | 本步分支 `overnight/mod2-a5`（**未提交**，worker 不 commit，待 lead 合并） | gofmt 干净 / build 0 / vet 0 / **11 包全绿** / AB **46 项 0 差异**（新构建 exe） |

> ①–④ 的数字是 2026-12-01 19:3x 用 detached worktree 在各自合并提交上**重跑**得到的（当时门禁由 lead 执行、未落盘），
> 不是当时原始输出、也不是估算；⑤ 是当场实测。每次 AB 都用该步源码**新构建的 exe**（`ARBITER_V2_EXE` 覆盖，
> 见 `docs/PENDING-FIXES.md` 2026-12-01 19:3x 那条）。

**最终结构**

- `internal/api` 非测试文件 **8 个、583 行**：`routes.go`（唯一路由表）/ `server.go`（health、state、StateSnapshot）/
  `durationstats.go` / `mutations.go`（桌面壳业务动作薄封装）/ `shadow.go` / `inproc.go` / `windows.go`（`pendingTasks`/`expiredLeases`）/ `doc.go`。
- 领域包 **4 个**：`api/{calendar,tasks,admin,debts}`，各自 `Register(mux, base *apibase.Server)`，共 **29 条**领域路由。
- 基座 `internal/apibase`：**9 文件 503 行**（判据「超过 800 行就停下来重新设计」**未触发**）。
- 路由总数不变：基础 3 + 领域 29 + 兜底 `/` = 与拆分前一致。

**运行层事实（必须知道）**：这五步只改源码，**不影响正在运行的 8787 服务**——它跑的是
`E:\task-arbiter-v2\bin\arbiter.exe`（2026-12-01 12:32:32 构建；`/api/health` → pid 61728、version `0.0.1-dev`）。
重构要生效必须**重建 `bin\arbiter.exe` 并重启 `TaskArbiterV2` 服务**；本次按红线**未重建生产二进制**，
所以「AB 46/0」证明的是源码树行为，不是生产进程已换新。

## 批次 3（2 小时，随时可插）脚本抽 .psd1 模块

| 项 | 内容 |
|---|---|
| 目标 | 把 `scripts/resolve-endpoint.ps1`、`scripts/arbiter-paths.ps1` 收成 `scripts/ArbiterTools.psd1` + `.psm1`，用 `Import-Module` 代替 dot-source |
| 允许改 | `scripts/*.ps1`（调用方）、新增 `.psm1/.psd1` |
| 验收 | `check-bom.ps1` OK；`migrate.ps1 -DryRun`、`calibrate-durations.ps1` dry-run、`rehearse-wrap.ps1` 干跑均正常 |
| 风险 | 模块路径解析（`$PSScriptRoot`）；PS 5.1 兼容（别用 7 的语法）；BOM |

## 派单模板（直接贴给 subagent）

```
【批次 X】<一句话目标>
【文件所有权】只允许改：<路径列表>；禁止改：<其它>
【先复现/先读】先 git log --oneline -3、读 <关键文件> 现状
【步骤】1) … 2) … 3) …
【自测（必须自己跑并贴数字）】
  go build -p 2 ./... ; go vet ./... ; go test -p 1 -count=1 ./...
  python scripts\ab_compare.py        # 必须 46 项 0 差异
【验收判据】<可机检的条件>
【输出】结论 + 改动文件清单 + 命令数字；不要贴大段代码
【禁止】不 commit、不 push、不改其它文件
```

## 并行与冲突

| 批次 | 能否并行 |
|---|---|
| 1（desktop） | 可与 3（scripts）并行——文件集不重叠 |
| 2（api） | **必须独占总线**，期间不要有其它分支改 `internal/**` |
| 3（scripts） | 随时，但避开正在改 scripts 的批次 |

## 记录结论的地方

- 每批完成 → `PROGRESS.md` 一行 + commit
- 行为未变证据 → 贴 `go test` 数字与 `ab_compare` 行到 PR/提交信息
- 若某批判定"不值得做" → 也要写清楚理由（避免下一轮重新讨论）

## 19:31 部署态确认（批次 2 完成并生效）

批次 2 五步全部合并（main `684ec7c`），且**已重建 `bin\arbiter.exe` 并重启服务**：
- 旧：12:32 构建的二进制，pid 61728
- 新：19:31:44 构建（17,394,688 B），pid **22188**，`/api/health` 正常
- 部署态官方 AB：**46 项 0 差异**
- 服务：Running/Automatic

结构终态：`internal/api` 8 个非测试文件（server/state/health/duration-stats/inproc/mutations/shadow/windows/routes）；
领域包 4 个（calendar/tasks/admin/debts，29 条路由各自 Register）；基座 `internal/apibase` 463 行。
