# 代码签名（T65）

> **现状：所有产物都未签名**（服务二进制、桌面端、zip、NSIS 安装包）。
> 本文给出证书类型/获取流程、`signtool` 签名与验证命令、CI 集成方案、密钥轮换与吊销，
> 并附 `scripts/verify-signatures.ps1`。**不购买证书、不伪造签名**；是否采购是用户决策。
>
> 相关：`docs/SECURITY.md`（R1 未签名残余风险）、`docs/SECURITY-REVIEW-CHECKLIST.md`
> （发布评审 H 节）、`scripts/package.ps1`（打包）、`cmd/desktop/build/windows/installer/project.nsi`
> （NSIS 安装脚本）。最后更新：2026-12-02（main `6fe68fe`）。

---

## 1. 现状（事实）

| 产物 | 位置 | 签名状态 | 影响 |
|---|---|---|---|
| 服务二进制 | `<工作目录>\bin\arbiter.exe` | **未签名** | 服务以 LocalSystem 运行，来源不可证；替换检测只能靠 ACL/哈希 |
| 桌面端 | `cmd/desktop/build/bin/arbiter.exe` → 安装到 `Program Files\arbiter` | **未签名** | 首次运行 SmartScreen 显示「未知发布者 / Windows 已保护你的电脑」 |
| 便携 zip | `dist\arbiter-<版本>-<commit>-win64.zip` | **未签名**（zip 格式本身不支持 Authenticode） | 分发完整性只能靠 SHA-256/渠道 |
| NSIS 安装包 | `cmd\desktop\build\bin\*installer*.exe` | **未签名** | 安装时 UAC「未知发布者」；企业策略可能直接拦 |
| NSIS 卸载器 | 由安装器在安装时生成 | 未签名 | 可用 NSIS `!uninstfinalize` 在生成时签名（需证书） |

**影响（如实）**：
- **SmartScreen**：无信誉的未签名 exe 首次下载/运行大概率弹「更多信息 → 仍要运行」，用户可能
  被劝退；有 reputation 的也未签名程序仍可能被提示。
- **Defender**：未签名不是「一定被杀」，但会降低信誉分；启发式/行为检测是否拦截无法保证。
- **企业环境**：AppLocker/WDAC/软件限制策略常按「发布者/签名」放行，未签名可能无法安装。
- **完整性**：目前没有密码学手段证明「这个 exe 出自本仓库构建」，只能靠 hash + 发布渠道。
- **不是漏洞**：这是已知缺口（`SECURITY.md` R1），文档与发布说明必须如实写，不许伪称已签名。

**当前验证预期**：`scripts\verify-signatures.ps1` 会 **exit 1（FAIL）**——因为未签名。
这是「如实报告」，不是脚本坏；签名采购落地后应转为 PASS。

---

## 2. 证书类型与获取流程

### 2.1 类型与取舍

| 类型 | 说明 | 私钥形态 | 典型成本（量级） | 适用 |
|---|---|---|---|---|
| **OV**（Organization Validation） | 验证企业/组织主体真实性；个人也可申请但部分 CA 限制 | **必须硬件令牌或云 HSM**（CA/B 2023 起） | 约 $200–400/年 | 通用分发、开源项目 |
| **EV**（Extended Validation） | 更严的主体/法律核验；**SmartScreen 信誉建立通常更快**（但不保证即时） | 硬件令牌/云 HSM | 约 $300–600/年 | 面向普通用户、下载量大 |
| **Azure Trusted Signing** | 微软云签名服务（无硬件令牌，证书由服务托管，按订阅计费） | 云 HSM（私钥不出服务） | 约 $10/月量级 | 已有 Azure 主体、愿走云服务 |
| **自签名证书** | 自己生成 | 任意 | 0 | **仅本地测试**；分发给用户会被当作不可信，禁止用于发布 |

> 成本为量级参考，实际以 CA 报价为准；本文不采购、不推荐具体商家。
> **CA/B Forum 要求**：2023-06 起 OV/EV 代码签名私钥必须存放在 FIPS 140-2 Level 2 的
> 硬件令牌或云 HSM 中（不能只是 `.pfx` 文件）。所以「买证书 = 同时选签名载体」。

### 2.2 获取流程（OV/EV 通用）

1. **确定主体**：企业（营业执照）或个体工商户；个人开发者需看 CA 是否接受个人 OV
   （部分 CA 只签组织，个人可选 Azure Trusted Signing 或特定 CA 的个人证书）。
2. **选 CA 与载体**：DigiCert / Sectigo / SSL.com / GlobalSign 等；选择「硬件 USB 令牌」
   或「云签名（HSM）」；确认支持 `signtool`。
3. **提交验证**：填组织信息、联系人、电话；CA 做电话/邮件/工商信息核验（通常 1–5 个工作日，
   EV 更久）；可能需要回拨公司电话。
4. **签发与安装**：证书装进 USB 令牌（装驱动）或云 HSM 客户端；记录 **证书指纹（SHA-1 与
   SHA-256）**、Subject、有效期。
