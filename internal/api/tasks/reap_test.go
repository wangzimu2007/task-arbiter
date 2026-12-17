package tasks

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

func TestReapDeadLeasesBeforeExpiry(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "arbiter.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Now()
	s := &Server{Server: &apibase.Server{Store: db, HolderPIDAlive: func(int) bool { return false }}}
	st := &core.State{
		Tasks: []core.Task{{ID: "dead-task", Title: "死任务", Status: core.TaskRunning, LeaseID: "lease-dead"}},
		Leases: []core.Lease{{ID: "lease-dead", TaskID: "dead-task", Title: "死任务", HolderPID: 9999,
			ExpiresAt: core.TimeOf(now.Add(2 * time.Hour)), Resources: map[string]int{"gpu": 1}}},
	}
	reaped := s.reapDeadLeases(st, now)
	if len(reaped) != 1 || len(st.Leases) != 0 {
		t.Fatalf("未到期死 holder 应提前回收：reaped=%d leases=%d", len(reaped), len(st.Leases))
	}
	if st.Tasks[0].Status != core.TaskFailed || st.Tasks[0].FailureReason != core.DeadHolderReapReason {
		t.Fatalf("任务应标 failed：%+v", st.Tasks[0])
	}
}

func TestBlockedDetailShowsRealHolder(t *testing.T) {
	detail := blockedDetail("GPU 槽位不足：可用 0/1", []map[string]any{{
		"title": "Wuwa-Weekly-Garden", "taskId": "task-bf4315a5",
		"leaseId": "lease-6c3b1494", "expiresAt": "2026-12-15T05:06:16+08:00",
	}})
	if strings.Contains(detail, "可用 1/1") {
		t.Fatalf("不应出现自相矛盾的可用 1/1：%s", detail)
	}
	// R3-V3 C16：detail 只按任务 ID/租约/解锁时间解释，不再拼接任务标题（标题可能含路径/参数；
	// 受信桌面仍可在 holders[].title 看标题）；防外部 409 从 detail 重新泄漏原文。
	for _, want := range []string{"task-bf4315a5", "lease-6c3b1494", "2026-12-15T05:06:16+08:00"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("细节缺 %q：%s", want, detail)
		}
	}
	if strings.Contains(detail, "Wuwa-Weekly-Garden") {
		t.Fatalf("detail 不应拼接任务标题（C16 最小披露）：%s", detail)
	}
}
