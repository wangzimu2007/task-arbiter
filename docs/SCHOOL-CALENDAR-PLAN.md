# 校历接入方案（调研 + 对照 + 路线）

- 日期：2026-12-11
- 范围：A-1 task-arbiter v2 的校历/周次/教学日层
- 关联：`docs/CALENDAR.md`、`CARD-D0-A1-20261211-校历接口.md`

## 一、结论

**当前做法方向正确，适合作为单校/单用户的 MVP；不建议现在推翻重做，也不建议马上抽象成“通用工作周期”。**

已经做对的：

- 学期边界与具体日期分离；旧 `calendar` 课表块不删，新增 `schoolCalendar` 字段；
- 写接口整份覆盖 + 旧版备份，读接口按日期查询；
- 缺失/坏 JSON fail-open 回旧 `WeekOf`，不会因为校历故障阻断调度；
- 临时 free 用“高优先级 availability 块”覆盖保留段，符合日历可用的常规做法。

需要补的，不是再加一张校历表，而是把**语义、校验、并发和消费契约**补齐。

## 二、外部做法对照

| 来源 | 关键做法 | 对本项目的含义 |
|---|---|---|
| [Ed-Fi School Calendar Best Practices](http://docs.ed-fi.org/reference/data-exchange/data-standard/3/model-reference/school-calendar-domain/best-practices/) | `Session` 表学期，`Calendar` 表一组日期，`CalendarDate` 表某天类型（教学日/假期/天气日）；多个年级/学生可有不同 Calendar | 单用户可把三者合成一个文档；若将来多年级/多学校，必须拆“学期定义 / 日期事实 / 例外”，不能只靠一个 terms 数组 |
| [OneRoster 1.2 academicSession](https://github.com/Ed-Fi-Alliance-OSS/Ed-Fi-API-Specifications/blob/main/api-specifications/oneroster/oneroster-api-1.2.yaml) / [Aeries 映射](https://support.aeries.com/support/solutions/articles/14000085077-aeries-to-oneroster-data-mapping) | 学期有 startDate/endDate；Aeries 示例明确 **endDate 是 exclusive**（D2+1 天） | 我们的 `end` 目前是 inclusive；必须写死口径并做适配，不能“看着像同构”就直接互换 |
| [RFC 5545 iCalendar](https://datatracker.ietf.org/doc/rfc5545/) | 重复事件用 RRULE，例外用 EXDATE；日期时间带 TZID | 假期/停课本质是 recurrence exception；当前 `holidays/dateOverrides` 是简化实现，够单校使用 |
| [RFC 7953 Calendar Availability](https://www.rfc-editor.org/rfc/rfc7953.txt) | 可用性用 `VAVAILABILITY` + `AVAILABLE`，优先级让新可用性覆盖默认可用性；PRIORITY 值越小优先级越高 | 我们临时 free 块用 priority=100 覆盖保留段，思路一致；但应把“临时可用覆盖”建模成显式 override，而不是伪装成课表块 |
| [Strath 教学日历政策](https://www.strath.ac.uk/media/ps/cs/gmap/academicaffairs/policies/Policy_on_the_Academic_Year_and_Teaching_Calendar.pdf) | 教学年按连续周编号，教学结构包含教学/评估/假期；周编号是排课基准 | 学术周次应显式存“第 1 周起始 Monday”，不能从任意 termStart 线性推；当前 `terms.teachingStart` 方向对，但要校验周一 |
| [busdays](https://pypi.org/project/busdays/0.2.0/) / 业务日历库 | 周末掩码 + holidays + 规则优先级；排除规则先于包含规则 | `isTeachingDay` 需要明确“周末、调休、假期、单日覆盖”的优先级，不能只按 holiday 判断 |

## 三、当前实现对照

### 保留

1. `GET /api/calendar?date=`；`PUT /api/calendar` 整份覆盖；D-0 负责数据。
2. `terms` 含 `start/end/teachingStart/teachingEnd`；`currentWeek` 按学期算，假期为 `null`。
3. `awayWindows/currentAway` 过滤非教学日；旧 `calendar` 块与 POST 不变。
4. fail-open、旧版备份、无编辑 UI。

### 必须补（P0）

1. **日期口径写入 schema**：`end` inclusive；提供导入适配时把 OneRoster/Aeries 的 exclusive end 减一天。文档和校验都要写，避免半年后接第二个数据源时错一天。
2. **时区**：`timezone` 字段（默认 `Asia/Shanghai`）；服务端按该时区解释日期，不依赖进程本地时区。
3. **一致性校验**：
   - term 之间不得重叠；`teachingStart/End` 必须在 term 内；
   - holiday 可与 term 重叠（停课），但不得 start>end；
   - dateOverride 必须落在唯一日期；重复日期取最后一条并 warn；
   - makeupWorkday 与 holiday 同日时，明确“调休上班优先”还是拒绝，建议拒绝并让人工修数据。
4. **`currentWeek` 类型契约**：配置 terms 后允许 `null`；在 `docs/API-v1.md` 明确“消费方必须处理 null”，并给旧客户端保留 `termStart` 线性值作为 `legacyWeek` 只读字段。
5. **写并发**：`PUT` 加 `version`/`If-Match`（或 `ETag`），防止 D-0 和别的脚本同时整份覆盖；当前只有备份，没有冲突检测。
6. **测试**：1/4、2/22 已覆盖；补 12/11=13 周、周末、调休日、结束日当天/次日的边界。

### 建议做（P1）

1. **显式 availability override**：把“用户离开电脑/临时 free”从课表块改为 `/api/availability/overrides`（带 TTL、自动过期、可审计），底层仍可映射到 priority 块；当前临时块能用，但会留在课表列表里，语义混。
2. **`GET /api/calendar?from=&to=`**：一次取区间；D-0/前端都少循环。
3. **`/api/calendar/meta`**：版本、来源、更新时间、校验 warning，便于排障。
4. **区分 away 与 reserved**：校历只过滤“课表类 away”；`reserved` 是用户手动保留（09:00–24:00），**不应**因为放假自动消失。当前没有过滤 reserved 是合理的，但要在文档写清，避免下一个会话“好心”改错。
5. **数据拆分**：单用户继续用 Settings blob；若未来多校/多年级，按 Ed-Fi 拆 `Session`/`CalendarDate`，不要在一个 terms 数组里加 grade 字段。

### 不建议

1. 现在就把 `term/holidays` 抽象成 `workPeriods/blackoutDays` 通用模型：只有一个用户、一个学校，过早抽象会增加迁移成本。
2. 用 ISO 8601 周号替代教学周号：教学周是校历语义，不是自然周；两者可并存，但不能混用。
3. 用 `currentWeek=0` 代替 `null`：0 会被误判为“第 0 周”，nullable 更准确；代价是消费方要兼容。
4. 让校历自动过滤用户 reserved：reserved 是“我在用电脑”，不是“有课”。

## 四、目标接口（建议）

```text
GET  /api/calendar?date=2027-01-04
GET  /api/calendar?from=2027-01-01&to=2027-01-15
PUT  /api/calendar           # If-Match: "<version>"；整份覆盖，写前备份
GET  /api/calendar/meta      # version/timezone/source/updatedAt/warnings
```

`GET /api/state` 保持：

```json
{
  "currentWeek": null,
  "legacyWeek": 16,
  "schoolCalendar": {
    "term": "2026-2027 秋季学期",
    "weekNo": null,
    "isTeachingDay": false,
    "inBreak": true,
    "reason": "学期内停课/假期"
  }
}
```

- `currentWeek`：校历语义；假期/学期外 `null`。
- `legacyWeek`：旧线性值，只读兼容；新代码不要用。
- `schoolCalendar.weekNo` 与 calendar API 一致。

## 五、落地顺序

| 阶段 | 内容 | 验收 |
|---|---|---|
| P0（1–2 天） | timezone、inclusive/exclusive 文档、一致性校验、If-Match、legacyWeek、边界测试 | 坏数据被拒；并发 PUT 返回 409；1/4、2/22、边界测试绿 |
| P1（2–3 天） | availability override、区间查询、meta、临时 free 从课表块迁出 | 临时 free 自动过期；课表列表不混入“用户离开”块 |
| P2（可选） | 多 Calendar/多年级/工作周期适配 | 只在出现第二个学校/团队时做，不提前 |

## 六、判断

你要的“学生优化 + 可推广到工作周期 + 可写入/可调用”，当前实现完成了**单学校的学生场景 MVP**和读取/写入接口；可推广性在概念上成立，但代码字段仍是学校语义。

**最合适的下一步不是重写，而是先把 P0 的语义/校验/并发补齐，再决定是否做 P2 抽象。** 这样既不损失旧日历，也不会让一个校历 JSON 在半年后变成新的技术债。

## P2 决策（2026-12-11）

**暂不做**：当前只有一个学校/一套 Calendar，没有第二个 Calendar 或工作周期使用方。按计划“只在出现第二个学校/团队时做”，现在引入 `periods/workStart/blackoutDays` 抽象会增加迁移成本且没有验收对象。等第二使用方出现，再按 Ed-Fi Session/Calendar/CalendarDate 拆分。
### P2 defer 证据（2026-12-12）

- 生产 `Settings.SchoolCalendar` 只有一套 terms，没有 `calendars[]` 或第二套 Calendar；
- 当前唯一使用方是 D-0 单校/单年级，没有第二个学校或工作周期验收对象；
- 因此不实现 Ed-Fi 式多 Calendar 抽象，避免无验收对象的投机代码。出现第二使用方时按 `Session/Calendar/CalendarDate` 拆分。