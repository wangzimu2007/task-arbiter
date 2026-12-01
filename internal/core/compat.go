package core

// LegacyCalendarEvent 是 v1 state.json 里 calendar[] 的一条（课表）。
type LegacyCalendarEvent struct {
	ID    string  `json:"id"`
	Title string  `json:"title"`
	Days  []int   `json:"days"`
	Start string  `json:"start"`
	End   string  `json:"end"`
	Weeks WeekSet `json:"weeks,omitempty"`
	// v1 的 state.json 里这两个键**总是存在**（0 也写），不要 omitempty
	BufferBefore int `json:"bufferBefore"`
	BufferAfter  int `json:"bufferAfter"`
	// Color 是 v2 增加的桌面配色（可选）。v1 不认这个键，回写 v1 形状时留空即可。
	Color string `json:"color,omitempty"`
}

// TimetableFromLegacy 把 v1 的「课表 + 保留段」合成 v2 的时间块表。
//
// 关键点：
//   - 课表块（free）排在前面，保留段（busy）排在后面 —— PolicyAt 是"先定义者优先"，
//     这样就能复现 v1 的"课表优先于保留段"
//   - 未覆盖时段默认 free（v2 的默认策略）
func TimetableFromLegacy(cal []LegacyCalendarEvent, resv []Window, termStart string) Timetable {
	tt := Timetable{DefaultPolicy: PolicyFree, TermStart: termStart}
	for _, ev := range cal {
		tt.Blocks = append(tt.Blocks, Block{
			ID:           ev.ID,
			Days:         ev.Days,
			Start:        ev.Start,
			End:          ev.End,
			Policy:       PolicyFree,
			Weeks:        ev.Weeks,
			Label:        ev.Title,
			BufferBefore: ev.BufferBefore,
			BufferAfter:  ev.BufferAfter,
			Source:       "semester",
			Color:        ev.Color,
		})
	}
	for _, w := range resv {
		if !w.Enabled {
			continue
		}
		tt.Blocks = append(tt.Blocks, Block{
			ID:     w.ID,
			Days:   w.Days,
			Start:  w.Start,
			End:    w.End,
			Policy: PolicyBusy,
			Label:  w.Title,
			Source: "manual",
		})
	}
	return tt
}

// BlocksToLegacy 把时间块按策略拆回 v1 的两个数组（写兼容接口时用）。
func BlocksToLegacy(tt Timetable) (cal []LegacyCalendarEvent, resv []Window) {
	for _, b := range tt.Blocks {
		switch b.Policy {
		case PolicyBusy:
			resv = append(resv, Window{
				ID: b.ID, Title: b.Label, Days: b.Days,
				Start: b.Start, End: b.End, Enabled: true,
			})
		default:
			cal = append(cal, LegacyCalendarEvent{
				ID: b.ID, Title: b.Label, Days: b.Days,
				Start: b.Start, End: b.End, Weeks: b.Weeks,
				BufferBefore: b.BufferBefore, BufferAfter: b.BufferAfter,
				Color: b.Color,
			})
		}
	}
	return cal, resv
}
