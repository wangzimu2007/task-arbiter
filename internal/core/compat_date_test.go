package core

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// R1-calendar-date：一次性块在 calendar[] 往返中保留 Date；循环块不输出 date。
func TestLegacyCalendarOneOffDateRoundTrip(t *testing.T) {
	tt := Timetable{
		DefaultPolicy: PolicyFree,
		Blocks: []Block{
			{ID: "c-recurring", Days: []int{2}, Start: "08:00", End: "10:00",
				Policy: PolicyFree, Weeks: WeekSpec("1-8"), Label: "英语"},
			{ID: "c-once", Date: "2026-12-16", Start: "09:00", End: "17:00",
				Policy: PolicyFree, Label: "临时可用（17:00 前）", Source: "manual", Priority: 90},
		},
	}
	cal, resv := BlocksToLegacy(tt)
	if len(resv) != 0 || len(cal) != 2 {
		t.Fatalf("应导出 2 条 calendar / 0 条 reserved，got cal=%d resv=%d", len(cal), len(resv))
	}
	byID := map[string]LegacyCalendarEvent{}
	for _, c := range cal {
		byID[c.ID] = c
	}
	once, ok := byID["c-once"]
	if !ok {
		t.Fatalf("calendar 缺一次性块 c-once：%+v", cal)
	}
	if once.Date != "2026-12-16" {
		t.Fatalf("一次性块 calendar 应保留 date=2026-12-16，got %q", once.Date)
	}
	if rec := byID["c-recurring"]; rec.Date != "" {
		t.Fatalf("循环块不应带 date，got %q", rec.Date)
	}

	raw, err := json.Marshal(cal)
	if err != nil {
		t.Fatal(err)
	}
	js := string(raw)
	if !strings.Contains(js, `"id":"c-once"`) || !strings.Contains(js, `"date":"2026-12-16"`) {
		t.Fatalf("一次性块 JSON 应带 date：%s", js)
	}
	// 循环块所在对象不能出现 date：按 id 切出片段核对。
	recStart := strings.Index(js, `"id":"c-recurring"`)
	recEnd := strings.Index(js[recStart:], `"id":"c-once"`)
	if recEnd > 0 && strings.Contains(js[recStart:recStart+recEnd], `"date"`) {
		t.Fatalf("循环块 JSON 不应有 date：%s", js[recStart:recStart+recEnd])
	}

	// 往返（v1 导入同样走 TimetableFromLegacy）：一次性块 Date 必须保留并可命中当日。
	back := TimetableFromLegacy(cal, resv, "")
	var got *Block
	for i := range back.Blocks {
		if back.Blocks[i].ID == "c-once" {
			got = &back.Blocks[i]
		}
	}
	if got == nil {
		t.Fatalf("往返后缺 c-once：%+v", back.Blocks)
	}
	if got.Date != "2026-12-16" {
		t.Fatalf("往返后一次性块应保留 Date，got %q", got.Date)
	}
	at := time.Date(2026, 12, 16, 10, 0, 0, 0, time.Local)
	if p, b := back.PolicyAt(at); p != PolicyFree || b.ID != "c-once" {
		t.Fatalf("往返后 12-16 10:00 应命中一次性 free 块，got policy=%v block=%q", p, b.ID)
	}
}
