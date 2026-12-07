package apibase

import (
	"sort"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// AccessWindows 返回未来一段时间内“先按 blockWins 裁决、再合并相邻同策略”的
// effective 区间，供调度/脚本判断计划开始时刻是否可跑。
//
// 为什么不能直接合并原始块：free 课表块可能被 busy 保留段覆盖，必须先裁决；
// 为什么不用按分钟采样：边界只在块的起止点变化，取边界中点评估即可。
func AccessWindows(st *core.State, now time.Time, horizon time.Duration) (free, reserved []map[string]any) {
	if st == nil {
		return []map[string]any{}, []map[string]any{}
	}
	if horizon <= 0 {
		horizon = 7 * 24 * time.Hour
	}
	endHorizon := now.Add(horizon)
	tt := &st.Timetable

	boundaries := []time.Time{now, endHorizon}
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	for !day.After(endHorizon) {
		for i := range tt.Blocks {
			b := &tt.Blocks[i]
			// Date 是一次性事件：只在该日生效，ActiveOnDay 不处理 Date。
			if b.Date != "" {
				if b.Date != day.Format("2006-01-02") {
					continue
				}
			} else if !b.ActiveOnDay(tt, day) {
				continue
			}
			start, end, ok := b.SpanOn(day)
			if !ok || end.Before(now) || start.After(endHorizon) {
				continue
			}
			if start.Before(now) {
				start = now
			}
			if end.After(endHorizon) {
				end = endHorizon
			}
			boundaries = append(boundaries, start, end)
		}
		day = day.AddDate(0, 0, 1)
	}

	sort.Slice(boundaries, func(i, j int) bool { return boundaries[i].Before(boundaries[j]) })
	unique := boundaries[:0]
	for _, t := range boundaries {
		if len(unique) == 0 || !t.Equal(unique[len(unique)-1]) {
			unique = append(unique, t)
		}
	}

	type span struct {
		start, end time.Time
		policy     core.Policy
	}
	spans := make([]span, 0, len(unique))
	for i := 0; i+1 < len(unique); i++ {
		start, end := unique[i], unique[i+1]
		if !end.After(start) || !end.After(now) {
			continue
		}
		mid := start.Add(end.Sub(start) / 2)
		p, _ := tt.PolicyAt(mid)
		if p == core.PolicyBusy {
			p = core.PolicyBusy
		} else {
			p = core.PolicyFree
		}
		if len(spans) > 0 && spans[len(spans)-1].policy == p && spans[len(spans)-1].end.Equal(start) {
			spans[len(spans)-1].end = end
			continue
		}
		spans = append(spans, span{start: start, end: end, policy: p})
	}

	free = []map[string]any{}
	reserved = []map[string]any{}
	for _, s := range spans {
		item := map[string]any{"start": core.TimeOf(s.start), "end": core.TimeOf(s.end)}
		if s.policy == core.PolicyBusy {
			reserved = append(reserved, item)
		} else {
			free = append(free, item)
		}
	}
	return free, reserved
}
