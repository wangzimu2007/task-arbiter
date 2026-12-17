package api

// T63：失败任务重置（POST /api/tasks/{id}/reset）的 HTTP 契约测试。
//
// 覆盖：成功重置后的状态/字段/可 acquire、保留时段走 pending、非 failed 拒绝、
// 不存在 404、非 POST 405、审计事件形状；桌面端绑定在 cmd/desktop 里另有测试。

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/taskqueue"
)

// failTask 把任务直接改成 failed（含失败痕迹），模拟重试用尽/依赖级联后的状态。
func failTask(t *testing.T, s *Server, id string) {
	t.Helper()
	now := s.CurTime()
	err := s.Store.Update(func(st *core.State) error {
		task := taskqueue.FindTask(st.Tasks, id)
		if task == nil {
			t.Fatalf("找不到任务 %s", id)
		}
		next := core.TimeOf(now.Add(-time.Minute))
		task.Status = core.TaskFailed
		task.Attempts = 2
		task.MaxAttempts = 2
		task.NextRetryAt = &next
		task.FailureReason = "执行失败（已尝试 2 次，放弃）"
		task.Reason = task.FailureReason
		task.NeedsManual = true
		task.ManualReason = "依赖任务失败"
		return nil
	})
	if err != nil {
		t.Fatalf("把任务改成 failed 失败：%v", err)
	}
}

func stateTaskByID(t *testing.T, s *Server, id string) map[string]any {
	t.Helper()
	_, stBody := getDesktop(t, s, "/api/state")
	return taskByID(t, stateTasks(t, stBody), id)
}

// TestResetFailedTask：failed → approved（manual 规则）→ 清空失败痕迹 → 可 acquire，
// 并写一条 actor=desktop 的 task_reset 审计。
func TestResetFailedTask(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	_, body := post(t, s, "/api/tasks", map[string]any{
		"title": "重跑我", "resources": map[string]int{"cpu": 1}, "manual": true,
	})
	id := body["task"].(map[string]any)["id"].(string)
	failTask(t, s, id)

	code, out := post(t, s, "/api/tasks/"+id+"/reset", nil)
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("重置应 200 ok：%d %v", code, out)
	}
	task := out["task"].(map[string]any)
	if task["status"] != "approved" {
		t.Fatalf("manual 任务重置后应 approved：%v", task["status"])
	}
	for _, field := range []string{"attempts", "nextRetryAt", "failureReason", "needsManual", "manualReason"} {
		if v, ok := task[field]; ok && v != nil && v != float64(0) && v != false {
			t.Fatalf("重置后 %s 应被清空，实际 %v", field, v)
		}
	}
	if out["fromStatus"] != "failed" {
		t.Fatalf("响应应带 fromStatus=failed：%v", out)
	}

	// 落库状态同样干净，且可以立即 acquire（manual 任务不受保留时段限制）。
	got := stateTaskByID(t, s, id)
	if got["status"] != "approved" || got["needsManual"] == true || got["failureReason"] != nil {
		t.Fatalf("落库状态不对：%v", got)
	}
	if code, body := post(t, s, "/api/acquire", map[string]any{"id": id}); code != http.StatusOK {
		t.Fatalf("重置后应能 acquire：%d %v", code, body)
	}

	// 审计：task_reset，actor=desktop（post 帮助函数带桌面标记），detail 带重置前现场。
	events := recentEventsByKind(t, s, "task_reset")
	if len(events) != 1 {
		t.Fatalf("应写 1 条 task_reset，实际 %d", len(events))
	}
	ev := events[0]
	if ev.Actor != "desktop" {
		t.Fatalf("桌面端调用 actor 应为 desktop：%q", ev.Actor)
	}
	if ev.Fields["id"] != id || ev.Fields["from"] != "failed" || ev.Fields["to"] != "approved" {
		t.Fatalf("审计 detail 形状不对：%v", ev.Fields)
	}
	if ev.Fields["attempts"] != float64(2) {
		t.Fatalf("审计应记录重置前 attempts=2：%v", ev.Fields["attempts"])
	}
	if !strings.Contains(ev.Fields["failureReason"].(string), "放弃") {
		t.Fatalf("审计应记录重置前 failureReason：%v", ev.Fields["failureReason"])
	}
}

// TestResetFailedTaskReevaluatesReserved：保留时段重置 → pending（重新等批准），
// 不能靠重置绕过批准；响应 reason 带保留时段说明。
func TestResetFailedTaskReevaluatesReserved(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	_, body := post(t, s, "/api/tasks", map[string]any{
		"title": "等批准", "resources": map[string]int{"cpu": 1},
	})
	id := body["task"].(map[string]any)["id"].(string)
	failTask(t, s, id)

	code, out := post(t, s, "/api/tasks/"+id+"/reset", nil)
	if code != http.StatusOK {
		t.Fatalf("重置应 200：%d %v", code, out)
	}
	task := out["task"].(map[string]any)
	if task["status"] != "pending" {
		t.Fatalf("保留时段重置应回 pending：%v", task["status"])
	}
	if reason, _ := task["reason"].(string); !strings.Contains(reason, "保留时段") {
		t.Fatalf("reason 应说明保留时段：%v", task["reason"])
	}
	if code, _ := post(t, s, "/api/acquire", map[string]any{"id": id}); code != http.StatusConflict {
		t.Fatalf("pending 任务不应可 acquire，实际 %d", code)
	}
}

