# R3-V2 修复记录（2026-12-18）

> 依据：C1（R2）R3-V1 独立复审 `20261218_Arbiter_C1_R3V1_IndependentReview_v1`（9 FAIL / 5 PARTIAL / 2 BLOCKED；可进入修复，须用户另批）；用户 2026-12-18 裁定“按推荐默认全部推进”；A-1 接收回执 `20261218_Arbiter_A1_R3V1_ReviewReceipt_v1`（候选 R3-C1..C9 + A1 首版排除 NSIS + 产品默认）。
> 本文件记录**本轮实际修复**（代码/测试/行为变化/验收/边界）；未覆盖的补证项（A1 实机安装、B7 交互、C1 异机、A5、B6 完整 forecast、C2 预备份失败/事务中断）仍按 R3-V1 结论保留为待补证，不在本记录冒称通过。

## 1. 修复清单（对应 R3-V1 FAIL 9 项 + A1 默认 + 空机默认）

| 候选 | R2 | 修复内容 | 主要文件 | 回归测试 |
|---|---|---|---|---|
| R3-C1 | R2-08 / C2 | 恢复**替换前**只读校验备份 schema；高于当前支持版本 → `400 unsupported_backup_version`，不生成 pre-restore、不改主库；替换后迁移失败 → 自动回滚到 pre-restore，响应 `500 restore_migration_failed` 带 `preRestoreBackup`/`rolledBack`（回滚失败带 `rollbackError` 与手工恢复入口） | `internal/backup/backup.go`、`internal/store/migrations.go`、`internal/api/admin/backup.go` | `TestR3Fix_C2_RestoreVersionAndRollback`（高版本拒绝/主库与备份数不变；迁移失败自动回滚、主库任务/schema 恢复、pre-restore 文件存在） |
| R3-C2 | R2-10 / B1 | 真实前台未知（从未上报/报告过期/断流）且游戏列表为空时**保守拒绝** `409 foreground_probe_unavailable`；明确锁屏/idle≥300/胜出 free 离开块（userAway）仍按设计放行；已知办公前台/重连/游戏列表非空保持原行为 | `internal/api/tasks/mutate.go` | `TestR3Fix_B1_UnknownForegroundFailsClosed`、`TestR3Fix_B1_ExpiredForegroundFailsClosed`（含 5s TTL 过期）；既有 R1-04/前台测试补锁屏对照 |
| R3-C3 | R2-12 / B3 | `ForegroundAway` 只在 `PolicyAt(now)==free` 且存在当前 free 块时为真；宽 free + 窄 busy 且 busy 胜出时不再把落败 free 当离开（显示字段 currentAway/currentReserved 保留展示语义） | `internal/api/tasks/mutate.go` | `TestR3Fix_B3_BusyWinsOverWideFree`（正/反顺序、优先级、`foreground.away=false`、free 优先级高放行） |
| R3-C4 | R2-18 / B5 | `approvalFresh` 要求年龄 `[0, ttl]`（负年龄/未来 ApprovedAt 不再 fresh）；acquire 发现批准不新鲜（过期/负年龄/未来/scope 变化）→ 写 `ApprovalInvalidatedAt`、清空 ApprovedAt（状态仍 approved，保持 409 语义）；仅带失效标记的 approved 允许重新 `/api/approve`，普通已批准任务仍 409 `bad_state` | `internal/api/tasks/helpers.go`、`internal/api/tasks/mutate.go`、`internal/api/tasks/approve.go`、`internal/core/types.go` | `TestR3Fix_B5_ApprovalClockRollback`（零/5m 边界/6m 过期/负年龄/未来/过期后回拨 09:36 与 10:03 均拒绝/重新批准恢复） |
| R3-C5 | R2-14 / B4 | 通用默认签到只认显式 `kind=signin`，**标题含“签到”不再默认授权**；个人兼容需显式 `settings.signinTitleCompat=true`（默认 false；创建时写 warnings 标记、审计可追溯）；外语同义标题不识别；显式签到/重型/网络等行为按显式声明；改名不改变默认权限 | `internal/api/tasks/helpers.go`、`internal/api/tasks/mutate.go`、`internal/core/types.go`、`internal/api/admin/settings.go` | `TestR3Fix_B4_SigninTitleCompat`（默认/兼容开启/改名默认拦截/兼容开启 overcommit/外语）；`signin_exempt_test` 显式开启兼容后保留原个人路径 |
| R3-C6 | R2-11 / B2 | `foregroundIdleSec` 改用 32 位模差 `uint32(GetTickCount64)-dwTime`（回绕后仍得真实短差值）；模差 > 约 24.8 天视为不可信 → 返回 0（保守留在场）；`ApplyForegroundReport` 对 provider 上报的巨大/负 idle 钳为 0，不把旧回绕产物当“离场” | `internal/adapters/foreground_windows.go`、`internal/apibase/foreground.go` | `TestIdleSecFromTicks_WrapAndBoundaries`（now=2^32+5000/last=4000 → 1s；299/300；now<last；>24.8d）；`TestR3Fix_B2_LargeIdleClamped`（巨大 idle→409、300→200） |
| R3-C7 | R2-03/02 / A3/A2 | 空库/新库首次启动自动初始化基础容量：`cpu=2, gpu=0, foreground=1, network=1`（`meta.resources.initialized` 标记）；已有资源/显式零容量/空对象不再回填；新增 `GET/POST/PUT /api/resources` 显式配置（本机；容量 0..1024、键校验、写 `resources_updated` 审计）；30min CPU1 可首租、15min 免 CPU 槽、16min 计槽、超容量直接拒绝 | `internal/store/resources.go`、`internal/store/store.go`、`internal/core/lease.go`、`internal/api/admin/resources.go`、`internal/api/admin/admin.go`、`cmd/arbiter/main.go` | `TestR3Fix_A2A3_DefaultResourcesAndConfig`（空库播种/幂等/30min 首租/15min/16min/超容量/显式零不回填/非法配置 400） |
| R3-C8 | R2-42 / A4 | 新增 `core.ShortageBlockers`（只取“需求+已用>容量”的资源维度）与 `core.OverCapacity`；acquire 只用实际短缺持有者作为 blockers/让路对象；单项需求 > 总容量 → `409 resource_busy` + `overCapacity=true`，不发无效让路；CPU 有余量的无关持有者不再阻塞/被让路 | `internal/core/policy.go`、`internal/core/lease.go`、`internal/api/tasks/mutate.go` | `TestR3Fix_A4_BlockersAndYieldTargets`（无关 CPU 持有者不阻塞 GPU 让路、只向短缺持有者发让路、cpu3>总2 不发让路） |
| R3-C9 | R2-31 / C3 | 非受信桌面（无 `X-Arbiter-Client: desktop`）的 `/api/state` 最小披露：`title`/`label` 递归脱敏为 `[redacted]`；`devices`/`gpuCards`/`cpuTopology` 不回传原始事实；`batchId` 作为协议幂等键保留（非硬件 ID，见边界）；409 的 `foreground.title` 仅受信桌面保留、外部为 `[redacted]`；受信桌面仍读完整 state/标题（`/api/foreground` 仍为桌面 capability 闸门） | `internal/api/state_redact.go`、`internal/api/server.go`、`internal/api/tasks/mutate.go`、`internal/api/server_test.go`（`get` 按受信桌面；3 个访问控制测试改无桌面头） | `TestR3Fix_C3_ExternalMinimalDisclosure`（外部 state 标题/日历/设备脱敏、桌面完整；外部 409 无原始窗口标题、桌面保留） |
| A1 | R2-01 | 首版发行排除 NSIS 卸载路径：`package.ps1 -Nsis` 未显式 `-AllowNsis` → 直接拒绝（exit 1）；`release-checklist.ps1` 新增 `nsis-excluded` 检查（dist 发现 `*installer*.exe` → FAIL；历史 `cmd\desktop\build\bin\arbiter-amd64-installer.exe` 存在 → WARN，不随首版发行）；`docs/RELEASE.md` 记录排除；实际包需隔离 VM 验证仍保留为 A1 待补证 | `scripts/package.ps1`、`scripts/release-checklist.ps1`、`docs/RELEASE.md` | `package.ps1 -Nsis` 实测被拒（exit 1）；`release-checklist` 语法/检查项（见验收记录）；未做真实 VM 安装/卸载 |

