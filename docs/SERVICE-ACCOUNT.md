# 服务账号方案（T66）

> **一句话**：生产**现在仍是 LocalSystem**。本文解释为什么、还有哪些选项、切到专用账号
> 需要改什么/验证什么，以及 `scripts/install-service.ps1 -ServiceAccount` 的设计与缺口。
> **本文只是方案，不实现切换、不动生产**；切换必须用户确认 + 演练（见 §6）。
>
> 相关：`docs/SERVICE.md`（服务安装/恢复/日志）、`docs/SECURITY.md`（服务账号是信任根，
> 见 R9）、`scripts/harden-data-acl.ps1`（T60 ACL 基线按 SYSTEM/Admins 写）、
> `internal/apibase/token_acl_windows.go`（秘密文件 ACL 按运行身份动态派生）。
> 最后更新：2026-12-02（main `6fe68fe`）。

---

## 1. 现状（事实，不是设想）

| 项 | 当前值 | 证据 |
|---|---|---|
| SCM 服务名 | `TaskArbiterV2` | `cmd/arbiter/service.go`（`serviceName`） |
| 运行账号 | **LocalSystem**（SCM 默认；创建时未指定 `Username`） | `cmd/arbiter/service.go` 的 `mgr.CreateService(..., mgr.Config{...})` 没有 `Username`/`Password` 字段 → SCM 默认 LocalSystem |
| 启动方式 | 开机自启（`StartAutomatic`）+ SCM 恢复策略（失败 60s/120s/60s 重启，1 天重置） | `cmd/arbiter/service.go`；`docs/SERVICE.md` |
| 工作目录 | 安装时显式 `-workdir`（服务 CWD 是 `System32`，必须显式） | `cmd/arbiter/service.go`、`scripts/install-service.ps1` |
| 数据/日志 | `<工作目录>\data`、`<工作目录>\bin`、`<工作目录>\logs` | `docs/OPERATIONS.md` |
| 机器级共享 | `%PROGRAMDATA%\arbiter\`（service-addr / lan-token / desktop-cap / desktop-exe pin） | `internal/apibase/{publish,access,capability,desktop_identity}.go` |

**LocalSystem 带来的实际能力**（也是风险）：
- 可读写 T60 基线里授予 `SYSTEM` 的数据/凭据/备份（`scripts/harden-data-acl.ps1` 按
  「SYSTEM F + Administrators F」写，普通用户不可读）；
- 可打开/终止**其它用户**的进程（管理员组默认有 `SeDebugPrivilege`，SYSTEM 令牌权限更高）——
  这是 `force-kill`（T57/T22 阶段 2）能终止交互用户拉的进程树的前提；
- 网络身份 = **机器账号**（域内）或匿名（工作组）；本项目目前不需要网络写，只出站 HTTPS 通知；
- DPAPI：SYSTEM 用自己的服务 profile；**交互用户作用域**的 DPAPI 秘密（如
  `%LOCALAPPDATA%\arbiter\git-token.dpapi`）服务进程**解不开**（服务也不需要它——那是开发机
  Git 凭据，不是运行时秘密）。

---

## 2. 候选账号类型对比

| 维度 | LocalSystem（当前） | 虚拟账号 `NT SERVICE\TaskArbiterV2` | 专用本地账号（带密码） | gMSA（域） |
|---|---|---|---|---|
| 权限级别 | 机器最高（等同管理员+系统） | 仅授予它的 ACL（最小权限） | 按账号组/ACL（可给管理员组成同权） | 按 ACL（域管理） |
| 密码管理 | 无密码 | 无密码（SCM 管理） | **有密码**，需存 SCM 凭据、受密码策略/过期影响 | AD 自动轮换，无人工密码 |
| 本机适用性 | ✅ 任何机器 | ✅ Win7+（本项目目标平台 OK） | ✅ 任何机器 | ❌ 需域加入（家用机通常不满足） |
| 数据目录 ACL | 已是基线（SYSTEM F） | **需追加该服务 SID 的 F/R ACE**（或改写脚本基线） | 需追加该账号 ACE | 需追加 gMSA SID ACE |
| ProgramData 共享文件 | 服务可写（SYSTEM） | 需给服务 SID 授予目录写（否则 cap/token/pin 落盘失败→降级） | 同左 | 同左 |
| DPAPI（用户作用域） | SYSTEM profile | **独立服务 profile**（需实测） | 该账号 profile（若=交互用户则可复用其 DPAPI） | 服务 profile |
| 网络身份 | 机器账号 | **匿名**（不能访问需要域认证的共享） | 该账号 | 机器账号 |
| 强杀其它用户进程 | ✅ 能 | ❌ 不能（无特权；只能操作自己拥有的进程） | 只有授予 `SeDebugPrivilege` 才能；=交互用户时只能杀同用户进程 | 同左 |
| 备份/更新影响 | 无 | 装/卸载需重新授 ACL；升级服务账号不变则无感 | 密码过期/改密 → 服务起不来（需排障） | AD 侧管理 |
| 事件日志/性能计数 | 可写 | 需 ACL（一般 default ok） | 一般 ok | 一般 ok |
| 故障恢复 | 最稳（SCM 无需密码） | 稳（无密码） | 密码错/过期即启动失败 | 稳（AD 管理） |
| 推荐场景 | 单用户家用机；要求强杀全功能 | 多用户/最小权限优先；可接受强杀降级 | 特殊合规；愿意管密码 | 公司域环境 |

**结论（当前项目定位：单用户家用机 + 强杀是核心功能）**：
- **保持 LocalSystem 是合理的当前选择**；它不是「最佳实践」，而是「功能完整 + 无密码依赖」
  的取舍。残余风险已在 `SECURITY.md` R9 如实列出。
- 如果未来要求最小权限：**优先 `NT SERVICE\TaskArbiterV2` 虚拟账号**（无密码、SCM 管理、
  可精确 ACL），代价是**强杀跨用户进程能力下降**（本机单用户时影响可控：任务进程通常就是
  该交互用户的进程，虚拟账号仍杀不了——需要评估是否改为「以交互用户身份运行服务」）。
- gMSA 只在域环境有意义；家用机不作为选项。sMSA（standalone MSA，Windows Server 2025+ 的非域托管账号）本项目目标平台暂无验证，不列入方案。
- **专用本地账号**是最后手段：密码要存 SCM、过期会炸服务、权限又往往要给回管理员组
  （否则强杀/读数据都受限），收益不明显。

---

## 3. 切换前必须满足的前置条件（全部满足才允许动生产）

1. **用户明确确认**：这是安全姿态/权限模型变更，不是普通升级；需说明强杀能力变化。
2. **非生产演练通过**：在 `<临时目录>` 起隔离实例（临时库/端口/PROGRAMDATA，
   `ARBITER_NOTIFY_DISABLED=1`，见 `docs/TESTING.md`），用目标账号跑通：
   - 服务能启动/停止/重启/开机自启；
   - 数据/日志/备份读写、`/api/health`、审计追加、备份创建/恢复；
   - capability/token/pin 落盘位置可写（`%PROGRAMDATA%\arbiter`）；
   - 桌面端身份链（pin + capability）仍工作；
   - `/api/processes` 上报 + 强杀路径（能杀/不能杀要有结论，不能假设）；
   - 重启后 SCM 自动恢复仍生效。
3. **ACL 迁移脚本就绪**（见 §4）：新账号 SID 对 `<数据目录>`、`backups`、`logs`、
   `<工作目录>\bin`（只读）、`%PROGRAMDATA%\arbiter`（写）精确授权；**不能**放宽回 Users。
4. **回滚脚本就绪**：一条命令恢复 LocalSystem + 恢复 ACL（备份原 ACL）。
5. **DPAPI 复核**：若启用备份加密（T50）等使用 DPAPI 的秘密，确认作用域（机器/服务账号）
   与解密方一致；开发机 Git 凭据（用户作用域）明确不迁移。
6. **文档更新**：`docs/SECURITY.md`（信任边界/残余风险）、`docs/SERVICE.md`（安装参数）、
   本文件（切换记录）。

> 现状：**以上 1–6 均未做**。所以**不切换**，生产保持 LocalSystem。

---

## 4. 切换需要改什么（设计，不实现）

### 4.1 代码/脚本改动点

| 位置 | 改动 | 风险 |
|---|---|---|
| `cmd/arbiter/service.go` | `mgr.Config` 增加可选的 `Username`（+ `Password` 由命令行/交互传入）；虚拟账号传 `NT SERVICE\<服务名>` 且密码留空；新增 `service install -account` | 密码不要出现在进程命令行（`sc.exe config` 的密码会进命令行，同机可见）；优先虚拟账号/gMSA（无密码） |
| `scripts/install-service.ps1` | 新增 `-ServiceAccount` / `-ServicePassword`（SecureString 交互输入）/ `-DryRun`；提权后 `sc.exe config <名> obj= <账号> password= ...` 或调用 exe 的新参数 | 必须校验账号存在、有「作为服务登录」权限；失败要回滚 |
| `scripts/harden-data-acl.ps1` | 接受 `-ServiceSid`/`-ServiceAccount`，把基线从「SYSTEM F + Admins F」扩展为「+ 服务账号 F」；`-VerifyOnly` 同步 | 现有基线/验收口径变了，`check-data-acl.ps1` 要同步；旧部署机升级时会「验证失败」 |
| `scripts/check-data-acl.ps1` | 同上（验收标准参数化） | 别把「服务账号 ACE」误判为违规 |
| `scripts/security-baseline-check.ps1` | 服务账号检查从「必须 LocalSystem=PASS」改为「LocalSystem=PASS；已登记专用账号=PASS/需 ACL 证据；未知=WARN」 | 脚本当前对非 LocalSystem 给 WARN，属保守 |
| `internal/apibase/token_acl_windows.go` | 已按运行身份动态派生（SYSTEM/Admins + 当前进程用户 R），换账号后**理论上**自动适配；需实测 ProgramData 共享文件 3 ACE 规则 | 共享文件仍写 SYSTEM F；换账号后要确认能写 |
| `cmd/desktop` / 部署脚本 | 桌面端身份 pin 与 capability 不依赖服务账号；但 `%PROGRAMDATA%\arbiter` 写权限要确认 | 部署脚本以管理员跑，通常覆盖 |
| 计划任务/包装器 | `wrap-task.ps1` 等以交互用户跑；服务换账号后 `force-kill` 权限变化要复核 | 强杀降级需在 UI/文档说明 |
| 备份/恢复 | T50 若用 DPAPI，需机器作用域或服务账号作用域；否则换账号后解不开 | 先做 T50 再决定 |

### 4.2 命令草图（**未实现，仅设计**）

```powershell
# 1) 目标账号（三选一）
#   A. 虚拟账号（推荐）：NT SERVICE\TaskArbiterV2（SCM 自动管理，无密码）
#   B. 专用本地账号：先 New-LocalUser，再给「作为服务登录」权限
#   C. gMSA（域）：由 AD 管理员创建，本机 sc.exe config 引用

