package api

import (
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// CARD-8：签到类在 network 槽位被占满时仍必须拿到租约；
// 普通任务仍应被 network 槽位挡住。
func TestSigninBypassesNetworkSlots(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	now := s.CurTime()
	if err := s.Store.Update(func(st *core.State) error {
		st.Resources["network"] = core.Resource{Capacity: 1}
		st.Leases = append(st.Leases, core.Lease{
			ID: "lease-blocker", TaskID: "task-blocker", Title: "占网任务",
			Resources: map[string]int{"network": 1},
			StartedAt: core.TimeOf(now), ExpiresAt: core.TimeOf(now.Add(time.Hour)),
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 普通任务：network 槽位不足，仍应拒绝。
	code, body := postAgent(t, s, "/api/tasks", map[string]any{
		"title": "普通网络任务", "kind": "file", "resources": []string{"network"},
		"durationMin": 5,
	})
	if code != 200 {
		t.Fatalf("普通任务创建失败：%d %v", code, body)
	}
	normalID := body["task"].(map[string]any)["id"].(string)
	code, body = postAgent(t, s, "/api/acquire", map[string]any{"id": normalID})
	if code != 409 {
		t.Fatalf("普通任务应被 network 槽位拒绝：%d %v", code, body)
	}
	if e, _ := body["error"].(string); e != "resource_busy" && e != "blocked_by_non_yieldable" {
		t.Fatalf("普通任务拒绝原因不对：%v", body)
	}

	// 签到任务：标题含“签到”即可豁免，即使 network 槽位已满。
	code, body = postAgent(t, s, "/api/tasks", map[string]any{
		"title": "社区签到-0705", "kind": "content", "resources": []string{"network"},
		"durationMin": 5,
	})
	if code != 200 {
		t.Fatalf("签到任务创建失败：%d %v", code, body)
	}
	signinID := body["task"].(map[string]any)["id"].(string)
	code, body = postAgent(t, s, "/api/acquire", map[string]any{"id": signinID})
	if code != 200 || body["lease"] == nil {
		t.Fatalf("签到任务应在 network 满时仍拿到租约：%d %v", code, body)
	}
	lease := body["lease"].(map[string]any)
	if lease["taskId"] != signinID {
		t.Fatalf("租约 taskId 不对：%v", lease)
	}
	// 普通任务仍不能拿到租约。
	code, _ = postAgent(t, s, "/api/acquire", map[string]any{"id": normalID})
	if code != 409 {
		t.Fatalf("普通任务不应在签到后变成可调度：%d", code)
	}
}
