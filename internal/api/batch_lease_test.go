package api

import (
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// CARD-3：runtime batch 一 batch 一 lease、batchId 幂等。
func TestRuntimeBatchLeaseIdempotency(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	createBody := map[string]any{
		"title": "Runtime Batch 1", "batchId": "rtb-test-1",
		"onBehalfOf": "workbench:test", "maxConcurrent": 1, "estimatedItems": 2,
		"resources": []string{"cpu"}, "durationMin": 10, "kind": "file",
	}
	code, body := postAgent(t, s, "/api/tasks", createBody)
	if code != 200 {
		t.Fatalf("建 batch 失败：%d %v", code, body)
	}
	task := body["task"].(map[string]any)
	id := task["id"].(string)
	if task["batchId"] != "rtb-test-1" || task["onBehalfOf"] != "workbench:test" {
		t.Fatalf("batch 字段未保存：%v", task)
	}
	if task["maxConcurrent"] != float64(1) || task["estimatedItems"] != float64(2) {
		t.Fatalf("batch 数值字段未保存：%v", task)
	}
	if task["status"] != "pending" {
		t.Fatalf("保留段 batch 应为 pending：%v", task["status"])
	}

	// 同一 batch 重复 create：同一 task，不重复建任务。
	code, body = postAgent(t, s, "/api/tasks", createBody)
	if code != 200 || body["idempotent"] != true {
		t.Fatalf("重复 create 应幂等：%d %v", code, body)
	}
	if got := body["task"].(map[string]any)["id"]; got != id {
		t.Fatalf("重复 create 应返回同一 task，got=%v want=%v", got, id)
	}
	st, err := s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if n := countBatchTasks(st.Tasks, "rtb-test-1"); n != 1 {
		t.Fatalf("同一 batch 应只有 1 个 task，实际 %d", n)
	}

	// 未批准前 acquire：明确 blocked_by_arbiter_approval，不是普通 not approved。
	code, body = postAgent(t, s, "/api/acquire", map[string]any{"id": id, "batchId": "rtb-test-1"})
	if code != 409 || body["code"] != "blocked_by_arbiter_approval" {
		t.Fatalf("未批准 batch 应 blocked_by_arbiter_approval：%d %v", code, body)
	}
	if body["desktopCapabilityRequired"] != true {
		t.Fatalf("批准状态应标记 desktopCapabilityRequired：%v", body)
	}

	// 桌面批准 → acquire 一次。
	if code, body = post(t, s, "/api/approve", map[string]any{"id": id}); code != 200 {
		t.Fatalf("桌面批准失败：%d %v", code, body)
	}
	code, body = postAgent(t, s, "/api/acquire", map[string]any{
		"id": id, "batchId": "rtb-test-1", "ttlMin": 5,
	})
	if code != 200 {
		t.Fatalf("批准后 acquire 失败：%d %v", code, body)
	}
	lease := body["lease"].(map[string]any)
	leaseID := lease["id"].(string)
	if lease["batchId"] != "rtb-test-1" {
		t.Fatalf("lease 未带 batchId：%v", lease)
	}

	// 同一 batch 重复 acquire：同一 lease，资源不重复占。
	code, body = postAgent(t, s, "/api/acquire", map[string]any{
		"id": id, "batchId": "rtb-test-1", "ttlMin": 5,
	})
	if code != 200 || body["idempotent"] != true {
		t.Fatalf("重复 acquire 应幂等：%d %v", code, body)
	}
	if got := body["lease"].(map[string]any)["id"]; got != leaseID {
		t.Fatalf("重复 acquire 应返回同一 lease，got=%v want=%v", got, leaseID)
	}
	st, err = s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Leases) != 1 {
		t.Fatalf("同一 batch 应只占 1 个 lease，实际 %d", len(st.Leases))
	}

	// 错误 batchId 的 acquire/renew/release 必须拒绝。
	code, body = postAgent(t, s, "/api/acquire", map[string]any{"id": id, "batchId": "wrong-batch"})
	if code != 409 || body["error"] != "batch_mismatch" {
		t.Fatalf("错误 batchId acquire 应 batch_mismatch：%d %v", code, body)
	}
	code, body = postAgent(t, s, "/api/renew", map[string]any{"id": id, "batchId": "wrong-batch"})
	if code != 409 || body["error"] != "batch_mismatch" {
		t.Fatalf("错误 batchId renew 应 batch_mismatch：%d %v", code, body)
	}
	code, body = postAgent(t, s, "/api/release", map[string]any{"id": id, "batchId": "wrong-batch"})
	if code != 409 || body["error"] != "batch_mismatch" {
		t.Fatalf("错误 batchId release 应 batch_mismatch：%d %v", code, body)
	}

	// 正常 renew 与 hold 审计。
	code, body = postAgent(t, s, "/api/renew", map[string]any{"id": id, "batchId": "rtb-test-1", "ttlMin": 5})
	if code != 200 {
		t.Fatalf("batch renew 失败：%d %v", code, body)
	}
	code, body = postAgent(t, s, "/api/renew", map[string]any{"id": id, "batchId": "rtb-test-1", "ttlMin": 5, "hold": true})
	if code != 200 {
		t.Fatalf("batch hold renew 失败：%d %v", code, body)
	}
	if got := recentEventsByKind(t, s, "runtime_batch_lease_held"); len(got) < 1 {
		t.Fatalf("应写 runtime_batch_lease_held 审计：%+v", got)
	}

	// 正确 release。
	code, body = postAgent(t, s, "/api/release", map[string]any{"id": id, "batchId": "rtb-test-1", "result": "ok"})
	if code != 200 {
		t.Fatalf("batch release 失败：%d %v", code, body)
	}
	st, err = s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Leases) != 0 {
		t.Fatalf("release 后租约应清空，实际 %d", len(st.Leases))
	}
	for _, kind := range []string{"runtime_batch_lease_acquired", "runtime_batch_lease_renewed", "runtime_batch_lease_released"} {
		if got := recentEventsByKind(t, s, kind); len(got) < 1 {
			t.Fatalf("缺少审计事件 %s", kind)
		}
	}
}

func countBatchTasks(tasks []core.Task, batchID string) int {
	n := 0
	for _, t := range tasks {
		if t.BatchID == batchID {
			n++
		}
	}
	return n
}

func TestRuntimeBatchDifferentIDs(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	create := func(batch string) string {
		code, body := postAgent(t, s, "/api/tasks", map[string]any{
			"title": "batch " + batch, "batchId": batch, "resources": []string{"cpu"},
			"durationMin": 5, "kind": "file",
		})
		if code != 200 {
			t.Fatalf("建 %s 失败：%d %v", batch, code, body)
		}
		return body["task"].(map[string]any)["id"].(string)
	}
	a, b := create("rtb-a"), create("rtb-b")
	if a == b {
		t.Fatal("不同 batchId 不应返回同一 task")
	}
}
