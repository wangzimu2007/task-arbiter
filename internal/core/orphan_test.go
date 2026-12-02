package core

import (
	"testing"
	"time"
)

func orphanLease(id, taskID string, expires time.Time) Lease {
	return Lease{ID: id, TaskID: taskID, ExpiresAt: TimeOf(expires)}
}

// TestReconcileOrphanTasks：只修正「released 租约对应、且任务仍 running」的任务。
func TestReconcileOrphanTasks(t *testing.T) {
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.Local)
	released := []Lease{orphanLease("lease-dead", "task-dead", now.Add(-time.Hour))}
	st := &State{
		Tasks: []Task{
			{ID: "task-dead", Status: TaskRunning, LeaseID: "lease-dead"},
			{ID: "task-live", Status: TaskRunning, LeaseID: "lease-live"},
			{ID: "task-done", Status: TaskDone, LeaseID: "lease-dead"},
		},
		Leases: []Lease{orphanLease("lease-live", "task-live", now.Add(time.Hour))},
	}
	if fixed := ReconcileOrphanTasks(st, released); fixed != 1 {
		t.Fatalf("应只修正 1 个孤儿任务，实际 %d：%+v", fixed, st.Tasks)
	}
	if st.Tasks[0].Status != TaskFailed || st.Tasks[0].LeaseID != "" || st.Tasks[0].FailureReason == "" {
		t.Fatalf("孤儿任务应 failed 且清 LeaseID/写原因：%+v", st.Tasks[0])
	}
	if st.Tasks[1].Status != TaskRunning || st.Tasks[1].LeaseID != "lease-live" {
		t.Fatalf("活跃任务不能被误改：%+v", st.Tasks[1])
	}
	if st.Tasks[2].Status != TaskDone {
		t.Fatalf("已终态任务不能被误改：%+v", st.Tasks[2])
	}
}

func TestReleasedLeasesAndRecords(t *testing.T) {
	now := time.Now()
	before := []Lease{orphanLease("a", "ta", now), orphanLease("b", "tb", now)}
	after := []Lease{orphanLease("b", "tb", now)}
	released := ReleasedLeases(before, after)
	if len(released) != 1 || released[0].ID != "a" || released[0].TaskID != "ta" {
		t.Fatalf("released 计算不对：%+v", released)
	}
	recs := OrphanTaskRecords(released)
	if len(recs) != 1 || recs[0].TaskID != "ta" || recs[0].LeaseID != "a" {
		t.Fatalf("记录不对：%+v", recs)
	}
	if got := OrphanTaskRecords([]Lease{{ID: "x"}, {TaskID: "t"}}); len(got) != 0 {
		t.Fatalf("缺少 task/lease 的记录应跳过：%+v", got)
	}
}
