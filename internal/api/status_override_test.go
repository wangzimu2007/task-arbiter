package api

import (
	"testing"
	"time"
)

func TestStatusOverrideCrossDayAndDelete(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := post(t, s, "/api/status-overrides", map[string]any{
		"title": "跨日临时保留", "date": "2026-12-01", "endDate": "2026-12-02",
		"start": "22:00", "end": "02:00", "status": "reserved",
	})
	if code != 200 {
		t.Fatalf("create override: %d %v", code, body)
	}
	ov := body["override"].(map[string]any)
	id, _ := ov["id"].(string)
	if id == "" || ov["status"] != "reserved" {
		t.Fatalf("bad override: %v", ov)
	}
	if blocks, _ := body["blocks"].([]any); len(blocks) != 2 {
		t.Fatalf("cross-day should create 2 blocks: %v", body["blocks"])
	}

	code, body = getDesktop(t, s, "/api/status-overrides")
	if code != 200 {
		t.Fatalf("list override: %d %v", code, body)
	}
	items, _ := body["overrides"].([]any)
	if len(items) != 1 {
		t.Fatalf("should list one override: %v", body)
	}
	item := items[0].(map[string]any)
	wantStart, _ := time.Parse(time.RFC3339, "2026-12-01T22:00:00+08:00")
	wantEnd, _ := time.Parse(time.RFC3339, "2026-12-02T02:00:00+08:00")
	gotStart, err1 := time.Parse(time.RFC3339, item["startAt"].(string))
	gotEnd, err2 := time.Parse(time.RFC3339, item["endAt"].(string))
	if err1 != nil || err2 != nil || !gotStart.Equal(wantStart) || !gotEnd.Equal(wantEnd) {
		t.Fatalf("window wrong: %v", item)
	}

	code, body = post(t, s, "/api/status-overrides/delete", map[string]any{"id": id})
	if code != 200 || body["removed"] != float64(2) {
		t.Fatalf("delete override: %d %v", code, body)
	}
	code, body = getDesktop(t, s, "/api/status-overrides")
	if code != 200 || len(body["overrides"].([]any)) != 0 {
		t.Fatalf("override should be gone: %d %v", code, body)
	}
}