// TestResetRequiresWriteAccess：只读档下本机代理（无桌面标记）调用 reset 应 403 read_only。
//
// reset 不在 readonlyPostPaths 白名单里：它改变任务状态并会触发重跑，属于「人工决定」
// 的写操作，只允许桌面端或显式切 readwrite（与 approve 同一口径，见 docs/MCP-SERVER.md）。
func TestResetRequiresWriteAccess(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe()) // Settings 零值 = 默认 readonly
	_, body := post(t, s, "/api/tasks", map[string]any{
		"title": "只读档重置", "resources": map[string]int{"cpu": 1}, "manual": true,
	})
	id := body["task"].(map[string]any)["id"].(string)
	failTask(t, s, id)

	code, out := postAgent(t, s, "/api/tasks/"+id+"/reset", nil)
	if code != http.StatusForbidden || out["error"] != "read_only" {
		t.Fatalf("只读档本机代理 reset 应 403 read_only：%d %v", code, out)
	}
	if got := stateTaskByID(t, s, id); got["status"] != "failed" {
		t.Fatalf("被拦截时不应改状态：%v", got["status"])
	}
}

// TestResetOnlyFailed：只有 failed 能重置；不存在 404；GET 405（GET 在只读档被当读放行，
// 绝不能因为一次 GET 就改状态）。
func TestResetOnlyFailed(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	_, body := post(t, s, "/api/tasks", map[string]any{
		"title": "正常任务", "resources": map[string]int{"cpu": 1}, "manual": true,
	})
	id := body["task"].(map[string]any)["id"].(string)

	if code, out := post(t, s, "/api/tasks/"+id+"/reset", nil); code != http.StatusBadRequest ||
		out["error"] != "invalid_param" {
		t.Fatalf("非 failed 应 400 invalid_param：%d %v", code, out)
	}
	if got := stateTaskByID(t, s, id); got["status"] != "approved" {
		t.Fatalf("拒绝时不应改状态：%v", got["status"])
	}
	if code, out := post(t, s, "/api/tasks/task-nope/reset", nil); code != http.StatusNotFound ||
		out["error"] != "task_not_found" {
		t.Fatalf("不存在应 404 task_not_found：%d %v", code, out)
	}

	// GET 同路径必须 405，且不改变失败任务的状态。
	failTask(t, s, id)
	code, out := getDesktop(t, s, "/api/tasks/"+id+"/reset")
	if code != http.StatusMethodNotAllowed || out["error"] != "method_not_allowed" {
		t.Fatalf("GET 应 405：%d %v", code, out)
	}
	if got := stateTaskByID(t, s, id); got["status"] != "failed" {
		t.Fatalf("GET 不应改状态：%v", got["status"])
	}
}

// TestResetReportedFailureDoneTask：普通 release=failed 记录 done+reportedFailure 后，
// 也可以显式重置回队列；字段清理、fromStatus=done、审计正确。
func TestResetReportedFailureDoneTask(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	_, body := post(t, s, "/api/tasks", map[string]any{
		"title": "报告失败", "resources": map[string]int{"cpu": 1}, "manual": true,
	})
	id := body["task"].(map[string]any)["id"].(string)
	err := s.Store.Update(func(st *core.State) error {
		task := taskqueue.FindTask(st.Tasks, id)
		if task == nil {
			t.Fatalf("找不到任务 %s", id)
		}
		task.Status = core.TaskDone
		task.LastResult = "failed"
		task.ReportedFailure = "执行失败（result=failed）"
		task.Attempts = 1
		task.MaxAttempts = 1
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	code, out := post(t, s, "/api/tasks/"+id+"/reset", nil)
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("done+reportedFailure 应可重置：%d %v", code, out)
	}
	if out["fromStatus"] != "done" {
		t.Fatalf("fromStatus 应为 done：%v", out["fromStatus"])
	}
	task := out["task"].(map[string]any)
	if task["status"] != "approved" || task["reportedFailure"] != nil || task["lastResult"] != nil {
		t.Fatalf("重置后应 approved 且清空报告失败字段：%v", task)
	}
	if code, _ := post(t, s, "/api/acquire", map[string]any{"id": id}); code != http.StatusOK {
		t.Fatalf("重置后应能 acquire：%d", code)
	}
	events := recentEventsByKind(t, s, "task_reset")
	if len(events) != 1 || events[0].Fields["from"] != "done" {
		t.Fatalf("审计 from 应为 done：%+v", events)
	}
}

// TestResetPlainDoneRejected：没有 reportedFailure 的普通 done 不允许重置。
func TestResetPlainDoneRejected(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	_, body := post(t, s, "/api/tasks", map[string]any{
		"title": "普通完成", "resources": map[string]int{"cpu": 1}, "manual": true,
	})
	id := body["task"].(map[string]any)["id"].(string)
	if err := s.Store.Update(func(st *core.State) error {
		task := taskqueue.FindTask(st.Tasks, id)
		task.Status = core.TaskDone
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	code, out := post(t, s, "/api/tasks/"+id+"/reset", nil)
	if code != http.StatusBadRequest {
		t.Fatalf("普通 done 应 400：%d %v", code, out)
	}
}
