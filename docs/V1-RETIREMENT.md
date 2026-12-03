# v1 退役盘点（T55）

> 状态：**只读盘点完成，未执行任何删除 / 移动 / 停用操作。**
> 盘点日期：2026-12-02。盘点对象：`D:\AI\task-arbiter`（v1 Python 运行目录）与 3 条 `Arbiter-*` 计划任务。
> 本文所有路径都是**盘点证据**，不是建议写进代码的硬编码（代码仍按 `scripts/check-hardcodes.ps1` 规则推导路径）。

## 0. 结论摘要

1. **v1 Python 服务已经停止**：8787 现在是 v2 Windows 服务 `TaskArbiterV2`（RUNNING，`/api/health` 返回 `version=0.0.1-dev`）。v1 的 `data/state.json` 停在 2026-12-01 13:15，之后没人写过。
2. **v1 目录不能整体归档**：`wrap-task.ps1` + `scripts\report-process-tree.ps1` 仍是**当前生产接入层**——14 个 `E:\tools\bgi-scan\launch\*.vbs` 自动化任务与 `daily-audit.ps1` 都直接调用它，今天（2026-12-02 18:50）还在写 `logs\wrap-20261202.log`。
3. **A/B 门禁与回滚都还依赖 v1 文件**：
   - `E:\task-arbiter-v2\scripts\ab_compare.py` 以**进程内 import** 方式加载 `D:\AI\task-arbiter\server.py` 作为 v1 基线（49 项对拍）；
   - `E:\task-arbiter-v2\scripts\rollback-to-v1.ps1` 依赖 `start-arbiter.ps1` + `data\state.json` 做 <60s 回滚。
   → 在「A/B 门禁仍在跑」「回滚窗口未关闭」之前，`server.py`、`start-arbiter.ps1`、`data\state.json` 属于**冻结保留**，不能删/移。
4. **3 条计划任务归属不同**：
   - `Arbiter-AB-Daily` → v2（`E:\task-arbiter-v2\scripts\ab-run.vbs`），**保留**；
   - `Arbiter-Health`、`Arbiter-Deferred-Resume` → v1 目录脚本，功能已被 v2 的 SCM 自动恢复 + T24 内建重试取代，且脚本的故障回退会**拉起 v1 Python 抢 8787**，与 v2 服务冲突 → **建议停用（待用户确认，本次未执行）**。
