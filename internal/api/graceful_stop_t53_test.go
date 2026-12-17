package api

// T53：优雅停止的 HTTP 语义 —— 停止标记置位后 /api/acquire 返回 503，
// 其它写端点（release/renew）不受影响（运行中任务要能正常交还租约）。

import (
	"net/http"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// TestAcquireRejectedWhileStopping：停止期间 acquire → 503 service_stopping + Retry-After。
func TestAcquireRejectedWhileStopping(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, out := post(t, s, "/api/tasks", map[string]any{
		"title": "待跑", "resources": map[string]int{"gpu": 1}, "durationMin": 5,
	})
	if code != http.StatusOK {
		t.Fatalf("建任务失败：%d %v", code, out)
	}
	taskID := out["task"].(map[string]any)["id"].(string)

	s.BeginShutdown()
	if !s.Stopping() {
		t.Fatal("BeginShutdown 后 Stopping 应为 true")
	}

	code, out = post(t, s, "/api/acquire", map[string]any{"id": taskID, "ttlMin": 5, "pid": 1234})
	if code != http.StatusServiceUnavailable {
		t.Fatalf("停止期间 acquire 应 503，实际 %d %v", code, out)
	}
	if out["error"] != "service_stopping" {
		t.Fatalf("错误码应为 service_stopping：%v", out)
	}
	if out["retryAfterSec"] == nil {
		t.Fatalf("应带 retryAfterSec 提示：%v", out)
	}

	// 停止期间不该真的签出租约。
	st, err := s.Store.Load()
	if err != nil {
		t.Fatalf("读库失败：%v", err)
	}
	if len(st.Leases) != 0 {
		t.Fatalf("停止期间不应产生租约：%+v", st.Leases)
	}
}

// TestReleaseAndRenewStillWorkWhileStopping：release/renew 不因停止标记被 503。
func TestReleaseAndRenewStillWorkWhileStopping(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	s.BeginShutdown()

	// 没有对应租约，业务上会 4xx（task_not_found / not_holder 之类），但**不能**是 503。
	for _, path := range []string{"/api/release", "/api/renew"} {
		code, out := post(t, s, path, map[string]any{"taskId": "no-such-task", "result": "ok", "ttlMin": 5})
		if code == http.StatusServiceUnavailable {
			t.Fatalf("%s 在停止期间不该被 503 拦截：%v", path, out)
		}
	}
	// 读端点照旧。
	if code, _ := getDesktop(t, s, "/api/state"); code != http.StatusOK {
		t.Fatalf("停止期间 /api/state 应仍可读：%d", code)
	}
}

// TestAcquireStillWorksBeforeShutdown：标记置位前 acquire 行为不变（回归）。
func TestAcquireStillWorksBeforeShutdown(t *testing.T) {
	st := freeState()
	st.Tasks = []core.Task{{ID: "task-1", Title: "跑", Status: core.TaskApproved, DurationMin: 5,
		Resources: map[string]int{"gpu": 1}}}
	s := newTestServer(t, st, goodProbe())

	code, out := post(t, s, "/api/acquire", map[string]any{"id": "task-1", "ttlMin": 5, "pid": 1234})
	if code != http.StatusOK {
		t.Fatalf("停止标记前 acquire 应正常：%d %v", code, out)
	}
	if out["ok"] != true {
		t.Fatalf("acquire 响应异常：%v", out)
	}
}
