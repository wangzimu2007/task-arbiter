package apibase

import (
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// CurrentBlockInfo 返回当前生效的某类时间块（给 /api/state 的 currentAway / currentReserved）。
func CurrentBlockInfo(st *core.State, now time.Time, policy core.Policy) map[string]any {
	cal := SchoolCalendarInfo(st, now)
	if cal.HasTerms && !cal.IsTeachingDay {
		return nil
	}
	for i := range st.Timetable.Blocks {
		b := &st.Timetable.Blocks[i]
		if b.Policy != policy {
			continue
		}
		if !b.ActiveAt(&st.Timetable, now) {
			continue
		}
		start, end, ok := b.SpanOn(now)
		if !ok {
			continue
		}
		title := b.Label
		if title == "" {
			title = b.ID
		}
		return map[string]any{
			"title": title,
			"start": core.TimeOf(start),
			"end":   core.TimeOf(end),
		}
	}
	return nil
}

// AwayWindows 返回今天起 8 天内所有「可用时段」窗口（v1 的 awayWindows 语义）。
//
// 为什么放在基座：/api/state 的 awayWindows 字段与债务域的 /api/free-slots
// 返回的是同一份派生结果。两处各算一份不仅重复，还会在同一时刻给出互相打架的
// 答案（例如将来只改了一处），所以实现只留一份在基座。
func AwayWindows(st *core.State, now time.Time) []map[string]any {
	out := []map[string]any{}
	cal := SchoolCalendarInfo(st, now)
	for offset := 0; offset < 8; offset++ {
		day := now.AddDate(0, 0, offset)
		if cal.HasTerms && !SchoolCalendarAt(st, day).IsTeachingDay {
			continue
		}
		for _, b := range st.Timetable.Blocks {
			if b.Policy != core.PolicyFree || !b.ActiveOnDay(&st.Timetable, day) {
				continue
			}
			start, end, ok := b.SpanOn(day)
			if !ok {
				continue
			}
			out = append(out, map[string]any{
				"id": b.ID, "title": b.Label, "start": core.TimeOf(start), "end": core.TimeOf(end),
			})
		}
	}
	return out
}

// AccessView 是给其他域/脚本的准入契约：只看 canRun/freeUntil，
// 不要把 currentAway.title 或固定谷时当成保留判断。
func AccessView(st *core.State, now time.Time) map[string]any {
	mode := st.Timetable.ModeAt(now)
	canRun := mode == core.ModeAvailable
	// only expose the effective block: a free block can override a reserved block.
	var away, reserved map[string]any
	if canRun {
		away = CurrentBlockInfo(st, now, core.PolicyFree)
	} else {
		reserved = CurrentBlockInfo(st, now, core.PolicyBusy)
	}
	signin := CurrentSignin(st, now)
	freeWindows, reservedWindows := AccessWindows(st, now, 7*24*time.Hour)
	reason := string(mode)
	if canRun {
		reason = "available"
	}
	freeUntil := ""
	if canRun && len(freeWindows) > 0 {
		if end, ok := freeWindows[0]["end"].(core.Time); ok {
			freeUntil = end.Std().Format(time.RFC3339)
		}
	}
	if !canRun {
		// canRun=false 时不要展示一个未来/无效的 freeUntil。
		return map[string]any{
			"asOf":            core.TimeOf(now),
			"canRun":          false,
			"mode":            string(mode),
			"reason":          string(mode),
			"freeUntil":       "",
			"currentAway":     nil,
			"currentReserved": reserved,
			"currentSignin":   signin,
			"freeWindows":     freeWindows,
			"reservedWindows": reservedWindows,
			"note":            "canRun 是唯一准入判断；currentAway 只是当前可用块，不是保留段；不要只认固定谷时。",
		}
	}
	return map[string]any{
		"asOf":            core.TimeOf(now),
		"canRun":          canRun,
		"mode":            string(mode),
		"reason":          reason,
		"freeUntil":       freeUntil,
		"currentAway":     away,
		"currentReserved": reserved,
		"currentSignin":   signin,
		"freeWindows":     freeWindows,
		"reservedWindows": reservedWindows,
		"note":            "canRun 是唯一准入判断；currentAway 只是当前可用块，不是保留段；不要只认固定谷时。",
	}
}