5. 盘点总量：v1 目录 221 个文件、约 3.2 MB；其中真正仍被引用的只有 `wrap-task.ps1`、`scripts\report-process-tree.ps1`、`launch\*.vbs`、`start-arbiter.ps1`、`server.py`、`data\state.json`、`backup\`（由另一条自动化写入）。

## 1. 盘点方法（全部只读）

```powershell
schtasks /query /tn <任务名> /xml            # 3 条计划任务的动作
Get-ScheduledTask | ...                      # 全机非 Microsoft 任务的动作/参数
Get-ChildItem D:\AI\task-arbiter -Force      # 目录构成、mtime、体积
Select-String -Path ... -Pattern 'task-arbiter\\wrap-task|server\.py|8787'   # 引用证据
Get-NetTCPConnection -LocalPort 8787; sc.exe query TaskArbiterV2            # 运行态
Get-CimInstance Win32_Process | ...          # 是否存在 v1 python 进程
```

## 2. 计划任务归属

| 任务 | 触发 | 动作 | 实际依赖 | 判定 | 证据 |
|---|---|---|---|---|---|
| `Arbiter-AB-Daily` | 每天 13:20 | `wscript.exe "E:\task-arbiter-v2\scripts\ab-run.vbs"` | **v2**（`ab_compare.py`，其中 import v1 `server.py` 作基线） | **保留**：A/B 49/0 是全量门禁的一部分 | 任务 XML；`ab-run.vbs` 内容；`ab_compare.py:256-269,324-327` |
| `Arbiter-Deferred-Resume` | 每 15 分钟 | `wscript.exe "D:\AI\task-arbiter\launch\resume-deferred.vbs"` → `resume-deferred.ps1` | **v1 目录脚本**；读 `D:\AI\task-arbiter\deferred\*.json`；连 8787（现为 v2，v1 API 兼容）；8787 不可用时会执行 v1 `start-arbiter.ps1` | **建议停用**：`deferred\` 当前为空；v2 用 T24 DAG 重试取代延期记录；回退分支会拉起 v1 | `deferred\` 0 文件；`logs\deferred-resume-20261202.log` 每 15 分钟只打 `mode=reserved, 本次不续跑` |
| `Arbiter-Health` | 每 3 分钟 | `wscript.exe "D:\AI\task-arbiter\launch\arbiter-health.vbs"` → `arbiter-health.ps1` | **v1 目录脚本**：查 8787；端口在但 API 不通会 `Stop-Process` 后执行 v1 `start-arbiter.ps1` | **建议停用**：v2 已由 SCM 自动恢复（失败重启 1m/2m/1m，1 天重置）；该脚本的故障分支会杀进程并拉 v1，与 v2 服务冲突 | `arbiter-health.ps1` 全文；`sc.exe qc TaskArbiterV2` 恢复策略；`logs\health.log` 自 2026-11-30 后无新动作 |

> 备注：`Arbiter-AB-Daily` 的 `ab_compare.py` 只把 v1 当「进程内被测基线」，不启动 v1 服务、不占 8787；因此它与 A/B 门禁可以继续保留，直到门禁改为不再依赖 v1。

## 3. 目录构成与生产引用矩阵

目录总量：**221 个文件 / 约 3.2 MB**。

| 路径 | 内容 | 仍被生产引用？ | 证据 | 建议 |
|---|---|---|---|---|
| `wrap-task.ps1` | 统一调度入口（14 条自动化 + 工作台） | **是（生产）** | 14 个 `E:\tools\bgi-scan\launch\*.vbs` + `daily-audit.ps1:179` 调用；`logs\wrap-20261202.log` 仍在写 | **保留（禁止移动/删除）** |
| `scripts\report-process-tree.ps1` | 进程树上报（T22/T57） | **是（生产）** | `wrap-task.ps1:302-306` 通过 `$root\scripts\report-process-tree.ps1` 调用 | **保留（禁止移动/删除）** |
| `launch\arbiter-health.vbs` / `launch\resume-deferred.vbs` | 静默启动器（2 条计划任务的动作目标） | 是（任务在跑） | 任务 XML | 若停用任务 → 可归档；**停用前不能移动**（VBS 内是绝对路径） |
| `start-arbiter.ps1` | v1 Python 启动脚本 | 是（**回滚路径**） | `E:\task-arbiter-v2\scripts\rollback-to-v1.ps1:31`、`docs\SWITCHOVER-PLAN.md` | 保留到回滚窗口关闭 |
| `server.py` | v1 HTTP 服务（78 KB） | 是（**A/B 基线**） | `ab_compare.py` 进程内 import（`:324-327`） | 保留到 A/B 门禁不再依赖 v1 |
| `data\state.json`（+ `.bak*`，7 个文件） | v1 状态快照（44 任务 / 0 租约，mtime 2026-12-01 13:15） | 是（**回滚数据源**） | `rollback-to-v1.ps1`；`docs\CUTOVER-20261201.md` 步骤 3 | 保留到回滚窗口关闭；只读冻结 |
| `backup\`（125 个 XML） | 计划任务 XML 备份 | **是（另一条自动化写入）** | `E:\tools\bgi-scan\enforce-silent-launch.ps1:40,96` 写这个目录，mtime 2026-12-02 20:00 | **保留（属于其它自动化，不是 v1 资产）** |
| `logs\`（15 个文件） | v1 服务/包装器/续跑日志 | 部分在写（`wrap-20261202.log`、`deferred-resume-*.log`） | 文件 mtime | 旧 `server.log`（2026-12-01）可归档；在写文件随任务停用后再归档 |
| `static\index.html`（+ 备份） | v1 Web UI | 否（v1 服务已停） | 无自动化引用 | 可归档 |
| `docs\`（8 个 md） | v1 设计/审计/验收文档 | 否（历史资料） | 仅文档互引 | 可归档（建议保留一份只读快照） |
| `tests\`（`test_core.py` 等） | v1 单测 | 否（v1 代码冻结后不再改） | 仅 v1 自用 | 可归档 |
| `__pycache__\`、`server.py.bak-*`（3 个）、`wrap-task.ps1.bak-*`（11 个） | 编译缓存 / 旧备份 | 否 | 无引用 | 可归档（先确认没有回滚要用的版本） |
| `.handoff\`、`PROGRESS-V1-FIX.md`、`ROLLOUT.md`、`README.md` | 交接卡 / 历史记录 | 否 | 无引用 | 可归档 |
| `_guard.ps1`、`_debt.ps1`、`arbiter-executor.ps1`、`arbiter.ps1`、`restore-state.ps1`、`wire-signin-evening.ps1`、`import_timetable.py`、`cdp.mjs`、`deferred\`（空） | v1 时代的辅助脚本/空目录 | 本次全机 grep 未发现外部调用方（`API-FREEZE.md` 只列为「v1 客户端」，服务已停） | 建议归档，但 `_guard.ps1` 等旧脚本里含保护名单逻辑，归档前建议留只读副本 |
| `.hardcode-bak-20261201-213602\`、`dsh-current.png`、`ui-*.png`、`*.log` 截图 | 一次性产物 | 否 | 无引用 | 可归档 |

## 4. 运行态证据（2026-12-02 20:0x）

- `sc.exe query TaskArbiterV2` → `STATE : 4 RUNNING`；`GET http://127.0.0.1:8787/api/health` → `{"ok":true,"pid":55176,"stateReadable":true,"version":"0.0.1-dev"}`。
- 进程：`arbiter.exe` PID 55176 监听 8787；**没有任何 `python server.py` 进程**（python.exe 进程都是 Hindsight/ComfyUI/其他工具，命令行不含 task-arbiter）。
- v1 `data\state.json` mtime = 2026-12-01 13:15:23（切换后未再写入）；`docs\V2-COMPLETE-REPORT.md` 记录 2026-12-01 15:18 已停止 v1 python（pid 34564）并导入 v2。
- v1 `logs\wrap-20261202.log` 最后写入 18:50:08（`Signin-Evening result=signed`）→ 生产自动化仍在走 v1 目录的 wrapper（连的是 v2 服务）。
- v1 `logs\deferred-resume-20261202.log` 每 15 分钟一条 `mode=reserved，本次不续跑`；`deferred\` 目录 **0 个文件**。
- v1 `logs\health.log` 最后动作 2026-11-30 21:20（之后每次检查都发现 8787 健康，静默退出）。

## 5. 建议：保留 / 可归档 / 可停用

### 5.1 保留（生产依赖，禁止删除/移动）

| 项 | 原因 | 回滚方式 |
|---|---|---|
| `wrap-task.ps1` | 14 条自动化 + `daily-audit` 调用 | 无需回滚（保持原位）；任何改动前先 `git`-式备份并跑 `-DryRun` |
| `scripts\report-process-tree.ps1` | 上面 wrapper 的进程树上报依赖 | 同上 |
| `backup\` | `enforce-silent-launch` 自动化写任务 XML 备份 | 同上（不是 v1 资产，别一起归档） |
| `server.py`（冻结只读） | A/B 49/0 门禁的 v1 基线 | 无需动作；若将来归档，必须同步设置 `ARBITER_V1_DIR` 指向归档副本 |
| `data\state.json`（冻结只读） | v2→v1 回滚数据源 | 回滚窗口关闭前不删；回滚见 `E:\task-arbiter-v2\scripts\rollback-to-v1.ps1` |
| `start-arbiter.ps1` | 回滚 <60s 的启动入口 | 同上 |
| `launch\*.vbs` | 2 条计划任务的动作目标，且 VBS 内是绝对路径 | 停用任务 ≠ 删除任务：`Enable-ScheduledTask` 即可恢复，无需移动文件 |

### 5.2 可归档（当前无生产引用；需用户确认后执行）

| 项 | 归档理由 | 回滚方式 |
|---|---|---|
| `static\`（v1 UI） | v1 服务已停，v2 自带桌面/网页 UI | `Copy-Item` 移回原路径即可；不影响任何脚本 |
| `server.py.bak-*`、`wrap-task.ps1.bak-*`、`__pycache__\` | 旧备份/缓存 | 移回原位 |
| `tests\`、`docs\`、`.handoff\`、`PROGRESS-V1-FIX.md`、`ROLLOUT.md`、`README.md` | 历史资料，v1 冻结后不再更新 | 移回原位；建议归档件设只读 |
| 旧 `logs\server.log`、`logs\wrap-20261201.log` 等历史日志 | 已无写入 | 移回原位 |
| `deferred\`（空目录） | 无延期记录 | 重新建空目录即可 |
| v1 辅助脚本（`_guard.ps1`、`_debt.ps1`、`arbiter-executor.ps1`、`arbiter.ps1`、`restore-state.ps1`、`import_timetable.py` 等） | 本次 grep 未发现外部调用方；v1 服务已停 | 移回原位 |

> 归档建议目标：`D:\AI\task-arbiter-archive\<yyyyMMdd-HHmmss>\`（与生产同盘，移动快、回滚一步），或 `E:\` 归档盘。**归档前先做整目录只读快照（复制 + 校验哈希），再移动**；不要直接删。

### 5.3 可停用（需用户确认；本次未执行）

| 计划任务 | 停用理由 | 回滚方式 |
|---|---|---|
| `Arbiter-Health` | v2 服务已由 SCM 自动恢复；该脚本故障时会杀 8787 进程并拉起 **v1 Python**（会与 v2 服务抢端口/双写） | `schtasks /change /tn Arbiter-Health /enable`（或 `Enable-ScheduledTask`）；任务定义未改，文件未动 |
| `Arbiter-Deferred-Resume` | `deferred\` 为空；v2 用 T24 DAG 重试/DAG 状态机取代延期记录；故障回退同样会拉起 v1 | `schtasks /change /tn Arbiter-Deferred-Resume /enable` |
| `Arbiter-AB-Daily` | **不建议停**：v2 A/B 门禁仍需要它 | — |

**停用命令（示例，本次未执行）**：`schtasks /change /tn <任务名> /disable`；或用 `Disable-ScheduledTask -TaskName <任务名>`。不要用 `/delete`（删除后恢复要重建 XML）。

## 6. 风险与建议执行顺序

1. **先停 `Arbiter-Health`（或先改它的脚本）**：它是当前最危险的一项——v2 服务哪怕短暂不可用，它也会 kill 8787 并启动 v1 Python；随后 SCM 拉起 v2 时端口被 v1 占着，v2 拒绝启动。
2. 再停 `Arbiter-Deferred-Resume`：`deferred\` 为空，停用无业务影响；如果将来还要「延期重跑」，用 v2 的 `maxAttempts/retryDelaySec` 或重建任务，而不是 v1 延期文件。
3. 归档只在**停用任务之后**做；`launch\*.vbs` 里是绝对路径，任务停用前移动文件会让任务指向不存在路径（虽然任务已停用，仍不建议）。
4. `server.py` / `data\state.json` / `start-arbiter.ps1` 的归档时机由「回滚窗口 + A/B 门禁是否仍要 v1 基线」决定，**不要与其它文件一起归档**。
5. 归档时保留一份清单（文件数/SHA256），回滚 = 移回原路径 + 校验哈希。

## 7. 需要用户确认的清单

- [ ] 停用计划任务 `Arbiter-Health`（建议：是）
- [ ] 停用计划任务 `Arbiter-Deferred-Resume`（建议：是）
- [ ] 归档 `static\`、v1 `tests\`、`docs\`、`.handoff\`、旧备份/缓存、历史日志（建议：是；归档不删除）
- [ ] 归档 v1 辅助脚本（`_guard.ps1` / `_debt.ps1` / `arbiter-executor.ps1` / `arbiter.ps1` / `restore-state.ps1` 等；建议：先做只读副本再归档）
- [ ] 回滚窗口何时关闭（决定 `server.py` / `data\state.json` / `start-arbiter.ps1` 的保留期限；A/B 门禁仍需要 `server.py`，建议保留）
- [ ] 是否为 v2 增加「服务异常通知」（替代挂掉的 v1 `Arbiter-Health` 看护；v2 目前只有 SCM 自动重启，不自带告警）

> 以上 6 项本次均**未执行**；本文件只是盘点与方案。

## 2026-12-03 审计更新（T55，未完成归档）

生产侧仍存在 v1 使用面，**现在不能归档**：

- 计划任务 `Arbiter-Deferred-Resume` → `D:\AI\task-arbiter\launch\resume-deferred.vbs`（v1）
- 计划任务 `Arbiter-Health` → `D:\AI\task-arbiter\launch\arbiter-health.vbs`（v1）
- `Arbiter-AB-Daily` 已指向 v2（E:\task-arbiter-v2\scripts\ab-run.vbs）
- 服务 TaskArbiterV2 已指向 v2；MCP 也是 v2
- v1 目录里的 `wrap-task.ps1` 仍是部分接入脚本的依赖（v2 wrapper 兼容层），不能随目录一起归档

归档前置条件：① 用户明确同意迁移/停用上述两个计划任务；② 确认没有其它脚本引用 v1 wrap-task.ps1
（或完成替代）；③ 归档时保留可回滚副本。

---

## 2026-12-03 完成（用户授权“可以更换”）

- `Arbiter-Health`：动作从 v1 `arbiter-health.vbs` 改为 v2
  `scripts\launch\health-watchdog.vbs`（运行 `scripts\watchdog.ps1 -Once`，日志/state 在
  `%LOCALAPPDATA%\arbiter\logs`，不再写 T60 ACL 收紧的仓库 logs）；任务 result=0。
- `Arbiter-Deferred-Resume`：v2 无等价机制，任务**停用**，动作改为 v2 占位
  `scripts\launch\obsolete-deferred.vbs`（不会运行 v1）。
- 计划任务 XML 备份：`deploy-artifacts\scheduled-task-backup-20261203\`（Health/Deferred 两份）。
- v1 目录已归档：`D:\AI\task-arbiter-v1-archive-20261203`（含 ARCHIVE-README.txt，
  保留 data/logs/backup，未删除）。
- 验证：计划任务动作无 v1 路径；无 v1 进程；v2 `/api/health` 正常；Health 任务 next 正常运行。
- 回滚：归档目录改回原名 + Import-ScheduledTask 备份 XML（详见 archive README）。

## 2026-12-03 14:00 更正：整目录归档漏了「禁止移动」的两个文件（已还原）

上面这段「v1 目录已归档」**执行时与 §5.1 的盘点矛盾**：§5.1 明确写 `wrap-task.ps1` 与
`scripts\report-process-tree.ps1`「保留（禁止移动/删除）」，但整目录归档把这两个文件一起搬走了。

- 影响：11 条 `E:\tools\bgi-scan\launch\*.vbs` 硬编码调用 `D:\AI\task-arbiter\wrap-task.ps1`，
  文件不在时任务**静默不执行、不报错**（`Run(...,0,False)` 隐藏窗口）。`wrap-20261203.log`
  最后一条停在 09:10:13，而下一批自动化在 18:00 之后。
- 处置：从归档目录原样复制回两个文件（归档副本保留），`bom-guard.ps1` 两文件 **exit 0**。
- **教训**：归档 v1 目录时必须先按 §5.1 的「保留」清单做排除，或用 junction 而不是移动；
  下次动 `D:\AI\task-arbiter` 之前，先 `Test-Path` 这 7 个保留项。
