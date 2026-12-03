# Round6 早报：外部自动化纳管

> 2026-12-04 01:00 · 窗口 00:30–09:00 · 计划实例 `D:\AI\overnight-dev\instances\round6-external-adoption-20261203-2320`

## 一句话

P0 完成：外部程序可**托管启动**（带租约、退出 release、history 记真实 exitCode/duration），已有进程可**确认后领养**（不杀）；Job Object 加固通过独立 review；Lumine2 复合 runbook 只做安全 dry-run。

## 任务结果

| 任务 | 状态 | 证据 |
|---|---|---|
| T0 基线/设计 | done | HEAD `6fa9be4`；build/vet/test=0；工作区干净 |
| T1 `arbiter-run` | done | DryRun=0；真实 `cmd exit 3` → release ok、history `exitCode=3`；BOM/Parser 0 |
| T2 `arbiter-adopt` | done | 不存在 PID 拒绝；短命进程领养→自动 release `durationSec=6`；不杀目标；BOM/Parser 0 |
| T3 Job Object | done | 独立 reviewer PASS（P/Invoke/句柄/回退）；selftest PASS；smoke 输出 `保护模式=job`；BOM/CRLF 修复 |
| T4 Lumine2 runbook | done | DryRun 输出单任务 `foreground,gpu,cpu`、`serve-start -MaxLen 32768`、game/client/停止顺序；`-Execute` 安全拒绝 |
| T5 报告 | done | 本文 + 交接卡 |

## 交付物

- `scripts/arbiter-run.ps1`：manual 任务 → acquire → 启动 → 等退出 → release；优先 Job Object，回退 `taskkill /T`。
- `scripts/arbiter-adopt.ps1`：已有 PID 领养；只观察，不杀；保护名单/已纳管拒绝。
- `scripts/lib/arbiter-job.ps1`：`KILL_ON_JOB_CLOSE` + P/Invoke。
- `scripts/arbiter-job-selftest.ps1`：父进程退出 + job 关闭后子树回收 PASS。
- `scripts/run-lumine2-managed.ps1` + `docs/LUMINE2-MANAGED.md`：Lumine2 复合任务 dry-run。
- `docs/EXTERNAL-RUN.md`、`docs/EXTERNAL-ADOPT.md`。

## 验证

- `go build ./cmd/... ./internal/...`=0
- `go vet ./cmd/... ./internal/...`=0
- `go test -p1 -count=1 ./cmd/... ./internal/...`=0
- `check-bom`=0；`check-hardcodes`=0（292 文件）
- `arbiter-job-selftest.ps1` PASS
- `arbiter-run -DryRun`=0；`run-lumine2-managed -DryRun`=0；不存在 PID adopt 拒绝=1（预期）
- git 工作区干净；提交 `31c63d6`（脚本/Job）、`ba94593`（Lumine2）。

## 已知限制

- `arbiter-run` 的 Job Object 路径已改为 `CREATE_SUSPENDED → Assign → ResumeThread`，先绑定再 resume，原竞态已消除；回退 `taskkill /T` 路径没有 Job 保护。
- `arbiter-adopt` 的 watcher 崩溃时租约靠 TTL/overrun 回收；不杀目标。
- Lumine2 `-Execute` 未实现，只允许 dry-run；实际游戏需用户确认可操作画面后执行。
- 不自动领养未知外部进程；不自动杀进程；无 per-process GPU VRAM 限额（笔记本 GeForce 无 MIG）。

## 下一步

1. 用 `arbiter-run` 实跑一次用户真实外部程序（需用户给命令/路径）。
2. 实机 Lumine2：用户确认游戏画面后，把 dry-run 计划落成执行器。
3. 可选：把保护模式写入 history/审计；外部纳管 UI。
## 追加：真实外部程序验证（2026-12-04 00:59）

- `arbiter-run` 托管真实 `ping.exe -n 4 127.0.0.1`：
  - `保护模式=job`；
  - 子进程 exitCode=0，耗时 3.0s；
  - release ok，leases 回到 0；
  - history：`Round6 real ping run` / result=ok / exitCode=0 / durationSec=3。
- `arbiter-adopt` 领养真实外部 `ping.exe -n 8 127.0.0.1`：
  - 目标 PID 未被脚本结束；
  - 进程自然退出后自动 release；
  - history：`Round6 real ping adopt` / result=ok / durationSec=8。
- 验证后 arbiter：mode=available，leases=0；没有启动 Lumine2 模型/游戏。
## 追加：Job 竞态加固（2026-12-04 01:20）

- `scripts/lib/arbiter-job.ps1` 新增 `CREATE_SUSPENDED` 启动路径：CreateProcess → AssignProcessToJobObject → ResumeThread；
- `arbiter-run` 默认走该路径，实测 `保护模式=job`；长命令 ping 1s、瞬时命令 exit 0 均通过；
- `arbiter-job-selftest` 改为验证 CREATE_SUSPENDED 路径，PASS；
- 回退 `taskkill /T` 路径仍无 Job 保护，已在 `docs/EXTERNAL-RUN.md` 说明。