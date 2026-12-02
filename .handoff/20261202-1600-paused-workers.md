# 停工交接 · 2026-12-02 16:00 · T8/T50/T51 三个 worker 安全点收工

> 用户要求「先不开工，等谷时（今天 18:00 后）再继续」。三个 worker 已停，未 commit，工作树保留。

## 恢复入口
```powershell
cd E:\task-arbiter-v2
git -C D:\AI\overnight-dev\.overnight\worktrees\backup-enc status --short
git -C D:\AI\overnight-dev\.overnight\worktrees\audit-chain status --short
git -C D:\AI\overnight-dev\.overnight\worktrees\pkg-verify status --short
# 主树 main 基线：9dd2d5b（含停工记录）
```

---

## T50 备份加密（worktree `backup-enc`，分支 `overnight/backup-enc`）—— 完成 ~10%

**已落盘（build OK）**
- 新增 `internal/secretfile/`：`harden_windows.go`（从 apibase/token_acl 迁移 4/3 ACE 规则：`HardenSecretFile`/`HardenSharedFile`/`HardenSharedDir`，SID 动态派生）、`harden_other.go` 空实现；
- `internal/apibase/token_acl_windows.go` / `token_acl_other.go` 改为 secretfile 薄封装（行为不变）；
- 修 `apibase` 两个测试辅助函数引用（`acl_cleanup_windows_test.go`、`token_acl_windows_test.go`）；
- `gofmt` 干净、`go build ./...` FULL BUILD OK、`go vet ./internal/apibase ./internal/secretfile` OK。

**未完成（下次从第 1 步开始）**
1. `internal/backup/crypto.go`：ABK1 头（4B magic + 1B version + 1B flags + 1B saltLen + 1B noncePrefixLen + 4B chunkSize + 16B salt + 8B noncePrefix + `[uint32 len][GCM 密文]` 分块，AAD = 头部+块序号，末尾零长 EOF 块防截断）；机器模式 HMAC-SHA256(master, salt) 派生每文件密钥；口令模式 PBKDF2-HMAC-SHA256 200k；
2. `internal/backup/keyfile.go`：`data\backup-key.bin` 32B 首次创建（O_EXCL）+ `secretfile.HardenSecretFile`；
3. `backup.go`：快照/导出/pre-restore 加密、`Info/Item/ExportInfo` 加 `encrypted`、List 读 magic、Restore 按 magic 自动识别；
4. `core/types.go` + `core/redact.go`：`BackupEncrypted *bool`（默认 true、`EffectiveBackupEncrypted()`、state 暴露生效值）；
5. `admin/settings.go`（可改/restartRequired=false）、`admin/backup.go`（可选 passphrase、encrypted 响应、错误 400/500 不泄露密钥）；
6. 测试：crypto roundtrip/篡改/错误密钥/口令跨机/旧明文兼容/关闭明文/ACL/state 脱敏；更新既有 backup 与 api 测试；
7. `docs/BACKUP.md` 加密章节 + `docs/API-v1.md`；
8. 门禁：全量 go build/vet/test、A/B 46/0、20 套 JS、harness 26/26、BOM/hardcodes、真机临时库。

---

## T51 审计哈希链（worktree `audit-chain`，分支 `overnight/audit-chain`）—— 代码骨架已写、未编译

**已落盘（未验证）**
- `internal/core/audit_chain.go`：canonical JSON 固定字段序 `id/at/kind/actor/detail/prevHash` + SHA-256 小写 hex，创世 prevHash 空串，导出 `AuditCanonicalPayload`；
- `internal/store/audit_chain.go`：`ALTER TABLE` 幂等补两列；旧库按 id 补链并写 `audit_chain_backfilled`（actor=system，持锁走 locked 版防自锁）；`AppendEvent` 统一入口（auditMu 串行）；`InsertEvent` 兼容别名；`VerifyAuditChain` 只读；`OpenReadOnly` mode=ro 不建表/不补链；
- `internal/store/store.go`：events 建表加 `prev_hash/event_hash`；`Open` 接迁移；`DB` 加 `auditMu`；`Event` 加字段（omitempty 只增）；三处查询补列、`scanEvents` 补扫描。

