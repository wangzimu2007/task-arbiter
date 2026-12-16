package core

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func day(y int, m time.Month, d int) time.Time {
	return time.Date(y, m, d, 0, 0, 0, 0, time.Local)
}

// R1-calendar-once-consumers：ActiveOnDay 必须与 PolicyAt/ActiveAt 同口径处理 Date；
// 一次性块只看具体日期，不参与 Days/Weeks；循环块行为不变。ICS/forecast/awayWindows/
// free-slots 都经这个入口按天展开。
func TestActiveOnDayOneOffDate(t *testing.T) {
	tt := Timetable{
		DefaultPolicy: PolicyFree,
		TermStart:     "2026-09-01",
		Blocks: []Block{
			// 一次性 free：故意带一个不匹配的 Weeks（第 1 周），Date 仍应独立生效。
			{ID: "once-free", Date: "2026-12-16", Days: nil, Weeks: WeekSpec("1"),
				Start: "09:00", End: "17:00", Policy: PolicyFree},
			// 一次性 busy。
			{ID: "once-busy", Date: "2026-12-17", Start: "09:00", End: "10:00", Policy: PolicyBusy},
			// 循环 busy：周二（day=2）。
			{ID: "rec-tue", Days: []int{2}, Start: "08:00", End: "09:00", Policy: PolicyBusy},
		},
	}
	byID := map[string]Block{}
	for _, b := range tt.Blocks {
		byID[b.ID] = b
	}
	cases := []struct {
		id   string
		day  time.Time
		want bool
	}{
		{"once-free", day(2026, 12, 16), true},  // 周三：Date 命中
		{"once-free", day(2026, 12, 17), false}, // 次日不生效
		{"once-free", day(2026, 12, 15), false},
		{"once-busy", day(2026, 12, 17), true},
		{"once-busy", day(2026, 12, 16), false},
		{"rec-tue", day(2026, 12, 15), true}, // 12-15 是周二
		{"rec-tue", day(2026, 12, 16), false},
		{"rec-tue", day(2026, 12, 17), false},
	}
	for _, c := range cases {
		if got := byID[c.id].ActiveOnDay(&tt, c.day); got != c.want {
			t.Errorf("%s.ActiveOnDay(%s)=%v，want %v", c.id, c.day.Format("2006-01-02"), got, c.want)
		}
	}
	// 一次性 busy 在 12-17 09:30 应命中；12-16 09:30 应回落默认 free。
	if p, b := tt.PolicyAt(time.Date(2026, 12, 17, 9, 30, 0, 0, time.Local)); p != PolicyBusy || b == nil || b.ID != "once-busy" {
		t.Fatalf("一次性 busy 应在 12-17 09:30 命中：policy=%v block=%+v", p, b)
	}
	if p, b := tt.PolicyAt(time.Date(2026, 12, 16, 9, 30, 0, 0, time.Local)); p != PolicyFree || (b != nil && b.ID == "once-busy") {
		t.Fatalf("一次性 busy 不应在 12-16 命中：policy=%v block=%+v", p, b)
	}
}

// R1-calendar-once-consumers：一次性 busy（Window）在 BlocksToLegacy↔TimetableFromLegacy
// 往返保留 Date；循环 Window 不输出 date（旧 v1 形状字节不变）。
func TestBusyOneOffWindowRoundTrip(t *testing.T) {
	tt := Timetable{
		DefaultPolicy: PolicyFree,
		Blocks: []Block{
			{ID: "busy-once", Date: "2026-12-17", Start: "09:00", End: "10:00",
				Policy: PolicyBusy, Label: "一次性保留"},
			{ID: "busy-rec", Days: []int{2}, Start: "08:00", End: "09:00",
				Policy: PolicyBusy, Label: "循环保留"},
		},
	}
	cal, resv := BlocksToLegacy(tt)
	if len(cal) != 0 || len(resv) != 2 {
		t.Fatalf("应导出 0 条 calendar / 2 条 reserved，got cal=%d resv=%d", len(cal), len(resv))
	}
	byID := map[string]Window{}
	for _, w := range resv {
		byID[w.ID] = w
	}
	if w := byID["busy-once"]; w.Date != "2026-12-17" {
		t.Fatalf("一次性 busy Window 应保留 Date：%+v", w)
	}
	if w := byID["busy-rec"]; w.Date != "" {
		t.Fatalf("循环 busy Window 不应带 Date：%+v", w)
	}
	raw, err := json.Marshal(resv)
	if err != nil {
		t.Fatal(err)
	}
	var objs []map[string]any
	if err := json.Unmarshal(raw, &objs); err != nil {
		t.Fatal(err)
	}
	for _, m := range objs {
		switch m["id"] {
		case "busy-once":
			if m["date"] != "2026-12-17" {
				t.Fatalf("一次性 busy JSON 应带 date：%v", m)
			}
		case "busy-rec":
			if _, has := m["date"]; has {
				t.Fatalf("循环 busy JSON 不应有 date：%v", m)
			}
		}
	}
	back := TimetableFromLegacy(cal, resv, "")
	var got *Block
	for i := range back.Blocks {
		if back.Blocks[i].ID == "busy-once" {
			got = &back.Blocks[i]
		}
	}
	if got == nil || got.Date != "2026-12-17" || got.Policy != PolicyBusy {
		t.Fatalf("往返后一次性 busy 应保留 Date/Policy：%+v", got)
	}
	if p, b := back.PolicyAt(time.Date(2026, 12, 17, 9, 30, 0, 0, time.Local)); p != PolicyBusy || b == nil || b.ID != "busy-once" {
		t.Fatalf("往返后 12-17 09:30 应命中一次性 busy：policy=%v block=%+v", p, b)
	}
	if !strings.Contains(string(raw), `"date":"2026-12-17"`) {
		t.Fatalf("reserved JSON 应含一次性 date：%s", raw)
	}
}
