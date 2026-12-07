package api

import "testing"

func TestAccessEndpointAvailable(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := get(t, s, "/api/access")
	if code != 200 {
		t.Fatalf("access: %d %v", code, body)
	}
	if body["canRun"] != true || body["mode"] != "available" || body["reason"] != "available" {
		t.Fatalf("free state access wrong: %v", body)
	}
	if body["currentReserved"] != nil {
		t.Fatalf("free state should not have currentReserved: %v", body)
	}
	// 同字段必须也在 /api/state 里，旧脚本只读 state 也能拿到。
	code, state := get(t, s, "/api/state")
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
	code, body := get(t, s, "/api/access")
	if code != 200 {
		t.Fatalf("access: %d %v", code, body)
	}
	if body["canRun"] != false || body["mode"] != "reserved" {
		t.Fatalf("reserved state access wrong: %v", body)
	}
	if body["currentReserved"] == nil {
		t.Fatalf("reserved state should expose currentReserved: %v", body)
	}
}
