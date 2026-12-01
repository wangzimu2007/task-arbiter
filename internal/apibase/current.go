package apibase

import (
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// CurrentBlockInfo 返回当前生效的某类时间块（给 /api/state 的 currentAway / currentReserved）。
func CurrentBlockInfo(st *core.State, now time.Time, policy core.Policy) map[string]any {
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
