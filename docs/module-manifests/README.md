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

## 新增模块时

1. 复制 `audio.json`，改 `module/version/actions`；
2. 每个 action 写明 `risk/approval/resources/limits`；
3. 未知资源键直接拒绝，不要静默忽略；
4. 通过 `docs/module-manifests/schema.json` 校验后再接入。
