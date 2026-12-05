# GPU 资源完整性（R 线）规划：峰值申报 / 超额审计 / 弹性 resize

> 2026-12-05 19:20；task-arbiter v2
> 决策：不在当前插队做完整动态 GPU 方案；分 R0/R1/R2 排入总规划。

## 结论

- **GPU 不做运行中动态 resize**；只做峰值申报 + 超额审计，涨资源必须释放/重新申请。
- **CPU/RAM** 可后续做 elastic resize；GPU 明确返回不支持。
- 当前优先级：U1–U5 grant（P0 UX）→ S2–S4（安全）→ R1（GPU 峰值准入）；R0 审计可搭下一次维护窗口。

## R0：只审计，不拦（建议下次维护窗口）

- 采集每个租约的 **declared vs observed**：
  - declared：`task.vramGB/ramGB` + kind 默认；
  - observed：CUDA 用 `nvidia-smi --query-compute-apps`；游戏/WDDM 用 GPU 性能计数器/ETW（先只做能拿到的）。
- 超申报写 `resource_overcommit` 审计 + state 明细；
- **不改准入、不杀进程、不阻断任务**；
- 目标：先找出哪些 automation 在低报，拿到真实数据。

## R1：GPU 峰值准入（U 之后、S 之后）

- GPU 任务必须按峰值申报；acquire 按峰值阻塞；
- 运行中申请更多 VRAM → `gpu_resize_unsupported`，只能释放再申请；
- 实际 > 申报 → 审计 + 阻塞新任务；不自动杀；
- 高优先级可对低优先级发 yield。

## R2：CPU/RAM 弹性 resize（更后）

- 只有 CPU/RAM 支持 `resize`；
- Windows Job Object 做内存/CPU 硬上限；
- GPU 仍无动态 resize。

## 为什么现在不做

1. U1–U5 是已排的 P0 UX，不能被 GPU 方案拖住；
2. GPU per-process VRAM 归因在消费级/WDDM 上不可靠，R0 要先拿数据；
3. 直接改峰值准入可能把现有低报任务全部拒掉，需要先审计/迁移；
4. 当前 network v3 测速/自动切换刚稳定，避免同时改两条核心路径。

## 排期建议

```text
现在 → U1–U5 grant
U 完成 → S2–S4 安全
同期/下次维护 → R0 审计-only
S 完成 → R1 GPU 峰值准入
之后 → R2 CPU/RAM elastic resize
```

## 回执

````text
【回执】GPU 资源完整性规划
1 结论：GPU 不做运行中动态 resize；先 R0 审计-only，R1 峰值准入排 U/S 之后，CPU/RAM resize 再后
2 排期：U1–U5 → S2–S4 → R1；R0 可搭下次维护窗口
3 风险：直接改峰值准入会拒掉现有低报任务；GPU per-process 归因在 WDDM 上不可靠
4 下一步：U1–U5 继续；R0 审计等维护窗口，不插队
````
