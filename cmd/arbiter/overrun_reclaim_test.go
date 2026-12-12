package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// TestExpiryTickReclaimsOverrun：过期超过 180 分钟、holder 进程仍活着，也必须强制回收，
// 并把任务标 failed/needsManual，避免长命 holder 永久卡住调度。
func TestExpiryTickReclaimsOverrun(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "arbiter.db"))
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	t.Cleanup(func() { db.Close() }) //nolint:gosec // 测试清理错误可忽略

	now := time.Now()
	lease := core.Lease{
		ID: "lease-overrun", TaskID: "task-1", Title: "超期任务",
		Resources: map[string]int{"gpu": 1},
		HolderPID: os.Getpid(), // 活着的长命 holder
		StartedAt: core.TimeOf(now.Add(-5 * time.Hour)),
		ExpiresAt: core.TimeOf(now.Add(-4 * time.Hour)),
	}
	st := &core.State{
		Resources: map[string]core.Resource{"gpu": {Capacity: 1}},
		Leases:    []core.Lease{lease},
		Tasks: []core.Task{{
			ID: "task-1", Title: "超期任务", Status: core.TaskRunning, LeaseID: lease.ID,
		}},
	}
	if err := db.Save(st); err != nil {
		t.Fatalf("写状态失败：%v", err)
	}

	expiryTick(db, tickProbe{p: core.ProbeResult{VramOK: true, RamOK: true}}, nil)

	got, err := db.Load()
	if err != nil {
		t.Fatalf("读状态失败：%v", err)
	}
	if len(got.Leases) != 0 {
		t.Fatalf("超过 180 分钟的 overrun 应被强制回收，实际仍占槽：%+v", got.Leases)
	}
	if len(got.Tasks) != 1 {
		t.Fatalf("任务数不对：%+v", got.Tasks)
	}
	task := got.Tasks[0]
	if task.Status != core.TaskFailed || !task.NeedsManual {
		t.Fatalf("任务应 failed + needsManual：%+v", task)
	}
	if !strings.Contains(task.FailureReason, "强制回收") || task.LastResult != "lease_overrun_reclaimed" {
		t.Fatalf("任务失败原因/LastResult 不对：%+v", task)
	}
}
