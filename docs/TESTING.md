# 测试

> 目标不是"跑出绿条"，而是**能证明 v2 与 v1 行为一致**。

## 三层

| 层 | 位置 | 跑法 | 作用 |
|---|---|---|---|
| 单元 | `internal/core/*_test.go` | `go test ./internal/core` | 时间块、租约、准入、优先级——纯函数，无 I/O |
| 集成 | `internal/store/*_test.go` | `go test ./internal/store` | SQLite 往返、v1 导入、并发丢更新 |
| 处理器 | `internal/api/*_test.go` | `go test ./internal/api` | 真实 HTTP handler（httptest）+ 临时库 |
| 外壳 | `cmd/desktop/app_test.go` | `go test ./cmd/desktop` | Wails 绑定的薄封装（不启动窗口） |
| 行为对拍 | `scripts/ab_compare.py` | `python scripts/ab_compare.py` | **v1 对 v2**，同一操作序列比状态码与字段 |

## 常用命令

```powershell
go test -p 1 ./...                 # 全量（低并发，避免和夜间任务抢）
go test -p 1 -count=1 ./...        # 不走缓存
go test -v -p 1 ./... | Select-String '^--- PASS' | Measure-Object   # 数测试函数
python scripts/ab_compare.py       # 行为对拍（v2 用 -probe fake，排除真实 GPU 干扰）
```

## 行为对拍（最重要）

`ab_compare.py` 起两个实例：

- **v1**：进程内导入 `D:\AI\task-arbiter\server.py`，临时 state + 随机端口，探针被 monkeypatch 成固定值
- **v2**：临时 SQLite + `serve -probe fake`

对同一操作序列比较 (状态码, 稳定字段)，当前 **46 步**。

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
