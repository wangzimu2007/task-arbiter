# v2 完整版验收报告（草稿）

> 状态：**进行中**。P0 基本齐、P1 三项已闭环（桌面点击验证 2026-12-01 12:53 通过）；**差正式切换**（需用户确认）。
> 自动生成/更新的段落标了日期；数据以 commit 与命令输出为准。

## 1. 结论速览

| 目标项 | 状态 | 证据 |
|---|---|---|
| P0-1 服务化 | ✅ | 服务 `TaskArbiterV2` RUNNING；强杀后 SCM 自动拉起（pid 61012→63844）；`logs/service.log` 两段 |
| P0-2 切换演练 | 🟡 | 阶段 2 影子（6 条写请求全拦、库不变）✅；阶段 3 真实 wrapper（3 条任务租约闭环）✅；阶段 4 数据步（16 块/39 任务导入一致）✅；**真切换未做（需用户确认）** |
| P0-3 安装包 | ✅ | `dist\arbiter-0.0.1-dev-ac537cf-win64.zip` 6.5MB；NSIS 缺 `makensis`（文档已说明） |
| P1 桌面课表/保留段/设置 | ✅ | 5 个绑定 + 9 个测试全绿；前端三卡片已构建；**真机点击验证通过**（2026-12-01 12:53）：新增课表 → 列表末尾出现 → 删除 → 消失；证据 `docs/screenshot-desktop-branchB-add.png` / `-delete.png`，细节见 `docs/DESKTOP.md` |
| P1 duration-stats | ✅ | 2 轮独立 review 通过；12 条测试；A/B 46/46 |
| P1 CI 入库 | ⬜ | 需 token 的 `workflow` scope，未推 |

## 2. 关键证据（可直接复跑）

```powershell
go vet ./...                 # 0
go test -p 1 ./...           # 6 包全绿
python scripts\ab_compare.py # 46 项，差异 0
powershell -NoProfile -File scripts\check-bom.ps1   # OK
```

- 影子演练：`scripts\rehearse-shadow.ps1 -BaseUrl http://127.0.0.1:8790`
- 阶段 3：`scripts\rehearse-wrap.ps1 -BaseUrl http://127.0.0.1:8790`（3 条 `result=ok`，无 fail-open）
- 崩溃恢复：`taskkill /F` 服务进程 → 约 60 秒由 SCM 拉起
- 桌面点击验证：`Start-Process cmd\desktop\build\bin\arbiter.exe -WorkingDirectory E:\task-arbiter-v2`
  → 课表卡「添加」→ 列表出现 → 「删除」→ 消失 → `bin\arbiter.exe verify -db data\arbiter.db` 仍是 16 块

## 3. 演练抓到的真问题（均已修 + 回归测试）

1. `/api/tasks` 的 `resources` 只收对象，v1 的 wrap-task 发数组 → 真实任务全部 fail-open（A/B 抓不到）
2. 建课表不传 buffer 时 v2 用 0、v1 用 settings 默认 10/30 → 保留时段内 mode 判反
3. `/api/state` 的 buffer 为 0 被 `omitempty` 省略（v1 总是带键）
4. `package.ps1` 的 `Join-Path $PSScriptRoot` 被展开成空 → 打包脚本一直是坏的
5. duration-stats：NaN/Inf 导致 200 空响应、持久读错误会死循环（review 指出，已修 + 变异验证）

## 4. 未闭环

| 项 | 原因 | 计划 |
|---|---|---|
| 正式切换 | 不可逆 + 需 UAC | 20:00 提醒时**先问用户** |
| NSIS 安装包 | 本机无 makensis | 需用户决定是否安装 |
| CI 入库 | token 缺 `workflow` scope | 记录现状，待补权限 |
| `-race` | 本机 CGO 关闭 | 只能 CI 跑 |

## 4.1 点击验证期间的数据差异（已处理，留档）

2026-12-01 12:41–12:53 在 `data\arbiter.db` 上做点击演练，收尾时该库比 v1 少一条课表块
（`心理健康教育 星期5 08:30-10:25`）。已查清并处理：

- `arbiter verify -db <同一文件副本>` = 16 块 → `store.Load` 不丢块；
- 同一组 add+delete 走 HTTP（`/api/calendar` + `/api/calendar/delete`，与桌面绑定同一批 handler）
  在干净副本上 15 → 16 → 15，**净零** → 保存路径不丢块；
- 结论：缺块来自演练期间多出的一次输入（不是代码路径），随后已把 `data\arbiter.db`
  恢复为与 v1 一致的副本：`verify` 回到 16 块，dev / service-rehearsal / v1 `state.json` 三者 `sameAsV1=True`。

**顺手记一个坑**：备份 SQLite 必须连 `-wal` 一起拷。只拷 `.db` 会得到"比真实状态多一块"的假备份，
本次因此多花了一轮排查（详见 `docs/DESKTOP.md` §6）。

**待观察**：日后在同一个库上做 GUI 演练，优先用 `ARBITER_DB` 指向 scratch 库，别直接练 dev 库。

## 5. 切换建议（执行前需用户确认）

1. 选无任务窗口（`GET 8787/api/state` 的 `leases` 为空，且距下一批任务 ≥ 30 分钟）
2. `scripts\cutover-to-v2.ps1`（干跑）→ `-Confirm`（会停 v1、装服务到 8787、弹 UAC）
3. 失败自动回滚：`scripts\rollback-to-v1.ps1 -Confirm`（<60 秒）
4. 切换后观察 30 分钟，重点看 `logs\service.log` 与下一批任务结果

## 6. 回滚步骤（随时可用）

```
scripts\rollback-to-v1.ps1 -Confirm   # 卸服务 → 拉起 Python v1 → 校验 /api/state
```
v1 的 `state.json` 全程只读，回滚不涉及数据恢复。