5. **内部登记**：把证书指纹/有效期/责任人写进发布流程（**私钥和密码永不进仓库/聊天**）。
6. **试签**：用测试构建签一个 exe，按 §3 验证命令确认 `Valid` + 时间戳；再正式启用。

### 2.3 本项目的决策清单（待用户）

- [ ] 是否采购？不采购 → 发布说明继续如实标注「未签名」，`verify-signatures.ps1` 保持 FAIL。
- [ ] 若采购：OV 还是 EV？硬件令牌还是云签名（Azure Trusted Signing/KeyLocker）？
- [ ] 签名主体（个人/组织）与预算。
- [ ] 是否要求**安装包 + 服务二进制 + 桌面端**全部签（建议全签；zip 见 §3.4）。

---

## 3. 签名与验证命令

> 前置：安装 Windows SDK（获得 `signtool.exe`，一般在
> `%ProgramFiles(x86)%\Windows Kits\10\bin\<版本>\x64\signtool.exe`；请用 x64 版本签 x64 产物）。

### 3.1 签名（通用）

```powershell
# A) 证书在「当前用户证书存储」（硬件令牌驱动会把它放进来）
signtool sign /fd SHA256 /sha1 <证书SHA1指纹> `
  /tr http://timestamp.digicert.com /td SHA256 `
  <产物路径>

# B) 证书在机器存储（服务账号/CI）加 /sm
signtool sign /fd SHA256 /sm /sha1 <证书SHA1指纹> `
  /tr http://timestamp.digicert.com /td SHA256 <产物路径>

# C) HSM 密钥容器（云签名客户端/部分令牌）
signtool sign /fd SHA256 /csp "<CSP 名称>" /kc "<密钥容器>" `
  /tr http://timestamp.digicert.com /td SHA256 <产物路径>

# D) Azure Trusted Signing（dlib 模式；以官方文档为准）
signtool sign /fd SHA256 /tr http://timestamp.digicert.com /td SHA256 `
  /dlib "<TrustedSigning dlib 路径>" /dmdf "<metadata.json>" <产物路径>
```

要点：
- `/fd SHA256`：文件摘要算法；`/tr` + `/td SHA256`：RFC3161 时间戳（**必须**，证书过期后
  已签产物仍有效）；
- 时间戳服务器备选：`http://timestamp.digicert.com`、`http://timestamp.sectigo.com`、
  `http://timestamp.globalsign.com/tsa/r6advanced1`；
- 签名顺序：**先签 exe/dll，再打包**；NSIS 安装包在 `makensis` 产物上签；卸载器可用
  NSIS `!uninstfinalize` 在生成时签（需在 `project.nsi` 里加指令）；
- zip：**Authenticode 不支持给 zip 签名**（见 §3.4 替代方案）。

一次性签多个（本项目建议清单）：

```powershell
$targets = @(
  'bin\arbiter.exe',
  'cmd\desktop\build\bin\arbiter.exe',
  'cmd\desktop\build\bin\arbiter-installer.exe'   # 实际名以 *installer*.exe 为准
)
foreach ($f in $targets) {
  if (Test-Path -LiteralPath $f) {
    signtool sign /fd SHA256 /sha1 <指纹> /tr http://timestamp.digicert.com /td SHA256 $f
  }
}
```

### 3.2 验证

```powershell
# signtool：/pa 用默认 Authenticode 策略（Windows 推荐），/all 校验所有签名，/v 详细
signtool verify /pa /v /all <产物路径>

# PowerShell（推荐写进脚本/CI，退出码可判）
$sig = Get-AuthenticodeSignature -LiteralPath <产物路径>
$sig.Status              # 期望 Valid
$sig.SignerCertificate.Subject
$sig.TimeStamperCertificate   # 非空 = 有时间戳
```

判定：
- `Status=Valid` 且时间戳存在 → PASS；
- `Status=NotSigned` → FAIL（当前所有产物的预期结果，直到采购证书）；
- `Status=HashMismatch/NotTrusted/UnknownError` → FAIL（签名坏/证书不受信/文件被改）。

### 3.3 CI 中签名（证书不入库）

**原则**：私钥/证书永不进仓库、不进日志、不进制品；CI 只拿短期凭据或在 HSM 里签。

方案 A（云签名，推荐，无长期密钥）：
- Azure Trusted Signing：GitHub Actions 用 **OIDC 联合凭据**换短期 token，`signtool /dlib`
  调用签名服务；私钥不出云 HSM；仓库只配置订阅/账户/证书 profile 标识。
- DigiCert KeyLocker / SSL.com eSigner 同理（API 凭据放 GitHub Environment secret）。

方案 B（PFX + secret，过渡方案，不推荐长期）：
- 把 PFX 以 base64 存 GitHub Environment secret（受保护环境 + 人工审批 + tag 触发）；
- runner 临时解码到 `%RUNNER_TEMP%`，签名后**立即删除**；日志里禁止打印密码/PFX；
- 缺点：私钥会短暂落到 runner；GitHub 托管 runner 无法插 USB 令牌，所以 OV/EV 硬件令牌
  必须走云签名或自托管 runner（不推荐自托管挂令牌）。

