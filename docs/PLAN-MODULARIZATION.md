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

## 批次 2（明天或周末，1–2 天）api 按领域拆子包

**为什么排第二**：收益最大但风险最高（29 个文件、4042 行、所有 handler 换接收者）。

| 项 | 内容 |
|---|---|
| 目标 | `internal/api` 拆成：`api`（共享基座）+ `api/tasks` + `api/calendar` + `api/admin`（settings/protected/registry/signin/debts） |
| 先决 | 先把 `mutate*.go` 里的共享设施抽成导出基座：`Server`、`withState`、`decode`、`errBody`、`HandleJSON`、`currentBlockInfo` |
| 分步 | ① 抽基座（行为不变，A/B 回归）→ ② 迁一个领域（如 calendar，最小）→ ③ 迁 tasks → ④ 迁 admin → ⑤ 路由集中注册 |
| 验收 | 每步后都要 `ab_compare` 46/0 + 全量测试；`go list` 确认无循环依赖 |
| 风险 | ① 基座抽太厚=白拆；② 子包互相 import；③ 路由表散落（应集中在 `api/routes.go`） |
| 判据 | 如果拆完基座超过 800 行，说明耦合没降，**停下来重新设计** |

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
