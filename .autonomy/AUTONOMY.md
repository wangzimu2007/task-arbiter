# Autonomy Protocol

- 项目：E:\task-arbiter-v2
- 窗口：至 2026-12-15 09:00（Asia/Shanghai）
- 模式：autonomous，目标 120 轮
- 唯一进度源：`.autonomy/STATE.json`
- 汇报：里程碑/阻塞/需决策才汇报；每轮更新 DIGEST。

## 允许自动

- 只读扫描、triage、代码修复、测试、本地门禁、docs/skill 修订、本地部署（满足门禁+回滚+health）。

## 必须停下问

- 对外 push/PR/发布；
- schema/生产数据/ACL/权限策略；
- 切安全 enforce；
- 账号/密钥/付费；
- 两互斥方向或验收不清。

## 每轮顺序

预检 → 收口 → 选 ready 任务 → 执行 → 门禁 → commit → 更新 STATE/DIGEST。

连续 3 轮同一阻塞：停止并报告。
