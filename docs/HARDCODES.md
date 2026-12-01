# 写死路径审计与防回归（HARDCODE-OK）

> 规则来源：`AGENTS.md` §3「代码/脚本禁止写死本机绝对路径」。
> 本文记录审计结果、白名单机制、检查脚本用法和允许的例外。
> 检查脚本：`scripts/check-hardcodes.ps1`；打包门禁：`scripts/package.ps1`（失败即中止）。

## 1. 为什么要有这道门禁

写死盘符路径、用户名、机器名，会在换机器 / 换安装目录 / 发布给别人时直接崩，
也会把个人用户名带进产物和日志。正确做法是**推导**：

- PowerShell：`$PSScriptRoot` / `$env:...` / 注册表 / `[Environment]::GetFolderPath()` / `Resolve-Path`
- Python：`__file__` / `os.environ` / `pathlib.Path.home()`
- Go：`os.Executable()` / `os.UserConfigDir()` / `os.Getenv()` / Known Folder API

## 2. 审计表（2026-12-01）

| # | 位置 | 类型 | 处理 | 备注 |
|---|---|---|---|---|
| 1 | `scripts/check-hardcodes.ps1` | 新增 | 防回归检查脚本 | UTF-8 BOM、PS5.1；默认跳过 `*_test.go` |
| 2 | `scripts/ab_compare.py` `V1_ROOT` | v1 仓库根 | `ARBITER_V1_DIR` → 候选目录（标注 HARDCODE-OK）→ 报错 | 候选：`D:\AI\task-arbiter`、`C:\AI\task-arbiter`、`~/task-arbiter` |
| 3 | `scripts/ab_compare.py` `V2_EXE` | v2 二进制 | `ARBITER_V2_EXE` → `Path(__file__).parent.parent/bin/arbiter.exe` | 不再依赖 `E:\task-arbiter-v2` |
| 4 | `cmd/desktop/main.go` 空库提示 | 提示文案 | 改占位符 `ARBITER_DB=<生产数据目录>\arbiter.db` | 不再写死 `E:\task-arbiter-v2` |
| 5 | `cmd/arbiter/service.go` 服务描述 | 服务描述 | 改中性文案「任务占用调度器（v2）」 | 不再引用 v1 盘符路径 |
| 6 | `cmd/arbiter/service.go` 注释 | 说明注释 | `C:\Windows\System32` → `%SystemRoot%\System32` | 只是解释，仍按可推导写法 |
| 7 | `scripts/overnight-digest.ps1` `$deferred` | v1 数据目录 | `Join-Path (Get-V1Dir) 'deferred'` | 环境变量 `ARBITER_V1_DIR` 优先 |
| 8 | `scripts/ArbiterTools.psm1` v1 候选目录 | v1 仓库根 | 保留候选 + 行内 `HARDCODE-OK` | `ARBITER_V1_DIR` 仍最高优先 |
| 9 | `scripts/ArbiterTools.psm1` 端口候选 | 端口 | 加宽到 `8780..8850`，并先读服务公布地址 | 与 Go `discover.go` 的探测范围一致 |
| 10 | `scripts/package.ps1` NSIS 目录 | 工具安装位置 | 先查注册表 `HKLM:\...\Uninstall\NSIS` 的 `InstallLocation`，再回退常见目录（`HARDCODE-OK`） | 不要求 `makensis` 在 PATH |
| 11 | `scripts/package.ps1` README/提示文案 | 文档示例（打包产物内） | 改 `<v1 数据目录>` 占位符 / 中性文案 | |
| 12 | `scripts/calibrate-durations.ps1`、`scripts/migrate.ps1` 注释示例 | 文档示例 | 改 `<v1 目录>` 占位符 | 只出现在帮助注释，不影响执行 |
| 13 | v1 `wrap-task.ps1` `$root` | v1 根目录 | `$root = $PSScriptRoot` | 脚本就在 v1 根目录下 |
| 14 | v1 `wrap-task.ps1` `-BaseUrl` 默认值 | 服务地址 | 显式参数 → `ARBITER_URL` → 服务公布文件（PROGRAMDATA/LOCALAPPDATA）→ `127.0.0.1:8787`（`HARDCODE-OK`） | 新增函数 `Resolve-ArbiterBaseUrl` |
| 15 | v1 `wrap-task.ps1` 延期记录的 `rerun` | 重跑命令 | 用 `$PSCommandPath` 拼 | 换目录也能重跑 |
| 16 | v1 `arbiter-executor.ps1` `$root` / `_vram.ps1` | v1 根 / 外部工具 | `$PSScriptRoot` / `ARBITER_VRAM_SCRIPT` → 本机默认（`HARDCODE-OK`） | 找不到恢复脚本时记 WARN 并退出 0（不再空跑失败） |
| 17 | v1 `arbiter-health.ps1`、`restore-state.ps1`、`resume-deferred.ps1`、`stop-arbiter.ps1` | v1 根目录 | `$root = $PSScriptRoot` | 注释里的示例路径同步改占位符 |
| 18 | v1 `start-arbiter.ps1` `$root` / `$py` | v1 根 / Python | `$PSScriptRoot` / `ARBITER_PYTHON` → DSH 运行时 → 常见 Python 安装 → PATH（排除 WindowsApps 别名；本机运行时路径标 `HARDCODE-OK`） | `server.py` 只用标准库 |
| 19 | v1 `_debt.ps1` `DebtLog` | v1 日志 | `Join-Path $PSScriptRoot 'logs\debt.log'` | |
| 20 | v1 `wire-signin-evening.ps1` wrap/target/backup/powershell.exe | v1 根 / 外部脚本 / 系统目录 | `$PSScriptRoot` / `ARBITER_SIGNIN_TARGET`（默认标 `HARDCODE-OK`）/ `$env:SystemRoot` | |
| 21 | v1 `_guard.ps1` 注释示例 | 文档示例 | `'<可执行文件路径>'` | |
| 22 | `cmd/desktop/build/windows/installer/project.nsi` UI 示例 | 安装器界面文案 | 进 `scripts/hardcodes-allowlist.txt` | 给用户看的「可写目录」示例，不是执行路径 |

