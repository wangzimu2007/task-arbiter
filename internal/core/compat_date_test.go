package core

import (
	"encoding/json"
	"testing"
	"time"
)

// R1-calendar-date：一次性块在 calendar[] 往返中保留 Date；循环块不输出 date；
// JSON 解码后的对象再回转仍保留日期；旧格式（无 date）仍可解码。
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
	// 键存在性：一次性 date 必须存在；循环对象不出现 date；一次性 days/weeks 显式 null。
	var objs []map[string]any
	if err := json.Unmarshal(raw, &objs); err != nil {
		t.Fatal(err)
	}
	for _, m := range objs {
		switch m["id"] {
		case "c-once":
			if m["date"] != "2026-12-16" {
				t.Fatalf("一次性块 JSON 应带 date：%v", m)
			}
			if v, has := m["days"]; !has || v != nil {
				t.Fatalf("一次性块 days 应显式 null：has=%v v=%v", has, v)
			}
			if v, has := m["weeks"]; !has || v != nil {
				t.Fatalf("一次性块 weeks 应显式 null：has=%v v=%v", has, v)
			}
		case "c-recurring":
			if _, has := m["date"]; has {
				t.Fatalf("循环块 JSON 不应有 date：%v", m)
			}
		}
	}

	// JSON 解码后再回转（v1 导入同样走 TimetableFromLegacy）：一次性块 Date 必须保留并可命中当日。
	var decoded []LegacyCalendarEvent
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	back := TimetableFromLegacy(decoded, resv, "")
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
		t.Fatalf("解码往返后一次性块应保留 Date，got %q", got.Date)
	}
	at := time.Date(2026, 12, 16, 10, 0, 0, 0, time.Local)
	if p, b := back.PolicyAt(at); p != PolicyFree || b.ID != "c-once" {
		t.Fatalf("往返后 12-16 10:00 应命中一次性 free 块，got policy=%v block=%q", p, b.ID)
	}

	// 旧格式：没有 date 的 v1 calendar 仍可解码，Date 为空且行为不变。
	var old []LegacyCalendarEvent
	oldJSON := `[{"id":"old","title":"旧课","days":[1],"start":"08:00","end":"09:00","weeks":null,"bufferBefore":0,"bufferAfter":0}]`
	if err := json.Unmarshal([]byte(oldJSON), &old); err != nil {
		t.Fatalf("旧格式无 date 应可解码：%v", err)
	}
	if len(old) != 1 || old[0].Date != "" {
		t.Fatalf("旧格式 Date 应为空：%+v", old)
	}
	oldTT := TimetableFromLegacy(old, nil, "")
	if len(oldTT.Blocks) != 1 || oldTT.Blocks[0].Date != "" || oldTT.Blocks[0].ID != "old" {
		t.Fatalf("旧格式回转异常：%+v", oldTT.Blocks)
	}
}
