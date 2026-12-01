# 分支 B 设计：桌面壳补课表 / 保留段 / 设置

> 目标：桌面上能直接改时间表和设置，不用再回头敲 API。
> 现状：服务端 `/api/calendar`、`/api/reserved`、`/api/settings`（含各自 delete/停用）**已存在且 A/B 验证过**，
> 桌面壳只补「App 绑定 + UI + 测试」，**不动 api 层**。

## 1. 新增绑定（`cmd/desktop/main.go`）

统一签名，前端只传 JSON 字符串，Go 侧转发给内部 `api.Server`（与 HTTP 层走同一套逻辑）：

```go
// calJSON/resvJSON/settingsJSON 是前端构造的请求体，格式与 HTTP API 完全一致
func (a *App) SaveCalendar(calJSON string) (string, error)
func (a *App) DeleteCalendar(calJSON string) (string, error)   // {"id": "..."}
func (a *App) SaveReserved(resvJSON string) (string, error)     // 含 "enabled": false 的停用
func (a *App) DeleteReserved(resvJSON string) (string, error)
func (a *App) SaveSettings(settingsJSON string) (string, error)
```

为什么传原始 JSON 而不是结构体：
- 前端与服务端字段完全一致，省一层映射，少一处漂移
- 新增字段（如 v1 的 `weeks` 空值语义）不用改绑定

返回 `(body, code)` 风格与现有 `ApproveTask` 保持一致：`{"ok":true,...}` 或 `{"error":"..."}`。

## 2. UI（`cmd/desktop/frontend/dist/index.html`）

在「今日可用时段」下面加三张卡片，折叠态默认收起，避免首屏变长：

### 课表卡片
```
时间  标题       周次        操作
08:00-09:00  数学分析(I)  1-16周    [删除]
[新增] 标题[____] 星期[1-7] 开始[08:00] 结束[09:00] 周次[1-16]  (提交)
```
- 结束时间**不允许 24:00**（v1 限制，服务端会 400，前端先拦）
- 周次留空 = 每周

### 保留段卡片
```
时段        标题           启用   操作
19:00-24:00 晚上保留       ✓      [停用] [删除]
[新增] 标题[____] 开始[19:00] 结束[24:00] 保留段允许 24:00
```
- 停用 = 同 id 提交 `enabled:false`（服务端语义：块移除、数组里保留）

### 设置卡片
```
学期开始日 [2026-08-24]  默认缓冲前[10]分 后[5]分  (保存)
```
- 缓冲范围 0–240（服务端 400 边界，前端先校验）

交互：所有写操作复用已有的 `askConfirm` / `showToast`，失败弹 toast 而不是 alert。

## 3. 测试（`cmd/desktop/app_test.go`）

| 用例 | 断言 |
|---|---|
| 新增课表 | 返回 ok；`/api/state` 的 calendar 数量 +1；块排在保留段之前 |
| 课表结束 24:00 | 返回 400 语义的错误，状态不变 |
| 停用保留段 | 时间块消失、reserved 数组仍有一条 `enabled=false`、mode 回 available |
| 设置边界 | bufferBefore=241 → 报错；=10 → 成功且能读回 |

## 4. 不做的事

- 不做拖拽排序（课程顺序由"先定义的块优先"决定，改顺序=改时间）
- 不做多学期并存（v1 只有 termStart 一个基准）
- 不改 api 层、不改 v1 契约

## 5. 验收

1. `go test ./cmd/desktop` 全绿
2. 真机点一遍：新增课表 → 界面出现 → 删除 → 消失（截图留证）
3. 写 `docs/DESKTOP.md`：界面结构、每个操作对应的接口、已知限制
