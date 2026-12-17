package api

import (
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// R1-calendar-date：POST /api/calendar 带 date 创建的一次性 free 块，也必须在 state.calendar[] 带 date。
func TestStateCalendarOneOffFromCalendarAPI(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := post(t, s, "/api/calendar", map[string]any{
		"title": "一次性特殊日程", "date": "2026-12-05", "start": "09:00", "end": "10:00",
	})
	if code != 200 {
		t.Fatalf("创建 date 事件失败：%d %v", code, body)
	}
	ev := body["event"].(map[string]any)
	id, _ := ev["id"].(string)
	if id == "" {
		t.Fatalf("创建响应缺 event.id：%v", body)
	}
	_, st := getDesktop(t, s, "/api/state")
	rawCal, _ := st["calendar"].([]any)
	found := false
	for _, raw := range rawCal {
		m := raw.(map[string]any)
		if m["id"] != id {
			continue
		}
		found = true
		if m["date"] != "2026-12-05" {
			t.Fatalf("/api/calendar 创建的一次性块在 calendar[] 应带 date：%v", m)
		}
	}
	if !found {
		t.Fatalf("calendar[] 未包含刚创建的一次性块 %s：%v", id, rawCal)
	}
}

// R1-calendar-date：POST /api/status-overrides(status=free) 创建的一次性块也必须在 calendar[] 带 date。
func TestStateCalendarFreeOverrideCarriesDate(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := post(t, s, "/api/status-overrides", map[string]any{
		"title": "临时可用（测试）", "date": "2026-12-16",
		"start": "09:00", "end": "17:00", "status": "free",
	})
	if code != 200 {
		t.Fatalf("创建 free override 失败：%d %v", code, body)
	}
	blocks, _ := body["blocks"].([]any)
	if len(blocks) != 1 {
		t.Fatalf("应生成 1 个一次性 free 块：%v", body["blocks"])
	}
	id, _ := blocks[0].(map[string]any)["id"].(string)
	if id == "" {
		t.Fatalf("创建响应缺块 id：%v", body["blocks"])
	}
	_, st := getDesktop(t, s, "/api/state")
	rawCal, _ := st["calendar"].([]any)
	found := false
	for _, raw := range rawCal {
		m := raw.(map[string]any)
		if m["id"] != id {
			continue
		}
		found = true
		if m["date"] != "2026-12-16" {
			t.Fatalf("free override 块在 calendar[] 应带 date：%v", m)
		}
	}
	if !found {
		t.Fatalf("calendar[] 未包含 free override 块 %s：%v", id, rawCal)
	}
}

// R1-calendar-date：/api/state.calendar[] 一次性块带 date；循环块不带；days/weeks 仍 null。
func TestStateCalendarOneOffCarriesDate(t *testing.T) {
	st := freeState()
	st.Timetable = core.Timetable{
		DefaultPolicy: core.PolicyFree,
		Blocks: []core.Block{
			{ID: "c-recurring", Days: []int{2}, Start: "08:00", End: "10:00",
				Policy: core.PolicyFree, Weeks: core.WeekSpec("1-8"), Label: "英语"},
			{ID: "c-once", Date: "2026-12-16", Start: "09:00", End: "17:00",
				Policy: core.PolicyFree, Label: "临时可用（17:00 前）", Source: "manual", Priority: 90},
		},
	}
	s := newTestServer(t, st, goodProbe())
	code, body := getDesktop(t, s, "/api/state")
	if code != 200 {
		t.Fatalf("GET /api/state 应 200，got %d", code)
	}
	rawCal, ok := body["calendar"].([]any)
	if !ok || len(rawCal) != 2 {
		t.Fatalf("calendar 应有 2 条：%v", body["calendar"])
	}
	byID := map[string]map[string]any{}
	for _, raw := range rawCal {
		m := raw.(map[string]any)
		byID[m["id"].(string)] = m
	}
	once := byID["c-once"]
	if once == nil {
		t.Fatalf("calendar 缺 c-once：%v", rawCal)
	}
	if once["date"] != "2026-12-16" {
		t.Fatalf("一次性 calendar 应带 date=2026-12-16，got %v", once["date"])
	}
	if v, ok := once["days"]; !ok || v != nil {
		t.Fatalf("一次性 calendar 的 days 键应存在且为 null：ok=%v v=%v", ok, v)
	}
	if v, ok := once["weeks"]; !ok || v != nil {
		t.Fatalf("一次性 calendar 的 weeks 键应存在且为 null：ok=%v v=%v", ok, v)
	}
	if rec := byID["c-recurring"]; rec == nil {
		t.Fatalf("calendar 缺 c-recurring：%v", rawCal)
	} else if _, has := rec["date"]; has {
		t.Fatalf("循环 calendar 不应输出 date：%v", rec)
	}
	// 原始 timetable.blocks 仍以 date 为准（准入不依赖 calendar[]）。
	blocks, _ := body["timetable"].(map[string]any)["blocks"].([]any)
	found := false
	for _, raw := range blocks {
		m := raw.(map[string]any)
		if m["id"] == "c-once" && m["date"] == "2026-12-16" {
			found = true
		}
	}
	if !found {
		t.Fatalf("timetable.blocks 应保留 c-once 的 date：%v", blocks)
	}
}
