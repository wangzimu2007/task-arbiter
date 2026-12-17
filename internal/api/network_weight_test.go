package api

import (
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

func createNetTask(t *testing.T, s interface{}, title string, duration int, extra map[string]any) (int, map[string]any) {
	t.Helper()
	body := map[string]any{"title": title, "kind": "content", "resources": []string{"network"}, "durationMin": duration}
	for k, v := range extra {
		body[k] = v
	}
	return postAgent(t, s.(*Server), "/api/tasks", body)
}

// CARD-A：重任务（stream）与轻任务（light）可共存；两个重任务仍互斥；
// 409 带 holders/expiresAt/class。
func TestNetworkWeightedAdmission(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	if err := s.Store.Update(func(st *core.State) error {
		st.Resources["network"] = core.Resource{Capacity: 1}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	create := func(title string, duration int) string {
		code, body := createNetTask(t, s, title, duration, nil)
		if code != 200 {
			t.Fatalf("create %s: %d %v", title, code, body)
		}
		return body["task"].(map[string]any)["id"].(string)
	}
	acquire := func(id string) (int, map[string]any) {
		return postAgent(t, s, "/api/acquire", map[string]any{"id": id})
	}

	heavy := create("重任务网络", 120)
	if code, body := acquire(heavy); code != 200 {
		t.Fatalf("重任务应拿到租约：%d %v", code, body)
	}
	light := create("轻任务巡检", 10)
	if code, body := acquire(light); code != 200 {
		t.Fatalf("轻任务应能与重任务共存：%d %v", code, body)
	}
	second := create("第二个重任务", 120)
	code, body := acquire(second)
	if code != 409 {
		t.Fatalf("第二个重任务应被拒：%d %v", code, body)
	}
	holders, _ := body["holders"].([]any)
	if len(holders) < 2 {
		t.Fatalf("409 应带持有者：%v", body)
	}
	first, _ := holders[0].(map[string]any)
	if first["expiresAt"] == nil || first["weight"] == nil || first["class"] == nil {
		t.Fatalf("holder 应带 expiresAt/weight/class：%v", first)
	}
}

// CARD-A Phase2：速率预算生效；light 任务保留 burst 通道。
func TestNetworkRateBudget(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	if err := s.Store.Update(func(st *core.State) error {
		st.Resources["network"] = core.Resource{Capacity: 1}
		st.Settings.NetworkBudgetKBps = 1000
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	create := func(title string, duration int, kb float64, class string) string {
		extra := map[string]any{"networkKBps": kb}
		if class != "" {
			extra["networkClass"] = class
		}
		code, body := createNetTask(t, s, title, duration, extra)
		if code != 200 {
			t.Fatalf("create %s: %d %v", title, code, body)
		}
		return body["task"].(map[string]any)["id"].(string)
	}
	heavy := create("下载任务", 120, 800, "stream")
	if code, body := postAgent(t, s, "/api/acquire", map[string]any{"id": heavy}); code != 200 {
		t.Fatalf("下载任务应拿到租约：%d %v", code, body)
	}
	second := create("第二个下载", 60, 300, "normal")
	code, body := postAgent(t, s, "/api/acquire", map[string]any{"id": second})
	if code != 409 || body["rateBudgetKBps"] == nil || body["rateUsedKBps"] == nil {
		t.Fatalf("第二个下载应被速率预算拒绝：%d %v", code, body)
	}
	// light 任务即使带 networkKBps 也保留 burst 通道。
	light := create("轻巡检", 10, 500, "light")
	if code, body := postAgent(t, s, "/api/acquire", map[string]any{"id": light}); code != 200 {
		t.Fatalf("light 任务应保留 burst 通道：%d %v", code, body)
	}
}

// CARD-A：GET /api/slots/network 返回权重/速率/持有者明细。
func TestNetworkSlotsEndpoint(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	if err := s.Store.Update(func(st *core.State) error {
		st.Resources["network"] = core.Resource{Capacity: 1}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	code, body := createNetTask(t, s, "重任务", 120, map[string]any{"networkKBps": 500})
	if code != 200 {
		t.Fatalf("create: %d %v", code, body)
	}
	id := body["task"].(map[string]any)["id"].(string)
	if code, body := postAgent(t, s, "/api/acquire", map[string]any{"id": id}); code != 200 {
		t.Fatalf("acquire: %d %v", code, body)
	}
	code, slots := getDesktop(t, s, "/api/slots/network")
	if code != 200 {
		t.Fatalf("slots: %d %v", code, slots)
	}
	if slots["used"] != 0.8 || slots["capacity"] != float64(1) {
		t.Fatalf("slots usage 不对：%v", slots)
	}
	if holders, _ := slots["holders"].([]any); len(holders) != 1 {
		t.Fatalf("slots holders 不对：%v", slots)
	}
}

// CARD-A Phase3：CPU 短任务不占 int 槽位；普通任务仍被挡。
func TestCPULightTaskBypassesSlots(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	if err := s.Store.Update(func(st *core.State) error {
		st.Resources["cpu"] = core.Resource{Capacity: 1}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	create := func(title string, duration int) string {
		code, body := postAgent(t, s, "/api/tasks", map[string]any{
			"title": title, "kind": "file", "resources": []string{"cpu"}, "durationMin": duration,
		})
		if code != 200 {
			t.Fatalf("create %s: %d %v", title, code, body)
		}
		return body["task"].(map[string]any)["id"].(string)
	}
	heavy := create("重 CPU", 60)
	if code, body := postAgent(t, s, "/api/acquire", map[string]any{"id": heavy}); code != 200 {
		t.Fatalf("重 CPU 应拿到租约：%d %v", code, body)
	}
	light := create("短 CPU", 10)
	if code, body := postAgent(t, s, "/api/acquire", map[string]any{"id": light}); code != 200 {
		t.Fatalf("短 CPU 应能共存：%d %v", code, body)
	}
	second := create("第二个重 CPU", 60)
	if code, body := postAgent(t, s, "/api/acquire", map[string]any{"id": second}); code != 409 {
		t.Fatalf("第二个重 CPU 应被拒：%d %v", code, body)
	}
}

// CARD-A Phase2 rate mode：budget 启用后，多个 stream 按真实速率预算放行，
// 不再被旧的权重容量 1.0 挡住。
func TestNetworkRateModeAllowsMultipleStreams(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	if err := s.Store.Update(func(st *core.State) error {
		st.Resources["network"] = core.Resource{Capacity: 1}
		st.Settings.NetworkBudgetKBps = 2500
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	create := func(title string) string {
		code, body := createNetTask(t, s, title, 120, nil)
		if code != 200 {
			t.Fatalf("create %s: %d %v", title, code, body)
		}
		return body["task"].(map[string]any)["id"].(string)
	}
	first := create("云游戏1")
	second := create("云游戏2")
	third := create("云游戏3")
	for _, id := range []string{first, second} {
		if code, body := postAgent(t, s, "/api/acquire", map[string]any{"id": id}); code != 200 {
			t.Fatalf("rate 预算内应允许 stream：%d %v", code, body)
		}
	}
	code, body := postAgent(t, s, "/api/acquire", map[string]any{"id": third})
	if code != 409 || body["rateBudgetKBps"] == nil {
		t.Fatalf("第三个 stream 应被速率预算拒绝：%d %v", code, body)
	}
}

// CARD-A 驱逐：P0 可请求 P3 network 租约让路；同级不互踢。
func TestNetworkPriorityYield(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	if err := s.Store.Update(func(st *core.State) error {
		st.Resources["network"] = core.Resource{Capacity: 1}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	create := func(title, priority string) string {
		code, body := createNetTask(t, s, title, 120, map[string]any{"priority": priority})
		if code != 200 {
			t.Fatalf("create %s: %d %v", title, code, body)
		}
		return body["task"].(map[string]any)["id"].(string)
	}
	acquire := func(id string) (int, map[string]any) {
		return postAgent(t, s, "/api/acquire", map[string]any{"id": id})
	}
	low := create("低优先级云游戏", "P3")
	lowCode, lowBody := acquire(low)
	if lowCode != 200 {
		t.Fatalf("低优先级先拿租约：%d %v", lowCode, lowBody)
	}
	lowLease := lowBody["lease"].(map[string]any)["id"].(string)

	// 同级（P3）不能驱逐，普通 409。
	same := create("同级云游戏", "P3")
	if code, body := acquire(same); code != 409 || body["yieldRequested"] != nil {
		t.Fatalf("同级不应驱逐：%d %v", code, body)
	}

	// P0 可请求 P3 让路。
	high := create("高优先级云游戏", "P0")
	code, body := acquire(high)
	if code != 409 || body["yieldRequested"] != true {
		t.Fatalf("P0 应请求 P3 让路：%d %v", code, body)
	}
	st, _ := s.Store.Load()
	found := false
	for _, l := range st.Leases {
		if l.ID == lowLease {
			found = true
			if l.YieldRequested == nil {
				t.Fatalf("P3 租约应收到 yieldRequested")
			}
		}
	}
	if !found {
		t.Fatalf("找不到低优先级 lease")
	}

	// 低优先级释放后，高优先级可重新拿到。
	if code, body := postAgent(t, s, "/api/release", map[string]any{"taskId": low, "leaseId": lowLease, "result": "yielded"}); code != 200 {
		t.Fatalf("release low: %d %v", code, body)
	}
	if code, body := acquire(high); code != 200 {
		t.Fatalf("高优先级重试应拿到租约：%d %v", code, body)
	}
}
