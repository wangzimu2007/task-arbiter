# 发版安全评审清单（T68）

> 用途：**发版 / 合并到 main / 部署生产**前逐项勾选。每一项都给出可复现的命令或测试名；
> 勾不完不许发版，勾了但拿不出输出的项视为未验证。
>
> 评审人必须**自己跑命令**，不信作者自述；结论写「PASS / PASS-WITH-NITS / FAIL + 证据」。
> 关联：`docs/SECURITY.md`（威胁与残余风险）、`docs/SECURITY-RUNBOOK.md`（事件处置）、
> `docs/SERVICE-ACCOUNT.md`、`docs/CODE-SIGNING.md`、`docs/DEV-WORKFLOW.md`（门禁流程）。
>
> 用法：复制本文件到评审单/PR 描述，把 `[ ]` 改成 `[x]` 并附输出摘要。
> 最后更新：2026-12-02（main `6fe68fe`）。

---

## 0. 必跑门禁（任何一项红 = FAIL，直接停）

- [ ] `go build -p 2 ./...` 通过（0 错误）
- [ ] `go vet ./...` 通过
- [ ] `gofmt -l .` 无输出（只检查 Go 文件；有输出 = 未格式化）
- [ ] `go test -p 1 -count=1 ./...` 全绿（记录包数/测试函数数）
- [ ] `python scripts\ab_compare.py` = **共 49 项，差异 0 项**（v1 对 v2 行为对拍）
- [ ] `powershell -NoProfile -ExecutionPolicy Bypass -File scripts\check-bom.ps1` exit 0
- [ ] `powershell -NoProfile -ExecutionPolicy Bypass -File scripts\check-hardcodes.ps1` exit 0（写死路径 0 处）
- [ ] 前端/桌面改动（如有）：`node cmd\desktop\frontend\*.test.js` 与 headless harness 按 `docs/TESTING.md` 全过
- [ ] CI 三个 job（quality / security / secret-scan）连续 success（或本地等价命令全过，见下）

CI 等价本地命令（security job）：

```powershell
gosec -quiet -severity high -confidence high ./...   # 需先 go install，见 ci.yml
govulncheck ./...
```

- [ ] `gosec` 无 high/high 命中
- [ ] `govulncheck` 无「called」级别漏洞（有输出需逐条评估，说明为什么可接受）
- [ ] 新增依赖已评估（为什么需要、维护方、是否有替代、go.sum 已更新并 review）

---

## A. 身份与访问控制

- [ ] Host/Origin 校验未被放宽：`internal/apibase/access.go` 的 `TestHostValidation`、
      `TestOriginValidation` 全过
- [ ] 局域网令牌闸门有效：`TestAccessLANRequiresToken`、`TestStrictModeRequiresTokenForLoopback`
- [ ] `/api/health` 只豁免令牌、仍过 Host/Origin（未变成全豁免）
- [ ] `/api/ics` 的 `?token=` 只放行该端点：`TestICSQueryTokenDoesNotUnlockOtherPaths`（回归：不得放宽成全局 query 令牌）
- [ ] AI 访问模式仍默认 readonly，且 `readonlyPostPaths` 只含调度必需写路径（`access.go` 注释/测试）
- [ ] 桌面 capability 仍要求「服务启动随机 + 重启轮换 + 恒定时间比较」：
      `TestDesktopClaimRequiresCapabilityEverywhere`、`TestDesktopCapability`
- [ ] 桌面进程身份仍 fail-closed：pin 目标可写 → 403 `desktop_image_untrusted`；
      `TestDesktopIdentityWritableTargetRejected`、`TestDesktopIdentityFailClosed`、`TestDesktopIdentityACLCheckErrorFailsClosed`
- [ ] 身份层错误响应不泄露 pin 路径/哈希/PID（`TestDesktopIdentityMiddlewareAndNoLeak`）
- [ ] 新增敏感端点已归入正确的闸门（普通读 / 写 / 桌面 capability / 仅本机 / 严格模式令牌），
      并在 `docs/API-v1.md` 写明
- [ ] 切档接口仍豁免 AI 模式（逃生口）且仅本机：`internal/api/security/presets.go`
- [ ] 安全档位表未悄悄改默认值（`presets.go` + `TestPresets*`，若改需在本文档/`SECURITY.md` 记录）

---

## B. 秘密与凭据

- [ ] 没有把 token/密码/密钥写进代码、日志、错误体、审计 detail、前端资源（grep 证据）
- [ ] 数据目录 secret 文件仍走 `hardenSecretFile` 收紧（`internal/apibase/token_acl_windows.go`）：
      `TestLANTokenCreationHardensACL`、`TestLANTokenLoadHardensACL`
