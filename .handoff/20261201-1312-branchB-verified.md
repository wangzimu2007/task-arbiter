# 交接卡 · 2026-12-01 13:12

## 一句话
交接卡里「按优先级的两步」已完成：**分支 B 真机点击验证通过** + **验收报告 P1 桌面项转 ✅**；
只剩正式切换（需用户点头，不自行执行）。

## 当前 HEAD
`d1ec563` → 本次提交后为最新（`git log --oneline -3` 为准）。

## 本次做完的
1. **点击验证**（12:41–12:53，普通权限）：起壳 → 展开课表卡 → 新增「点击验证-临时课 / 周2 / 20:00-21:00」
   → 列表末尾出现 → 点该行「删除」→ 消失。
   证据：`docs/screenshot-desktop-branchB-add.png`、`docs/screenshot-desktop-branchB-delete.png`
2. **`docs/DESKTOP.md`**：界面结构、操作→绑定→接口映射、交互细节、已知限制、
   验证记录、复跑步骤、以及「用 agent-desktop 点它」的 6 条坑。
3. **`docs/V2-COMPLETE-REPORT.md`**：P1 桌面 🟡→✅；新增 §4.1 记录点击演练期间的数据差异及处理。

## 数据侧（已恢复，别忽略）
- 演练收尾时 `data\arbiter.db` 比 v1 少一块（`心理健康教育 周5 08:30-10:25`）。
- 已确认**不是代码路径**：`store.Load` 不丢块；同一 add+delete 走 HTTP 是净零（15→16→15）。
- 已把 dev 库恢复成 v1 一致副本：`verify` = 16 块；dev / service-rehearsal / v1 `state.json` 三者 `sameAsV1=True`。
- **坑**：备份 SQLite 必须连 `-wal` 一起拷，只拷 `.db` 会得到假备份（详见 DESKTOP.md §6）。

## 还没做（都要用户点头）
1. **正式切换 20:00 窗口**：`scripts\cutover-to-v2.ps1` 干跑 → 贴给用户 → 得确认再 `-Confirm`（会停 v1、装服务到 8787、弹 UAC）
2. NSIS 安装包：本机无 `makensis`
3. CI 入库：token 缺 `workflow` scope

## 环境事实（沿用上一张卡，未变）
- 服务 `TaskArbiterV2` 已装、监听 **8788**（`data\service-rehearsal.db`）、Auto 启动
- 8787 是 v1 Python，**不要停**
- 桌面壳产物 `cmd\desktop\build\bin\arbiter.exe`；`ARBITER_DB` 可指 scratch 库做隔离演练
- `wails build -s` 需 PATH 含 `E:\Go\bin;E:\Go\go\bin`，缓存 `E:\Go\cache` / `E:\Go\mod`
- DSH 自带 Python：`C:\Users\wangzimu\.dsh\dsh-runtimes\dsh-primary-runtime\dependencies\python\python.exe`
  （`python` 是商店占位符）

## 验证基线（未变；本次只改文档，未动 Go 代码）
```
go vet ./...                 → 0
go test -p 1 ./...           → 6 包全绿
python scripts\ab_compare.py → 46 项，差异 0
bin\arbiter.exe verify -db data\arbiter.db → blocks=16
```
