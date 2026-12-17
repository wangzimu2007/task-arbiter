package api

import (
	"net/http"
	"testing"
)

func TestCalendarDateEvent(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := post(t, s, "/api/calendar", map[string]any{
		"title": "一次性特殊日程", "date": "2026-12-05",
		"start": "09:00", "end": "10:00",
	})
	if code != http.StatusOK {
		t.Fatalf("创建 date 事件失败：%d %v", code, body)
	}
	ev := body["event"].(map[string]any)
	if ev["date"] != "2026-12-05" {
		t.Fatalf("响应未回显 date：%v", ev)
	}
	_, st := getDesktop(t, s, "/api/state")
	blocks := st["timetable"].(map[string]any)["blocks"].([]any)
	found := false
	for _, raw := range blocks {
		b := raw.(map[string]any)
		if b["date"] == "2026-12-05" {
			found = true
			if b["label"] != "一次性特殊日程" {
				t.Fatalf("date 事件标题不对：%v", b)
			}
		}
	}
	if !found {
		t.Fatal("state 中缺少 date 事件")
	}

	code, body = post(t, s, "/api/calendar", map[string]any{
		"title": "非法日期", "date": "2026-13-40", "start": "09:00", "end": "10:00",
	})
	if code != http.StatusBadRequest {
		t.Fatalf("非法 date 应 400：%d %v", code, body)
	}
}
