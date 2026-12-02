# 测试

> 目标不是"跑出绿条"，而是**能证明 v2 与 v1 行为一致**。

## 三层

| 层 | 位置 | 跑法 | 作用 |
|---|---|---|---|
| 单元 | `internal/core/*_test.go` | `go test ./internal/core` | 时间块、租约、准入、优先级——纯函数，无 I/O |
| 单元 | `internal/ics/*_test.go` | `go test ./internal/ics` | RFC 5545 转义/折行/UTC/跨天（T25） |
| 单元 | `internal/schedule/*_test.go` | `go test ./internal/schedule` | 排期建议：置信度/空闲窗/只读（T25） |
| 集成 | `internal/store/*_test.go` | `go test ./internal/store` | SQLite 往返、v1 导入、并发丢更新 |
| 处理器 | `internal/api/*_test.go` | `go test ./internal/api` | 真实 HTTP handler（httptest）+ 临时库 |
| 外壳 | `cmd/desktop/app_test.go` | `go test ./cmd/desktop` | Wails 绑定的薄封装（不启动窗口） |
| 行为对拍 | `scripts/ab_compare.py` | `python scripts/ab_compare.py` | **v1 对 v2**，同一操作序列比状态码与字段 |
| 令牌兼容冒烟 | `scripts/smoke-debt-compat.ps1` | `powershell -File scripts\smoke-debt-compat.ps1` | 真二进制 + 临时库 + 随机端口，模拟 `_debt.ps1` / `arbiter-executor.ps1` 的读法（T82） |
| 前端纯函数 | `cmd/desktop/frontend/*.test.js` | `node cmd\desktop\frontend\<名>.test.js` | vm 抽成品源码里的纯函数；源码结构断言 |
| PWA 端到端 | `cmd/desktop/frontend/pwa.test.js` | `node cmd\desktop\frontend\pwa.test.js` | 本地 HTTP 源 + headless Edge：SW 接管/离线壳/API 零缓存 |
| 无感 GUI | `cmd/desktop/frontend/tools/run-scenarios.mjs` | `scripts\ui-headless-test.ps1` | headless Edge + stub Wails 桥，20 个场景 |

## 常用命令

```powershell
go test -p 1 ./...                 # 全量（低并发，避免和夜间任务抢）
go test -p 1 -count=1 ./...        # 不走缓存
go test -v -p 1 ./... | Select-String '^--- PASS' | Measure-Object   # 数测试函数
python scripts/ab_compare.py       # 行为对拍（v2 用 -probe fake，排除真实 GPU 干扰）
powershell -File scripts\smoke-debt-compat.ps1   # 令牌兼容冒烟（临时库+随机端口，跑完自清理）
```

## 行为对拍（最重要）

`ab_compare.py` 起两个实例：

- **v1**：进程内导入 `D:\AI\task-arbiter\server.py`，临时 state + 随机端口，探针被 monkeypatch 成固定值
- **v2**：临时 SQLite + `serve -probe fake`

对同一操作序列比较 (状态码, 稳定字段)，当前 **49 步**（T82 起令牌端点逐字段比对，并单独断言 v2 字段不被删）。

为什么必须这么测：**文档和源码会不一致**。今夜靠它抓到：

1. `POST /api/calendar` 响应字段是 `label` 而不是 v1 的 `title`
2. 保留时段其实拦**所有**非 manual/非签到任务（不只是前台）
3. `release` 是同幂等的（没租约也 200）
4. 未批准时申请返回的 `error` 是字符串 `not approved`，不是 `bad_code`
5. 销账后没释放还原租约（v1 会释放）

这些用单元测试和手点都发现不了。

## 已知缺口

| 缺口 | 影响 | 计划 |
|---|---|---|
| 没开 `-race` | **本机跑不了**：Windows 的 race detector 需要 cgo，而本机 `CGO_ENABLED=0`、没有 gcc/clang | 只能在 CI（Linux runner）或装了 MinGW 的机器上跑：`CGO_ENABLED=1 go test -race -p 1 ./...` |
| fuzz 只覆盖解析层 | `FuzzParseClock` / `FuzzWeekSet` / `FuzzBlockActiveAt` 各跑 8 秒无 panic；业务逻辑仍靠表驱动 | 可加 `FuzzAdmit`（需构造 ProbeResult） |
| `internal/adapters` 只测解析 | 探针本身依赖真实硬件 | 采样逻辑抽出来才能测 |
| 桌面 UI 无自动化测试 | 用 agent-desktop 手工点过批准/释放/删除 | 至少保住绑定层测试 |
| `ab_compare.py` 没进 CI | 需要 v1 的 Python 环境 | 手动跑 |

## fuzz

```powershell
go test -run '^$' -fuzz '^FuzzParseClock$' -fuzztime 8s ./internal/core
```

三个 fuzzer 的目标都是「**任何输入都不能 panic**」：