# 2) 预检（只读）：账号存在？当前服务？ACL 现态？
Get-LocalUser -Name '<账号>'            # B 类
Get-Service TaskArbiterV2 | Format-List Name,Status,StartType

# 3) 授 ACL（设计目标；需管理员，先 -DryRun）
#    数据目录/backups/logs + bin 只读 + ProgramData\arbiter 写
icacls '<数据目录>' /grant '<账号>:(OI)(CI)(F)'
icacls '<数据目录>\backups' /grant '<账号>:(OI)(CI)(F)'
icacls '%PROGRAMDATA%\arbiter' /grant '<账号>:(OI)(CI)(F)'

# 4) 切账号（A 类虚拟账号示例；B 类需 password）
sc.exe config TaskArbiterV2 obj= "NT SERVICE\TaskArbiterV2" password= ""
sc.exe sdshow TaskArbiterV2      # 看服务安全描述符（可选）
Restart-Service TaskArbiterV2

# 5) 验收（全部要过）
Invoke-RestMethod http://127.0.0.1:8787/api/health
Get-Content '<工作目录>\logs\service.log' -Tail 50
.\scripts\check-data-acl.ps1            # 用参数化后的新基线
.\scripts\security-baseline-check.ps1

# 6) 回滚
sc.exe config TaskArbiterV2 obj= LocalSystem password= ""
Restart-Service TaskArbiterV2
```

> ⚠️ `sc.exe config ... password=` 会把密码放进进程命令行（同机可见）。B 类账号建议改成
> `New-Service -Credential`/服务控制管理器安全写入，或干脆用虚拟账号/gMSA。

---

## 5. `scripts/install-service.ps1 -ServiceAccount` 设计（本次不实现）

**目标接口**（向后兼容：不带 `-ServiceAccount` 时行为不变，仍 LocalSystem）：

```powershell
# 预览
.\scripts\install-service.ps1 -Addr 127.0.0.1:8787 -ServiceAccount 'NT SERVICE\TaskArbiterV2' -DryRun

