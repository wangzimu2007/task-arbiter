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
		"durationMin": 120,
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

	// 签到任务：R2-14/B4 后通用默认仅显式 kind=signin 豁免；本用例验证个人兼容路径
	// （标题含“签到”），需显式开启 settings.signinTitleCompat，开启后会留 warnings/审计。
	if code, body := post(t, s, "/api/settings", map[string]any{"signinTitleCompat": true}); code != 200 {
		t.Fatalf("开启 signinTitleCompat 失败：%d %v", code, body)
	}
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
	// A：state.slots 必须能看见 network 超占（2/1），并写 signin_overcommit。
	_, state := getDesktop(t, s, "/api/state")
	slots, ok := state["slots"].(map[string]any)
	if !ok {
		t.Fatalf("state 缺 slots：%v", state["slots"])
	}
	net, ok := slots["network"].(map[string]any)
	if !ok || net["used"] != float64(2) || net["capacity"] != float64(1) || net["free"] != float64(0) {
		t.Fatalf("slots.network 应为 used=2/cap=1/free=0：%v", net)
	}
	if got := recentEventsByKind(t, s, "signin_overcommit"); len(got) == 0 {
		t.Fatal("签到超占应写 signin_overcommit 审计")
	}
	// 普通任务仍不能拿到租约。
	code, _ = postAgent(t, s, "/api/acquire", map[string]any{"id": normalID})
	if code != 409 {
		t.Fatalf("普通任务不应在签到后变成可调度：%d", code)
	}
}
