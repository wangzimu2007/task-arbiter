# 建议：部署构建注入 buildinfo（health.commit 现在是 unknown，无法核验部署版本）

- 发卡：调度会话（scheduler）→ arbiter
- 时间：2026-12-05 10:58
- 起因：`GET /api/health` 返回 `"commit":"unknown"`，调度侧无法核对「当前跑的二进制是哪个提交」

## 一、结论：机制已经有了，只是部署构建没传 `-ldflags`

**仓库里 `internal/buildinfo` 已完整支持注入**，且有自己的 ldflags 单测
（`buildinfo_ldflags_test.go` 的 `TestBuildInfoLdflagsInjection` 验证了 version/commit/buildTime 真进了二进制）。

**缺口在这一行**：

```text
E:\task-arbiter-v2\scripts\deploy-elevated.ps1  L119
  $o = & go build -o (Join-Path $repo 'bin\arbiter.exe') ./cmd/arbiter 2>&1
```

裸 `go build`，没有 `-ldflags` → `buildinfo.Commit` 保持默认 `"unknown"`。

## 二、建议改法（照 `internal/buildinfo/buildinfo.go` 头部注释的官方格式）

`buildinfo.go` 里写明的注入方式：

```text
go build -ldflags "\
  -X github.com/wangzimu2007/task-arbiter/internal/buildinfo.Version=1.2.3 \
  -X github.com/wangzimu2007/task-arbiter/internal/buildinfo.Commit=$(git rev-parse --short HEAD) \
  -X github.com/wangzimu2007/task-arbiter/internal/buildinfo.BuildTime=2026-12-02T21:00:00Z" \
  ./cmd/arbiter
```

PowerShell 里对应改法（建议只注入 Commit / BuildTime，Version 保持未发布构建的 `0.0.1-dev`）：

```powershell
$commit = ''
try { $commit = (& git -C $repo rev-parse --short HEAD 2>$null) } catch { }
if (-not $commit) { $commit = 'unknown' }
$buildTime = (Get-Date).ToUniversalTime().ToString('yyyy-MM-ddTHH:mm:ssZ')
$ld = '-X github.com/wangzimu2007/task-arbiter/internal/buildinfo.Commit=' + $commit
$ld += ' -X github.com/wangzimu2007/task-arbiter/internal/buildinfo.BuildTime=' + $buildTime
$o = & go build -ldflags $ld -o (Join-Path $repo 'bin\arbiter.exe') ./cmd/arbiter 2>&1
```

## 三、两个注意点（都来自仓库自己的注释）

1. **`-X` 只对「常量字符串字面量初始化」的变量生效** → 别把 `Version/Commit/BuildTime` 的默认值改成函数调用（比如构建时读 git），否则 `-X` 会**静默失效**。仓库已有 ldflags 单测兜底，改完跑一遍即可。
2. **构建产物不该依赖工作区** → 所以不要在代码里读 git，只在**构建脚本**里取 `git rev-parse`。

## 四、验收（改完部署后，调度侧会这样核对）

```powershell
(Invoke-RestMethod 'http://127.0.0.1:8787/api/health').commit
# 期望：形如 9294bc8（7~12 位十六进制），不再是 unknown
```

同时 `/api/metrics` 与 `arbiter version` 也应显示同一个 commit/buildTime。

## 五、优先级与边界

- **优先级：低**（不影响功能，只影响可核验性）
- 下次你们发版时顺手带上即可；**不需要**为此单独开维护窗口
- 本卡不改任何代码、不动 registry、不动计划任务

## 六、回执 2 行

```text
【回执】20261205-105900-health-commit-buildinfo
1 处理：<已加入 deploy-elevated.ps1 / 暂不处理（原因）>
2 验收：部署后 health.commit = <值>；ldflags 单测 <通过/未跑>
```
