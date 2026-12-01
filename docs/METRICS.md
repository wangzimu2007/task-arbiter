# 资源趋势（T34）

主界面的「资源趋势」卡片：CPU / 内存 / 显存的历史采样 + 折线图（24 小时 / 7 天）。
**只做历史展示，不做通知/告警**；当前值仍看顶部 4 张状态卡（由 `/api/state` 的
`ledger` 实时给出）。

数据链路：探针 → 每 60 秒一行 CSV → `GET /api/metrics/history` 按桶聚合 → 前端内联
SVG 画图。

---

## 1. 采样

| 项 | 值 | 代码位置 |
| --- | --- | --- |
| 采样间隔 | **60 秒** | `internal/metrics/metrics.go` 的 `SampleInterval` |
| 启动行为 | 进程启动即先采一次，之后按间隔采 | `metrics.Sampler.Start` |
| 保留天数 | **7 天**（启动时裁一次 + 每天裁一次） | `internal/metrics/metrics.go` 的 `RetentionDays` |
| 写入方式 | `O_APPEND` 单行一次写入 + `fsync`；文件为空时先写表头 | `metrics.Append` |
| 裁剪方式 | 读 → 过滤 → 同目录临时文件 + `Rename` 原子替换；表头只留一行；解析不了的坏行保留 | `metrics.Prune` |

### 存储位置

`<数据目录>/logs/metrics.csv`

「数据目录」的推导（与局域网令牌同一个约定，见 `apibase.Server.MetricsLogPath`）：

1. `Server.MetricsLog`（测试/特殊部署显式指定）优先；
2. 否则 `<数据目录>/logs/metrics.csv`：
   - 服务端（`arbiter serve` / `arbiter service`）：`ARBITER_DATA_DIR`，未设置时是进程
     工作目录下的 `data/`（`cmd/arbiter/main.go` 的 `dataDir()`）；
   - 桌面端本地库模式：库文件（`ARBITER_DB` / exe 同目录 data / CWD data /
     `%LOCALAPPDATA%\arbiter\data`）所在目录；
   - 单测/裸跑（没有 DataDir、没有库）：当前目录下的 `logs/metrics.csv`。
3. 服务模式与本地库模式**只有一方在采**：桌面端连上 8787 时由服务进程采样，桌面壳
   不会重复写。

> 为什么不用 SQLite 表：趋势是高频旁路数据，CSV 追加不需要事务/迁移，坏了也不影响
> 主库；7 天 × 每分钟 1 行 ≈ 1 万行、不到 1 MB。

### CSV 字段

表头固定（`metrics.CSVHeader`，写入/裁剪/文档共用一处定义）：

```
at,cpu_pct,ram_used_mb,ram_total_mb,vram_used_mb,vram_total_mb,gpu_util_pct
```

| 列 | 含义 | 探针失败时 |
| --- | --- | --- |
| `at` | 采样时刻，RFC3339（带时区偏移） | 必有 |
| `cpu_pct` | CPU 使用率 %（0–100） | 留空 |
| `ram_used_mb` | 已用内存 MB（= 总量 − 可用） | 留空 |
| `ram_total_mb` | 物理内存总量 MB | 留空 |
| `vram_used_mb` | 显存已用 MB | 留空 |
| `vram_total_mb` | 显存总量 MB | 留空 |
| `gpu_util_pct` | GPU 利用率 %（nvidia-smi） | 留空 |

探针失败（例如没有 nvidia-smi、取内存失败）不会中断采样：该行照样写入、对应列留空，
这样「这个时刻采过样但探针全挂」也能在聚合里体现（`samples` 计数、曲线断开）。

采样示例：

```
at,cpu_pct,ram_used_mb,ram_total_mb,vram_used_mb,vram_total_mb,gpu_util_pct
2026-12-02T01:17:56+08:00,7.0,10240.0,16384.0,3072.0,8192.0,3.0
```

### 怎么调频率 / 保留天数

改 `internal/metrics/metrics.go` 顶部的两个常量，重新 build 部署即可：

```go
SampleInterval = 60 * time.Second // 采样间隔
RetentionDays  = 7               // 保留天数
```

裁剪在「启动时」与「距上次裁剪 ≥ 24 小时」各跑一次，不需要重启也能按新常量生效。
采样器支持 `metrics.Sampler{Interval, Retention, Now}` 字段注入，单测就是靠它跑毫秒级
循环，不需要等 60 秒。

---

## 2. API

### `GET /api/metrics/history`

新增端点（v1 没有；不影响任何既有响应，A/B 46 项对照不含它）。只读档（默认档）下
GET 天然放行（访问控制只拦写方法）。

**参数**

| 参数 | 可选值 | 默认 |
| --- | --- | --- |
| `range` | `24h` / `7d` / `30d` | `24h` |
| `bucket` | `1m` / `5m` / `15m` / `1h` | 按 range 自动：24h→`5m`、7d→`15m`、30d→`1h` |

非法参数返回 `400 {"error":"invalid_param","detail":"..."}`；只支持 GET（其它方法 405）。

**返回**

```json
{
  "ok": true,
  "range": "24h",
  "bucket": "5m",
  "from": "2026-12-01T10:00:00+08:00",
  "to": "2026-12-02T10:00:00+08:00",
  "source": "data/logs/metrics.csv",
  "points": [
    {
      "t": "2026-12-02T09:50:00+08:00",
      "cpu": 12.5, "cpuMax": 20,
      "ramPct": 62.5, "ramMax": 65,
      "ramUsedMB": 10240,
      "vramPct": 37.5, "vramMax": 40, "vramUsedMB": 3072,
      "gpuUtil": 3, "gpuMax": 9,
      "samples": 5
    }
  ]
}
```

