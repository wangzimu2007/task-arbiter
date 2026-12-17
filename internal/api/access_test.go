package api

import "testing"

func TestAccessEndpointAvailable(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := getDesktop(t, s, "/api/access")
	if code != 200 {
		t.Fatalf("access: %d %v", code, body)
	}
	if body["canRun"] != true || body["mode"] != "available" || body["reason"] != "available" {
		t.Fatalf("free state access wrong: %v", body)
	}
	if body["currentReserved"] != nil {
		t.Fatalf("free state should not have currentReserved: %v", body)
	}
	if fw, ok := body["freeWindows"].([]any); !ok || len(fw) == 0 {
		t.Fatalf("free state should expose freeWindows: %v", body["freeWindows"])
	}
	// 同字段必须也在 /api/state 里，旧脚本只读 state 也能拿到。
	code, state := getDesktop(t, s, "/api/state")
	if code != 200 {
		t.Fatalf("state: %d %v", code, state)
	}
	acc, ok := state["access"].(map[string]any)
	if !ok || acc["canRun"] != true {
		t.Fatalf("state.access missing/wrong: %v", state["access"])
	}
}

func TestAccessEndpointReserved(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	code, body := getDesktop(t, s, "/api/access")
	if code != 200 {
		t.Fatalf("access: %d %v", code, body)
	}
	if body["canRun"] != false || body["mode"] != "reserved" {
		t.Fatalf("reserved state access wrong: %v", body)
	}
	if body["currentReserved"] == nil {
		t.Fatalf("reserved state should expose currentReserved: %v", body)
	}
	if body["freeUntil"] != "" {
		t.Fatalf("reserved state must not expose freeUntil: %v", body)
	}
	if rw, ok := body["reservedWindows"].([]any); !ok || len(rw) == 0 {
		t.Fatalf("reserved state should expose reservedWindows: %v", body["reservedWindows"])
	}
}

func TestAccessFreePriorityOverridesReserved(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	now := s.CurTime()
	code, body := post(t, s, "/api/calendar", map[string]any{
		"title": "临时可用", "date": now.Format("2006-01-02"),
		"start": "00:00", "end": "23:59", "bufferBefore": 0, "bufferAfter": 0,
		"priority": 50,
	})
	if code != 200 {
		t.Fatalf("calendar: %d %v", code, body)
	}
	code, acc := getDesktop(t, s, "/api/access")
	if code != 200 {
		t.Fatalf("access: %d %v", code, acc)
	}
	if acc["canRun"] != true || acc["currentReserved"] != nil {
		t.Fatalf("free priority should override reserved: %v", acc)
	}
	if acc["freeUntil"] == "" {
		t.Fatalf("free override should expose freeUntil: %v", acc)
	}
	if fw, ok := acc["freeWindows"].([]any); !ok || len(fw) == 0 {
		t.Fatalf("free override should expose freeWindows: %v", acc["freeWindows"])
	}
}