## 2. 产品默认（用户 2026-12-18 选择“按推荐默认全部推进”）

- **空机**：初始化基础容量（cpu=2/gpu=0/foreground=1/network=1），可经 `/api/resources` 调整；GPU 默认 0（无独显基本路径），需显式配置；显式零/空对象标记为已配置，不再自动回填。
- **签到**：通用默认仅 `kind=signin`；个人兼容 `signinTitleCompat` 显式开启（默认关，warnings/审计可见）；标题不再默认授权。
- **披露**：对外（非受信桌面）state 最小披露；受信桌面保留必要展示；`batchId` 保留为协议键（不是硬件设备标识）；MCP/通知/诊断包/同机第三方用户仍待补证。
- **恢复**：高版本替换前拒绝；迁移失败自动回滚并返回 pre-restore；C1“活跃租约/运行中任务不自动延续/重新核实”未在本轮改动（待第二台机器/产品裁定）。
- **A1**：首版排除 NSIS；实际发行清单/VM 安装→哨兵→卸载保留仍待补证（不能因本记录宣布 R2-01 已通过）。

## 3. 行为变更/兼容性说明

1. **前台任务**：真实前台未知（无报告/过期）且游戏列表为空时不再默认放行；依赖“空闲/锁屏/明确离开”或已知前台/重连。已有桌面端 reporter 正常上报时不受影响；脚本/测试需注入报告或锁屏对照。
2. **重新批准**：`/api/approve` 仍只接受 pending，另接受“带 `approvalInvalidatedAt` 的 approved”（失效后重批）；普通已批准任务仍 409 `bad_state`。
3. **`ApprovalInvalidatedAt`**：任务 JSON 新增可选字段（不落独立列；tasks 表 data JSON 兼容旧库，无需 schema 迁移）。
4. **`/api/state`**：无桌面头调用者看到脱敏 title/label 与脱敏设备字段；桌面端/桌面脚本需带 `X-Arbiter-Client: desktop`（+ capability）才能拿到完整标题/设备；本机只读/只读档访问控制不变。
5. **资源默认**：新库/空库（`resources.initialized` 不存在且 resources 为空）会播种；已有库（含显式零/空对象/Save 过）不回填；`/api/resources` 仅本机可调。
6. **C2 错误**：`400 unsupported_backup_version`（带 `backupSchema`/`currentSchema`/`restored:false`）；迁移失败 `500 restore_migration_failed`（带 `preRestoreBackup`/`rolledBack`，回滚失败带 `rollbackError`）。
7. **A4 错误**：超总量为 `409 resource_busy` + `overCapacity:true`（不再 `yield_requested`/`blocked_by_non_yieldable`）；正常让路只含实际短缺持有者。