**未完成**
1. gofmt + `go build ./...`（**首要**：store.go 六列扫描与 schema 改动可能编译冲突）；
2. `GET /api/audit/verify` 端点 + `admin.Register` 路由；
3. CLI `arbiter audit verify -db <path>`（只读、`-json`、退出码）；
4. 测试：链正确性、改 detail/at、删中间事件、迁移补链、并发 append、只读打开、端点 405/HEAD/形状、CLI；
5. `docs/AUDIT-LOG.md` 哈希链章节（算法/verify/迁移语义/管理员级篡改边界/外部锚）；
6. 门禁：全量、A/B 46/0、20 JS、harness 26/26、BOM/hardcodes、真机（临时库改一条 → badIndex；旧库迁移）；
7. 检查 T36 脱敏未被改动、新字段不泄漏 detail。

---

## T8 交付包验证（worktree `pkg-verify`，分支 `overnight/pkg-verify`）—— PASS-WITH-NITS（停工点）

**已完成（全绿）**
- 产物（version 0.0.1-dev，HEAD c98d400）：
  - portable zip：`dist\arbiter-0.0.1-dev-c98d400-win64.zip` 8,971,174 B，sha256 `110ae59e…f2b472`；
  - NSIS 安装包：`cmd\desktop\build\bin\arbiter-amd64-installer.exe` 10,553,383 B，sha256 `7c305d87…b2e929`；
  - 内含桌面 exe 21,625,856 B sha256 `31304a54…6c2cd4`。
- portable 冒烟：默认启动存活 + 标题「任务仲裁 · task-arbiter」+ `logs\desktop.log`；强制本地模式（`ARBITER_REMOTE_BASE=不可达`）自动建 `data\arbiter.db`(+backups/logs) 并回退本地库 ✓（服务模式不建本地库是设计行为）。
- **修了一个真 bug**：`cmd\desktop\build\windows\installer\project.nsi` 缺 UTF-8 BOM → NSIS `Bad text encoding project.nsi:35`（T22 加的中文注释）。已给 nsi 加 BOM（内容 0 改动，工作树唯一改动），`wails build -s -nsis` 重新成功。**check-bom 只覆盖 .ps1 不含 .nsi，故漏网——建议扩展检查。**
- NSIS `/D` 探针：自编译临时 NSIS 验证 `/S /D=%TEMP%` 静默提权安装 exit 0 且文件落 TEMP、Program Files 未污染 → 真实包沙箱验证可行。

**未完成**
1. 真实安装包沙箱安装/卸载：先记录前置状态（Public Desktop、All Users 开始菜单、`HKLM\...\Uninstall\wangzimu2007arbiter`、`%TEMP%\arbiter-install-test`），再 `installer.exe /S /D=%TEMP%\arbiter-install-test`（/D 最后、不加引号），验证目录/快捷方式/卸载清理、`%LOCALAPPDATA%\arbiter\data` 保留；若被 `.onVerifyInstDir` 拦住则如实记「设计性守卫阻止非 PF 静默安装」。
2. `docs/DESKTOP.md` 打包/安装/卸载/沙箱记录 + 说明「安装包只装 exe+快捷方式；生产升级仍须 `scripts\deploy.ps1` 写 pin，否则桌面 fail-closed」；`PROGRESS.md` T8 含哈希。
3. 建议把 `.nsi` 纳入 BOM 检查（本次失败根因）。


---

## 生产状态（保持不动）
- 服务 `TaskArbiterV2` pid 55176，127.0.0.1:8787；桌面 `C:\Program Files\arbiter\arbiter.exe` 21,621,760 B @15:17:53；pin sha256 `9515d109…`；身份/ACL/通知渠道/CPU 拓扑/设备/GPU 卡全部在线。
- 主树 main `9dd2d5b`（停工记录），远端已同步；仓库根/`scripts` 仍开发态可写。

## 谷时恢复顺序
1. 收 T8/T50/T51 的收工汇报与各自 `git status`；
2. 先做 T51 的 gofmt+build（最小、解阻塞）、再做 T50 的 crypto、最后 T8 打包；
3. 三者完成后 T52/T53 → T55 → T54（24h soak）→ T56（可选）。