扫描基线：仓库默认口径 **19 处未白名单命中 → 0 处**（另有 7 处白名单跳过；`*_test.go` 测试夹具按例外默认不纳扫）。

## 3. 检查脚本用法

```powershell
# 逐条列出命中（默认扫描仓库；默认豁免 *_test.go 测试夹具）
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\check-hardcodes.ps1

# 只给汇总
.\scripts\check-hardcodes.ps1 -Quiet

# 连 Go 测试夹具一起扫（用于审计「夹具确实都在例外里」）
.\scripts\check-hardcodes.ps1 -IncludeTests

# 扫别的目录（如 v1 目录）
.\scripts\check-hardcodes.ps1 -Root 'D:\AI\task-arbiter'
```

- 扫描文件：`.go` / `.ps1` / `.psm1` / `.psd1` / `.py` / `.nsi` / `.nsh` / `.json`
- 排除目录：`.git`、`dist`、`node_modules`、`frontend\wailsjs`、`cmd\desktop\build\bin`
- 排除文件：`*.test.js`（前端测试可含示例）；`*_test.go`（测试夹具，默认豁免）
- 检测规则：
  - R1 盘符绝对路径 `[A-Za-z]:\`（排除 `HKLM:\`、`HKCU:\` 这类注册表盘符）
  - R2 用户名 `C:\Users\<名字>`、`/Users/<名字>`
  - R3 机器名 `LAPTOP-XXXX`
- 输出：`文件:行号  [规则] 匹配内容`；末尾汇总 `共 N 处…`
- 退出码：`0` 无未白名单命中；`1` 有命中（或扫描根目录不存在）

打包门禁：`scripts/package.ps1` 在打包前调用本脚本，**有命中直接 FAIL 中止**；
临时跳过用 `.\scripts\package.ps1 -SkipHardcodeCheck`（不建议，只用于紧急发版）。

## 4. 白名单规则

优先用**行内白名单**：写死项所在行末尾加 `HARDCODE-OK`（任意注释形式，大小写不敏感），该行即被跳过。

```powershell
$candidates += 'D:\AI\task-arbiter'  # HARDCODE-OK: v1 候选目录，可用 ARBITER_V1_DIR 覆盖
```

```python
candidates = [pathlib.Path(r"D:\AI\task-arbiter")]  # HARDCODE-OK: v1 候选目录，可用 ARBITER_V1_DIR 覆盖
```

```go
// HARDCODE-OK: 测试夹具示例路径
```

行内加不了注释时（如 NSIS 字符串、被生成的脚本），写进 `scripts/hardcodes-allowlist.txt`：
每行一个正则（`#` 开头是注释，空行忽略，大小写不敏感），命中整行即跳过。
**每一条都要写清为什么可以例外**，并在本文件审计表登记。

## 5. 允许的例外

1. **测试夹具**：`*_test.go` 里的路径只是构造输入，可替换、不参与生产运行。
   检查器默认不纳扫；用 `-IncludeTests` 可强制审计。
2. **文档示例**：`docs/*.md`、README、脚本帮助注释里的示例——给读者看的格式说明，
   不参与执行；能用占位符的尽量用占位符（`<v1 目录>`、`<生产数据目录>`）。
3. **安装器 UI 文案**：给用户看的「可写目录」示例（`project.nsi`），走 allowlist。
4. **系统常量 / 内置值**：`%SystemRoot%` 展开后的系统目录、内置 SID、固定端口号
   `http://127.0.0.1:8787`、协议名等——这些不是「本机个人路径」，不需要白名单。
5. **显式覆盖参数**：环境变量（`ARBITER_V1_DIR` / `ARBITER_V2_EXE` / `ARBITER_VRAM_SCRIPT` /
   `ARBITER_SIGNIN_TARGET` / `ARBITER_PYTHON` / `ARBITER_URL`）比写死值优先，
   写死值只作为本机默认兜底且必须带 `HARDCODE-OK`。

## 6. 新增代码时怎么自证

```powershell
# 1) 仓库检查（应 exit 0）
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\check-hardcodes.ps1
# 2) PowerShell 脚本 BOM + 语法
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\check-bom.ps1
# 3) 打包前门禁会再自动跑一次
```

如果确实必须写死本机路径：先问「能不能推导」，不能推导再按第 4 节加白名单，
并在第 2 节审计表补一行——**白名单是留痕，不是免检**。