- [ ] ProgramData 共享副本仍是 SYSTEM/Admins F + Users R（`TestLANTokenSharedCopyACL`、
      `TestProgramDataTokenCopy`）——**放宽成 Users F 就是 FAIL**
- [ ] 强杀密码只存 PBKDF2 哈希（200k 次 + 随机盐），口令/哈希不进 state/日志：
      `TestForceKillPasswordCredentialFile`、`TestForceKillPasswordPolicy`
- [ ] 令牌轮换/回读仍仅本机（`ServeLANTokenRotate`/`ServeLANTokenReveal` 的 loopback 检查未被去掉）
- [ ] 仓库无新增明文凭据：`git diff` 自查 + gitleaks（secret-scan job）
- [ ] 开发机 Git 凭据不随仓库分发（`docs/GIT-CREDENTIALS.md`；DPAPI 文件不入库）

**只读基线自检**（部署机/发版机）：

- [ ] `powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\security-baseline-check.ps1`
      → 无 FAIL；WARN 逐条记录理由（未签名是已知 WARN）
- [ ] `powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\check-data-acl.ps1`
      （管理员）exit 0；非管理员时记录「无法完整验证 ACL」
  > 2026-12-02 实测：生产 T60 尚未执行，此项当前会 FAIL（security-baseline-check.ps1 报 4 项），
  > 属待执行加固；执行 harden-data-acl.ps1（先 -DryRun）后重跑，不得勾绿。
- [ ] `powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\harden-data-acl.ps1 -VerifyOnly`
      （管理员）exit 0
- [ ] 桌面端安装目录：`.\scripts\harden-install-acl.ps1 -Path <安装目录> -VerifyOnly` exit 0

---

## C. 通知渠道

- [ ] `/api/state` 与渠道接口只回显 `ChannelSummary`，**不回显 config/密钥**
      （`internal/notify/channel.go`；回归：新增字段不得带密钥）
- [ ] 渠道管理接口需要桌面 capability（普通脚本 403）
- [ ] 发送失败不阻塞主流程（`internal/notify/manager.go`）
- [ ] 测试隔离 kill-switch 仍有效：`ARBITER_NOTIFY_DISABLED=1` → `SkipNotifyDisabled`
      （`manager_env_test.go`、`notify_channels_test.go`）
- [ ] 新增测试/脚本若启动真实二进制：必须临时 `-workdir` + cwd + `ARBITER_NOTIFY_DISABLED=1`
      + 临时库/端口（`docs/TESTING.md` 红线；2026-12-02 事故类型）
- [ ] 审计/日志中无渠道密钥（T36/T78 脱敏未被绕过）

---

## D. 审计与备份

- [ ] 审计链算法/字段未变（变了就是换链，必须升版本并写文档）：
      `internal/core/audit_chain.go` 头注释 + `audit_chain_test.go` 全过
- [ ] 追加写仍并发安全、补链闸门仍在（空哈希重启不重盖章）：
      `internal/store/audit_chain_test.go` 相关用例
- [ ] `GET /api/audit/verify` 行为不变：只回 `ok/total` 或 `ok=false,badIndex/reason`，
      不泄露事件内容/哈希原值（`internal/api/admin/audit_verify.go`）
- [ ] 离线 `arbiter audit verify -db <path>` 只读打开、不建表/不迁移/不写库
      （`cmd/arbiter/audit_cmd.go` + `audit_cmd_test.go`）
- [ ] `arbiter verify` 只读（T84）：`verify_test.go`
- [ ] 备份/恢复语义未变：先 `pre-restore` → ATTACH 事务 → 失败回滚；名字白名单不放宽
      （`docs/BACKUP.md` + 测试）
- [ ] 备份相关审计（`backup_created` / `backup_restored`）仍在写
- [ ] **已知残余风险仍如实**：备份未加密（T50 未完成）、审计无签名/外锚——文档不得写成已解决

---

## E. 强杀 / 抢占

- [ ] 强杀功能默认仍关（未配置密码 = `enabled=false`）
- [ ] guard 端点仍要求「本机 + desktop 标记 + capability」（`RequireDesktopCapability`）
- [ ] 密码错误限流仍在（连续 5 次锁 60 秒）：`TestForceKillPasswordRateLimit`
- [ ] 短时令牌 5 分钟、改密/关闭撤销全部令牌：`TestPreemptTokenLifecycle`
- [ ] 强杀状态迁移 CAS 未被绕过（`ApplyForceKill`：已完成/下一轮 → superseded）
- [ ] 审计 kind `task_force_killed`/`force_kill_*`/`preempt_auth_failed` 字段未含密码/令牌
- [ ] 强杀目标仅限本任务上报的进程树（T57 `reportToken` + 后代校验），没有「按 PID 盲杀」新逻辑

