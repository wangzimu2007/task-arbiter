# 模块接口授权调研：manifest + batch grant

> 2026-12-06 21:45；task-arbiter v2
> 结论：**采用「模块能力清单（manifest）+ 批级 capability grant」，不按接口批、不按对话批。**
> 状态：设计评审文档；未改生产行为。

## 1. 结论

| 方案 | 安全边界 | 便捷性 | 可审计 | 可行性 | 结论 |
|---|---|---|---|---|---|
| 按 API 接口永久批准 | 低：同接口输入范围不可控 | 高 | 差 | 高 | 不采用 |
| 每任务 60 分钟批准 | 高 | 低（任务多时不断点） | 高 | 已完成 | 保留为默认/高风险 |
| 按对话批准 | 低：对话不是身份边界 | 高 | 差 | 中 | 不采用 |
| 按模块永久服务账号 | 低：无用户在场感知 | 高 | 中 | 中 | 仅系统任务 |
| **manifest + batch grant** | **高** | **高** | **高** | **高** | **推荐** |

关键判断：

- **接口**只决定“有哪些 action / 默认资源 / 风险等级”，不直接等于授权；
- **用户批准的单位是 batch**，一次用户意图对应一个 `batchId`；
- grant 绑定 **module + actions + batchId + audience + 资源包络 + TTL + maxUses**；
- 高风险动作（前台、覆盖/删除用户文件、付费、语音克隆/仿冒类合成）仍走显式单任务确认；
- 模型只能消费 grant，不能签发、续期或扩大范围。

## 2. 标准对照：RFC 9396（OAuth RAR）

RFC 9396 的 `authorization_details` 用 JSON 结构表达细粒度授权，核心字段包括：

- `type`：授权类型；
- `actions`：允许的动作；
- `locations`：资源位置；
- `identifier`：具体资源标识；
- `privileges`：权限级别。

它还要求：

- 用户同意时展示合并后的授权范围；
- 资源服务器必须按同意的 details 执行；
- 未知类型/字段/值必须拒绝（`invalid_authorization_details`）；
- 敏感请求数据要防篡改、按需最小化共享。

这直接支持本方案：
`type=module_capability`、`actions=[transcribe,denoise]`、`identifier=batchId`、`locations=[audio.runtime]`。

