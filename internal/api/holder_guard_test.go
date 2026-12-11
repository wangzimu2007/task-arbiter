package api

import (
	"net/http"
	"testing"
)

func createHeldTask(t *testing.T, s *Server) string {
	t.Helper()
	code, body := doAPI(t, s, http.MethodPost, "/api/tasks", map[string]any{
		"title": "holder-guard", "kind": "file", "resources": []string{"cpu"}, "durationMin": 5,
	}, true)
	if code != 200 {
		t.Fatalf("建任务失败：%d %v", code, body)
	}
	task, _ := body["task"].(map[string]any)
	id, _ := task["id"].(string)
	if id == "" {
		t.Fatalf("任务无 id：%v", body)
	}
	code, body = doAPI(t, s, http.MethodPost, "/api/acquire", map[string]any{"id": id}, true)
	if code != 200 {
		t.Fatalf("acquire 失败：%d %v", code, body)
	}
	return id
}

func assertHeld(t *testing.T, s *Server, taskID string) {
	t.Helper()
	code, body := doAPI(t, s, http.MethodGet, "/api/state", nil, false)
	if code != 200 {
		t.Fatalf("state 失败：%d", code)
	}
	leases, _ := body["leases"].([]any)
	for _, raw := range leases {
		l, _ := raw.(map[string]any)
		if l["taskId"] == taskID {
			return
		}
	}
	t.Fatalf("任务 %s 的租约不应被释放：%v", taskID, leases)
}

func TestNonHolderReleaseRenewDeleteRejected(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	taskID := createHeldTask(t, s)
	// acquire 时 HolderPIDLookup=4000；换成 5000 模拟非 holder 进程。
	s.HolderPIDLookup = func(string) int { return 5000 }

	code, body := doAPI(t, s, http.MethodPost, "/api/release", map[string]any{"id": taskID}, false)
	if code != http.StatusForbidden || body["error"] != "not_lease_holder" {
		t.Fatalf("非 holder release 应 403 not_lease_holder：%d %v", code, body)
	}
	assertHeld(t, s, taskID)

	code, body = doAPI(t, s, http.MethodPost, "/api/renew", map[string]any{"id": taskID}, false)
	if code != http.StatusForbidden || body["error"] != "not_lease_holder" {
		t.Fatalf("非 holder renew 应 403 not_lease_holder：%d %v", code, body)
	}
	assertHeld(t, s, taskID)

	code, body = doAPI(t, s, http.MethodPost, "/api/tasks/delete", map[string]any{"id": taskID}, false)
	if code != http.StatusForbidden || body["error"] != "not_lease_holder" {
		t.Fatalf("非 holder delete 应 403 not_lease_holder：%d %v", code, body)
	}
	assertHeld(t, s, taskID)

	// 桌面身份是用户逃生口：同一非 holder PID，但桌面请求应允许释放。
	code, body = doAPI(t, s, http.MethodPost, "/api/release", map[string]any{"id": taskID}, true)
	if code != 200 {
		t.Fatalf("桌面身份应允许释放：%d %v", code, body)
	}
}

func TestUnknownCallerKeepsLegacyRelease(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	taskID := createHeldTask(t, s)
	// 反查不到 PID：保持旧行为（fail-open），不把未知调用方误判为攻击。
	s.HolderPIDLookup = func(string) int { return 0 }
	code, body := doAPI(t, s, http.MethodPost, "/api/release", map[string]any{"id": taskID}, false)
	if code != 200 {
		t.Fatalf("未知 callerPID 应保持旧释放行为：%d %v", code, body)
	}
}
