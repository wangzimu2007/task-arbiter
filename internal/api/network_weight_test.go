package api

import (
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// CARD-A：network 权重制。重任务占 0.9，轻任务 0.01；
// 重+轻可共存，两个重任务仍互斥；409 带 holders/expiresAt。
func TestNetworkWeightedAdmission(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	if err := s.Store.Update(func(st *core.State) error {
		st.Resources["network"] = core.Resource{Capacity: 1}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	create := func(title string, duration int) string {
		code, body := postAgent(t, s, "/api/tasks", map[string]any{
			"title": title, "kind": "content", "resources": []string{"network"},
			"durationMin": duration,
		})
		if code != 200 {
			t.Fatalf("create %s: %d %v", title, code, body)
		}
		return body["task"].(map[string]any)["id"].(string)
	}
	acquire := func(id string) (int, map[string]any) {
		return postAgent(t, s, "/api/acquire", map[string]any{"id": id})
	}

	heavy := create("重任务网络", 60)
	if code, body := acquire(heavy); code != 200 {
		t.Fatalf("重任务应拿到租约：%d %v", code, body)
	}
	light := create("轻任务巡检", 10)
	if code, body := acquire(light); code != 200 {
		t.Fatalf("轻任务应能与重任务共存：%d %v", code, body)
	}
	second := create("第二个重任务", 60)
	code, body := acquire(second)
	if code != 409 {
		t.Fatalf("第二个重任务应被拒：%d %v", code, body)
	}
	holders, _ := body["holders"].([]any)
	if len(holders) < 2 {
		t.Fatalf("409 应带持有者：%v", body)
	}
	first, _ := holders[0].(map[string]any)
	if first["expiresAt"] == nil || first["weight"] == nil {
		t.Fatalf("holder 应带 expiresAt/weight：%v", first)
	}
}
