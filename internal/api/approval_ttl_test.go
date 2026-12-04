package api

import (
	"net/http"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

func TestApproveWithTTL(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	code, body := post(t, s, "/api/tasks", map[string]any{
		"title": "TTL 批准测试", "resources": []string{"cpu"}, "durationMin": 5,
	})
	if code != 200 {
		t.Fatalf("建任务失败：%d %v", code, body)
	}
	id := body["task"].(map[string]any)["id"].(string)
	code, body = post(t, s, "/api/approve", map[string]any{"id": id, "ttlMin": 5})
	if code != http.StatusOK {
		t.Fatalf("带 TTL 批准失败：%d %v", code, body)
	}
	task := body["task"].(map[string]any)
	if task["approvalTtlMin"] != float64(5) {
		t.Fatalf("approvalTtlMin 应为 5：%v", task)
	}
	st, err := s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	var approved *core.Task
	for i := range st.Tasks {
		if st.Tasks[i].ID == id {
			approved = &st.Tasks[i]
		}
	}
	if approved == nil || approved.ApprovalTTLMin != 5 || approved.ApprovedAt == nil {
		t.Fatalf("状态未记录 TTL 批准：%+v", approved)
	}

	code, body = post(t, s, "/api/approve", map[string]any{"id": id, "ttlMin": 999})
	if code != http.StatusBadRequest {
		t.Fatalf("超范围 TTL 应 400：%d %v", code, body)
	}
}
