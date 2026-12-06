# 检查点 2026-12-06 18:05：S4 holder proof audit 阶段

> 自动检查点；未部署、未重启。

## 本轮完成

- S4 按 roadmap 的「先 audit → warn → enforce」只做 audit：
  - `release` 原有 `lease_release_by_nonholder` 保持不变；
  - 新增 `lease_renew_by_nonholder`：非 holder 续租只留痕，不拒绝；
  - 新增 `task_delete_by_nonholder`：带 active lease 的任务被非 holder 删除时留痕，不改变删除行为。
- 保留 `holderPid` 以服务端反查为准；不采信客户端自报。
- 未启用任何 enforce，不改变现有客户端行为。

## 门禁

```text
go build ./cmd/... ./internal/...        exit 0
go test -p 1 ./cmd/... ./internal/...    exit 0
i18n 84/84、ui 280/280、pwa 62/62、mobilepair 58/58
```

## Live 观察

- service `96bbf9f`，pid 26660；mode=available；leases=0，pending=0；
- currentAway 命中「临时可用（18:00 前）」；
- 未重启、未部署。

## S4 后续

1. 观察审计中 nonholder renew/delete 频率；
2. 对内部脚本（wrap-task、runtime）先加 holder 证明/令牌，避免误伤；
3. 再考虑 warn，最后 enforce；每步独立 flag/回滚。

## 回滚

- revert 本轮 S4 audit 提交即可；无 schema/迁移；
- 事件是旁路写入，失败不影响主流程。
