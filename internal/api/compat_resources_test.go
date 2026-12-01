package api

import "testing"

// v1 的 wrap-task.ps1 把登记表里的 resources 原样发过来（字符串数组），
// v2 必须同样接受，否则真实任务全部 fail-open。这是阶段 3 演练抓到的契约缺口。
func TestTasksAcceptsResourceArray(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())

	code, body := post(t, s, "/api/tasks", map[string]any{
		"title":     "数组资源",
		"resources": []string{"cpu", "gpu"},
		"kind":      "game",
	})
	if code != 200 {
		t.Fatalf("数组形式应被接受：%d %v", code, body)
	}
	task := body["task"].(map[string]any)
	res := task["resources"].(map[string]any)
	if res["cpu"] != float64(1) || res["gpu"] != float64(1) {
		t.Fatalf("数组应转成 {资源:1}，实际 %v", res)
	}
}

// 对象形式仍然要支持（A/B 与手工调用用这种）。
func TestTasksAcceptsResourceObject(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := post(t, s, "/api/tasks", map[string]any{
		"title":     "对象资源",
		"resources": map[string]int{"cpu": 2},
	})
	if code != 200 {
		t.Fatalf("对象形式应被接受：%d %v", code, body)
	}
	res := body["task"].(map[string]any)["resources"].(map[string]any)
	if res["cpu"] != float64(2) {
		t.Fatalf("数量应保留，实际 %v", res)
	}
}

// 非法类型要 400，不能 panic。
func TestTasksRejectsBadResources(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	if code, _ := post(t, s, "/api/tasks", map[string]any{
		"title": "坏资源", "resources": "cpu",
	}); code != 400 {
		t.Fatalf("字符串资源应 400，实际 %d", code)
	}
}
