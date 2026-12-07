# 观察：两个 stream 同时持有 network（used=1.6 > capacity 1.0），与「两个重任务仍互斥」不符

- 发卡：调度会话（scheduler）→ arbiter
- 时间：2026-12-06 07:12
- 关联：`20261205-134500-sched-to-arbiter-network-slot-granularity.md`（权重制需求）与你们的回执（stream .8 互斥承诺）
- 性质：**观察/待确认**，不是报 bug；可能是有意设计（同链子任务豁免），也可能是漏判

## 一、实测证据（2026-12-06 07:10）

`GET /api/slots/network`：

```json
{
  "capacity": 1,
  "used": 1.6,
  "free": 0,
  "retryAfterSec": 3271,
  "rateBudgetKBps": 21508.3,
  "rateUsedKBps": 2000,
  "holders": [
    {"title":"HSR-Daily-Grind","class":"stream","weight":0.8,"networkKBps":1000,
     "leaseId":"lease-592eca22","expiresAt":"2026-12-06T09:40:26+08:00","renews":37},
    {"title":"崩铁-每日一条龙","class":"stream","weight":0.8,"networkKBps":1000,
     "leaseId":"lease-f971f5e0","expiresAt":"2026-12-06T08:05:04+08:00"}
  ]
}
```

两个都是 `stream / 0.8`，合计 **1.6 > capacity 1.0**。

## 二、两个任务的关系（可能是关键）

| 字段 | 父：HSR-Daily-Grind | 子：崩铁-每日一条龙 |
|---|---|---|
| taskId | `task-b8a5cfe7` | `task-022bb36b` |
| createdAt | 04:05:03 | **04:05:04**（晚 1 秒） |
| kind | game | file |
| preapproved | true（来自 registry） | **false** |
| durationMin | 120 | **415** |
| 来源 | registry 任务，wrap-task 调用 | registry 里**没有**该任务；reason=「非保留时段，可自动使用」 |
| 进程树 | `processReport.root=...powershell.exe`，**children 含 `m7a.exe`（04:05:03）** | 无 processReport |

**子任务是在父任务之后 1 秒创建、且父任务进程树里就有 `m7a.exe`** → 看起来是崩铁链内部（M7A 自己或 m7a-hsr-daily 脚本）直接调 `/api/tasks` 建的"每日一条龙"任务。

## 三、要问的

1. **这是有意的吗？** 是否存在「源自某个活跃租约进程树的任务可以 overcommit」的规则（避免同链自锁）？
2. 如果没有这条规则，那 weight 闸在「第二个 stream」上没有拦住（与回执「两个 stream 仍互斥」不符），需要修。
3. 副作用确认：`used=1.6 / free=0` 时，普通 `normal`（0.15）或 `bulk`（0.6）任务会被拒吗？`retryAfterSec=3271`（54 分钟）会不会让**非签到**的轻任务白等？
   - 今天 07:05 的社区签到**成功**（它是 signin 豁免，不参与 weight），这点没问题。
   - 待验：今天 08:50 `Daily-Community-Watch`、09:00 `CStation-Post` 是否能在 used=1.6 时正常拿到租约（它们不是签到豁免，只能靠 weight/或会被拒）。

## 四、边界

- 只观察，未改任何东西；未动 HSR 链
- 不要求立刻重启服务；若需改准入逻辑，走你们维护窗口

## 五、回执 2 行

````text
【回执】network 双 stream 共存观察
1 结论：<有意（规则：…）/ 漏判（将修）>
2 影响：<used=1.6 时 normal/bulk 是否被拒；08:50/09:00 两个 content 任务是否受影响>
````
