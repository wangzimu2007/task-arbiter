package apibase

// T53：优雅停止的审计与状态快照（不依赖真实 HTTP 服务，纯库级断言）。
//
// 端到端（真监听 + 在途请求 + 停止超时）由 cmd/arbiter 的 shutdown_test.go 覆盖。

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// TestShutdownAuditDetailCounts：停止时的状态快照只读、计数正确、不改库。
func TestShutdownAuditDetailCounts(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	defer func() { _ = db.Close() }()
	st := &core.State{
		SchemaVersion: store.SchemaVersion,
		Resources:     map[string]core.Resource{},
		Tasks: []core.Task{
			{ID: "task-run", Status: core.TaskRunning},
			{ID: "task-pre", Status: core.TaskPreempted},
			{ID: "task-pending", Status: core.TaskPending},
			{ID: "task-done", Status: core.TaskDone},
		},
		Leases: []core.Lease{{ID: "lease-1", TaskID: "task-run"}},
	}
	if err := db.Save(st); err != nil {
		t.Fatalf("写状态失败：%v", err)
	}
	fixedNow := time.Date(2026, 12, 2, 23, 30, 0, 0, time.Local)
	s := &Server{Store: db, Now: func() time.Time { return fixedNow }}

	detail := s.ShutdownAuditDetail()
	if detail["stateReadable"] != true {
		t.Fatalf("stateReadable 应为 true：%v", detail)
	}
	if detail["runningTasks"] != 1 {
		t.Fatalf("运行中任务应 1 个：%v", detail["runningTasks"])
	}
	if detail["preemptedTasks"] != 1 {
		t.Fatalf("让路中断任务应 1 个：%v", detail["preemptedTasks"])
	}
	if detail["activeLeases"] != 1 {
		t.Fatalf("活跃租约应 1 个：%v", detail["activeLeases"])
	}
	if detail["at"] != "2026-12-02T23:30:00" {
		t.Fatalf("at 应用注入时钟：%v", detail["at"])
	}

	// 快照是只读的：库内容不变。
	after, err := db.Load()
	if err != nil {
		t.Fatalf("读库失败：%v", err)
	}
	if len(after.Tasks) != 4 || len(after.Leases) != 1 {
		t.Fatalf("快照不该改库：%+v", after)
	}
}

// TestWriteShutdownAudit：写一条 service_stopping 审计（含 detail 快照），
// 且不影响业务状态；写失败不 panic（库传 nil 走安静分支）。
func TestWriteShutdownAudit(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	defer func() { _ = db.Close() }()
	if err := db.Save(&core.State{
		SchemaVersion: store.SchemaVersion,
		Resources:     map[string]core.Resource{},
		Tasks:         []core.Task{{ID: "task-run", Status: core.TaskRunning}},
		Leases:        []core.Lease{{ID: "lease-1", TaskID: "task-run"}},
	}); err != nil {
		t.Fatalf("写状态失败：%v", err)
	}
	s := &Server{Store: db, Now: func() time.Time {
		return time.Date(2026, 12, 2, 23, 40, 0, 0, time.Local)
	}}
	s.WriteShutdownAudit()

	events, err := db.RecentEvents(10)
	if err != nil {
		t.Fatalf("读事件失败：%v", err)
	}
	var found *store.Event
	for i := range events {
		if events[i].Kind == auditServiceStopping {
			found = &events[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("应写入 %s 事件：%+v", auditServiceStopping, events)
	}
	if found.Actor != "arbiter" {
		t.Fatalf("actor 应为 arbiter：%q", found.Actor)
	}
	if found.At != "2026-12-02T23:40:00" {
		t.Fatalf("at 应为注入时钟：%q", found.At)
	}
	var detail map[string]any
	if err := json.Unmarshal([]byte(found.Detail), &detail); err != nil {
		t.Fatalf("detail 不是 JSON：%q", found.Detail)
	}
	if detail["reason"] != "service_stop" {
		t.Fatalf("detail.reason 不对：%v", detail["reason"])
	}
	if detail["runningTasks"] != float64(1) || detail["activeLeases"] != float64(1) {
		t.Fatalf("detail 快照不对：%v", detail)
	}
	// 审计 detail 不含路径/密钥（停止事件只该有计数与时间）。
	if strings.Contains(found.Detail, "pass") || strings.Contains(found.Detail, ":\\") {
		t.Fatalf("detail 可能包含敏感内容：%s", found.Detail)
	}

	// Store 为 nil 时安静跳过（不 panic）。
	(&Server{}).WriteShutdownAudit()
}

// TestBeginShutdownSticky：停止标记幂等且可读。
func TestBeginShutdownSticky(t *testing.T) {
	s := &Server{}
	if s.Stopping() {
		t.Fatal("初始状态不该是 stopping")
	}
	s.BeginShutdown()
	s.BeginShutdown()
	if !s.Stopping() {
		t.Fatal("BeginShutdown 后应为 stopping")
	}
}
