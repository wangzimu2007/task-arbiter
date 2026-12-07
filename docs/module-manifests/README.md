# Module capability manifests (P0)

P0 只定义契约，不启用 enforcement。

## 文件

- `schema.json`：manifest JSON Schema（2020-12），未知字段会被拒绝；
- `audio.json`：audio 模块样例，只声明 MCP 当前已暴露的 `probe/transcribe`；
  23 个完整 action 在 P1 补资源/风险声明。

## 兼容规则

- 新字段一律可选；旧 grant 请求/响应、旧调用方不受影响；
- `module/actions/audience` 在 P0 只存元数据与回显，不参与 grant 消费；
- P1 才启用跨模块/跨动作校验；
- action 的 `risk` 决定批准策略：`readonly` 自动、`background_compute` batch grant、
  `synthesis` 提示/显式、`foreground`/`destructive`/`external` 永远显式；
- 模块不得自行审批；审批统一由 task-arbiter 做；
- 禁止在 grant 中出现 `foreground`。

## 多模块授权：authorizationDetails[]（P2）

grant 可选 `authorizationDetails` 数组；提供时表示一次授权覆盖多个模块/动作：

```json
{
  "scope": "batch",
  "batchId": "batch-001",
  "authorizationDetails": [
    {"module": "office-docs", "actions": ["pptx.create"], "resources": {"cpu": 1}},
    {"module": "audio", "actions": ["transcribe"], "resources": {"gpu": 1}, "vramGB": 8}
  ],
  "maxUses": 3,
  "ttlMin": 60
}
```

规则：

- 最多 8 项；每项 1–16 个 action；禁止 `foreground`；
- 旧 `module/actions/resources` 单模块 grant 继续可用，不传 `authorizationDetails` 时行为不变；
- 消费时，task 创建带 `module/action` 或 acquire 带 `execution.module/action`：
  - 命中某个 detail → 通过；
  - module 不对/action 不在 detail → `403 grant_scope_mismatch`；
  - 含 details 但没传 module/action → `403 grant_scope_required`；
  - 资源超出 detail → `403 grant_resource_mismatch`；
- 消费时 `Uses` 只增加一次；旧单模块兼容。

## explicit 授权 claim（identity-sensitive）

`audio/clone` 一类 `identity_sensitive` 动作不能在 auto-approve/普通 batch grant 下执行。

- 签发：`POST /api/acquire` 带 `execution:{module:"audio",action:"clone"}`；
  只有 task 为 `manual=true`（桌面可设）或 `approvedAt!=nil`（桌面/显式批准）才签发；
  否则 `403 explicit_approval_required`；
- claim：token 内 `explicit=true`；
- verify：200 响应带 `"explicit": true`，音频侧只校验 claim，不读 `manual/preapproved`；
- 非 clone 动作 token 的 `explicit=false`，行为不变；
- 不接受 caller 在 acquire 请求里自报 `explicit:true`。

## 新增模块时

1. 复制 `audio.json`，改 `module/version/actions`；
2. 每个 action 写明 `risk/approval/resources/limits`；
3. 未知资源键直接拒绝，不要静默忽略；
4. 通过 `docs/module-manifests/schema.json` 校验后再接入。
