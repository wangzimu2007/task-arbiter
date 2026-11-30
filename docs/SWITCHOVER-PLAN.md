# 切换演练方案（v1 → v2）

> 目标：在不影响 13 条计划任务的前提下，验证 v2 能替代 v1，再切换。
> 前置：v1 已冻结（`D:\AI\task-arbiter\docs\API-FREEZE.md`）；v2 的 A/B 37 步全一致。

## 阶段 0：准备（不动生产）

1. `E:\task-arbiter-v2\scripts\migrate.ps1 -From D:\AI\task-arbiter\data\state.json`（只预览）
2. 确认输出：`blocks=16`、`registry=14`、`protected=3`、`calendar=15 reserved=1` 与 v1 一致
3. `go test ./...` 全绿；`bin\arbiter.exe verify` 可读

## 阶段 1：只读并行（不改任何任务）

v2 跑在 **8788**，v1 继续在 8787 服务：

```powershell
# 用 v1 的 state 副本起 v2，避免影响 v1
cd E:\task-arbiter-v2
.\scripts\migrate.ps1 -From D:\AI\task-arbiter\data\state.json -Apply
.\bin\arbiter.exe serve -addr 127.0.0.1:8788 -db data\arbiter.db
```

观察 24 小时，每 30 分钟比一次（可手动，也可等定时 A/B）：

- `GET /api/state` 的 `mode` / `currentWeek` / `currentAway` / `currentReserved`
- `calendar` / `reserved` / `signinWindows` / `registry` / `protected` 数量
- `ledger.vram` 的 total/used/util（两边探针相同的话应一致）

**判定**：出现任何字段不一致且不是探针抖动 → 停止，记录到 PROGRESS 的"待决"。

## 阶段 2：写路径影子测试（关键）

在**不接入计划任务**的前提下，用一条低风险任务验证写路径：

1. 选 `Daily-Verify`（纯后台、无副作用）
2. 手动调用 v2 的 `/api/tasks` + `/api/acquire`，实际执行一次
3. 对比 v1 同时段的行为（不实际执行，只看接口返回）

预期：都是 `approved` → `acquire 200` → `release ok`。

## 阶段 3：切换（需要用户批准）

1. 停 v1：`D:\AI\task-arbiter\stop-arbiter.ps1`
2. 用**最新** state 再迁移一次（阶段 1 之后可能又跑过任务）
3. 把 13 条计划任务的 wrapper 指向 v2？
   - **注意**：`wrap-task.ps1` 调的是 `http://127.0.0.1:8787`，v2 默认 8788
   - 两个选择：v2 监听 8787（改 `-addr`），或给 `wrap-task.ps1` 传 `-BaseUrl`
   - 建议：**v2 监听 8787**，不动 13 条任务
4. 观察首个夜间循环（04:10 起）

## 阶段 4：回滚（随时可用）

```powershell
# 1) 停 v2
# 2) 恢复 v1
D:\AI\task-arbiter\start-arbiter.ps1
# 3) 如果 v2 期间有新的 state 变更，人工核对后决定是否需回灌
```

> v1 的 `state.json` 在切换期间**不要删**。v2 用 SQLite，两者并存不冲突。

## 已知差异（切换前必须接受）

| 项 | v1 | v2 |
|---|---|---|
| 存储 | `state.json`（单文件） | SQLite（WAL） |
| 端口 | 8787 | 默认 8788（可配） |
| 错误码 | 部分句子（`not approved`） | 已照抄 |
| 死配置 | `restoreVramFloorMiB` / `restoreRamFloorGB` 定义未用 | 未实现 |
| 外壳 | 无（HTTP + 页面） | Wails（未开始） |

## 演练记录表（切换时填）

| 阶段 | 开始 | 结束 | 结果 | 备注 |
|---|---|---|---|---|
| 0 准备 | | | | |
| 1 只读并行 | | | | |
| 2 写路径影子 | | | | |
| 3 切换 | | | | |
| 4 回滚验证 | | | | |
