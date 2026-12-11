# 校历（school calendar）

状态：2026-12-11 接入。**只读/只做接口，不做编辑 UI。**

## 接口

### GET /api/calendar?date=YYYY-MM-DD

```json
{
  "ok": true,
  "date": "2027-01-04",
  "term": "2026-2027 秋季学期",
  "weekNo": null,
  "isTeachingDay": false,
  "inBreak": true,
  "reason": "学期内停课/假期",
  "configured": true
}
```

- `date` 省略 = 服务当前时间。
- `isWeekend` / `isMakeupWorkday` 是**事实字段**：前者表示周六/周日，后者表示命中启用中的 `makeupWorkdays`；不参与结论判定。
- `isTeachingDay` = 在学期教学期内且非假期，**不排除周末**；判断“当天有没有课”请结合 `isWeekend`、课表 `days` 与各域口径。
- 未配置或 JSON 损坏：`configured=false`，`currentWeek` 回退旧 `termStart` 线性算法（fail-open）。

### PUT /api/calendar

整份覆盖，写前备份旧版到 `<数据目录>/school-calendar.bak-<yyyyMMdd-HHmmss>.json`。响应返回 `version`；写入可带 `If-Match: "<version>"`，不一致返回 409 `calendar_version_mismatch`。

数据与 D-0 `tools\signin-calendar.json` 同构，新增可选 `terms`：

```json
{
  "terms": [
    {
      "name": "2026-2027 秋季学期",
      "start": "2026-09-14",
      "end": "2027-01-15",
      "teachingStart": "2026-09-14",
      "teachingEnd": "2027-01-03"
    }
  ],
  "holidays": [
    {"name": "停课考试期", "start": "2027-01-04", "end": "2027-01-15", "enabled": true}
  ],
  "makeupWorkdays": [],
  "dateOverrides": []
}
```

最低校验：JSON 可解析、日期合法、`end >= start`、term 不重叠、teaching 范围在 term 内、dateOverrides 不重复、timezone 是合法 IANA 名。**`start`/`end` 均为 inclusive（含当天）**；OneRoster/Aeries 的 exclusive end 导入时要减一天。`enabled=false` 的假期/覆盖忽略。

## 行为

- `/api/state.currentWeek`：有 `terms` 时按当前学期第 1 周起算；假期/停课/学期外为 `null`，不再线性增长。
- `/api/state.legacyWeek`：旧 `termStart` 线性周次，只读兼容；新代码不要用。
- `/api/state.schoolCalendar`：只增字段，返回 `term/weekNo/isTeachingDay/inBreak/reason/configured`。
- `/api/state.awayWindows`：校历存在且当天非教学日时，不生成课表类 away。
- `/api/state.currentAway`：同样过滤停课/假期。
- 旧 `/api/state.calendar` 仍是课表块数组，未改名；校历走 `schoolCalendar`。

## 验收样例（2027 春季校历）

- `2027-01-04`：`weekNo=null`、`isTeachingDay=false`、`inBreak=true`、`awayWindows=[]`。
- `2027-02-22`：`weekNo=1`、`isTeachingDay=true`、`inBreak=false`。
- `2026-12-11`（秋季）：`weekNo=13`。

## 区间查询与 meta

- `GET /api/calendar?from=2027-01-01&to=2027-01-15`：最多 366 天，返回 `days[]` + `version`。
- `GET /api/calendar/meta`：返回 `configured/version/timezone`。
- 临时 free/reserved 不再写成课表块，统一走既有 `POST /api/status-overrides`（`date/endDate/start/end/status=free|reserved`，窗口到期自动失效），并保留审计/列表/删除入口。