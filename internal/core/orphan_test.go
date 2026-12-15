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

// TestReconcileOrphanTasksLegacyFallback：旧 manual-engine 任务 LeaseID 为空时，
// released 中有同 TaskID 租约也能按 TaskID 兜底；活跃/无关/非 manual 任务不动。
func TestReconcileOrphanTasksLegacyFallback(t *testing.T) {
	now := time.Date(2026, 12, 15, 23, 10, 0, 0, time.Local)
	released := []Lease{
		orphanLease("lease-old", "task-manual-old", now.Add(-time.Hour)),
		orphanLease("lease-old-round", "task-manual-newround", now.Add(-time.Hour)),
	}
	st := &State{
		Tasks: []Task{
			{ID: "task-manual-old", Kind: "manual-engine", HolderKind: "manual-engine", Status: TaskRunning, LeaseID: ""},
			{ID: "task-manual-live", Kind: "manual-engine", Status: TaskRunning, LeaseID: ""},
			{ID: "task-manual-newround", Kind: "manual-engine", Status: TaskRunning, LeaseID: ""},
			{ID: "task-normal-empty", Kind: "image", Status: TaskRunning, LeaseID: ""},
		},
		Leases: []Lease{
			orphanLease("lease-live", "task-manual-live", now.Add(time.Hour)),
			orphanLease("lease-newround", "task-manual-newround", now.Add(time.Hour)),
		},
	}
	if fixed := ReconcileOrphanTasks(st, released); fixed != 1 {
		t.Fatalf("旧 manual 记录应按 TaskID 兜底修正 1 个，实际 %d：%+v", fixed, st.Tasks)
	}
	if st.Tasks[0].Status != TaskFailed || st.Tasks[0].FailureReason != OrphanTaskReason || st.Tasks[0].LeaseID != "" {
		t.Fatalf("旧 manual 记录应 failed：%+v", st.Tasks[0])
	}
	if st.Tasks[1].Status != TaskRunning || st.Tasks[2].Status != TaskRunning || st.Tasks[3].Status != TaskRunning {
		t.Fatalf("活跃 manual/同任务新轮/无关普通任务不应被误改：%+v", st.Tasks)
	}
}

// TestReconcileLegacyManualHolders：已无活跃租约的旧 manual-engine 孤儿被清；
// 有活跃租约、已有 LeaseID、非 manual 的任务都不动。
func TestReconcileLegacyManualHolders(t *testing.T) {
	now := time.Date(2026, 12, 15, 23, 10, 0, 0, time.Local)
	st := &State{
		Tasks: []Task{
			{ID: "old-orphan", Kind: "manual-engine", Status: TaskRunning, LeaseID: ""},
			{ID: "old-active", HolderKind: "manual-engine", Status: TaskRunning, LeaseID: ""},
			{ID: "new-linked", Kind: "manual-engine", Status: TaskRunning, LeaseID: "lease-new"},
			{ID: "normal", Kind: "image", Status: TaskRunning, LeaseID: ""},
			{ID: "done-manual", Kind: "manual-engine", Status: TaskDone, LeaseID: ""},
		},
		Leases: []Lease{orphanLease("lease-active", "old-active", now.Add(time.Hour))},
	}
	records := ReconcileLegacyManualHolders(st)
	if len(records) != 1 || records[0].TaskID != "old-orphan" || records[0].Reason != LegacyManualHolderReason {
		t.Fatalf("只应清理 old-orphan：%+v", records)
	}
	if st.Tasks[0].Status != TaskFailed || st.Tasks[0].FailureReason != LegacyManualHolderReason || st.Tasks[0].LeaseID != "" {
		t.Fatalf("old-orphan 应 failed：%+v", st.Tasks[0])
	}
	for _, i := range []int{1, 2, 3, 4} {
		if st.Tasks[i].Status == TaskFailed {
			t.Fatalf("task[%d] 不应被清理：%+v", i, st.Tasks[i])
		}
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
