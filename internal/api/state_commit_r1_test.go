package api

import (
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"modernc.org/sqlite"
)

// SQLite 回滚时，表里的计数也会回滚。用测试进程中的独立计数器区分
// “只拒绝第一次写”和“每次都拒绝”。函数仅在测试程序启动时注册一次。
var r106Attempts sync.Map // 临时库路径 → *atomic.Int64，测试结束即移除

func init() {
	sqlite.MustRegisterScalarFunction("r106_attempt", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		n, ok := r106Attempts.Load(args[0])
		if !ok {
			return nil, errors.New("R1-06: unknown test database")
		}
		return n.(*atomic.Int64).Add(1), nil
	})
}

// Store.Save 每次在事务内恰好插入一条 settings。触发器放在夹具建好之后，
// 只观察本次请求的状态写入，审计、通知等独立表不会触发它。
func r106Watch(t *testing.T, s *Server, failAt int) func() (int64, int) {
	t.Helper()
	path := s.Store.Path()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	var attempts atomic.Int64
	r106Attempts.Store(path, &attempts)
	t.Cleanup(func() { r106Attempts.Delete(path) })
	for _, q := range []struct {
		stmt string
		args []any
	}{
		{"CREATE TABLE r106_probe(path TEXT, fail_at INTEGER, commits INTEGER)", nil},
		{"INSERT INTO r106_probe VALUES (?, ?, 0)", []any{path, failAt}},
		{`CREATE TRIGGER r106_save AFTER INSERT ON settings BEGIN
			UPDATE r106_probe SET commits = commits + 1;
			SELECT CASE WHEN r106_attempt(path) = fail_at
				THEN RAISE(ABORT, 'R1-06 injected save failure') END FROM r106_probe;
		END`, nil},
	} {
		if _, err := db.Exec(q.stmt, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	return func() (int64, int) {
		t.Helper()
		var commits int
		if err := db.QueryRow("SELECT commits FROM r106_probe").Scan(&commits); err != nil {
			t.Fatal(err)
		}
		return attempts.Load(), commits
	}
}

func TestR1_06_StateCommit(t *testing.T) {
	for _, op := range []string{"acquire", "handoff", "yield", "affinity", "create", "release", "rule"} {
		for failAt := 0; failAt <= 2; failAt++ {
			t.Run(fmt.Sprintf("%s/failAt%d", op, failAt), func(t *testing.T) {
				r106CheckRequest(t, op, failAt)
			})
		}
	}
}

func r106CheckRequest(t *testing.T, op string, failAt int) {
	var s *Server
	if op == "create" {
		s, _, _ = newNotifyEventServer(t, reservedState(), goodProbe())
	} else if op == "release" {
		s, _, _ = newNotifyEventServer(t, freeState(), goodProbe())
	} else {
		state := freeState()
		state.Settings.CPUAffinityAuto = op == "affinity"
		s = newTestServer(t, state, goodProbe())
	}
	s.DurationLog, s.NotifyEventsSync = os.DevNull, true
	load := func() *core.State {
		t.Helper()
		st, err := s.Store.Load()
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	setupAcquire := func(id string, params map[string]any) {
		t.Helper()
		params["id"] = id
		if code, out := post(t, s, "/api/acquire", params); code != 200 {
			t.Fatalf("fixture acquire: HTTP %d %v", code, out["error"])
		}
	}
	path, event, notice := "/api/acquire", "runtime_batch_lease_acquired", ""
	req := map[string]any{"title": "worker", "durationMin": 10, "resources": []string{"cpu"}}
	var owner, id string
	var setterCalls int
	switch op {
	case "create":
		path, event, notice = "/api/tasks", "task_created", "task_pending"
	case "rule":
		path, event = "/api/rules", "rule_saved"
		req = ruleBody("test", map[string]any{"kind": "probe", "probe": "vramFreeGB", "op": "lt", "value": 5},
			map[string]any{"kind": "notify", "message": "test"}, nil)
	case "handoff":
		event = "foreground_handoff"
		s.SetForegroundReport(apibase.ForegroundReport{OK: true, PID: 4242, Process: "game.exe"})
		owner = createForegroundTask(t, s, "owner", true)
		setupAcquire(owner, map[string]any{"foregroundIntent": "takeover", "targetPid": 4242})
		id = createForegroundTask(t, s, "next", true)
		req = map[string]any{"id": id, "foregroundIntent": "takeover", "targetPid": 4242, "handoffFromTaskId": owner}
	case "yield":
		event = "task_yield_requested"
		owner = createTaskT21(t, s, map[string]any{"title": "background", "resources": []string{"gpu"}, "durationMin": 30, "priority": "P3"})
		setupAcquire(owner, map[string]any{})
		id = createTaskT21(t, s, map[string]any{"title": "requester", "resources": []string{"gpu"}, "durationMin": 10, "priority": "P0"})
		req = map[string]any{"id": id}
	case "acquire", "affinity", "release":
		req["batchId"] = "r106"
		id = createTaskT21(t, s, req)
		req = map[string]any{"id": id, "batchId": "r106"}
		if op == "release" {
			setupAcquire(id, map[string]any{"batchId": "r106"})
			path, event, notice = "/api/release", "runtime_batch_lease_released", "task_reported_failed"
			req["result"] = "failed"
		}
		if op == "affinity" {
			s.Probes = fakeTopoProbes{probe: cpuTestProbe(), topo: testCPUTopology(nil)}
			s.AffinitySetter = func(_ int, _ uint64) error {
				setterCalls++
				return nil
			}
		}
	}
	before := load()
	if op == "release" {
		leaseID := before.Leases[0].ID
		s.SetForegroundReport(apibase.ForegroundReport{OK: true, PID: before.Leases[0].HolderPID, Process: "fake.exe"})
		t.Cleanup(func() { s.ForgetLeaseForeground(leaseID) })
		if seen, _ := s.LeaseForeground(leaseID); !seen {
			t.Fatal("未建立前台记录")
		}
	}
	events := eventCount(t, s.Store, event)
	read := r106Watch(t, s, failAt)
	code, out := post(t, s, path, req)
	after := load()
	attempts, commits := read()
	delta := eventCount(t, s.Store, event) - events
	t.Logf("HTTP=%d writes=%d commits=%d leases=%d->%d %s=%d", code, attempts, commits, len(before.Leases), len(after.Leases), event, delta)
	ok := failAt != 1
	wantCode, wantWrites, wantCommits, wantEvents := 200, int64(1), 1, 1
	if !ok {
		wantCode, wantCommits, wantEvents = 500, 0, 0
		if out["error"] != "internal_error" || !reflect.DeepEqual(before, after) {
			t.Error("首写失败后必须保留原有任务、租约和规则，并返回 internal_error")
		}
	} else if op == "yield" {
		wantCode = 409
		if out["error"] != "yield_requested" || len(after.Leases) != 1 || after.Leases[0].TaskID != owner || after.Leases[0].YieldRequested == nil {
			t.Error("409 必须保留持有者并持久化让路标记")
		}
	} else if op == "affinity" {
		// 绑定成功后回填实际核组属于附加写入，失败不能把已发租约改报 500。
		wantWrites = 2
		if failAt == 0 {
			wantCommits = 2
		}
	}
	if code != wantCode || attempts != wantWrites || commits != wantCommits || delta != wantEvents {
		t.Errorf("want HTTP=%d writes=%d commits=%d %s=%d", wantCode, wantWrites, wantCommits, event, wantEvents)
	}
	if notice != "" && slices.Contains(notifyEventNames(t, s), notice) != ok {
		t.Errorf("通知 %s 必须只在保存成功后发出", notice)
	}
	if op == "release" {
		if seen, _ := s.LeaseForeground(before.Leases[0].ID); seen == ok {
			t.Error("前台记录只应在释放成功后清除")
		}
	}
	if op == "affinity" && (setterCalls != wantEvents || eventCount(t, s.Store, "cpu_affinity_applied") != wantEvents) {
		t.Errorf("亲和性设置次数=%d，期望=%d", setterCalls, wantEvents)
	}
	if !ok {
		return
	}
	switch op {
	case "acquire", "affinity", "handoff":
		task := FindTaskForTest(t, s, id)
		if len(after.Leases) != 1 || after.Leases[0].TaskID != id || task.Status != "running" || task.LeaseID != after.Leases[0].ID || task.LeaseID == "" {
			t.Fatal("成功响应必须对应同一条运行任务和租约")
		}
		if lease, _ := out["lease"].(map[string]any); lease["id"] != task.LeaseID || lease["taskId"] != id {
			t.Error("响应返回的租约与持久化结果不一致")
		}
		if op == "handoff" && FindTaskForTest(t, s, owner).LastResult != "handoff" {
			t.Error("旧前台任务未完成移交")
		}
		if op == "affinity" && (len(after.Leases[0].SuggestedCores) > 0) != (failAt == 0) {
			t.Error("持久化核组与附加保存结果不符")
		}
	case "release":
		if len(after.Leases) != 0 || FindTaskForTest(t, s, id).Status != "done" {
			t.Error("释放未持久化")
		}
	case "create":
		if len(after.Tasks) != 1 || after.Tasks[0].Status != core.TaskPending {
			t.Error("待审批任务未持久化")
		}
	case "rule":
		if len(after.Rules) != 1 {
			t.Error("规则未持久化")
		}
	}
}

func TestR1_06_OtherWriters(t *testing.T) {
	for _, tc := range []struct {
		path, event string
		body        map[string]any
	}{
		{"/api/settings", "settings_updated", map[string]any{"defaultBufferBefore": 13}},
		{"/api/tasks/priority", "task_priority_pinned", map[string]any{"id": "a", "pinned": "P1"}},
		{"/api/tasks/deps", "task_deps_updated", map[string]any{"id": "b", "dependsOn": []string{"a"}}},
		{"/api/tasks/delete", "task_deleted", map[string]any{"id": "b"}},
		{"/api/calendar", "", map[string]any{"title": "class", "days": []int{1}, "start": "08:00", "end": "09:40"}},
		{"/api/timetable/import", "", importBody("test.csv", []byte("名称,星期,开始,结束\nclass,1,08:00,09:40\n"))},
	} {
		for _, failAt := range []int{1, 2} {
			t.Run(fmt.Sprintf("%s/failAt%d", tc.path, failAt), func(t *testing.T) {
				st := freeState()
				st.Tasks = []core.Task{{ID: "a", Status: core.TaskApproved}, {ID: "b", Status: core.TaskApproved}}
				s := newTestServer(t, st, goodProbe())
				s.DurationLog, s.NotifyEventsSync = os.DevNull, true
				before, err := s.Store.Load()
				if err != nil {
					t.Fatal(err)
				}
				read := r106Watch(t, s, failAt)
				code, _ := post(t, s, tc.path, tc.body)
				attempts, commits := read()
				after, err := s.Store.Load()
				if err != nil {
					t.Fatal(err)
				}
				wantCode, wantCommits := 200, 1
				if failAt == 1 {
					wantCode, wantCommits = 500, 0
				}
				t.Logf("HTTP=%d writes=%d commits=%d", code, attempts, commits)
				if code != wantCode || commits != wantCommits || attempts != 1 || reflect.DeepEqual(before, after) != (failAt == 1) {
					t.Errorf("要求单次写入，HTTP=%d commits=%d，失败时保留原状态", wantCode, wantCommits)
				}
				if tc.event != "" && eventCount(t, s.Store, tc.event) != wantCommits {
					t.Error("成功审计应与提交一致")
				}
			})
		}
	}
}

// TestW3EarlyReapAudit 以主状态的提交结果为准，覆盖回滚、重试和仍会提交的 409。
func TestW3EarlyReapAudit(t *testing.T) {
	const kind = "lease_reaped_dead_holder"
	for _, tc := range []struct {
		name, batch      string
		failAt, wantCode int
	}{
		{"save_failure_then_retry", "w3", 1, 200},
		{"committed_acquire", "w3", 0, 200},
		{"committed_conflict", "other", 0, 409},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestServer(t, freeState(), goodProbe())
			s.DurationLog, s.NotifyEventsSync = os.DevNull, true
			s.HolderPIDAlive = func(pid int) bool { return pid != 9101 && pid != 9102 }
			id := createTaskT21(t, s, map[string]any{
				"title": "requester", "resources": []string{"gpu"}, "durationMin": 10, "batchId": "w3",
			})
			req := map[string]any{"id": id, "batchId": tc.batch}
			expires := core.TimeOf(s.Now().Add(time.Hour))
			if err := s.Store.Update(func(st *core.State) error {
				for i, resource := range []string{"gpu", "cpu", "cpu"} {
					name := fmt.Sprintf("holder-%d", i)
					l := core.Lease{ID: "lease-" + name, TaskID: name, Title: name, HolderPID: 9101 + i,
						Resources: map[string]int{resource: 1}, ExpiresAt: expires}
					st.Leases = append(st.Leases, l)
					st.Tasks = append(st.Tasks, core.Task{ID: name, Title: name, LeaseID: l.ID,
						Resources: l.Resources, Status: core.TaskRunning})
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			load := func() *core.State {
				t.Helper()
				st, err := s.Store.Load()
				if err != nil {
					t.Fatal(err)
				}
				return st
			}
			before := load()
			read := r106Watch(t, s, tc.failAt)
			if tc.failAt == 1 {
				code, out := post(t, s, "/api/acquire", req)
				attempts, commits := read()
				events := eventCount(t, s.Store, kind)
				unchanged := reflect.DeepEqual(before, load())
				t.Logf("W3: HTTP=%d attempts=%d commits=%d unchanged=%t reapedAudit=%d", code, attempts, commits, unchanged, events)
				if code != 500 || out["error"] != "internal_error" || attempts != 1 || commits != 0 || !unchanged {
					t.Fatal("首次保存失败应返回 500，任务和租约均不变")
				}
				if events != 0 {
					t.Fatalf("回滚后仍出现 %d 条提前回收审计", events)
				}
			}

			// 再请求一次，已回收租约不得重复记账，存活租约不得被误记。
			for round := 1; round <= 2; round++ {
				code, out := post(t, s, "/api/acquire", req)
				st := load()
				attempts, commits := read()
				events := recentEventsByKind(t, s, kind)
				t.Logf("W3: round=%d HTTP=%d attempts=%d commits=%d reapedAudit=%d", round, code, attempts, commits, len(events))
				if code != tc.wantCode || commits != round || attempts != int64(round+tc.failAt) {
					t.Fatalf("提交结果不符，error=%v", out["error"])
				}
				if code == 409 && out["error"] != "batch_mismatch" {
					t.Fatalf("预期 batch_mismatch，得到 %v", out["error"])
				}
				if (core.HolderLease(st.Leases, id) != nil) != (code == 200) {
					t.Fatal("新租约与请求结果不一致")
				}
				if core.HolderLease(st.Leases, "holder-2") == nil || len(events) != 2 {
					t.Fatal("应保留存活租约，且只为两个已回收租约写审计")
				}
				for i := 0; i < 2; i++ {
					name := fmt.Sprintf("holder-%d", i)
					j := slices.IndexFunc(st.Tasks, func(task core.Task) bool { return task.ID == name })
					if j < 0 || st.Tasks[j].Status != core.TaskFailed || st.Tasks[j].FailureReason != core.DeadHolderReapReason ||
						st.Tasks[j].LeaseID != "" || core.HolderLease(st.Leases, name) != nil {
						t.Fatalf("%s 的任务和租约未完成回收", name)
					}
					k := slices.IndexFunc(events, func(e EventDetail) bool { return e.Fields["leaseId"] == "lease-"+name })
					if k < 0 || events[k].Actor != "arbiter" || events[k].Fields["taskId"] != name ||
						events[k].Fields["title"] != name || events[k].Fields["holderPid"] != float64(9101+i) ||
						events[k].Fields["expiresAt"] != expires.Format() || events[k].Fields["reason"] != core.DeadHolderReapReason {
						t.Fatalf("%s 的回收审计缺失或字段不符", name)
					}
				}
			}
		})
	}
}

func TestR1_06_GrantConsumedOnFailedCreate(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, res := postWithHeaders(t, s, "/api/approval/grants", map[string]any{
		"scope": "batch", "batchId": "r106", "maxUses": 1, "ttlMin": 5,
	}, desktopGrantHeaders(s))
	if code != 200 {
		t.Fatalf("fixture grant HTTP %d", code)
	}
	req := map[string]any{"title": "test", "resources": []string{"cpu"}, "batchId": "r106", "grantId": res["grant"].(map[string]any)["id"]}
	read := r106Watch(t, s, 1)
	code, _ = post(t, s, "/api/tasks", req)
	retry, _ := post(t, s, "/api/tasks", req)
	writes, commits := read()
	if code != 500 || retry == 200 || writes != 1 || commits != 0 || eventCount(t, s.Store, "task_created") != 0 || eventCount(t, s.Store, "runtime_batch_grant_used") != 1 {
		t.Errorf("授权在内存中已消费，必须单独记账且不重复使用 HTTP=%d retry=%d writes=%d commits=%d", code, retry, writes, commits)
	}
}