- `FuzzParseClock`：时间串解析
- `FuzzWeekSet`：周次（数组 / 字符串 / null 三种 JSON 形状）
- `FuzzBlockActiveAt`：块判定（含跨零点与 `24:00`）
- `FuzzStateFromLegacy`（store）：v1 `state.json` 导入——坏 JSON、错类型的时间戳、乱结构都只允许"报错"，不允许 panic
- `FuzzAdmit`（core）：准入判定——随机 kind/需求/探针状态；断言两条不变式
  （放行必无原因、拒绝必有原因），以及「探针降级时需 gpu 的任务必须被拒」

## CI

`.github/workflows/ci.yml` 已写好但**未入库**：推它需要 GitHub token 的 `workflow` scope，
当前 token 没有，push 会被拒。等补权限后 `git add -f` 收编。

在那之前，提交前手动跑：

```powershell
go vet ./...; go test -p 1 -count=1 ./...
```

## 前端算逻辑测试（无 npm、无浏览器）

桌面壳的拖拽/配色是纯算术 + DOM 事件。算术部分抽出来单独测，不用起 GUI：

```powershell
& 'C:\Users\wangzimu\.dsh\dsh-runtimes\dsh-primary-runtime\dependencies\node\bin\node.exe' cmd\desktop\frontend\calmath.test.js
# 期望：PASS=36 FAIL=0 → RESULT=OK
```

做法：脚本**直接读 `cmd/desktop/frontend/dist/index.html`**，把 `<script>` 里
「`const DAYS` … `// ---------- 骨架`」这段源码切出来，丢进 `vm` 沙箱求值，再断言
`toMin/toHHMM/snapTo/clamp/styleFor/mixWhite` 以及拖动/拉边的换算结果。

这样测的是**成品源码本身**，不是抄一份副本；一旦有人改了吸附粒度、边界（23:55）或配色混白比例，测试会直接红。
局限：只覆盖纯函数，**DOM 事件绑定与 pointer 交互仍要真机点**（见 `docs/DESKTOP.md` §9.4 的手法）。

现有前端测试（全部 `node <文件名>`，无 npm 依赖）：

`agenda / audit / backup / calmath / foreign / i18n / metrics / notify / onboarding / popover / presets / priority / schedule / theme / ui`，
外加 T25 的 `pwa.test.js`（含 headless Edge 端到端）。一键全跑：

```powershell
$node = '<DSH 内置 node.exe>'
Get-ChildItem cmd\desktop\frontend\*.test.js | ForEach-Object { & $node $_.FullName; if ($LASTEXITCODE -ne 0) { throw "$($_.Name) 失败" } }
```

## 移动 / PWA / ICS / 排期建议（T25）

```powershell
# Go：ICS 文本构建、排期建议纯逻辑、/api/ics 令牌门禁、两个新端点、桌面绑定
go test -p 1 -count=1 ./internal/ics ./internal/schedule ./internal/apibase ./internal/api ./cmd/desktop

# 前端：manifest/图标/SW 接线/响应式 + 真浏览器端到端（SW 激活与接管、断网壳、
# /api 与带 token 的请求不进 Cache Storage、缓存体无敏感内容）
node cmd\desktop\frontend\pwa.test.js
# 期望：pwa.test.js: 62 passed, 0 failed → RESULT=OK

# 前端：排期/订阅纯函数 + 面板接线 + i18n 成对
node cmd\desktop\frontend\schedule.test.js
# 期望：schedule.test.js: 45 passed, 0 failed → RESULT=OK

# 无感 GUI：移动端布局 + ICS 订阅地址
powershell -NoProfile -ExecutionPolicy Bypass -File scripts\ui-headless-test.ps1 -Scenario t25-mobile
powershell -NoProfile -ExecutionPolicy Bypass -File scripts\ui-headless-test.ps1 -Scenario t25-ics
```

覆盖要点：

- **ICS**：转义（含 `\;` 不被二次转义）、75 octets 折行 + UTF-8 边界、UTC 换算、跨天
  DTEND、非法事件跳过、未知 STATUS 不输出、空日历合法；query token 放行/拒绝、严格模式、
  query 令牌不能解锁其它路径、429 限流/窗口过期/成功清计数/计数表裁剪；端点 200/400/405/HEAD、
  `include` 过滤、区间裁剪、LAN 无令牌 403 且响应不泄露日历内容、运行中/建议事件。
- **排期建议**：样本不足（0 样本/坏值）、置信度阈值 0/1/2/3/4/5/99、预计耗时边界
  （0/0.17/0.84/10/69.5/100/负数/NaN/Inf）、保留段/timetable 与仅 `Reserved`、停用保留段、
  租约占用、free 课表可建议、`DefaultPolicy=busy` 无空闲窗、多任务不重叠、`maxWindows` 夹取、
  工作时段太短、候选启停/队列/去重/正在跑排除、**只读不修改 state**、确定性、参数归一化。
- **PWA**：静态断言 + 端到端（见上）；安全红线 `/api` 与 token URL 不进缓存。

