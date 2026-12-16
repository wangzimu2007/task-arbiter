package tasks

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// lateWriteBackFixture 预置 Codex 指的“迟到写回”现场：
// L1 已成功强杀（Interrupt 留有 L1 成功快照）；任务已进入 L2 且 L2 失败
// （t.ForceKill 被 L2 失败记录覆盖、L2 租约仍在）。不启动真实进程。
func lateWriteBackFixture(t *testing.T) (*Server, *store.DB, string, time.Time, *core.ForceKillRecord, *core.ForceKillRecord) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "late-writeback.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.Local)
	oldAt := now.Add(-2 * time.Minute)
	s := &Server{Server: &apibase.Server{Store: db, NotifyLogPath: os.DevNull, NotifyEventsSync: true}}
	s.Now = func() time.Time { return now }

	const id = "task-r112-late"
	l1 := &core.ForceKillRecord{
		At: core.TimeOf(oldAt), Actor: "desktop", Confirmed: true, Success: true,
		Killed: []core.KillResult{{PID: 5001, Name: "cmd.exe"}, {PID: 5002, Name: "python.exe"}},
		Reason: "进程树已全部终止",
	}
	l2 := &core.ForceKillRecord{
		At: core.TimeOf(now.Add(-time.Minute)), Actor: "desktop", Confirmed: true, Success: false,
		Failed: []core.KillResult{{PID: 5001, Error: "new-round failure"}},
		Reason: "L2 失败", Partial: true,
	}
	task := core.Task{
		ID: id, Title: "迟到写回", Status: core.TaskRunning, LeaseID: "lease-L2",
		NeedsManual: true, ForceKill: l2,
		Interrupt: &core.InterruptSnapshot{
			TaskID: id, LeaseID: "lease-L1", ForceKilled: true, ForceKill: l1,
			At: core.TimeOf(oldAt), RequeueAt: core.TimeOf(oldAt.Add(time.Minute)),
		},
	}
	lease2 := core.Lease{ID: "lease-L2", TaskID: id, Title: "L2", Resources: map[string]int{"gpu": 1},
		HolderPID: 7002, ExpiresAt: core.TimeOf(now.Add(time.Hour))}
	if err := db.Save(&core.State{Tasks: []core.Task{task}, Leases: []core.Lease{lease2}}); err != nil {
		t.Fatal(err)
	}
	return s, db, id, oldAt, l1, l2
}

