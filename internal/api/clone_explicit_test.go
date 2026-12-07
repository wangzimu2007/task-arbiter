package api

import "testing"

func TestCloneRequiresExplicitApproval(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())

	// 非桌面创建：reservedState 下是 pending，不能算 explicit。
	code, body := postAgent(t, s, "/api/tasks", map[string]any{
		"title": "audio clone pending", "resources": []string{"cpu"}, "durationMin": 5,
	})
	if code != 200 {
		t.Fatalf("create pending clone task: %d %v", code, body)
	}
	task := body["task"].(map[string]any)
	taskID := task["id"].(string)
	if task["status"] != "pending" {
		t.Fatalf("expected pending in reservedState: %v", task)
	}

	code, body = post(t, s, "/api/acquire", map[string]any{
		"id": taskID, "execution": map[string]any{"module": "audio", "action": "clone"},
	})
	if code != 403 || body["error"] != "explicit_approval_required" {
		t.Fatalf("unapproved clone should be rejected: %d %v", code, body)
	}

	// 桌面批准后才算 explicit。
	code, body = post(t, s, "/api/approve", map[string]any{"id": taskID})
	if code != 200 {
		t.Fatalf("approve: %d %v", code, body)
	}
	code, body = post(t, s, "/api/acquire", map[string]any{
		"id": taskID, "execution": map[string]any{"module": "audio", "action": "clone"},
	})
	if code != 200 {
		t.Fatalf("approved clone acquire: %d %v", code, body)
	}
	token := body["executionToken"].(string)
	if token == "" {
		t.Fatalf("missing clone token: %v", body)
	}

	code, body = post(t, s, "/api/executions/verify", map[string]any{
		"token": token, "taskId": taskID, "module": "audio", "action": "clone",
	})
	if code != 200 || body["explicit"] != true {
		t.Fatalf("verify should claim explicit: %d %v", code, body)
	}
}

func TestNonCloneTokenNotMarkedExplicit(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := post(t, s, "/api/tasks", map[string]any{
		"title": "office job", "resources": []string{"cpu"}, "durationMin": 5,
	})
	if code != 200 {
		t.Fatalf("create: %d %v", code, body)
	}
	taskID := body["task"].(map[string]any)["id"].(string)
	code, body = post(t, s, "/api/acquire", map[string]any{
		"id": taskID, "execution": map[string]any{"module": "office-docs", "action": "pptx.create"},
	})
	if code != 200 {
		t.Fatalf("acquire: %d %v", code, body)
	}
	token := body["executionToken"].(string)
	code, body = post(t, s, "/api/executions/verify", map[string]any{
		"token": token, "taskId": taskID, "module": "office-docs", "action": "pptx.create",
	})
	if code != 200 || body["explicit"] != false {
		t.Fatalf("non-clone should not be explicit: %d %v", code, body)
	}
}

func TestWechatCloudSummaryRequiresExplicit(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	code, body := postAgent(t, s, "/api/tasks", map[string]any{
		"title": "wechat cloud summary", "resources": []string{"cpu", "network"}, "durationMin": 5,
	})
	if code != 200 {
		t.Fatalf("create: %d %v", code, body)
	}
	taskID := body["task"].(map[string]any)["id"].(string)
	code, body = post(t, s, "/api/acquire", map[string]any{
		"id": taskID, "execution": map[string]any{"module": "wechat-todo", "action": "summarize-cloud"},
	})
	if code != 403 || body["error"] != "explicit_approval_required" {
		t.Fatalf("cloud summary should require explicit: %d %v", code, body)
	}
	code, body = post(t, s, "/api/approve", map[string]any{"id": taskID})
	if code != 200 {
		t.Fatalf("approve: %d %v", code, body)
	}
	code, body = post(t, s, "/api/acquire", map[string]any{
		"id": taskID, "execution": map[string]any{"module": "wechat-todo", "action": "summarize-cloud"},
	})
	if code != 200 {
		t.Fatalf("approved cloud summary acquire: %d %v", code, body)
	}
}
