# CARD-2 交接：/api/release 真实执行结果字段

- 卡片：`D:\AI\language-rewrite\.handoff\dispatch-20261203\modules\CARD-2-release-result-fields.md`
- 仓库：`E:\task-arbiter-v2`（仅 Go，未改 `E:\tools`）
- 状态：完成，已部署服务 pid 40928（部署后）并实测三条 curl

## 改动

- `internal/api/tasks/mutate.go`
  - release 请求新增可选 `exitCode` / `durationSec` / `runStatusPath`，并兼容 `taskId` 键（老 `id` 不变）。
  - 校验：exitCode 0..255；durationSec >=0 且有限；runStatusPath 最长 512；不读文件。
  - 匹配租约后把字段传给 `RecordDuration`；不传字段 = 老行为。
- `internal/apibase/duration.go`
  - 既有 history 存储 `durations.csv` 扩展三列：`exitCode,durationSec,runStatusPath`；老行只有前 7 列，读回为 null。
  - `DurationRecord` 新增 nullable 字段；`ReadDurations` 同秒按 seq 逆序（后写优先）。
  - `RecordDuration` 用 `encoding/csv` 写，正确转义 title/path 中的逗号/引号。
- `internal/api/durationstats.go`：有 `durationSec` 时优先用它（秒/60），否则保持 actualMin。
- 测试：`internal/apibase/duration_fields_test.go`、`internal/api/release_fields_test.go`。

## 存储说明（与卡片的偏差）

仓库实际没有 SQLite run/history 表；`/api/history` 读的是 `logs/durations.csv`。
按卡片“优先复用现有记录、不新开表”，在既有 CSV 记录上扩三列，未新开 SQLite 表。
老 CSV 行不受影响，读到的新字段为 null。

## 验收输出（2026-12-03 21:31）

```text
curl 1 旧调用: 200 {"actualDurationMin":0,"ok":true,"released":"task-f0a7e2d5","result":"ok"}
curl 2 新字段: 200 {"actualDurationMin":0,"ok":true,"released":"task-0f716219","result":"ok"}
curl 3 history limit=1:
{"items":[{"at":"2026-12-03 21:31:13","title":"CARD2-new-d27ad6","taskId":"task-0f716219","startedAt":"2026-12-03 21:31:12","endedAt":"2026-12-03 21:31:13","actualMin":0.02,"result":"ok","exitCode":4,"durationSec":12.5,"runStatusPath":"E:\\tmp\\r.json"}],"retentionDays":0,"total":159}
curl 4 非法 exitCode=300: 400
```

## 门禁

- `go build ./cmd/... ./internal/...` = 0
- `go vet ./cmd/... ./internal/...` = 0
- `go test -p 1 ./cmd/... ./internal/...` = 0
- `go build ./...` / `go vet ./...` 仍被既有 `data\backups: Access is denied` 挡住（非本卡改动）

## 回滚

`git revert <CARD-2 commit>`。老 CSV 前 7 列不变，回滚不影响老记录。