CI 步骤草图（**未接入**，仅为设计）：

```yaml
# .github/workflows/release.yml（设计稿；不属于本任务交付）
- name: sign
  if: startsWith(github.ref, 'refs/tags/')
  shell: pwsh
  run: |
    # 云签名：先 OIDC 登录，再 signtool /dlib；PFX 模式则从 secret 解码到 RUNNER_TEMP
    signtool sign /fd SHA256 /tr http://timestamp.digicert.com /td SHA256 <产物>
- name: verify
  shell: pwsh
  run: |
    .\scripts\verify-signatures.ps1   # 期望 exit 0；失败即断发布
```

> 当前仓库 CI（`.github/workflows/ci.yml`）**没有** release job；接入时间由用户决定。
> 未签名阶段不要在 CI 里把 `verify-signatures.ps1` 当必过门禁（它现在必然 FAIL）。

### 3.4 zip 怎么办

Authenticode **不能签 zip**。可选替代（按推荐顺序）：
1. **优先分发已签名安装包**（NSIS `.exe`），zip 只作为开发者便携包；
2. 为 zip 生成 `SHA256SUMS` 并用**代码签名证书签一个校验文件**（例如把 sums 放进已签名
   安装包/单独签一个 `.ps1` 校验脚本），发布页同时给 hash；
3. 只发 hash + HTTPS 渠道，并在发布说明标注「zip 未签名，请核对 SHA-256」。

`verify-signatures.ps1` 对 zip 的默认行为：**FAIL 并提示**（因为无法证明来源）；
可用 `-SkipZip` 显式跳过并在评审单记录理由。

---

## 4. 密钥轮换与吊销

| 场景 | 动作 |
|---|---|
| 证书即将到期（30–60 天） | 续签/换新证书 → 用新证书重签新版本；**旧版本已有时间戳，不受过期影响** |
| 证书过期后发现旧签名 | 旧签名仍可能被接受（有时间戳），但新构建必须用新证书 |
| 私钥疑似泄露 | ① CA 侧**吊销**（CRL/OCSP 生效）→ ② 重新签发 → ③ 对所有在售/在服产物重签并重发 → ④ 发布安全公告 |
| 硬件令牌丢失/损坏 | 视为私钥泄露：吊销 + 重签；云签名则重置凭据 |
| 例行轮换 | 记录新旧指纹；新旧证书可同时有效一段时间（过渡期双签或新版本起用新证书） |
| 吊销后 | 已分发的二进制**无法撤回**；只能靠新版本 + 公告 + 校验指引 |

**登记表**（采购后填写，本文件只留格式）：

| 证书 | Subject | 指纹(SHA-256) | 有效期 | 载体 | 责任人 | 备注 |
|---|---|---|---|---|---|---|
| （待采购） | — | — | — | — | — | — |

---

## 5. 验证脚本：`scripts/verify-signatures.ps1`

```powershell
# 默认：验证仓库内已知产物（服务二进制/桌面端/NSIS 安装包/dist zip）
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\verify-signatures.ps1

# 指定文件/目录（CI 产物目录）
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\verify-signatures.ps1 `
  -Path .\dist\arbiter-installer.exe, .\bin\arbiter.exe -Json
```

行为：
- 逐文件 `Get-AuthenticodeSignature`；要求 `Valid` **且**有时间戳（`-AllowNoTimestamp` 可放宽）；
- `NotSigned` / 签名无效 → **FAIL**（exit 1）；zip → 默认 FAIL 并给出替代方案（`-SkipZip` 跳过）；
- 文件不存在：显式 `-Path` 指定 → FAIL（无法验证=不通过）；默认扫描且一个产物都没有 → exit 2；
- 只读：不签名、不改文件、不联网（时间戳验证用系统证书链，离线可工作但可能报不受信）。

**当前预期结果**：全部 `NotSigned` → **FAIL，exit 1**。这是 T65 未采购证书的已知状态；
采购并签名后应转 PASS，再考虑接入发布 CI 门禁。

---

## 6. 待办（按顺序）

1. [ ] 用户决策：是否采购、类型、主体、预算（本文不代为决策、不采购）。
2. [ ] 采购后登记证书指纹/有效期/载体/责任人（§4 表）。
3. [ ] 在构建流程里加「签名 → 验证」步骤（先手动，再 CI release job）。
4. [ ] 发布说明模板固定写：已签名产物清单 + 证书 Subject/指纹 + SHA-256；
       未签名阶段如实写「未签名」。
5. [ ] NSIS 卸载器签名（`!uninstfinalize`）评估。
6. [ ] zip 的 `SHA256SUMS` + 签名校验方案落地。
7. [ ] 把 `verify-signatures.ps1` 接进发布门禁（**仅在证书落地后**；现在接会永久红）。
