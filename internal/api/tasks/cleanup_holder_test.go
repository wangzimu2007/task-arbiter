package tasks

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

func TestCheckLeaseHolderAllowsDeadHolderRelease(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "arbiter.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s := &Server{Server: &apibase.Server{Store: db, HolderPIDAlive: func(int) bool { return false }}}
	lease := &core.Lease{ID: "lease-dead", TaskID: "task-dead", HolderPID: 9999}
	req := httptest.NewRequest(http.MethodPost, "/api/release", nil)
	if !s.checkLeaseHolder(req, lease, "lease_release") {
		t.Fatal("死 holder 的 release 应放行")
	}
	if s.checkLeaseHolder(req, lease, "lease_renew") {
		t.Fatal("死 holder 只应允许 release，不允许 renew")
	}
	// root 仍活：不能只凭 holder 已死放行。
	rootAlive := *lease
	rootAlive.ProcessReport = &core.ProcessReport{Root: core.ProcessRef{PID: 1234}}
	s.HolderPIDAlive = func(pid int) bool { return pid == 1234 }
	if s.checkLeaseHolder(req, &rootAlive, "lease_release") {
		t.Fatal("ProcessReport.root 仍活着时不应放行")
	}
}

func TestTaskCleanupDryRunAndActiveLease(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "arbiter.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Now()
	st := &core.State{
		Tasks: []core.Task{
			{ID: "t-approved", Title: "approved", Status: core.TaskApproved, CreatedAt: core.TimeOf(now.Add(-time.Hour))},
			{ID: "t-leased", Title: "approved but leased", Status: core.TaskApproved, LeaseID: "lease-active", CreatedAt: core.TimeOf(now.Add(-time.Hour))},
			{ID: "t-running", Title: "running", Status: core.TaskRunning, LeaseID: "lease-run"},
		},
		Leases: []core.Lease{{ID: "lease-active", TaskID: "t-leased"}},
	}
	if err := db.Save(st); err != nil {
		t.Fatal(err)
	}
	s := &Server{Server: &apibase.Server{Store: db, Now: func() time.Time { return now }}}
	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/tasks/cleanup", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		s.handleTaskCleanup(rec, req)
		return rec
	}

	if rec := post(`{"status":"approved","dryRun":true}`); rec.Code != http.StatusOK {
		t.Fatalf("dry-run code=%d body=%s", rec.Code, rec.Body.String())
	}
	got, err := db.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Tasks) != 3 {
		t.Fatalf("dry-run 不应删任务：%d", len(got.Tasks))
	}

	rec := post(`{"status":"approved","dryRun":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("cleanup code=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"deleted":["t-approved"]`) {
		t.Fatalf("应只删无 lease 的 approved：%s", rec.Body.String())
	}
	got, err = db.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Tasks) != 2 {
		t.Fatalf("应保留 leased/running：%d", len(got.Tasks))
	}
	for _, task := range got.Tasks {
		if task.ID == "t-approved" {
			t.Fatal("t-approved 应被删除")
		}
	}
}
