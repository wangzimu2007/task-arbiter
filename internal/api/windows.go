package api

import (
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// awayWindows 返回今天起 8 天内所有「可用时段」窗口（v1 的 awayWindows 语义）。
func awayWindows(st *core.State, now time.Time) []map[string]any {
	out := []map[string]any{}
	for offset := 0; offset < 8; offset++ {
		day := now.AddDate(0, 0, offset)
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

// pendingTasks 返回待批准任务（v1 的 pending 字段）。
func pendingTasks(st *core.State) []core.Task {
	out := []core.Task{}
	for _, t := range st.Tasks {
		if t.Status == core.TaskPending {
			out = append(out, t)
		}
	}
	return out
}

// expiredLeases 返回已过期但仍占槽的租约。
func expiredLeases(st *core.State) []core.Lease {
	out := []core.Lease{}
	for _, l := range st.Leases {
		if l.Expired {
			out = append(out, l)
		}
	}
	return out
}