# 专用账号（交互输入密码，不落盘、不打印）
.\scripts\install-service.ps1 -ServiceAccount '.\arbiter-svc' -ServicePassword (Read-Host -AsSecureString) -Start
```

**步骤设计（fail-safe 顺序）**：
1. 参数校验：服务名、账号格式（`NT SERVICE\<服务名>` / 域\用户 / .\用户）、-DryRun；
2. 环境预检：管理员？服务已存在？目标账号存在（虚拟账号免检）？
3. ACL 预检：数据/backups/logs/bin/ProgramData 是否已含目标账号 ACE；缺则**先授**（带确认，
   失败即中止，不切账号）；
4. 账号权限：本地账号需要「作为服务登录」（`SeServiceLogonRight`）；用 `secedit` 导出/改
   安全策略并回读校验（不要只写不验）；
5. 切服务账号：优先 `arbiter service install -account ...`（新参数）；否则 `sc.exe config`；
6. 启动 + 验收：`/api/health`、服务日志、`check-data-acl`、`security-baseline-check`；
   任何一步失败 → 自动回滚到 LocalSystem + 恢复 ACL；
7. 输出：改了什么、验证证据、回滚命令；**不自动删除任何备份/旧 ACL 记录**。

**缺口清单（明确未做）**：
- [ ] `cmd/arbiter/service.go` 无账号参数（`mgr.Config.Username` 未使用）
- [ ] `scripts/install-service.ps1` 无 `-ServiceAccount` / `-DryRun`
- [ ] `harden/check-data-acl.ps1` 基线写死「SYSTEM/Admins」，不支持服务 SID 参数化
- [ ] 没有「账号切换」的自动化测试/演练脚本
- [ ] 没有强杀能力在专用账号下的实测结论（T57 验收项「真实任务观测」仍以 LocalSystem 跑）
- [ ] 没有密码过期/轮换策略与 SCM 凭据备份说明
- [ ] `security-baseline-check.ps1` 对非 LocalSystem 只给 WARN（等方案落地后再给判定规则）
- [ ] 回滚脚本未写（依赖手工 `sc.exe config` + ACL 恢复）
- [ ] 未在影子/临时实例演练过
- [ ] 未取得用户确认（**这是硬前提**）

---

## 6. 结论与纪律

- **当前生产：保持 LocalSystem，不做切换**。`SECURITY.md` R9 已把它列为残余风险，不是
  「已解决」。
- 切换（哪怕只是换虚拟账号）**必须**：用户确认 + 临时实例演练 + ACL/DPAPI/强杀三项实测结论 +
  回滚脚本就绪；缺一不可。
- 本文任何命令都**没有**在本机生产执行过；除只读预检外的命令请当作设计稿，执行前先 `-DryRun`
  并备份 ACL（`icacls <目录> /save <文件>`）。

## 2026-12-03 决策

用户明确：单用户家用机，**保持 LocalSystem 现状**，不做专用服务账号迁移。
理由：强杀跨进程/全功能可用、无密码依赖；残余风险已在 docs/SECURITY.md R9 记录并接受。
