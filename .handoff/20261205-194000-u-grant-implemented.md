# U1–U5 短时用户授权 grant 实现

> 2026-12-05 19:40；task-arbiter v2
> 状态：代码/测试完成，未部署。

## 已实现

### U1 数据模型

- `approvalGrant` 内存存储，服务重启即失效；
- 字段：`id/scope(batch|gpu)/batchId/resources/vramGB/maxUses/uses/issuedBy/createdAt/expiresAt/revoked`；
- `Task.grantId` 记录授权来源，便于审计。

### U2 端点

- `POST /api/approval/grants`
- `GET /api/approval/grants`
- `POST /api/approval/grants/{id}/revoke`
- 全部要求桌面 capability；非桌面 403。

### U3 消费

- `POST /api/tasks` / `POST /api/acquire` 接受 `grantId`；
- 校验 scope、batchId、GPU 资源/vram、次数、过期/撤销；
- 通过后自动 approved，写 `runtime_batch_grant_used` 审计；
- 同一 batch 重放按 batch 幂等返回已有任务，不重复消费 grant。

### U4 安全边界

- grant 不允许 `foreground`；
- `scope=gpu` 必须声明 GPU 且 vram 不超过 grant；
- 模型/普通本机脚本不能签发、查看、撤销或延长 grant；
- 过期/撤销立即失效。

### U5 测试

- 桌面签发 + 保留时段自动批准；
- 非桌面签发/查看 403；
- 跨 batch 403；
- GPU grant 次数耗尽 403；
- 撤销后 403；
- 过期后 403；
- 同 batch 重放幂等且不重复计数；
- 全量 `go build` + `go test -p1 ./cmd/... ./internal/...` 通过。

## 未做

- 未部署 live；需要维护窗口。
- 未改 schema/registry/签到脚本。

## 5 行回执

````text
【回执】U1–U5 grant
1 改了什么：内存 grant 模型 + 桌面签发/列表/撤销端点 + tasks/acquire grantId 消费/审计 + Task.grantId
2 怎么验的：桌面签发/保留时段批准/非桌面403/跨batch403/GPU次数耗尽/撤销/过期/幂等重放；全量 Go 测试通过
3 备份/回滚：代码提交；内存 grant 重启即失效，无 schema 变更
4 未做项：未部署 live；未做桌面 UI 按钮（API 已可用）；未改 registry
5 风险提示：grant 只在内存，重启后失效；模型不能签发/延长；foreground/takeover 不允许 grant
````
