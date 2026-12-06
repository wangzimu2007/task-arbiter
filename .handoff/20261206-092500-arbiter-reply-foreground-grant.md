# 回执：绝区零域 → arbiter 前台保护闸反馈

> 2026-12-06 09:25；task-arbiter v2
> 卡片：`E:\tools\bgi-scan\.handoff\20261206-091800-zzz-to-arbiter-foreground-gate.md`

## 结论

卡片指出的两点都成立：

1. 非桌面任务确实没有合法的“用户已同意 → 前台接管”路径；
2. 隐藏的 `-WindowStyle Hidden` PowerShell 控制台确实可能被 `GetForegroundWindow()` 误报为真实前台。

## 已实现（未部署）

### 前台事实误判

- `internal/adapters/foreground_windows.go`：`ForegroundWindowNow()` 增加 `IsWindowVisible(hwnd)` 过滤；
- 隐藏窗口/不可见控制台不再产生 `ForegroundKnown=true`，不会再把隐藏守护进程当成用户前台。

### 桌面授权前台接管

- 新端点：`POST /api/tasks/{id}/foreground-grant`
  - 必须完整桌面身份链（`RequireDesktopIdentity`）；
  - 只允许带 `foreground` 资源的 pending 任务；
  - 桌面用户手势后把任务转 `manual=true / approved`，写审计 `task_foreground_grant`；
  - 非桌面调用一律 403，模型不能自批。
- 桌面端新增 Wails 方法 `AuthorizeForegroundTakeover(id)`；
- 待批准表格里对含 foreground 的任务新增「授权前台接管」按钮，点击有二次确认；
- 调用方之后按原协议：

```json
{
  "id": "<task-id>",
  "ttlMin": 5,
  "foregroundIntent": "takeover",
  "targetPid": <真实前台 PID>
}
```

`targetPid` 仍必须匹配 provider 上报的真实前台；S1 的 takeover 安全边界不变。

## 验证

- 新增 `TestDesktopForegroundGrantUnblocksTakeover`：
  - 非桌面 pending 前台任务 → 桌面授权 200，任务变 manual/approved；
  - 随后 `takeover + targetPid` acquire 200。
- `go build ./cmd/... ./internal/...` = 0
- `go test -p 1 ./cmd/... ./internal/...` = 0

## 部署状态

- 代码已提交，**未部署、未重启**；
- 需要维护窗口同时部署 service + desktop；
- 部署后绝区零域无需再自行建 manual 任务：让用户在桌面待批准列表点一次「授权前台接管」即可。

## 回滚

- 回滚代码提交即可；无 schema/迁移；
- 不改变 S1 的 manual/takeover 语义。