细节与已知限制：`docs/MOBILE-PWA-ICS.md`。

## 导入防护（T81）

xlsx 是 zip 容器，`excelize` 打开时会把条目解压进内存；导入接口的 5MB 文件上限
挡不住高压缩比（「zip 炸弹」）。T81 在把字节交给 excelize 之前，只读 zip 中央目录
做两道判断（`internal/timetable/xlsxguard.go`）：

- 解压后总大小 > 64 MiB → 拒绝；
- 压缩比 > 100:1 → 拒绝（解压后 ≥ 64 KiB 才开始判比例，避免极小合法文件误杀）；
- 工作表行数 > 5000（含表头）→ 拒绝；用 `Rows()` 流式读，超限立刻停，不会先吃满内存。

三种拒绝都是普通解析错误，HTTP 层统一 **400 `invalid_param`**（与「文件损坏/格式不认识」
同一口径，不回显防护阈值细节）。

```powershell
# 单元：压缩比/体积/行数/正常文件回归/内存不涨（TotalAlloc 断言）
go test -count=1 ./internal/timetable/
# HTTP：炸弹 → 400 invalid_param；超行数 → 400
go test -count=1 -run 'TestTimetableImportRejects' ./internal/api/
```

## 探针锁外采样（T80）

`/api/state` 的探针采样（CPU 3×100ms 平均、GPU/进程查询）与设备事实快照都在业务锁
**外面**先采完，再取锁读状态；否则每次状态请求都会把写请求（acquire/release/approve）
挡在锁后面。默认设备层另有 8s stale-while-revalidate 缓存（T48），无需重复采集。

```powershell
# 确定性：探针卡住时写请求仍能完成（证明没持业务锁）
go test -count=1 -run 'TestStateSnapshotSamplesProbesOutsideLock' ./internal/api/
# 压测：100 并发 /api/state + 20 并发写，零成本探针 vs 5ms 探针的写 P95 差 ≤150ms
go test -count=1 -run 'TestStateSnapshotConcurrentLoadWritesP95' -v ./internal/api/
# 基准（数字留档；防以后把探针挪回锁内）
go test -count=1 -run '^$' -bench 'StateSnapshot|WriteWithConcurrentStateReaders' ./internal/api/
```

本机实测（2026-12-02，24 核）：`BenchmarkStateSnapshot` ≈ 130µs/op；
2ms 探针 ≈ 2.56ms/op；100 并发 state + 20 写时写 P95 零成本探针 ≈120ms、
5ms 探针 ≈153ms（DB 串行读是主要成本，与探针锁无关）。

## 运行健壮性（T53）

覆盖：优雅停止（停止接新租约/等在途请求/审计/可配置超时）、令牌与密钥的环境变量
优先级、关键端点限流（429 + Retry-After）。

```powershell
# 优雅停止 + 环境变量 + 限流（纯逻辑/HTTP 语义）
go test -count=1 -run 'TestShutdown|TestRateLimit|TestLANToken|TestDesktopCapability|TestRotateLANToken' ./internal/apibase/ ./internal/api/
# 端到端：真监听 + 在途请求 + 审计 + ARBITER_STOP_TIMEOUT_SEC
go test -count=1 -run 'TestGracefulStop|TestShutdownTimeout' -v ./cmd/arbiter/
# 通知渠道密钥环境变量（只读注入、不写回文件、更新路径不落盘 env 值）
go test -count=1 -run 'TestApplyEnvSecrets|TestSummariesReflectEnvSecrets' ./internal/notify/
go test -count=1 -run 'TestNotifyChannelUpdateDoesNotPersistEnvSecret' ./internal/api/
# 桌面壳 capability 环境变量优先级
go test -count=1 -run 'TestDesktopCap' ./cmd/desktop/
```

口径与安全影响见 `docs/OPERATIONS.md` §10（优雅停止顺序、环境变量优先级表、
限流默认值/开关/调参）。默认限流 1200 次/分钟、突发 200，桌面轮询与 A/B 对拍不受影响。

## 测试实例隔离（2026-12-02 事故后强制）

任何启动真实二进制/临时实例的测试（A/B 对拍、冒烟、演练、手工验）：

1. **必须传 `-workdir <临时目录>`** 且进程 `cwd` 也在临时目录；否则 `s.dataDir()` 会回落到相对 `data`（即生产/仓库数据目录），可能读到生产 `notify-channels.json`；
2. **必须设置 `ARBITER_NOTIFY_DISABLED=1`**（环境级总开关，`internal/notify.Manager.Dispatch` 直接返回 `notify_disabled`，不会对外发送）；
3. 数据库/端口/`PROGRAMDATA`/`LOCALAPPDATA` 一并指向临时目录；
4. 生产库/服务只读、不写入。

`scripts/ab_compare.py` 与 `scripts/rehearse-shadow.ps1` 已内置以上两项；新增脚本请照做。