| 字段 | 说明 |
| --- | --- |
| `t` | 桶起点（RFC3339；按 `bucket` 对齐） |
| `cpu` / `cpuMax` | 桶内 CPU 使用率平均值 / 最大值（%） |
| `ramPct` / `ramMax` | 内存使用率（已用/总量）平均值 / 最大值（%） |
| `ramUsedMB` | 内存已用平均值（MB） |
| `vramPct` / `vramMax` / `vramUsedMB` | 显存使用率 / 已用（无 GPU 数据时为 `null`） |
| `gpuUtil` / `gpuMax` | GPU 利用率平均值 / 最大值（%） |
| `samples` | 桶内采样行数（含探针全挂的行） |

规则：

- 只聚合落在 `[now-range, now]` 里的采样；未来时间戳忽略；
- **空桶跳过**（不输出全 null 的点），前端按真实时间连线，断档自然断开；
- 所有指标都没有的桶仍然输出（`samples>0`、其余为 `null`），用来表达「采过样但探针挂了」；
- 文件不存在 / 时间窗内没有采样 → `200` + `points: []`（空数组，不是 404、不是 null）；
- 读文件出现权限/IO 错误 → `500 {"error":"io_error"}`（不能假装「没有历史」）。

curl 示例：

```bash
curl -s 'http://127.0.0.1:8787/api/metrics/history?range=7d&bucket=15m'
```

### 桌面端绑定

前端通过 Wails 绑定调用 `App.GetMetricsHistory(range, bucket)`（`cmd/desktop/main.go`），
内部转发到同一条路由；服务模式（连 8787）与本地库模式行为一致。

---

## 3. 前端图表

卡片位置：4 张状态卡之后、折叠列表之前（主界面第一屏可见）。**只画历史**，当前值卡片
保持原样。

- **三条折线**：CPU / 内存 / 显存，均为 0–100% 占用率；各带渐变面积、网格线、
  y 轴 0/50/100% 刻度、x 轴首尾时间；hover 显示竖线 + 最近桶的数值（自定义 tooltip，
  不依赖 `title`）；
- **右上切换**：`24 小时` / `7 天`，默认 24h；旁边显示「每桶 5 分钟 · 共 288 个样本」
  这类 meta（桶间隔按响应里的 `bucket` 本地化）；
- **无 GPU**：显存列全空时不画显存线、隐藏显存图例，显示「无 GPU 数据」提示；
- **三态**：加载中 / 空数据（「还没有采样数据（服务启动后每 60 秒记录一次）」）/
  错误（显示详情 + 重试按钮）；加载、错误、空态时图表隐藏，只有状态行；
- **颜色**：三色走主题 token，不写死：
  - `--metric-cpu` / `--metric-ram` / `--metric-vram`（`:root` 默认深色系）；
  - `html[data-theme="dark"]` 里覆盖成亮色变体（`#ffa94d` / `#69db7c` / `#74c0fc`），
    7 套主题（paper / dark / morandi / indigo / forest / amber / mono）下都按 token 渲染；
- **i18n**：所有文案走 `t()`，key 是 `metrics.*`（zh / en 各一套，含桶间隔与样本数模板）；
  语言切换后动态区块重画；
- **无第三方库 / 无外部资源**：内联 SVG + 原生 JS，图表不引 chart.js/echarts/d3；
- **刷新**：启动拉一次，之后每 60 秒刷新；页面隐藏时跳过；切 24h/7d 立即重拉。

前端纯函数（桶自动选择 / 点序列转换 / 百分比与时间格式化 / SVG path 生成 / hover 最近点）
在 `cmd/desktop/frontend/dist/index.html` 的「metrics 纯函数」区块里，
`metrics.test.js` 用 vm 抽取同一段源码跑断言。

---

## 4. 测试与排障

```powershell
# Go：采样/裁剪/聚合/API/桌面绑定
go test -count=1 ./internal/metrics ./internal/api ./cmd/desktop

# 前端纯函数 + 源码断言
node cmd/desktop/frontend/metrics.test.js

# headless 场景（stub GetMetricsHistory：卡片渲染 / 切 7d 传参 / 无 GPU / 空数据）
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/ui-headless-test.ps1 -Scenario t34-metrics
```

排障顺序：

1. 看文件在不在：服务的 `<数据目录>/logs/metrics.csv`（Windows 服务通常看服务工作目录
   下的 `data/logs/`；桌面端本地库模式看库文件同目录的 `logs/`）；
2. 看行数与时间：`Get-Content <path> -Tail 3`，每行 `at` 是否在近 7 天内、该列是否有值；
3. 看 API：`curl http://127.0.0.1:8787/api/metrics/history`，`points` 是否非空；
4. 无 GPU：确认本机有 `nvidia-smi`（探针走它），没有就只能看到 CPU/内存两条线；
5. 界面空态：服务刚启动时第一个 60s 周期内只有 1 个样本，24h/5m 桶也能画出单点
   （单点不画线，属于正常：折线需要至少 2 个点）。

已知边界：

- 只保留 7 天，更早数据按设计删除（要长期留存请自行备份 CSV）；
- 采样写失败只记日志、不影响服务（旁路数据，不能挡住租约主流程）；
- 采样器按「单写入方」设计：服务进程与桌面本地库模式不会同时采同一份文件（连服务时
  桌面壳只读）。
