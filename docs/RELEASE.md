# 发布工程（T69）

> 本文定义 task-arbiter 的版本规则、打包、SBOM、数据库结构迁移/回滚、发布清单与产物命名。
> 相关：`docs/CODE-SIGNING.md`（签名现状）、`docs/SECURITY.md`（残余风险）、
> `docs/DESKTOP.md`（桌面壳与安装）、`CHANGELOG.md`（变更记录）、
> `internal/buildinfo`（版本单一来源）、`internal/store/migrations.go`（迁移框架）。
> 最后更新：2026-12-02（T69）。

---

## 1. 版本规则（语义化版本与 v0.0.1-dev）

采用 [SemVer 2.0.0](https://semver.org/lang/zh-CN/)：`X.Y.Z[-预发布][+构建元数据]`。

| 场景 | 版本号 | 说明 |
|---|---|---|
| 未发布开发构建 | `0.0.1-dev` | 固定值（`internal/buildinfo.DevVersion`）；HEAD 无 tag 时自动使用 |
| 正式发布 | 由 git tag 决定（`vX.Y.Z`） | `scripts/package.ps1` 自动去掉前导 `v`；tag 同时是版本证据 |
| 预发布 | `X.Y.Z-rc.1` | 只有在 tag 上也这么写时才生效 |

规则（实现见 `internal/buildinfo`，T71 提供基座、T69 补齐发布链路）：

1. **单一来源**：`internal/buildinfo.Version/Commit/BuildTime` 是唯一来源；
   `buildinfo.Version` 的默认值写成常量引用 `core.Version`（`= 0.0.1-dev`），
   这样 `-ldflags -X` 才能覆盖（`-X` 只对常量初始化表达式生效，有构建测试兜底）。
   `core.Version` 是默认版本常量，不是 buildinfo 的别名。
2. **默认值不是发布版本**：`Version` 默认等于 `core.Version == buildinfo.DevVersion`
   （`0.0.1-dev`）；正式版本只能由 `-ldflags -X` 注入（`scripts/package.ps1` 在构建前
   自验注入可读）。
3. **tag 规则**：发布 tag 必须形如 `vX.Y.Z`（可带预发布）；`HEAD` 上的合法 tag 即发布版本。
   本仓库当前没有 tag（T69 不创建 tag、不发布）。
4. **格式校验**：`buildinfo.ValidateVersion` 要求三段数字、数字段无前导零、
   预发布/构建元数据只含 `[0-9A-Za-z.-]`。脚本侧用等价的 `Test-SemverString`。
5. **文件名安全**：版本号含 `+` 构建元数据时，产物文件名把 `+` 换成 `-`（展示版本不变）。

注入链路：

```powershell
# scripts/package.ps1 内部实际执行（等价）
$ldflags = Get-GoLdflags   # -X <module>/internal/buildinfo.Version=... -X ...Commit=... -X ...BuildTime=...
go build -ldflags $ldflags -o <临时>\arbiter.exe ./cmd/arbiter
<临时>\arbiter.exe version -json   # 自验：version/commit 必须等于期望值
wails build -s -ldflags $ldflags
```

命令输出（`version` 默认单行是 T71 既有契约，不要加行；细节用 `-json`）：

```text
$ arbiter version
task-arbiter 0.0.1-dev

$ arbiter version -json
{
  "version": "0.0.1-dev",
  "commit": "abc1234",
  "buildTime": "2026-12-02T12:00:00Z",
  "dev": true
}
```

`arbiter status -json` 的 `build` 段与 `GET /api/metrics` / `GET /api/health` 同样来自
`buildinfo.Snapshot()`（T71）。

### 1.1 两个 schemaVersion（别混淆）

| 名称 | 位置 | 值 | 用途 |
|---|---|---|---|
| `core.StateVersion` | `/api/state.schemaVersion` | **1（冻结）** | v1 API 契约，A/B 对拍要求不变 |
| `store.SchemaVersion` | SQLite `meta.schemaVersion` | 当前 2 | 库结构版本，迁移框架目标版本 |

`arbiter verify` 报告的 `schemaVersion` 是**库结构版本**；校验旧版本库用
`verify -expect-schema <n>`。

---

## 2. 打包

入口：`scripts\package.ps1`（可选 `-Nsis` 生成安装包）。

流程：

1. 跑 `scripts\check-hardcodes.ps1`（写死路径门禁，`-SkipHardcodeCheck` 可跳过）；
2. 检查运行目录 ACL（未收紧只告警，不阻断打包，见脚本头部）；
3. 版本 = `Get-RepoVersion`（HEAD tag 或 `0.0.1-dev`），commit = git 短 sha，BuildTime = UTC；
4. **构建前自验**：用同一串 `-ldflags` 构建 CLI 并跑 `version -json`，断言 version/commit；
5. `wails build -s -ldflags <注入>` 构建桌面端；
6. 组装 zip + README.txt，写 `<zip>.sha256`；
7. 可选 NSIS（同样注入 `-ldflags`）。

产物命名与哈希：

```text
dist\arbiter-<version>-<commit>-win64.zip
dist\arbiter-<version>-<commit>-win64.zip.sha256   # 内容：<sha256>  <文件名>（sha256sum 格式）
dist\README.txt                                    # 最近一次打包的说明副本
```

校验：

```powershell
$zip = Get-ChildItem dist\*.zip | Sort-Object LastWriteTime -Descending | Select-Object -First 1
(Get-FileHash $zip.FullName -Algorithm SHA256).Hash.ToLowerInvariant()
Get-Content ($zip.FullName + '.sha256')
```

已知限制：`wails build` 缺 `makensis` 时会 warning 且退出码 0；脚本会先查注册表再回退
常见安装目录，找不到会明确提示跳过 NSIS（见 `docs/DESKTOP.md`）。

---

## 3. 生成 release notes

入口：`scripts\release-notes.ps1`。

```powershell
.\scripts\release-notes.ps1                              # 上一个 tag..HEAD；无 tag 则全历史
.\scripts\release-notes.ps1 -Since v0.0.1                  # 指定起点
.\scripts\release-notes.ps1 -Out dist\release-notes.md
```

- 按 Conventional Commits 前缀分类（feat→新增、fix→修复、docs→文档、refactor→重构、
  test→测试、build/ci→构建与 CI、perf→性能、security→安全，其余→其它）；
- 合并提交默认只出现在「合并记录」，不混入功能分类（`-IncludeMerges` 可纳入分类）；
- 输出 Markdown（UTF-8 无 BOM），头部记录版本/分支/范围/提交数/生成时间/命令；
- PS 5.1 默认按 GBK 解码 git 输出，脚本已切 UTF-8 控制台解码，中文提交信息不会乱码。

---

## 4. SBOM

入口：`scripts\gen-sbom.ps1` → `dist\sbom.json`（`-Out` 可改）。

- 格式：**CycloneDX 1.5 JSON**（`bomFormat=CycloneDX`），含 `metadata.component`、
  `components`（每个 Go module 一个 library）、`dependencies`；
- 依赖清单：`go mod edit -json`（**离线**解析 `go.mod` 的 Require/Replace），
  不用 `go list -m all`（它会为整张模块图联网拉 `.info`，离线必失败）；
- 许可证：按 `<GOMODCACHE>\<模块>@<版本>` 路径读 `LICENSE*` 文本做启发式识别
  （MIT/Apache-2.0/BSD-2/BSD-3/ISC/MPL-2.0/Unlicense/0BSD/GPL/LGPL/AGPL/CC-BY）；
  读不到文件或识别不出 → `license.name = "unknown"`，并在 `metadata.properties` 里统计数量；
- `serialNumber` 由组件 purl 排序后 SHA-256 派生（同样依赖生成同样 serial，便于复现）；
- 不包含 Go 标准库组件（`metadata.properties.task-arbiter:goVersion` 记录 go 版本）。

```powershell
.\scripts\gen-sbom.ps1
.\scripts\gen-sbom.ps1 -Out dist\sbom.json
```

已知限制：module cache 未下载的模块许可证为 unknown（版本仍准确）；双许可模块只按
文本命中记第一个（如 Apache+MIT 记 Apache-2.0），发布评审可人工复核。

---

## 5. 数据库结构迁移与回滚

### 5.1 框架

`internal/store/migrations.go`：

- `baselineSchema`（v1 全部表，`CREATE TABLE IF NOT EXISTS`，每次 Open 幂等执行）；
- `migrations`：版本 N-1 → N 的显式步骤（`Up`/可选 `Down`），当前 `v1 → v2` 加查询索引；
- `Open` 流程：PRAGMA（事务外）→ 基线建表 + 版本补 1（事务）→ 逐版本迁移（**每步单独事务**）
  → T51 审计链数据迁移（一次性闸门，仍由 `audit_chain.go` 负责）；
- 安全语义：
  - 已处于目标版本 → noop（不写库、不备份）；
  - 迁移前 `VACUUM INTO` 一致性快照 `<db>.bak-v<from>-to-v<to>-<UTC 时间戳>`，
    **备份失败即中止，不改任何结构**；
  - 某步失败 → 该步事务回滚，`meta.schemaVersion` 保持上一版本，进程报错退出；
  - 库内版本高于程序支持版本 → 拒绝打开（防止旧程序覆盖新结构）；
  - 有数据或降级时一定备份；全新空库从 v1 升 v2 不产空备份文件。
- 降级（`Down`）只撤结构变更，不负责恢复数据；数据回退用变更前快照。

与既有能力的兼容：T51 哈希链（`events` 补列/补链不变）、T84 `verify`（新增
`-expect-schema`，默认仍期望当前版本）、备份/恢复（表清单不变）。

### 5.2 命令行

```powershell
arbiter migrate -list                      # 列出迁移表（版本/名称/是否支持降级）
arbiter migrate -db data\arbiter.db -dry-run   # 只看当前版本与计划，不写库
arbiter migrate -db data\arbiter.db -to 2      # 升级到 v2（默认目标=当前版本）
arbiter migrate -db data\arbiter.db -to 1      # 降级到 v1（走 Down，先备份）
arbiter migrate ... -json                      # 机器可读报告（from/to/steps/backup/noop）
arbiter verify -db data\arbiter.db -expect-schema 1   # 校验旧版本库（只读）
```

退出码：0 成功/无需迁移；1 迁移失败；2 参数错误（`migrate`）/ 校验不通过（`verify`）。

### 5.3 升级/降级演练

入口：`scripts\schema-migration-drill.ps1`（**只允许临时目录**）。

```powershell
.\scripts\schema-migration-drill.ps1            # 默认 %TEMP%\arbiter-mig-drill-<随机>，跑完删除
.\scripts\schema-migration-drill.ps1 -Keep      # 保留目录排查
.\scripts\schema-migration-drill.ps1 -SkipBuild # 用已构建的 bin\arbiter.exe
```

演练步骤（全部真跑真实二进制的 `migrate`/`verify`/`import`）：

1. `migrate -to <前一个版本>` 构造 v(N-1) 旧库样本 → `verify -expect-schema v(N-1)`；
2. 用 v1 `state.json` 导入一条任务数据（落库到 vN）→ `verify` 确认 `tasks=1`；
3. 降级 vN → v(N-1)：检查 `down` 步骤、备份文件存在、`verify -expect-schema v(N-1)` 且数据保留；
4. 重新升级 v(N-1) → vN：备份存在、`verify` 通过且数据保留；
5. 再迁移一次确认幂等（`noop`）。

Go 单测（`internal/store/migrations_test.go`）覆盖：新库直达当前版本、v1 SQL 夹具升级
（数据逐项保留、T51 补链、索引存在）、幂等、降级+再升级、迁移失败回滚（版本不变、索引
不建、备份保留）、未来版本库拒绝打开、`Save` 不篡改库版本、迁移计划连号。

---

## 6. 发布清单

入口：`scripts\release-checklist.ps1`（**只读**，不构建、不写文件、不发布）。

```powershell
.\scripts\release-checklist.ps1            # 日常检查（WARN 不阻断）
.\scripts\release-checklist.ps1 -Strict    # 发布门禁：WARN 也算不通过
.\scripts\release-checklist.ps1 -Json      # 机器可读（checks/summary/verdict）
.\scripts\release-checklist.ps1 -AllowUnsigned -SkipCi   # 未签名阶段/离线环境
```

7 项检查与判定：

| id | 检查 | PASS | WARN | FAIL |
|---|---|---|---|---|
| `worktree` | 干净工作树 | 无未提交改动 | 有改动（发布须干净树） | — |
| `ci` | CI green | 最新 run 成功且对应 HEAD | 未装 gh/未登录/运行中/不是当前 HEAD | 最新 run 失败 |
| `version` | 版本一致 | 合法 semver + `wails.json productVersion` 核心一致 + tag 规则 | 发布版无 tag | 版本非法 / productVersion 不一致 / tag 不匹配 |
| `changelog` | CHANGELOG 有记录 | 顶部条目匹配当前版本（开发版接受 `Unreleased`） | — | 文件缺失/无条目/不匹配 |
| `signature` | 签名状态 | 全部产物签名有效且含时间戳 | 未签名但 `-AllowUnsigned` | 未签名/签名无效（默认） |
| `artifacts` | 产物哈希 | 最新 zip 的 `.sha256` 与实际哈希一致 | dist 无 zip | 缺 `.sha256` 或哈希不一致 |
| `sbom` | SBOM 存在 | CycloneDX 且 components>0 | 未生成，或含 unknown 许可证 | 非 JSON/非 CycloneDX/无 components |

退出码：0 无 FAIL；1 有 FAIL；2 不在 git 工作树。

---

## 7. 发布流程（建议顺序）

1. 确认目标版本：HEAD 打 `vX.Y.Z` tag（发布动作；T69 不创建 tag）；
2. `CHANGELOG.md` 增加该版本条目；`cmd/desktop/wails.json` 的 `info.productVersion`
   同步为 `X.Y.Z`；
3. 跑全量门禁：gofmt / build / vet / `go test -p 1 -count=1 ./...` / A/B 对拍 /
   前端测试 / UI harness / `check-bom.ps1` / `check-hardcodes.ps1`；
4. `scripts\gen-sbom.ps1` 生成 `dist\sbom.json`；
5. `scripts\package.ps1 [-Nsis]` 打包（含版本注入自验 + SHA256）；
6. 签名（证书到位后，见 `docs/CODE-SIGNING.md`）→ `scripts\verify-signatures.ps1`；
7. `scripts\release-notes.ps1 -Out dist\release-notes.md` 生成发布说明；
8. `scripts\release-checklist.ps1 -Strict` 全部 PASS（未签名阶段用
   `-AllowUnsigned` 时须在发布记录里写明未签名风险）；
9. 分发 zip + sha256 + SBOM + release notes；**发布渠道动作不进本仓库脚本**。

---

## 8. 已知缺口与禁止事项

已知缺口（如实）：

- **产物未签名**（T65 未采购证书）：`verify-signatures.ps1` 预期 FAIL；发布清单默认
  也判 FAIL，只有显式 `-AllowUnsigned` 降级为 WARN。签名不是"待补的通过项"，
  是用户决策项，见 `docs/CODE-SIGNING.md`。
- 仓库当前**没有 git tag**，版本恒为 `0.0.1-dev`；CI 结果需要 `gh` CLI 才能自动核对
  （未安装时清单记 WARN）。
- SBOM 许可证识别是文本启发式，module cache 未命中时为 `unknown`；双许可只记一个。
- 降级只撤结构，不恢复数据；跨版本回滚依赖变更前快照。

禁止事项（T69 范围）：

- 不创建 git tag、不推送 release、不执行发布渠道动作；
- 不在仓库里写死本机绝对路径（`check-hardcodes.ps1` 门禁）；
- 不重建生产 `bin\arbiter.exe`、不碰生产库/服务（发布检查与演练全部只读或临时目录）；
- 不把 `-SkipHardcodeCheck`、`-AllowUnsigned`、`-SkipCi` 当默认发布参数。

## 首版发行排除 NSIS（2026-12-18，R2-01 / R3-V1 A1）

- **首版只分发便携 zip**；不包含 NSIS 安装器（其卸载 `RMDir /r $INSTDIR` 递归清理存在 P0 条件风险，实际入口/哨兵保留待隔离 VM 验收）。
- `scripts/package.ps1 -Nsis` 必须同时显式 `-AllowNsis`，否则直接拒绝（exit 1）；`-AllowNsis` 仅留给未来/另行验收，不属于首版发行。
- `scripts/release-checklist.ps1` 的 `nsis-excluded` 检查：`dist` 出现 `*installer*.exe` → FAIL；仓库中历史 `cmd\desktop\build\bin\arbiter-amd64-installer.exe` 存在 → WARN（**不得随首版发行**，保留为历史构建产物）。
- 隔离 VM 的安装→无关哨兵→卸载保留验证仍是 R2-01 的待补证项；本排除不宣称 R2-01 已通过。

## 首版首启（R3-V3 C17，2026-12-18）

- **首版定位：服务 + 桌面客户端**，不承诺“双击桌面自动建库”的便携模式。包内 `README.txt` 已统一改写：先按 `docs/DEPLOY-RUNBOOK.md` / `scripts/deploy.ps1` 安装启动服务（由服务建库、默认容量与迁移），再启动桌面端；无服务且本地库不存在时桌面端会退出（避免静默建空库/绕开单写者）。
- **便携本地模式（可选）**：`arbiter.exe -allow-local-write` 首次会建本地库并播种默认容量 `cpu=2,gpu=0,foreground=1,network=1`（与 serve 同一 `EnsureDefaultResources`）；本地可写需带该开关，同一时间仅一个写者。默认只读回退仍不建库。
- **旧档导入**：`import` 缺 `resources` 字段（或 null）→ 视为未配置，首启播种默认容量；显式 `{}` / 显式零 → 保持已配置、不回填。
- 首版仍只分发便携 zip，排除 NSIS（见上节）。