来源：[RFC 9396](https://www.rfc-editor.org/rfc/rfc9396.html)

## 3. 现有架构可行性（已核对代码/接口）

### 3.1 已具备

- `TaskReq` 已有：
  - `batchId`（幂等键）
  - `onBehalfOf`（审计）
  - `maxConcurrent` / `estimatedItems`
  - `grantId`
- 已有 grant：
  - `scope=batch|gpu`
  - `batchId`、resources/vramGB
  - `maxUses`、`expiresAt`、`revoked`
  - 桌面 capability 才能签发/查看/撤销
  - 任务/acquire 消费，写 `runtime_batch_grant_used` 审计
- 已有 runtime batch 契约：一个 batch 一个 task/lease，复用 `/api/tasks + acquire + renew + release`。

### 3.2 缺口

1. grant 没有 `module/actions/audience`，无法限制“音频模块的转写”不能拿去跑图像模块；
2. 桌面端没有 grant 签发/查看 UI；
3. 音频运行时只有 MCP `probe/transcribe` 两个 action；完整音频模块 `D:\audio-tools\audio-module.json` 有 23 个 action，但还没有资源/风险/limits 声明；
4. 办公域/其他域还没有统一的 job envelope 适配器；
5. 调用方身份还没有统一的服务 token/audience 校验。

## 4. 建议的数据契约

### 4.1 模块 manifest

```json
{
  "schemaVersion": 1,
  "module": "audio",
  "version": "1.0.0",
  "displayName": "本地音频",
  "actions": {
    "probe": {
      "risk": "readonly",
      "resources": { "cpu": 1 },
      "approval": "auto"
    },
    "transcribe": {
      "risk": "background_compute",
      "resources": { "gpu": 1, "vramGB": 8, "cpu": 2 },
      "approval": "batch_grant",
      "limits": { "maxDurationSec": 7200, "maxFiles": 20 }
    },
    "clone": {
      "risk": "synthesis",
      "resources": { "gpu": 1, "vramGB": 8 },
      "approval": "explicit",
      "note": "声音克隆/仿冒风险，必须单独确认"
    }
  },
  "forbidden": ["foreground"],
  "defaultOutputRoot": "桌面\\生成音频"
}
```

### 4.2 grant 扩展

在现有字段上增加：

```json
{
  "scope": "batch",
  "module": "audio",
  "actions": ["transcribe", "denoise"],
  "audience": "office",
  "batchId": "batch-office-20261206-001",
  "resources": { "gpu": 1, "vramGB": 8 },
  "ttlMin": 60,
  "maxUses": 10
}
```

校验规则：

- `module/action` 必须在 manifest 内；
- 实际任务资源 ≤ grant 包络；
- batchId 必须匹配；audience 必须匹配调用方；
- 不允许 `foreground`；
- 每次消费原子扣次数，写审计；
- 过期/撤销/次数耗尽立即拒绝。

### 4.3 统一 job envelope

```json
{
  "module": "audio",
  "action": "transcribe",
  "batchId": "batch-office-20261206-001",
  "grantId": "grant-xxx",
  "requestedBy": "office/session-xxx",
  "params": { "language": "zh" },
  "input": ["D:\\...\\meeting.m4a"],
  "outputRoot": "桌面\\生成音频"
}
```

office 只拿到 jobId；音频 worker 执行；arbiter 负责租约/审计/释放。

## 5. 风险分级与批准策略

| risk | 例子 | 策略 |
|---|---|---|
| `readonly` | probe、分析、时长扫描 | 自动放行 + 限流 + 审计 |
| `background_compute` | transcribe、denoise、split、sr、master | batch grant，用户一次授权 |
| `synthesis` | TTS、声音克隆、变声 | batch grant + 明确展示“合成/克隆”风险；clone 建议 explicit |
| `foreground` | 需要窗口/键鼠 | 永远 explicit/takeover，不允许 grant |
| `destructive/external` | 覆盖文件、付费 API | 永远 explicit |

## 6. 身份与越权边界

- grant 的 **audience** 必须绑定调用方类型（office/workbench/audio）；
- 不能只信 `requestedBy` 字符串，调用方要有服务级身份：
  - 本机模块可用独立的 loopback service token；
  - 跨域 HTTP 不要复用桌面 capability；
  - 桌面 capability 只用于用户手势签发/撤销。
- 同一 grant 不能被另一个模块或另一个 batch 复用；
- 失败的 grant 消费要写审计，不能静默；
- grant 只在内存，服务重启即失效；不落明文 token。

## 7. 实施阶段

### P0（最小闭环）

1. 定义 manifest JSON Schema + `audio` 样例（先把 `probe/transcribe` 标好）；
2. grant 增加 `module/actions/audience` 字段与校验；
3. 桌面 UI：签发一批音频授权（展示资源/TTL/次数/禁止前台）；
4. 音频 MCP + 办公适配器：生成 batchId、传 grantId；
5. 测试：跨模块/跨批/超资源/超次数/过期/撤销/重放。

### P1

- 音频 23 个 action 全部补 manifest 风险/资源；
- 通用模块清单（图像/视频/办公）；
- 审计看板：grant 使用次数、拒绝原因、任务耗时。

### P2

- 统一 capability broker，office 不直连音频内部接口；
- manifest 版本升级/兼容策略；
- 可选数据范围（input path allowlist、输出保留策略）。

## 8. 可行性判断

**高。** 原因是：

- arbiter 的 batchId/grantId/审计/资源包络已经存在；
- 不需要新 scheduler，不需要新数据库表；
- 主要工程量在：
  1. grant 字段与校验（小）；
  2. 桌面签发 UI（中）；
  3. 音频/办公调用方适配（中）；
  4. manifest 与风险分级（中，但可增量）。

不建议改造成的：

- 按接口永久批准；
- 按对话全放行；
- 让模型自己签发/延长 grant；
- 用 desktop capability 直接给 office 服务。

## 9. 未决问题

1. 本机跨域调用方身份用统一 service token 还是独立 mTLS/命名管道？
2. 音频 `clone/TTS` 是否一律 explicit，还是 batch grant 内允许但强制提示？
3. grant 是否允许跨保留时段自动批准？建议：允许 background_compute，但 foreground 永远不允许。
4. 输出目录 allowlist 是否在 P0 就做？建议 P1。

## 10. 验证清单

- [ ] 非桌面签发 grant → 403
- [ ] 跨模块/跨 action → 403
- [ ] 跨 batch → 403
- [ ] 资源超过 grant 包络 → 403
- [ ] maxUses 原子扣减/重放不重复计数
- [ ] 过期/撤销立即失效
- [ ] foreground 请求带 grant → 拒绝
- [ ] 每任务审计含 grantId/module/action/batchId/taskId
