package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/api/tasks"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

func addPendingTask(t *testing.T, s *Server, id string) {
	t.Helper()
	if err := s.Store.Update(func(st *core.State) error {
		st.Tasks = append(st.Tasks, core.Task{
			ID: id, Title: "补跑测试", Status: core.TaskPending, Kind: "game-bg",
			Resources: map[string]int{"gpu": 1}, DurationMin: 1,
		})
		return nil
	}); err != nil {
		t.Fatalf("加 pending 任务失败：%v", err)
	}
}

func TestUserExplicitApproveToken(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	addPendingTask(t, s, "task-catchup-1")

	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	do := func(path, body string, headers map[string]string) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatalf("请求 %s 失败：%v", path, err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		return resp.StatusCode, out
	}

	code, body := do("/api/approve/token", `{"reason":"用户明确授权：今天补跑原神"}`, desktopHeaders(s))
	if code != http.StatusOK || body["token"] == "" {
		t.Fatalf("签发 token 失败：%d %v", code, body)
	}
	token, _ := body["token"].(string)

	// 未带 token/桌面 capability：仍拒绝
	addPendingTask(t, s, "task-catchup-2")
	if code, _ := do("/api/approve", `{"id":"task-catchup-2"}`, nil); code != http.StatusForbidden {
		t.Fatalf("无 token 应 403，实际 %d", code)
	}

	// 带 token：脚本侧无需 capability，approve → acquire
	if code, body := do("/api/approve", `{"id":"task-catchup-1"}`, map[string]string{tasks.HeaderUserApproveToken: token}); code != http.StatusOK {
		t.Fatalf("token 批准应 200，实际 %d %v", code, body)
	}
	if code, body := do("/api/acquire", `{"id":"task-catchup-1","ttlMin":5}`, nil); code != http.StatusOK {
		t.Fatalf("token 批准后 acquire 应 200：%d %v", code, body)
	}

	// 审计必须能区分 actor 并带用户理由
	events, err := s.Store.RecentEvents(20)
	if err != nil {
		t.Fatalf("读审计失败：%v", err)
	}
	found := false
	for _, ev := range events {
		if ev.Kind == "task_approved" && ev.Actor == "user-explicit" && strings.Contains(ev.Detail, "今天补跑原神") {
			found = true
		}
	}
	if !found {
		t.Fatalf("缺少 actor=user-explicit 且带理由的 task_approved 审计")
	}

	// 单次 token 复用失败
	addPendingTask(t, s, "task-catchup-3")
	if code, _ := do("/api/approve", `{"id":"task-catchup-3"}`, map[string]string{tasks.HeaderUserApproveToken: token}); code != http.StatusForbidden {
		t.Fatalf("token 复用应 403，实际 %d", code)
	}
}
