# 请复核：arbiter 登记表 42 条的资源声明是否与真实运行模式一致

- 发卡：调度会话（scheduler）→ arbiter/各域
- 时间：2026-12-05 10:19
- 背景事故：**崩铁云游戏链被登记成前台任务，导致连续几天误判"与原神抢前台"**

## 一、已确认并修正的错登（3 条，仅供知悉，无需重做）

| 任务 | 改前 | 改后 | 真实模式 |
|---|---|---|---|
| `HSR-Daily-Grind` | `foreground+gpu+cpu+network` | **`cpu+network`** | 云游戏后台（`m7a-hsr-daily.ps1` L12 自注「云游戏后台运行，不占本地前台/GPU，可与原神并行」）|
| `M7A-Main` | 同上 | **`cpu+network`** | 同上（浏览器驱动云端游戏，chrome `--remote-debugging-port=9222`）|
| `M7A-Fallback` | 同上 | **`cpu+network`** | 同上 |

三条 title 同时加了「云游戏后台，不占本地前台/GPU」标注（registry 没有 notes 字段，模式标注只能进 title）。

**错登的实际代价（实测数据）**：

- 每天 04:05 HSR 申请前台租约被拒 → 等满 10 分钟 → `fail-open` 硬闯 → **白丢 10 分钟窗口**
- 修好后同一调用：**64 秒 → 3.6 秒**，且从「未拿到租约、跳过进程树上报」变成「真租约 + 上报成功 + 正常释放」
- 期间多个会话（含调度自己）读到 registry 就判「HSR 与 Daily-All 冲突」，**连续误判多次**

## 二、请复核的四个问题

### Q1（重要）现有 11 条 foreground 里，还有没有"其实不占前台"的？

| # | 任务 | 当前 resources | durationMin | 请确认：真占本地前台？ |
|---|---|---|---|---|
| 1 | `Daily-All` | foreground+gpu+cpu | 84 | ☐ 是 ☐ 否 |
| 2 | `ZZZ-Weekly` | foreground+gpu+cpu | 90 | ☐ 是 ☐ 否 |
| 3 | `WeeklyBoss-Friday-0730` | foreground+gpu+cpu | 180 | ☐ 是 ☐ 否 |
| 4 | `Wuwa-Weekly-Garden` | foreground+gpu+cpu | 160 | ☐ 是 ☐ 否 |
| 5 | `Weekly-Cultivate` | foreground+gpu+cpu | 70 | ☐ 是 ☐ 否 |
| 6 | `Weekly-Artifact-Scan` | foreground+gpu+cpu | 60 | ☐ 是 ☐ 否 |
| 7 | `Tonight-Artifact-Scan-Once` | foreground+gpu+cpu | 50 | ☐ 是 ☐ 否 |
| 8 | `Rescan-Once-0200` | foreground+gpu+cpu | 30 | ☐ 是 ☐ 否 |
| 9 | `BGI-DogFood-1100` | foreground+gpu+cpu | 20 | ☐ 是 ☐ 否 |
| 10 | `Salvage` | foreground+gpu+cpu | 2 | ☐ 是 ☐ 否 |
| 11 | `Lumine2-Gameplay` | foreground+gpu+cpu | 60 | ☐ 是 ☐ 否 |

### Q2（反向）有没有"实际占前台却登记成后台"的？

这种情况会让两个前台任务被放行并发，后果比错标前台更严重（真抢前台且无保护）。
重点怀疑：`Daily-Audit` / `Daily-Community-Watch` / `Daily-Verify` / `ZZZ-Stop` / `M7A-Relic` 这些 `cpu`/`cpu+network` 条目，是否真的完全不碰前台/键鼠？

### Q3 `kind` 与显存记账是否合理

- 云游戏类目前仍是 `kind=game` → `needDefaultsGB.game` = 12GB RAM / **8GB VRAM**
- 但已去掉 `gpu` 资源，所以 VRAM 不再被计入槽位 —— 这个组合是否会让 `ledger`/`vram` 统计口径不一致？
- 是否应改用 `kind=game-bg`？注意 `game-bg` 默认是 12GB/**10GB** VRAM，比 `game` 还高，**直接换可能反而更糟**

### Q4 是否要在 registry 里加一个模式字段

现在只能把「云游戏后台」写进 title。若要机器可读，建议 registry 增加 `mode` 字段（如 `foreground` / `cloud` / `background`），校验工具直接读它，不必再解析中文 title。**要不要加、谁改代码**，请 arbiter 侧定。

## 三、已就绪的校验工具（复核后用它验收）

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File E:\tools\bgi-scan\tools\check-foreground-truth.ps1
```

- 输出两张清单：**云游戏后台任务**（可并行）/ **真占前台自动化**（才需要错开）
- 不一致时 **exit 1** 并点名（云游戏类又写了 foreground/gpu、或 title 与 resources 矛盾）
- 已接入 **06:30 哨兵**，每天自动检查，异常推微信
- 维护方式：新增/改模式的云游戏任务，只需改 registry + 该脚本顶部的 `CLOUD_TASKS` 列表

## 四、边界

- 我只改了上述 3 条的 `resources` 与 `title`，**没有动** `enabled` / `preapproved` / `priority` / 计划任务触发时间
- 本卡是**复核请求**，不是要求重做修复；发现其它错登时请回执告知，由调度侧统一改 registry（arbiter 规则归调度，见 HANDOFF L96 分工矩阵）

## 五、回执 5 行

```text
【回执】20261205-101900-registry-resource-audit
1 Q1 结论：11 条 foreground 中，不占前台的还有 <任务名 / 无>
2 Q2 结论：误登为后台但真占前台的有 <任务名 / 无>
3 Q3 结论：kind/显存记账 <合理 / 建议改成 ...>
4 Q4 结论：registry 是否加 mode 字段 <加 / 不加>，由 <谁> 改
5 风险提示：<其它需要调度侧修改的登记项 / 无>
```