## 4. 边界与待补证（不因本轮修复消失）

- A1：真实发行物/隔离 VM 安装→放哨兵→卸载保留；当前只声明首版排除 NSIS 并在打包/清单层阻止，历史安装器文件仍在仓库（不随首版发行）。
- B7/R2-45/46：交互式 5 分钟批准/刷新/任务详情未验证；纯 node 单测 6 项失败根因未查。
- C1/R2-07：第二台机器/VM 真换机；恢复后活跃租约/运行中任务重新核实策略（本轮未改）。
- C2：pre-restore 预备份失败、替换中断、真实高版本数据仍未注入/验证。
- A5/R2-04：成套升级/中断/回退仍 BLOCKED（无隔离 VM）。
- B6/R2-16：仅查次日/纯缓冲尾段/完整 forecast 一致性仍待确认。
- C3：MCP/通知/诊断包/同机未授权读取仍未闭合；`batchId` 保留协议键需产品确认；硬件标记经 devices/gpuCards/cpuTopology 脱敏。
- 真实桌面 reporter/session 边界、真实 49.7 天/API tick 注入仍为补证项。

## 5. 验收记录（本轮）

- 定向回归：`go test -run 'TestR3Fix' ./internal/api`（全部通过；含 B1/B3/B5/B2/B4/A2A3/C2/C3/A4）。
- 全量 `internal/api`：通过（见 `.handoff/20261218-*-R3V2-验收.md` / 构建日志）。
- 全量 `cmd/... ./internal/...`：**exit 0**（cmd/arbiter、cmd/desktop、internal/api、core、store、backup、adapters 等全部 ok；2026-12-18 02:0x）。
- 构建：`go build ./cmd/arbiter ./cmd/desktop ./internal/...` 通过。
- E2E 隔离空库（serve 启动播种/30min 首租/15min/外部 state 脱敏）：通过；证据 `E:\task-arbiter-r3-v1\evidence\raw\r3v2-e2e.json`（默认 cpu2/gpu0/foreground1/network1；30min 200；15min cpuSlotExempt=true；readonly 代理配置 403；外部 state 脱敏）。
- `package.ps1 -Nsis`（无 `-AllowNsis`）被拒；`release-checklist` `nsis-excluded` 检查；未做真实安装。
- 提交：`1e68e4e`（main）；CI：`50121287151` **success**（quality/security/secret-scan 全部绿）。
- **已部署生产**（用户 2026-12-18 02:33 明确“部署”后执行）：`live=e1e02cd`（build commit `e1e02cd`，包含 `1e68e4e` 全部运行时代码；`main` 与 `live` 运行时差异 0）；`deploy.ps1 -SkipDesktop -Force` exit 0（`acl-check ok` / `service rebuilt+restarted`）；预部署备份 `deploy-artifacts\deploy-20261218-023254`；部署后验证：health/ready/audit/forecast/verify OK，任务 757/租约 0/待批 0，资源 cpu2/gpu1/fg1/net1 保留（state 视图 igpu1），外部 state 脱敏生效，桌面进程已启动无身份失败/403。详见 `.handoff/20261218-0240-R3-V2部署.md`、`E:\task-arbiter-r3-v1\evidence\raw\r3v2-postdeploy.json`。

## 6. C1 复核后更正（2026-12-18 02:57；以 C1 评审为准）

- C1 `20261218_Arbiter_R3V2_FixReview_v1` 结论：**有限接收，9 FAIL 尚未全部闭合，暂不放行推广**。原 9 项 = **4 项按原场景接收**（A3/B1/B2/B3）+ **4 项原反例改善但相关缺口**（C2/B5/B4/A4）+ **C3 原观察部分仍在**。本文件前文“9 FAIL 全部修复/闭合”的自测口径不再作为闭合结论，以 C1 复核为准。
- 勘误：`r3v2-release-checklist.json` 对应 `4118e9a` dirty 38 项，不是最终干净版本/成品放行证明；`get` 助手改桌面请求弱化普通消费者基线；T439–454 15min 释放用了外层 30min 租约 ID；E2E `health.commit=unknown`。均接受，纳入 R3-V3 的 C18/C19。
- 生产 `live=e1e02cd` 保留（C1 无必须整体回退证据；回滚材料 `deploy-artifacts/deploy-20261218-023254`）；未推广/R4。
- R3-V3 范围：`docs/R3-V3-SCOPE.md`（待用户裁定；A-1 未启动）。
