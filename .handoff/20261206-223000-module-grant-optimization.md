# 模块能力授权：优化空间与落地时机

> 2026-12-06 22:30；基于 RFC 9396 + 现有 arbiter 契约复核
> 结论：方案成立；**现在只落契约层 P0，不现在上通用 broker/UI 全量**。
> 全量启用等 S4/G1 完成 + 音频/办公接口稳定。

## 1. 有优化空间，建议修正为

| 原方案 | 优化后 |
|---|---|
| 一个通用 broker 一次做完 | 先契约层，再适配器；不先做“大插件平台” |
| 每个模块一份 manifest，所有 action 都走 grant | action 内分 risk：readonly 自动、后台 compute 批、synthesis explicit、foreground 永远 explicit |
| 一个 grant 一个模块 | 单模块 grant 先做；后续用 authorization_details[] 支持多模块组合 |
| 只绑 batchId | 再绑 module/actions/audience + manifestDigest |
| 每个任务都进 arbiter | 只有耗资源/有副作用/需租约的任务才进；小操作直连模块 |
| 模块自己返回产物 | 统一 artifact 契约（path/mime/bytes/sha256），避免 arbiter 搬大文件 |
| 按接口/按对话 | 维持：按 batch；接口只声明能力 |

## 2. 关键优化点

1. **manifest 版本化 + 摘要绑定**
   - grant 记录 `manifestVersion`/`manifestDigest`；
   - 模块升级后不能自动扩大旧授权。

2. **audience**
   - grant 绑定调用方（office/audio/workbench）；
   - 不能只信 `requestedBy` 字符串；本机 service token/独立身份。

3. **风险分级**
   - `readonly`：自动 + 限流；
   - `background_compute`：batch grant；
   - `synthesis`：batch grant + 明确提示；克隆/仿冒建议 explicit；
   - `foreground`/破坏性/付费：永远 explicit。

4. **多模块组合延后**
   - P0 单模块 grant；
   - P1 再扩 `authorization_details[]`，支持“PPT + 配图”一次授权；
   - 避免第一版做成不可审计的万能 grant。

5. **小操作不进 arbiter**
   - PPT 改文字、读文件、预览等不耗资源动作直接走模块；
   - 生成/渲染/导出/GPU 重任务才进 task/lease。

6. **artifact 契约**
   - 模块返回产物清单，不通过 arbiter 传二进制；
   - 输出目录 allowlist，避免任意路径写入。

7. **幂等/失败语义**
   - `clientJobId` + `batchId`；
   - worker 崩溃/租约丢失/renew 失败的统一状态；
   - 重试不能重复消费 grant。

8. **UI 只做一个授权面板**
   - 展示模块/动作/资源/TTL/次数/禁止项；
   - 不让每个模块自己做审批页。

## 3. 时机判断

### 现在适合做的

- manifest schema / audio 样例；
- grant 增加 `module/actions/audience` 的**可选字段**（不改变旧行为）；
- 契约测试、兼容测试、文档；
- 不动 live、不重启。

### 等一阶段的

- 桌面 grant 签发 UI；
- 音频/办公真实接入和 enforcement；
- 通用 broker/多模块。

等待条件：

1. **S4/G1 完成**（当前 S4 只有 audit 代码 `71a53c3`，未部署；live `96bbf9f`）；
2. **U grant UI 可用**（目前只有 API，无桌面注入入口）；
3. **音频/PPT 接口至少有一个稳定版本**（音频 MCP 目前只暴露 probe/transcribe，完整模块 23 action 尚未统一资源/风险声明）。

## 4. 建议顺序

```text
现在：P0 契约层（manifest + 可选字段 + 测试），不改变行为
  ↓
S4 部署 + G1 收口 + U grant UI
  ↓
P1：音频接入（probe/transcribe 先行）→ 第二个模块（PPT 或修图）
  ↓
P2：多模块 authorization_details[]、通用 broker、审计看板
```

## 5. 不要现在做的

- 不要为 PPT/修图/音频各写一套审批；
- 不要让 office 直接持有桌面 capability；
- 不要按接口永久放行；
- 不要在接口还没稳定时做通用插件 SDK；
- 不要为一两个小操作引入完整 task/lease。

## 6. 结论

- 方案是**最有效的**：标准（RAR）支持 + 现有 batchId/grantId 可承接；
- 也是**最可行的**：无需新表/新调度器；
- **但不建议现在全量落地**；
- 现在做 P0 契约层，等 S4/G1 + 接口稳定后再启用 UI/接入。
