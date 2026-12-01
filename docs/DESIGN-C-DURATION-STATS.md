# 分支 C 设计：`GET /api/duration-stats`

> 目标：把 `logs/durations.csv` 里的实测耗时聚合成 JSON，让校准脚本不用自己解析 CSV。
> 契约：**只增不改**——新端点，v1 没有，也不影响任何现有响应。

## 1. 数据源

`logs/durations.csv`（由 `POST /api/release` 追加）：

```
at,title,taskId,startedAt,endedAt,actualMin,result
2026-12-01 05:19:34,"Daily-All",task-904f875e,...,69.5,ok
```

目录受 `ARBITER_LOG_DIR` 控制，与写侧一致。

## 2. 响应（200）

```json
{
  "ok": true,
  "generatedAt": "2026-12-01T09:30:00+08:00",
  "source": "logs/durations.csv",
  "items": [
    {
      "name": "Daily-All",
      "samples": 3,
      "medianMin": 69.5,
      "maxMin": 69.5,
      "suggestedMin": 84,
      "lastMin": 69.5,
      "lastAt": "2026-12-01 05:19:34"
    }
  ]
}
```

字段说明：
- `name`：任务标题（与登记表的 `name` 对齐，可直接拿去 `POST /api/registry`）
- `samples`：样本数；`< 3` 时前端/脚本应只作参考
- `suggestedMin`：`max(1, ceil(maxMin × 1.2))`，与 `calibrate-durations.ps1` 同一算法
- `items` 按 `samples` 降序

## 3. 边界

| 情况 | 行为 |
|---|---|
| CSV 不存在 | 200，`items: []`，`source` 照常返回（前端显示"没有数据"） |
| `os.Open` 失败且**不是**"文件不存在" | **500 `{"error":"io_error"}`**（权限/IO 错误不能假装成功） |
| 某行解析失败（`*csv.ParseError`） | 跳过该行，`skipped++`，继续读 |
| **持久**读错误（CSV 是目录、网络盘掉线） | `skipped++` 后 **break**，200 返回；否则会死循环烧 CPU |
| `actualMin` 为负 / 非数字 / `NaN` / `Inf` | 跳过并计 `skipped`（NaN/Inf 会让 JSON 编码失败，变成 200 + 空体） |
| 空标题 | 计 `skipped`；表头 `title` 不计 |
| 非 GET/HEAD | **405 `method_not_allowed`** |
| 同名任务大小写不同 | 按原样分组（与登记表一致，不做归一化） |

可选参数：`?name=Daily-All` 只返回该任务（方便脚本单查）。

## 4. 实现要点

- 新文件 `internal/api/durationstats.go`（+ `durationstats_test.go`），**不动现有 handler**
- 路由加在 `server.go` 的路由表末尾，一行
- 每次请求都读 CSV（文件小、几百行）；不做缓存，避免"改了文件还看到旧数"
- 读文件用 `os.ReadFile` + `encoding/csv`；大文件防御：超过 8 MB 只读末尾 8 MB

## 5. 测试

| 用例 | 断言 |
|---|---|
| 三条样本 | `samples=3`、`median`/`max`/`suggested` 计算正确 |
| 只有 1 条 | `samples=1`，`suggested = ceil(值×1.2)` |
| 文件不存在 | 200 + `items: []` |
| 坏行混入 | 跳过坏行，其余正常，`skipped ≥ 1` |
| `?name=` 过滤 | 只返回匹配项 |

## 6. A/B 关系

`ab_compare.py` 的 46 步**不包含**这个端点（v1 没有）。因此：
- 不需要加 norm
- 但要确认新增路由不影响既有 46 步（跑一次 A/B 看 0 差异即可）

## 7. 和校准脚本的衔接

`calibrate-durations.ps1` 已改造完成，参数与语义：

| 参数 | 作用 |
|---|---|
| `-Base` | **登记表**所在 arbiter（默认自动探测，通常 v1 的 8787） |
| `-StatsBase` | **`/api/duration-stats`** 所在实例（默认自动探测 v2、**排除 8787**） |

为什么拆两个地址：v1 没有这个端点（实测 404）。所以脚本会：

1. 先问 `$StatsBase/api/duration-stats`；命中时表头写「样本=全部历史」，`-Days` 不生效（API 不分窗口）
2. 端点不可用（404 / 老版本二进制）→ 回退解析 wrap 日志 + `logs/durations.csv`，表头写「近 N 天」
3. 两条路径**互斥**（`if (-not $apiUsed)` 包住整段日志解析），避免样本重复累加

算法只有服务端一处（`ceil(max × 1.2)`，最小 1）；脚本回退路径里保留同样公式，属纯兜底。
`-Apply` 写回仍受 `MinSamples`（默认 3）限制。
