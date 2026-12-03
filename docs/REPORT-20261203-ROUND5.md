# Round5 谷时收口报告（2026-12-03 18:00）

## 1. 路径债彻底解决

- 新增自动化客户端 `E:\tools\bgi-scan\arbiter-client\`：
  `wrap-task.ps1`、`arbiter.ps1`、`scripts\report-process-tree.ps1`、`logs\`、`deferred\`、`backup\`。
- 14 个 `launch\*.vbs` 从自身位置推导 `bgiRoot`，调用
  `bgiRoot\arbiter-client\wrap-task.ps1`；UTF-16LE+BOM；不再出现 `D:\AI\task-arbiter`。
- 8 个关联脚本同步改相对路径：`daily-audit.ps1`、`enforce-silent-launch.ps1`、
  `m7a-hsr-daily.ps1`、`m7a-hsr-loop.ps1`、`m7a-cw-loop-test.ps1`、`zzz-weekly.ps1`、
  `wuwa-echo\scripts\run-cultivation.ps1`、`_deprecated\stageA-midnight.ps1`。
- v1 目录已移入 `D:\AI\task-arbiter-v1-archive-20261203\restored-20261203-1800`；
  活跃引用扫描 = **0**。
- 验证：14 VBS UTF-16+BOM/无 v1；11 个外部/client PS1 BOM=True、PS5 Parser 0；
  client 3 脚本 bom-guard 0；VBS + wrapper `-DryRun` 冒烟成功；`arbiter.ps1 status` 正常。
- 备份：`deploy-artifacts\path-debt-backup-20261203-180018\`（14 VBS + v1 目录）。
- 详细见 `docs/PATH-DEBT.md`。

## 2. 部署硬化

- `deploy-elevated.ps1`：复制后断言 SHA256(安装)==SHA256(构建) + 内嵌 UI 标记；
  `.bak-*` 只保留最近 5 份，旧备份移到 `deploy-artifacts\old-desktop-backs`（不删除）；
- `deploy.ps1`：独立复验构建/安装 hash + UI 标记，失败 exit 1；
- 实际部署结果：`desktop-verify sha256=2A0098CD… ui=ok`；本轮轮转后 `.bak`=5，
  移走旧备份 23 份。

## 3. 可靠性/运维

- restore 后自动 `MigrateTo(SchemaVersion)`，返回 `schemaFrom/schemaTo/schemaSteps`；
  迁移失败返回 `restore_migration_failed` 并写审计；新增 store 测试通过。
- metrics 首次采样失败 2s 重试一次（`RetryDelay` 可注入），新增测试通过；
- soak-analyze 新增稳态段（最后 50%）：min/avg/max/首末差/斜率每小时；
- `scripts/daily-health.ps1` 只读巡检（health/ready、任务、失败任务、soak、部署指纹、磁盘），
  本机跑 exit 0，准确报告 D 盘 18GB 警告；
- wrap-task 日志不再拼接子进程中文 stdout，消除乱码来源；client wrapper DryRun 复验通过。

## 4. 真实验证

- 临时 arbiter 实例（端口 18999、临时 DB、`ARBITER_NOTIFY_DISABLED=1`）：
  `create → acquire → release failed → retry → acquire → release failed → failed →
  reset → approved → acquire → release ok → delete` 全链路通过；
- dead-letter/重试分类：`TestDispatchRetryClassification` 全部 PASS（5xx 重试耗尽/400 永久失败）；
- P95 压测 `TestStateSnapshotConcurrentLoadWritesP95` 连续 3 次 PASS；
- 生产冒烟：health ok、反馈接口 200、未知任务 reset 404；未真发外部通知。

## 5. UI

- 任务页新增“全部任务”折叠表 + 搜索（标题/taskId/状态），失败任务区重试入口复用；
- 通知历史 dead-letter 已在行详情显示；JS 23/23、harness 33/33。

## 6. 门禁/发布

- go build/vet 0；全量 `go test -p1 ./cmd/... ./internal/...` 通过；
- A-B 49 步 0 diff；BOM/硬编码 OK；
- 服务 pid **4136**；桌面安装位 sha **FC375189645F549C**（含 `foldAllTasks`）；
- 发布包：`dist/arbiter-0.0.1-dev-6a6aa8a-win64.zip`，
  SHA256 `f27ddd551d460106bb4868e68949be71caffbb65b0053cdd0ad034c150671687`
  + NSIS + SBOM。

## 7. 24h soak

- 部署后干净窗口：**2026-12-03 18:13:54 起 24h**；
- 目录 `deploy-artifacts\soak-24h-20261203-181354`；monitor/watchdog 运行中；
- 到点后跑 `scripts/soak-analyze.ps1`；当前还不能称为已完成的 24h 证据。

## 8. 已知边界

- T65 代码签名仍待用户采购决定；产物未签名。
- ADB 真机（MuMu ADB 未开）、WebView 目视确认仍需用户/硬件参与。
- 外部真实微信/邮件通知未在本轮发送（安全约束）；用本地假渠道/单测验证。
- `arbiter-client` 在 E:\tools，不受仓库 git 管理；升级时需同步（已在 docs/PATH-DEBT 记录）。
