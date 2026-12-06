package api

import (
	"testing"
	"time"
)

func acquireWithExecution(t *testing.T, s *Server, title string) (string, string) {
	t.Helper()
	code, body := post(t, s, "/api/tasks", map[string]any{
		"title": title, "resources": []string{"cpu"}, "durationMin": 5,
	})
	if code != 200 {
		t.Fatalf("create task: %d %v", code, body)
	}
	id := body["task"].(map[string]any)["id"].(string)
	code, body = post(t, s, "/api/acquire", map[string]any{
		"id": id, "execution": map[string]any{"module": "office-docs", "action": "pptx.export"},
	})
	if code != 200 {
		t.Fatalf("acquire with execution: %d %v", code, body)
	}
	token, _ := body["executionToken"].(string)
	if token == "" {
		t.Fatalf("acquire should return executionToken: %v", body)
	}
	return id, token
}

func verifyExecution(t *testing.T, s *Server, token, taskID, module, action string) (int, map[string]any) {
	t.Helper()
	return post(t, s, "/api/executions/verify", map[string]any{
		"token": token, "taskId": taskID, "module": module, "action": action,
	})
}

func TestExecutionTokenVerifyAndReplay(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	id, token := acquireWithExecution(t, s, "office job")

	code, body := verifyExecution(t, s, token, id, "office-docs", "pptx.export")
	if code != 200 || body["ok"] != true {
		t.Fatalf("verify should pass: %d %v", code, body)
	}
	code, body = verifyExecution(t, s, token, id, "office-docs", "pptx.export")
	if code != 403 || body["error"] != "execution_invalid" {
		t.Fatalf("replay should be invalid: %d %v", code, body)
	}
}

func TestExecutionTokenMismatchDoesNotConsume(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	id, token := acquireWithExecution(t, s, "office mismatch")

	code, body := verifyExecution(t, s, token, id, "audio", "transcribe")
	if code != 403 || body["error"] != "execution_mismatch" {
		t.Fatalf("mismatch should be rejected: %d %v", code, body)
	}
	// Mismatch must not consume the token; the correct binding still works.
	code, body = verifyExecution(t, s, token, id, "office-docs", "pptx.export")
	if code != 200 {
		t.Fatalf("correct binding should still pass: %d %v", code, body)
	}
}

func TestExecutionTokenRevokedOnRelease(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	id, token := acquireWithExecution(t, s, "office release")

	code, body := post(t, s, "/api/release", map[string]any{"id": id, "result": "ok"})
	if code != 200 {
		t.Fatalf("release: %d %v", code, body)
	}
	code, body = verifyExecution(t, s, token, id, "office-docs", "pptx.export")
	if code != 403 || body["error"] != "execution_invalid" {
		t.Fatalf("token should be revoked after release: %d %v", code, body)
	}
}

func TestExecutionTokenExpired(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	id, token := acquireWithExecution(t, s, "office expired")

	now := s.CurTime().Add(10 * time.Minute)
	s.Now = func() time.Time { return now }
	code, body := verifyExecution(t, s, token, id, "office-docs", "pptx.export")
	if code != 403 || body["error"] != "execution_expired" {
		t.Fatalf("expired token should fail: %d %v", code, body)
	}
}
