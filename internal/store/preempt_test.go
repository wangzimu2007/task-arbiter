package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// TestPreemptStateRoundTrip 钉住 T21 的持久化口径：preempted 任务、中断快照、
// 让路请求的宽限期字段都走 tasks.data JSON（**不需要迁移**），Save→Load 必须无损。
func TestPreemptStateRoundTrip(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	defer db.Close()

	at := core.TimeOf(time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local))
	deadline := core.TimeOf(at.Add(90 * time.Second))
	requeueAt := core.TimeOf(at.Add(120 * time.Second))
	recovered := core.TimeOf(at.Add(3 * time.Minute))

	st := &core.State{
		SchemaVersion: SchemaVersion,
		Resources:     map[string]core.Resource{"gpu": {Capacity: 1}},
		Tasks: []core.Task{{
			ID: "task-pre", Title: "被让路", Kind: "image",
			Resources: map[string]int{"gpu": 1}, DurationMin: 30,
			Status: core.TaskPreempted, PreemptedAt: &at,
			PreemptReason: "让路中断", PreemptedBy: "高优先任务", PreemptCount: 2,
			NeedsManual: true, ManualReason: "连续被让路",
			Interrupt: &core.InterruptSnapshot{
				TaskID: "task-pre", LeaseID: "lease-1", StatusBefore: core.TaskRunning,
				Resources: map[string]int{"gpu": 1},
				YieldRequested: &core.YieldRequest{
					By: "task-req", ByTitle: "高优先任务", At: at,
					Deadline: &deadline, TimedOut: true,
				},
				At: at, RequeueAt: requeueAt, RecoveredAt: &recovered, RequeueReason: "manual",
			},
		}},
		Leases: []core.Lease{{
			ID: "lease-1", TaskID: "task-pre", Title: "被让路",
			Resources: map[string]int{"gpu": 1},
			StartedAt: at, ExpiresAt: requeueAt,
			YieldRequested: &core.YieldRequest{
				By: "task-req", ByTitle: "高优先任务", At: at, Deadline: &deadline, TimedOut: true,
			},
		}},
	}
	if err := db.Save(st); err != nil {
		t.Fatalf("保存失败：%v", err)
	}
	got, err := db.Load()
	if err != nil {
		t.Fatalf("读取失败：%v", err)
	}
	if len(got.Tasks) != 1 {
		t.Fatalf("任务数不对：%d", len(got.Tasks))
	}
	task := got.Tasks[0]
	if task.Status != core.TaskPreempted || task.PreemptCount != 2 ||
		task.PreemptedAt == nil || !task.NeedsManual || task.ManualReason == "" {
		t.Fatalf("任务 preempted 字段往返丢失：%+v", task)
	}
	if task.Interrupt == nil {
		t.Fatalf("中断快照丢失")
	}
	snap := task.Interrupt
	if snap.TaskID != "task-pre" || snap.LeaseID != "lease-1" || snap.StatusBefore != core.TaskRunning {
		t.Fatalf("快照关键字段往返丢失：%+v", snap)
	}
	if snap.YieldRequested == nil || snap.YieldRequested.Deadline == nil || !snap.YieldRequested.TimedOut {
		t.Fatalf("快照里的让路请求/宽限期往返丢失：%+v", snap.YieldRequested)
	}
	if snap.RecoveredAt == nil || snap.RequeueReason != "manual" {
		t.Fatalf("快照恢复标记往返丢失：%+v", snap)
	}
	if !snap.At.Std().Equal(at.Std()) || !snap.RequeueAt.Std().Equal(requeueAt.Std()) {
		t.Fatalf("快照时间点往返不一致：at=%v requeueAt=%v", snap.At, snap.RequeueAt)
	}
	if len(got.Leases) != 1 || got.Leases[0].YieldRequested == nil ||
		got.Leases[0].YieldRequested.Deadline == nil {
		t.Fatalf("租约上的让路宽限期往返丢失：%+v", got.Leases)
	}

	// 事件写入/读取沿用 events 表（T21 不新增表结构）。
	if err := db.InsertEvent("task_preempted", "arbiter", `{"taskId":"task-pre"}`, "2026-12-01T10:00:00"); err != nil {
		t.Fatalf("写事件失败：%v", err)
	}
	events, err := db.RecentEvents(5)
	if err != nil || len(events) != 1 || events[0].Kind != "task_preempted" || events[0].Actor != "arbiter" {
		t.Fatalf("事件往返不对：%v %+v", err, events)
	}
}
