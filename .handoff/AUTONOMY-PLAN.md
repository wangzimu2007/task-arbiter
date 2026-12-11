# AUTONOMY-PLAN：模块能力授权

> 机器状态：`autonomy-state.json`  
> 协议：`AUTONOMY.md`  
> 本文件只写“做什么、验收、依赖”，不写每轮进度。

## 阶段 0：契约（已完成）

- T0：manifest schema + audio 样例 + grant 可选 module/actions/audience；
- 证据：`d921e26`；不改变 live 行为。

## 阶段 1：安全/U 前置

### T1 S4 audit 部署与观察

- 目标：把 `71a53c3` 的 release/renew/delete 非 holder 审计带上 live；
- 验收：
  - service 部署 health 200 / commit 匹配；
  - 审计事件可查；
  - 不改变 release/renew/delete 行为；
- 约束：无 active lease/pending；失败回滚；
- 后续：观察 nonholder 频率，再决定 warn/enforce。

### T2 U grant 桌面签发 UI

- 目标：桌面可签发/查看/撤销 batch/gpu grant；
- 验收：
  - 非桌面签发/查看 403；
  - 桌面 UI 展示 scope/batchId/TTL/maxUses；
  - 不启用 module/actions 强制校验；
  - i18n/ui 测试绿；
- 依赖：无（可与 T1 并行）；
- 备注：P0 的 module/actions/audience 先只读展示。

## 阶段 2：音频 P1

### T3 音频 probe/transcribe 接 batchId/grantId

- 依赖：T1、T2、音频接口稳定；
- 验收：无 grant 行为不变；带 grant 时保留段自动批准；batchId 幂等；
- 风险：音频接口还在建，先等。

### T4 音频端到端验收

- 依赖：T3；
- 验收：probe/transcribe 真实任务、次数/撤销/过期、审计含 module/action/batchId；
- 资源：本地低占用窗/free，按 arbiter 租约；云端 API 成本才看 DeepSeek 谷时。

## 阶段 3：第二模块

### T5 PPT 或修图接入

- 依赖：T4；
- 二选一，优先看接口成熟度：
  - PPT：CPU/文档/产物导出；
  - 修图：GPU/图像/路径隐私；
- 验收：manifest + job envelope + 与音频共用 grant。

## 阶段 4：多模块

### T6 authorization_details[]

- 依赖：T5；
- 一个用户手势授权两个模块；每模块独立资源/次数；旧单模块 grant 兼容。

## 阶段 5：调研

### T7 定期调研

- 每 3 天；来源链接/版本/置信度；
- 主题队列在 state；不重复已有结论。

## 自动部署门禁

见 `AUTONOMY.md` §2：测试全绿、无 lease/pending、有回滚、health 复验；不做 schema/ACL/矩阵 enforce。

## 阶段 6：本地模型资源管理（2026-12-11）

- LM-3：holder 租约续期/过期回收（ready）
- LM-4：128K/Inkling/Ollama profile 实测校准（ready）
- LM-5：UI/文档收口（依赖 LM-3）`n- LM-6：最终验收/交付汇报；用 delivery-report 结构，逐条对齐最初语意（依赖 LM-3/4/5）
- 18:05 检查点从 state.nextTaskId=LM-3 开始前先查 canRun；**DeepSeek API 谷时 ≠ arbiter free**：谷时只影响云端 API 成本（工作日 09:00–12:00、14:00–18:00 为峰，其余含周末为谷），本地重测试/部署只看 canRun；reserved 只做代码/文档/轻测试。