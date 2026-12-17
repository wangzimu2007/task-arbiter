package api

import (
	"testing"
)

func TestApproveTaskMethod(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	_, body := post(t, s, "/api/tasks", map[string]any{
		"title": "待批", "resources": map[string]int{"cpu": 1},
	})
	id := body["task"].(map[string]any)["id"].(string)

	res, code := s.ApproveTask(id)
	if code != 200 || res["ok"] != true {
		t.Fatalf("批准失败：%d %v", code, res)
	}
	// 再批一次应 409
	if _, code := s.ApproveTask(id); code != 409 {
		t.Fatalf("重复批准应 409，got %d", code)
	}
	// 不存在应 404
	if _, code := s.ApproveTask("nope"); code != 404 {
		t.Fatalf("不存在应 404，got %d", code)
	}
}

func TestDeleteTaskCleansLease(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	_, body := post(t, s, "/api/tasks", map[string]any{
		"title": "占位", "resources": map[string]int{"gpu": 1}, "manual": true,
	})
	id := body["task"].(map[string]any)["id"].(string)
	if code, _ := post(t, s, "/api/acquire", map[string]any{"id": id}); code != 200 {
		t.Fatalf("申请失败")
	}
	_, st := getDesktop(t, s, "/api/state")
	if len(st["leases"].([]any)) != 1 {
		t.Fatalf("应有 1 条租约")
	}

	if _, code := s.DeleteTask(id); code != 200 {
		t.Fatalf("删除失败：%d", code)
	}
	_, st = getDesktop(t, s, "/api/state")
	if len(st["tasks"].([]any)) != 0 {
		t.Fatalf("任务应已删除")
	}
	if len(st["leases"].([]any)) != 0 {
		t.Fatalf("租约应连带删除，实际还剩 %d", len(st["leases"].([]any)))
	}
	if _, code := s.DeleteTask(id); code != 404 {
		t.Fatalf("重复删除应 404")
	}
}

func TestReleaseTaskMethod(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	_, body := post(t, s, "/api/tasks", map[string]any{
		"title": "占位", "resources": map[string]int{"cpu": 1}, "manual": true,
	})
	id := body["task"].(map[string]any)["id"].(string)
	if code, _ := post(t, s, "/api/acquire", map[string]any{"id": id}); code != 200 {
		t.Fatalf("申请失败")
	}
	if _, code := s.ReleaseTask(id); code != 200 {
		t.Fatalf("释放失败")
	}
	_, st := getDesktop(t, s, "/api/state")
	if len(st["leases"].([]any)) != 0 {
		t.Fatalf("释放后不该有租约")
	}
	task := st["tasks"].([]any)[0].(map[string]any)
	if task["status"] != "done" {
		t.Fatalf("任务应变 done：%v", task["status"])
	}
	// 再释放一次：幂等 200
	if _, code := s.ReleaseTask(id); code != 200 {
		t.Fatalf("重复释放应幂等 200，got %d", code)
	}
}