---

## F. 并发 / 单写者

- [ ] `store.Open` 仍先抢 `<dbPath>.lock`，拿不到拒绝启动（不降级无锁写）：
      `internal/store/lock_test.go`
- [ ] 锁实现仍用 OS 排他（Windows 共享模式不含 FILE_SHARE_WRITE / Unix flock），
      没有退回「判死 PID 删锁」
- [ ] 网络盘/SMB 限制仍在文档声明（`docs/SINGLE-WRITER.md`）
- [ ] 桌面本地库可写回退（T75-B）若未实现，文档仍标注缺口

---

## G. 日志 / 脱敏 / HTTP / 健壮性

- [ ] 影子日志脱敏仍覆盖密码/渠道密钥/token：`internal/api/shadow.go` + `core/redact` 测试；
      非 JSON body 只记长度+SHA-256
- [ ] `/api/state` 路径/秘密脱敏未被回退（`internal/apibase/redact_paths.go` + `TestRedactLocalPaths`）
- [ ] 日志轮转仍生效（10 MiB × 5）：`internal/logrotate/logrotate_test.go`
- [ ] HTTP 超时/头上限未被去掉：`cmd/arbiter/http_hardening_test.go`（5s/15s/60s/64 KiB）
- [ ] 写请求 body 上限 1 MiB：`bodylimit_test.go`；新增上传/管理端点也有上限
- [ ] 参数校验新增/修改有测试（T77；范围/枚举/必填），错误体不泄露内部路径
- [ ] panic 兜底：`internal/safego/safego_test.go` + `cmd/arbiter/panic_guard_test.go`；
      新增后台循环用 `safego.Go/Do` 而不是裸 `go func`
- [ ] 新增后台协程/循环都有退出路径（服务 Stop 时能收敛，不泄漏）

---

## H. 发布与签名

- [ ] 产物清单已记录：zip/NSIS 安装包路径、大小、SHA-256（`dist\`）
- [ ] `scripts\verify-signatures.ps1` 已运行并记录结果：
      **当前预期 FAIL（未签名，T65 未采购证书）**——不是回归，是已知缺口
- [ ] 发布说明如实写「未签名 / SmartScreen 可能告警」，不伪称已签名
- [ ] 安装包按 `REQUEST_EXECUTION_LEVEL admin` 装到 Program Files（T22 要求），升级走提权部署
- [ ] 部署顺序：ACL 收紧 → 校验通过 → 写 pin → 重启服务（`scripts\deploy.ps1` 内置）
- [ ] 回滚路径可用：`scripts\rollback-to-v1.ps1 -Confirm`（<60s）或恢复 `*.bak-*` 二进制

---

## I. 文档与运维

- [ ] 本次改动若新增/修改资产、信任边界、默认开关、威胁缓解 → **同步更新 `docs/SECURITY.md`**
- [ ] 新增/修改事件处置流程 → 更新 `docs/SECURITY-RUNBOOK.md`
- [ ] 新增脚本：`.ps1` 带 UTF-8 BOM、无写死绝对路径、只读优先、头部注释块（用途/参数/退出码/坑）
- [ ] 新增/修改接口 → `docs/API-v1.md`；改数据/备份语义 → `docs/BACKUP.md`；
      改审计事件 kind → `docs/AUDIT-LOG.md`
- [ ] 服务账号/签名/密钥相关变更 → `docs/SERVICE-ACCOUNT.md` / `docs/CODE-SIGNING.md`
- [ ] `docs/TESTING.md` 的隔离红线未被削弱（2026-12-02 事故教训）
- [ ] 已知残余风险没有在文档里被悄悄删掉或写成「已解决」

---

## 评审结论模板

```text
结论：PASS / PASS-WITH-NITS / FAIL
证据：build/vet/test = …；A/B = 49/0；gosec/govulncheck = …；BOM/hardcodes = …
基线自检：security-baseline-check.ps1 = PASS/WARN/FAIL（逐条）
签名：verify-signatures.ps1 = FAIL（未签名，已知缺口 T65）
NITS（不阻断但需记录）：…
阻断项（FAIL 时）：文件:行 — 问题 — 证据 — 建议修法
残余风险确认：审计无外锚 / 备份未加密 / 无签名 / LocalSystem —— 文档已如实列出
评审人/日期：…
```

> 原则：**拿不出命令输出 = 未验证**；已知缺口写清楚比「勾绿」重要。
