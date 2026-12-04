# 批准口径/三层语义：上线注意点与更优顺序（调研）

> 2026-12-04 11:45；给 12:00 A 线开工用。只读调研，未改代码。

## 结论

1. 三层（presence / automation / impact）应落成**一个纯函数 Decide(input) → Decision**，不是三个独立开关。presence/automation/impact 是三组属性；verdict 只有一个。
2. 顺序必须改成：
   **修 wrap-task fail-open → 数据修正+基线 → 纯函数复刻旧行为 → expand 字段 → 影子 Audit → 软降级 → create/acquire 分级强制 → 信任边界收紧 → 收敛。**
   原顺序“先修创建口径”若在客户端 fail-open 未修前做，会被 wrap-task 变成“create 失败→裸跑”，安全性反而下降。
3. `manual/preapproved` 不该再是授权输入；服务端只认“可派生来源 + 桌面/用户手势”。但**第一版不要返 4xx**：软降级 pending + warning + audit，让 acquire 拒绝码（exit 3）去停任务。
4. `create` 的 `status` 只能等于或低于决策结果（allow→approved；defer→pending）；`acquire` 必须重新 Decide + Admit，不能复用旧批准。
5. 批准不要只绑 60 分钟；绑 `(taskId, policyRevision, scheduleRevision, scopeKey, inputDigest, expiresAt)`。时间表/资源范围变了，旧批准自动失效 → pending，不要 deny。
6. kind 形状校验只作用于 **create + registry write**，不作用于历史任务/租约；先 dry-run/Audit，再 warn，再 enforce；空 kind 要兼容。
7. 不要“由 kind 推导 resources”。kind 还影响不可让路/强杀保护，语义耦合；形状校验只做一致性告警/降级。
8. 后台轻任务标准要有**可强制包络**：无 foreground、无 gpu、kind 白名单、ram/cpu 阈值；运行时用 Job Object 限内存/CPU，前台/GPU 用事实对账；GPU 不受 Job 限制，可能用 GPU 的 kind 不建议豁免。
9. 不要上 OPA/Rego/独立 PDP/分布式共识；Go 纯函数 + 表驱动测试足够。不要自动杀进程。

## 需要特别注意的坑

- **wrap-task fail-open**：create 失败当前会直接跑；这是收紧服务端前必须修的硬前置。
- **影子假差异**：新旧逻辑必须用同一份输入快照和同一个 now；否则时间/状态变化会制造假差异。
- **create/acquire TOCTOU**：创建时 approved 不等于 acquire 能过；用 decision_id + acquire 重算，而不是缓存信任。
- **manual/preapproved 自报**：MCP/脚本可直接创建 manual；takeover 只要求 manual，模型可自批抢前台。至少先把 MCP schema 的 manual/preapproved 移除。
- **桌面 capability 不是“用户批准”**：同用户可读，只是软边界；用户手势/Windows Hello 才能证明在场。
- **server 4xx 会触发 fail-open**：迁移期用 pending/warning，不要用 400。
- **时间表变更**：60 分钟批准要绑 scopeKey/段实例，否则改表后旧批准仍生效。
- **重叠块**：不要靠数组顺序；显式 priority + 更窄块 + deny-overrides + 最终稳定全序。
- **signin/manual 例外**：例外必须来自可信来源；标题含“签到”不是可信身份。
- **网络/磁盘**：light 任务仍可能打满带宽/磁盘；需要并发/预算，不能只看 foreground。
- **存量数据**：M7A 三条是 P0；先修数据再录基线，否则影子噪声会掩盖真差异。

## 建议的 A 线本轮范围

1. 修 `wrap-task` fail-open（备份/BOM/Parser）。
2. 数据修正 3 条 registry + 前后快照。
3. 纯函数 Decide() 复刻旧行为，create/reset/acquire 共用；只修 `preapproved` 前台口径的状态一致性。
4. decision 字段 + 影子审计（旧路径仍裁决）。
5. 非桌面 manual / 非 registry preapproved 软降级 pending + warning + ignored_claim；MCP schema 移除字段。
6. kind 形状校验 dry-run/Audit，不 enforce。
7. automation/impact/强制信任边界留后续窗口；时间不够写 handoff，不半路强制。

## 来源

- OPA Decision Logs（decision_id/input/result/bundle revision）：https://www.openpolicyagent.org/docs/management-decision-logs
- OPA Policy Language（默认 deny、规则冲突）：https://www.openpolicyagent.org/docs/policy-language
- Kubernetes ValidatingAdmissionPolicy（Audit/Warn/Deny、failurePolicy）：https://kubernetes.io/docs/reference/access-authn-authz/validating-admission-policy/
- Martin Fowler ParallelChange（expand/migrate/contract）：https://martinfowler.com/bliki/ParallelChange.html
- GitHub Scientist（新旧逻辑并排、单侧返回）：https://github.com/github/scientist
- CWE-367 TOCTOU：https://cwe.mitre.org/data/definitions/367.html
- OWASP LLM06 Excessive Agency（下游审批，不让模型自批）：https://genai.owasp.org/llmrisk/llm062025-excessive-agency/
- Windows Job Objects（内存/CPU 强制限制；GPU 不受限）：https://learn.microsoft.com/en-us/windows/win32/procthread/job-objects
- Microsoft WTSINFOEX（锁屏 SessionFlags）：https://learn.microsoft.com/en-us/windows/win32/api/wtsapi32/ns-wtsapi32-wtsinfoex_level1_a

## 置信度

高：单一决策函数、先影子后强制、fail-open 前置、决策日志字段、scope 绑定、kind 仅做形状校验、不要让模型自批。
中：轻任务 RAM≤8 是否过松、CPU rate 分母换算、Windows Hello 的接入成本、Job Object 对现有 wrapper 的改造量。
