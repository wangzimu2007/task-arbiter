package tasks

import (
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// 第一次 CurTime 位于批准或结果落库读取状态后。暂停该写者，给第二个写者
// 提交机会。共享 Store 锁时第二个写者会等待，超时只用于放行，不作为断言。
func overlapStateWrites(t *testing.T, s *Server, first, second func()) {
	t.Helper()
	read, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	var paused atomic.Bool
	s.Now = func() time.Time {
		if paused.CompareAndSwap(false, true) {
			close(read)
			<-resume
		}
		return time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	}
	var writes sync.WaitGroup
	defer writes.Wait()
	defer release()
	writes.Go(first)
	select {
	case <-read:
	case <-time.After(5 * time.Second):
		t.Fatal("首个写者未读取状态")
	}
	started, done := make(chan struct{}), make(chan struct{})
	writes.Go(func() {
		close(started)
		defer close(done)
		second()
	})
	<-started
	select {
	case <-done:
		t.Log("首个写者暂停期间第二个写者已返回")
	case <-time.After(200 * time.Millisecond):
	}
}

func TestR1_05_ConcurrentStateWrites(t *testing.T) {
	for _, mode := range []string{"update_control", "guard", "apply_failed", "apply_success"} {
		t.Run(mode, func(t *testing.T) {
			db, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			s := &Server{Server: &apibase.Server{Store: db, NotifyLogPath: os.DevNull, NotifyEventsSync: true}}
			running := core.Task{ID: "running", Status: core.TaskRunning, LeaseID: "lease"}
			lease := core.Lease{ID: running.LeaseID, TaskID: running.ID, Resources: map[string]int{"cpu": 1}}
			if err := db.Save(&core.State{
				Tasks:  []core.Task{running, {ID: "pending", Status: core.TaskPending}},
				Leases: []core.Lease{lease},
			}); err != nil {
				t.Fatal(err)
			}
			approve := func() {
				if body, code := ApproveTaskAsTTL(s.Server, "pending", 15, "desktop"); code != http.StatusOK || body["ok"] != true {
					t.Errorf("批准失败 HTTP %d", code)
				}
			}
			switch mode {
			case "update_control":
				overlapStateWrites(t, s, approve, func() {
					if err := db.Update(func(st *core.State) error {
						st.Settings.ForceKillEnabled = true
						return nil
					}); err != nil {
						t.Error(err)
					}
				})
			case "guard":
				overlapStateWrites(t, s, approve, func() {
					if settings, err := s.setForceKillEnabled(true); err != nil || !settings.ForceKillEnabled {
						t.Errorf("设置未成功返回：%v", err)
					}
				})
			default:
				// 直接提交模拟执行结果，跳过进程枚举、授权和实际执行。
				overlapStateWrites(t, s, func() {
					prep := &forceKillPrep{task: running, lease: lease, actor: "desktop"}
					rec := &core.ForceKillRecord{Actor: prep.actor, Confirmed: true}
					if mode == "apply_failed" {
						rec.Failed = []core.KillResult{{PID: 1234, Error: "fixture"}}
					}
					code, body := s.applyForceKill(prep, rec)
					if mode == "apply_failed" {
						if code != http.StatusConflict || body["needsManual"] != true {
							t.Errorf("失败应保留人工处理标记 HTTP %d", code)
						}
					} else if code != http.StatusOK || body["preempted"] != true {
						t.Errorf("成功应进入让路状态 HTTP %d", code)
					}
				}, approve)
			}
			st, err := db.Load()
			if err != nil {
				t.Fatal(err)
			}
			if task := FindTask(st, "pending"); task == nil || task.Status != core.TaskApproved || task.ApprovalTTLMin != 15 || task.ApprovedAt == nil {
				t.Error("已成功提交的批准被覆盖")
			}
			task := FindTask(st, running.ID)
			if task == nil || len(st.Tasks) != 2 {
				t.Fatal("任务丢失")
			}
			if mode == "apply_success" {
				if task.Status != core.TaskPreempted || task.Interrupt == nil || !task.Interrupt.ForceKilled || len(st.Leases) != 0 {
					t.Error("成功落库后应保留中断快照并释放租约")
				}
				return
			}
			if task.Status != core.TaskRunning || task.LeaseID != lease.ID || len(st.Leases) != 1 || st.Leases[0].ID != lease.ID {
				t.Error("运行中任务或租约被覆盖")
			}
			if mode == "apply_failed" {
				if !task.NeedsManual || task.ForceKill == nil || len(task.ForceKill.Failed) != 1 {
					t.Error("409 应保留人工处理标记和失败记录")
				}
			} else if !st.Settings.ForceKillEnabled {
				t.Error("已成功提交的设置被覆盖")
			}
		})
	}
}