// R1-12 P2（整合版回归）：applyForceKill 的 Already 分支（processes.go:692）也必须返回
// 命中快照（L1）的成功明细；旧轮成功回执不得混入 L2 的失败记录，L2 任务/租约不得改变。
func TestR1_12_LateWriteBackUsesMatchedSnapshot(t *testing.T) {
	s, db, id, oldAt, l1, l2 := lateWriteBackFixture(t)
	prep := &forceKillPrep{task: core.Task{ID: id}, lease: core.Lease{ID: "lease-L1", TaskID: id}, actor: "desktop"}
	rec := &core.ForceKillRecord{Actor: "desktop", Confirmed: true, Killed: []core.KillResult{{PID: 9999}}}
	code, body := s.applyForceKill(prep, rec)
	if code != http.StatusOK || body["ok"] != true || body["alreadyApplied"] != true || body["alreadyKilled"] != true {
		t.Fatalf("迟到 L1 写回应命中 Already：HTTP %d body=%v", code, body)
	}
	fk, ok := body["forceKill"].(*core.ForceKillRecord)
	if !ok || fk == nil {
		t.Fatalf("alreadyKilled 响应应带 forceKill（L1 命中快照）：%v", body)
	}
	if !fk.Success {
		t.Fatalf("旧轮成功回执 forceKill.success 应为 true（不得混入 L2 失败）：%+v", fk)
	}
	if len(fk.Failed) != 0 {
		t.Fatalf("旧轮成功回执不应带 L2 失败明细：%+v", fk.Failed)
	}
	if fk.Reason != "进程树已全部终止" || !fk.At.Std().Equal(oldAt) {
		t.Fatalf("旧轮成功回执应取 L1 快照的时间/原因：at=%v reason=%q", fk.At.Std(), fk.Reason)
	}
	if len(fk.Killed) != 2 || fk.Killed[0].PID != 5001 || fk.Killed[1].PID != 5002 {
		t.Fatalf("旧轮成功回执 killed 明细应与 L1 一致：%+v", fk.Killed)
	}
	if fk == l2 || fk.Success != l1.Success {
		t.Fatalf("不应返回当前 L2 失败记录：fk=%p l2=%p", fk, l2)
	}

	taskOut, _ := body["task"].(*core.Task)
	if taskOut == nil || taskOut.Status != core.TaskRunning || taskOut.LeaseID != "lease-L2" ||
		taskOut.ForceKill == nil || taskOut.ForceKill.Success {
		t.Fatalf("响应中的 task 应保持 L2 现场（running/L2/当前失败记录）：%+v", taskOut)
	}
	st, err := db.Load()
	if err != nil {
		t.Fatal(err)
	}
	got := FindTask(st, id)
	if got == nil || got.Status != core.TaskRunning || got.LeaseID != "lease-L2" ||
		got.ForceKill == nil || got.ForceKill.Success || len(got.ForceKill.Failed) != 1 {
		t.Fatalf("迟到写回不得改写任务（L2 现场应保持）：%+v", got)
	}
	l2Lease := core.HolderLease(st.Leases, id)
	if l2Lease == nil || l2Lease.ID != "lease-L2" {
		t.Fatalf("L2 租约必须保留：%+v", st.Leases)
	}
	if findLeaseByID(st, "lease-L1") != nil {
		t.Fatalf("L1 租约不应被重新加入：%+v", st.Leases)
	}
}

// R1-12 P2 对照：同一 L2 轮次的重复失败（逐 PID 相同）仍返回 409，
// 并保留当前 L2 失败记录（失败路径不改用旧成功快照）。
func TestR1_12_LateWriteBackDuplicateFailureKeepsCurrent(t *testing.T) {
	s, db, id, _, _, l2 := lateWriteBackFixture(t)
	prep := &forceKillPrep{task: core.Task{ID: id}, lease: core.Lease{ID: "lease-L2", TaskID: id}, actor: "desktop"}
	rec := &core.ForceKillRecord{Actor: "desktop", Confirmed: true,
		Failed: []core.KillResult{{PID: 5001, Error: "new-round failure"}}}
	code, body := s.applyForceKill(prep, rec)
	if code != http.StatusConflict || body["error"] != "force_kill_failed" ||
		body["alreadyApplied"] != true || body["needsManual"] != true {
		t.Fatalf("同轮重复失败应 409 needsManual：HTTP %d body=%v", code, body)
	}
	fk, ok := body["forceKill"].(*core.ForceKillRecord)
	if !ok || fk == nil || fk.Success {
		t.Fatalf("重复失败回执应保留当前 L2 失败记录：%v", body)
	}
	if len(fk.Failed) != 1 || fk.Failed[0].PID != 5001 || fk.Failed[0].Error != "new-round failure" {
		t.Fatalf("失败明细应为当前 L2 失败：%+v", fk.Failed)
	}
	if fk == l2 || fk.At.Std().Equal(l2.At.Std()) == false {
		// 允许重新读取后的等价记录；只要求不是旧 L1 成功快照。
		if fk.Success {
			t.Fatalf("不得把旧 L1 成功快照当成失败回执：%+v", fk)
		}
	}
	st, err := db.Load()
	if err != nil {
		t.Fatal(err)
	}
	got := FindTask(st, id)
	if got == nil || got.ForceKill == nil || got.ForceKill.Success || len(got.ForceKill.Failed) != 1 {
		t.Fatalf("重复失败不应改写当前失败记录：%+v", got)
	}
	if l := core.HolderLease(st.Leases, id); l == nil || l.ID != "lease-L2" {
		t.Fatalf("重复失败应保留 L2 租约：%+v", st.Leases)
	}
}
