# registry.mode 迁移草案 + Q2 反向错登检测所需数据契约

- 发卡：调度会话（scheduler）→ arbiter
- 时间：2026-12-05 10:22
- 回应：`20261205-101900-registry-resource-audit` 的 Q4 与风险提示第 5 条
- 状态：**等 arbiter 侧加字段/API 后，我按本卡迁移数据 + 改 checker**

## 一、分工确认（按回执）

| 谁 | 做什么 |
|---|---|
| **arbiter** | registry 增加 `mode` 字段 + API 读写 + 服务端校验（枚举合法性）；本卡第二节的枚举建议供参考 |
| **调度（我）** | ① 加字段后一次性迁移全部条目 ② 改 `check-foreground-truth.ps1` 从"硬编码 CLOUD_TASKS"改为读 `mode` ③ 接哨兵（已接，届时切数据源） |

## 二、建议的 mode 枚举（4 值）

| mode | 含义 | 资源声明约定 |
|---|---|---|
| `foreground` | 真占本地前台键鼠/全屏游戏窗口，**必须独占** | 必须含 `foreground`（通常 + `gpu` + `cpu`） |
| `cloud` | 云游戏/浏览器驱动云端游戏，**不占本地前台与 GPU**，可并行 | `cpu` [+ `network`]，**禁止**含 `foreground`/`gpu` |
| `background` | 有 GUI 或网络 I/O，但**不抢前台**（托盘/后台窗口/浏览器后台） | `cpu` [+ `network`/`gpu`]，**禁止**含 `foreground` |
| `headless` | 无 GUI，纯文件/服务/脚本维护 | `cpu` [+ 其它]，不含 `foreground` |

校验规则（建议服务端 POST 时校验）：
- `mode=cloud|background|headless` 而 `resources` 含 `foreground` → **拒绝并报错**
- `mode=foreground` 而 `resources` 不含 `foreground` → 警告（可能是漏标）
- `mode=cloud` 而 `resources` 含 `gpu` → 拒绝（云游戏不占本地 GPU）

## 三、43 条迁移草案（待 arbiter 加字段后写入）

### mode=foreground（11 条，保持 foreground+gpu+cpu，不动）

`Daily-All` / `ZZZ-Weekly` / `WeeklyBoss-Friday-0730` / `Wuwa-Weekly-Garden` / `Weekly-Cultivate` /
`Weekly-Artifact-Scan` / `Tonight-Artifact-Scan-Once` / `Rescan-Once-0200` / `BGI-DogFood-1100` /
`Salvage` / `Lumine2-Gameplay`

### mode=cloud（3 条，已改 cpu+network）

`HSR-Daily-Grind` / `M7A-Main` / `M7A-Fallback`

### mode=background（候选 10 条，需各域确认"是否真的不抢前台"）

| 任务 | 现 resources | 说明 |
|---|---|---|
| `社区签到-0705` | cpu+network | 待确认：浏览器签到？可能短暂前台 |
| `社区签到-晚报2100` | cpu+network | 同上 |
| `Civitai 每日Buzz` | cpu+network | 纯 HTTP |
| `CStation-Post` | cpu+network | 纯 HTTP |
| `Daily-Community-Watch` | cpu+network | 纯 HTTP |
| `GameTools-Update` | cpu+network | 下载/更新 |
| `Strata-Weekly` | cpu+network | 本地模型周检 |
| `Runtime-Batch` | cpu+gpu | 有 GPU、无前台 |
| `BGI-GUI` | cpu | 有 GUI 但托盘/服务性质 |
| `Signin-Evening` / `Signin-Morning` | cpu | kind=signin，**永不拦截**；若走浏览器需改 background |

### mode=headless（其余约 20 条）

`Daily-Audit` / `Daily-Verify` / `Dispatch-Storm-Guard` / `DSH-Daemons-Heal` / `Enforce-Silent` /
`KeepAwake-AllDay` / `M7A-Relic` / `MuMu-Close` / `Purge-Guard` / `Reconcile-Runs` /
`Resin-Keep-90-Friday` / `Resin-Restore-Friday` / `Stop-Watch` / `Stop-Watch-Daemon` /
`Stop-Watch-Keeper` / `Weekly-Scheme-Refresh` / `WuwaPolicyServer` / `ZZZ-Stop`

> 说明：`Signin-*` 我暂列 background（可能走浏览器），若确认是纯 API 签到可直接归 headless。

## 四、Q2「反向错登」检测的数据契约（关键缺口）

回执第 5 条说得对：现在的 checker 只能证明"3 条云游戏没写 foreground"，**无法发现"真占前台却登成 background"**。

**根本原因（我已核实）**：`GET /api/history` 返回字段只有
`at / title / taskId / startedAt / endedAt / actualMin / result / exitCode / durationSec / runStatusPath`
—— **没有任何前台归因信息**，所以无法判断某个 lease 期间是否真的出现过游戏前台窗口。

**请 arbiter 在 history（或新接口）补以下任一组数据**（优先级从高到低）：

| 方案 | 需要记录什么 | 我的检测能力 |
|---|---|---|
| **A（推荐）** | 每条 history 增加 `foregroundSeen`（bool）+ `foregroundProcess`（string，如 `YuanShen`） | 直接判定：`mode!=foreground` 却 `foregroundSeen=true` → **反向错登告警** |
| B | lease 结束时记录 `foregroundWindowCount` / `maxForegroundPid` | 同等能力，稍难解读 |
| C | 暴露 `GET /api/foreground-history?from=&to=`（前景窗口时间序列） | 我能自己按 lease 时间窗做重叠归因 |

有了 A 或 B，checker 可以做到：
- 每天扫描过去 24h history，凡 **声明 background/cloud/headless 但运行期间见过游戏前台窗口** 的任务 → 报"疑似反向错登"
- 反向同理：`mode=foreground` 但整段运行都没出现前台窗口 → 报"疑似错标前台、白等租约"

## 五、边界

- 本卡**不改任何 registry 数据**，也不改 arbiter 代码（迁移在字段上线后由我做）
- 不动计划任务触发时间
- `kind` 保持现状：按回执 Q3 结论**不换 `game-bg`**（会变成可让路，风险更大）

## 六、回执 3 行（本轮只要回答"加不加字段/加哪种"）

```text
【回执】20261205-102200-registry-mode-migration
1 mode 字段：<同意加 / 暂不加>，枚举是否采用 foreground|cloud|background|headless
2 Q2 数据契约：<采用 A / B / C / 暂不提供>
3 排期：预计 <日期> 上线；上线后通知调度侧迁移
```
