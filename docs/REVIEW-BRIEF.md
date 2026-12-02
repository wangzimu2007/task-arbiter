# Review 标准（给独立 reviewer 用）

> reviewer 的职责是**找问题**，不是改代码。产出必须可执行、可定位（文件:行 + 理由）。

## 输入

- `git log --oneline origin/main..HEAD` 与 `git diff origin/main...HEAD`（分支 A/B/C 各自的改动）
- 分支说明：做什么、动了哪些文件、声称验证过什么

## 必跑命令（在 E:\task-arbiter-v2）

```powershell
$env:Path='E:\Go\bin;E:\Go\go\bin;'+$env:Path
$env:GOCACHE='E:\Go\cache'; $env:GOMODCACHE='E:\Go\mod'
go build -p 2 ./...
go vet ./...
go test -p 1 -count=1 ./...
python scripts\ab_compare.py     # 必须「共 49 项，差异 0 项」（T82 起含令牌端点逐字段断言）
powershell -NoProfile -File scripts\check-bom.ps1   # 改过 .ps1 才跑
```

结果**自己跑，不信分支作者的自述**。

## 检查清单

### 正确性
- 端口/路径是否还有写死（`D:\AI\task-arbiter`、`E:\task-arbiter-v2`、`8787/8788` 字面量）
- 新增 API 是否只增不改（v1 契约冻结）；新增字段是否在 `ab_compare.py` 的 norm 里处理
- 文件句柄/监听器/DB 是否在所有路径上正确关闭（尤其 `defer` 是否过早执行）
- 错误路径：绑定失败、库打不开、目录不可写时，是否 fail-fast 而不是"假装成功"

### 并发与状态
- `Server.mu` / `DB.mu` 的写入路径是否都覆盖到
- 影子模式下写请求是否**真的不落库**（读库后对比 tasks 数量）

### 契约与兼容
- 响应字段名、大小写、空数组 vs null 是否与 v1 一致
- 幂等接口（release/approve）在多调一次时是否仍 200

### 测试
- 新增行为是否有测试；测试是否会在实现被改坏时**失败**（不是只跑通）
- 有无"测试通过但断言空转"（只断言 code == 200 之类）

### 脚本
- `.ps1` 是否带 UTF-8 BOM（`check-bom.ps1`）
- 是否用了 `Set-StrictMode` 之外会静默吞错的写法（`-EA SilentlyContinue` 滥用）

## 输出格式（必须）

```
## 结论
PASS / PASS-WITH-NITS / FAIL

## 问题
1. [FAIL] internal/api/shadow.go:39 — defer f.Close() 会在函数返回时关闭文件，之后写日志静默失败
   证据：跑 shadow 演练后 logs/shadow-writes.log 为空
2. [NIT] cmd/arbiter/main.go:302 — 日志里打印了两次候选列表

## 命令结果
go build: PASS
go vet: PASS
go test: PASS (92 tests)
ab_compare: 49/49, diffs 0
```

## 边界

- 不改代码、不 commit、不 push
- 不评价风格偏好（命名、注释密度），除非影响可维护性
- 不重复作者已声明的已知问题；只标"声明了但没修"或"没意识到"的
