# 术语更正：DeepSeek API 谷时 vs arbiter free/reserved

日期：2026-12-11 14:25

## 结论

- **谷时**是 DeepSeek API 的错峰定价术语：北京时间工作日 09:00–12:00、14:00–18:00 为高峰，其余时段（含周末、法定节假日全天）为空闲/谷时；只影响**云端 API 调用成本**。
- **free/reserved** 是 arbiter 的本地时间表/资源准入；唯一准入是 `/api/access` 的 `canRun`，`reserved` 时只做代码/文档/轻测试。
- 两者独立：不能用“现在是谷时”替代本地 `canRun`，也不能用 `free` 替代云端成本判断。

## 已更正

- 全局 `~/.dsh/AGENTS.md`：改为“DeepSeek API 谷时只影响云端成本/本地准入只看 canRun”。
- skills：`task-arbiter`、`autonomy-loop`、`lumine2-gameplay`、`parallel-dev-review`。
- 项目：`.handoff/AUTONOMY.md`、`AUTONOMY-PLAN.md`、`autonomy-state.json`。
- 长期记忆：删除“周末不是全谷时”的错误事实，写入正确区分。

## 历史文档

2026-12-11 之前的交接卡若用“谷时收工/谷时窗口”指本地低占用窗，按当时的本地低占用窗理解；新文档不再用“谷时”指代本地准入。