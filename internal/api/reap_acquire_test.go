package api

import (
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// 事故回归：未到期但 holder 已死的租约，acquire 同资源任务时应在入口被提前回收，
// 不得再返回 blocked_by_non_yieldable。
func TestAcquireReapsUnexpiredDeadHolderLease(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	s.HolderPIDAlive = func(int) bool { return false }

	st, err := s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	st.Tasks = append(st.Tasks, core.Task{
		ID: "task-dead-holder", Title: "已死持有者任务", Status: core.TaskRunning,
		Resources: map[string]int{"gpu": 1}, LeaseID: "lease-dead-holder",
	})
	st.Leases = append(st.Leases, core.Lease{
		ID: "lease-dead-holder", TaskID: "task-dead-holder", Title: "已死持有者任务",
		Resources: map[string]int{"gpu": 1}, HolderPID: 9999,
		ExpiresAt: core.TimeOf(time.Now().Add(time.Hour)),
	})
	if err := s.Store.Save(st); err != nil {
		t.Fatal(err)
	}

	id := createTaskT21(t, s, map[string]any{
		"title": "同资源新任务", "resources": map[string]int{"gpu": 1}, "durationMin": 10,
	})
	code, body := acquireTaskT21(t, s, id)
	if code != 200 {
		t.Fatalf("死持有者租约应被提前回收，acquire 应成功：%d %v", code, body)
	}
	after, err := s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range after.Leases {
		if l.ID == "lease-dead-holder" {
			t.Fatalf("旧死租约仍在：%+v", l)
		}
	}
	for _, task := range after.Tasks {
		if task.ID == "task-dead-holder" && task.Status != core.TaskFailed {
			t.Fatalf("死租约任务应转 failed：%+v", task)
		}
	}
}
