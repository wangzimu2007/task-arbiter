# Claims 模型 SPEC：声明 vs 实测（2026-12-13）

> 状态：设计稿，**未实现**。变更类：general（并发/状态机 + 生产准入）；自主等级：approve-plan。
> 来源：[Kubernetes requests/limits](https://kubernetes.io/docs/concepts/configuration/manage-resources-containers/)、[Mesos oversubscription](https://mesos.apache.org/documentation/latest/oversubscription/)、[Windows Job accounting](https://learn.microsoft.com/en-us/windows/win32/api/winnt/ns-winnt-jobobject_basic_accounting_information)、[cgroup v2 PSI](https://www.kernel.org/doc/html/latest/admin-guide/cgroup-v2.html)。

## 1. 背景

当前 lease 只有声明资源（`resources: {cpu:1, foreground:1, ...}`），准入完全按声明计算：

- 云游戏登记 `foreground` 但实际窗口未置前 → 后续前台任务被长期阻塞；
- 登记 `durationMin` 很高 → 只影响 TTL，不预留未来，但进程异常时阻塞更久；
- CPU 是整槽（capacity=2），不看实际利用率；
- holder 进程已死时，要等 TTL/巡检才清理。

目标：**声明用于硬准入，实测用于可撤销声明的降级/回收；未知保持保守，硬资源不降级。**

## 2. 目标与非目标

### 目标

1. 任务实际不占前台时，允许后续前台任务继续（不等待该任务完成）；
2. holder 进程已死时，快速释放 claim（不等 TTL）；
3. CPU 从“整槽”升级为“mCPU request + 实测观测”；
4. 所有降级/重叠可审计、可回滚。

### 非目标

- 不把 GPU/真实前台硬声明按实测降级；
- 不引入 cgroup/Job 强制 CPU 限制作为首期；
- 不改变 v1 lease/acquire 响应字段，只增可选字段；
- 不自动杀进程（只发 yield/标记冲突）。

## 3. 资源分类

| 资源 | 类型 | 可降级 | 说明 |
|---|---|---|---|
| foreground | hard/revocable | 仅 revocable | 真实前台排他；cloud/background 可 revocable |
| gpu | hard | 否 | 独占 |
| cpu | revocable | 是 | 首期加 `cpuMilli`；实测只观测 |
| network | revocable | 是 | 已有权重模型 |
| disk/其他 | hard | 否 | 保持现状 |

## 4. 数据模型（只增字段）

```json
"claims": {
  "foreground": {
    "mode": "hard|revocable",
    "state": "declared|active|idle|unknown",
    "observedAt": "RFC3339",
    "idleSince": "RFC3339",
    "reason": "cloud-mode|holder-dead|observed-not-foreground"
  },
  "cpu": {
    "mode": "revocable",
    "requestMilli": 500,
    "observedMilli": 20,
    "observedAt": "RFC3339"
  }
}
```

- 旧客户端不传 `claims`：按当前行为（等价 hard）；
- 新任务可通过 `mode=cloud`/`resources.foreground=false` 选择 revocable；
- `/api/state` 暴露 claims；`/api/audit` 记录状态变化。

## 5. 观测循环

每 10–15 秒：

1. **liveness**：holderPid/process tree 是否存在；
   - 连续 30s 不存在 → `holder-dead`，释放 lease/claims，审计 `claim_released_holder_dead`。
2. **foreground**：
   - 用现有 `ForegroundReport`（PID/process/title/locked/idle）；
   - 该 lease 的进程树是否等于真实前台；
   - 连续 60s 不等 → `foreground.state=idle`（仅 revocable）；
   - provider 缺失/锁屏：`unknown`，**不降级**；锁屏/空闲由现有 `Locked/IdleSec` 判 `userAway` 放行。
3. **CPU**：
   - 首期用 process tree `GetProcessTimes` 差分，算 EWMA `observedMilli`；
   - 只写 state/审计，不直接拒绝；
   - 后续如接入 Job 对象，可提高精度。

## 6. 准入算法

```text
hardForeground = sum(claims.foreground.mode=hard && state!=released)
revocableForeground = sum(claims.foreground.mode=revocable && state=active)
unknownForeground = sum(mode=revocable && state=unknown)

if hardForeground > 0: deny foreground
if revocableForeground > 0: deny foreground
if unknownForeground > 0: deny foreground  # 保守
若只有 idle revocable: allow + overlap grant

CPU:
required = hard/revocable requestMilli（idle 的 revocable 不计）
if required > capacity - used: deny
全局 CPU 利用率 >= 90/95%: deny（保护）
```

放行时审计：

```text
foreground_overlap_granted
  newTaskId, heldByLeaseId, heldByTaskId,
  claimState=idle, observedAt, reason
```

## 7. 冲突处理

- 被降级的 revocable claim 后来 `active`：
  - 给后来任务发 `yield`（复用现有机制）；
  - 宽限期不响应 → 标记 `foreground_conflict`，按优先级处理（默认不杀）；
- 不允许两个 hard foreground；
- 不允许 revocable active 与 hard 同时存在。

## 8. 与现有代码的接口

复用：

- `ForegroundReport` / `ApplyForegroundReport`（已修 Locked/IdleSec）；
- `processReport` + reportToken + process tree（用于 liveness/CPU）；
- yield/preempt 事件；
- `/api/state` 的 lease/audit。

新增：

- lease.claims（内部状态；v1 响应只增字段）；
- 可选的 `POST /api/leases/{id}/claims`：holder 主动释放/更新 claim；
- 审计事件：`claim_idle`, `claim_active`, `claim_released_holder_dead`, `claim_overlap_granted`, `claim_conflict`.

## 9. 分阶段

1. **P1 liveness**：holder-dead 30s 快速释放，不等 TTL；无行为风险。
2. **P2 foreground revocable**：cloud tasks 可选；60s idle → 后续前台可进；conflict yield。
3. **P3 CPU mCPU**：capacity=1000m，旧 `cpu=1` 兼容 500m；实测只观测。
4. **P4 Job 精确计量**（可选）：服务托管启动时使用。

## 10. 验收

- 死 holder 30s 内释放；不再等 TTL；
- cloud foreground claim idle 60s 后，后续前台任务 acquire 成功，审计含 overlap；
- claim 变 active 时，后来任务收到 yield；
- unknown/provider 缺失时仍保守拒绝；
- hard foreground 绝不重叠；
- 全量测试 + only-new 0 + 独立 verifier 复核。

## 11. 风险与回滚

- 误判 idle → 两个前台重叠：用 unknown 保守 + 60s 迟滞 + yield 兜底；
- 观测开销：10–15s 采样，仅观测；
- 回滚：claims 全是可选字段，旧客户端不传即回到当前行为；代码按 commit revert。
