package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

func TestApproveWithTTL(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	code, body := post(t, s, "/api/tasks", map[string]any{
		"title": "TTL 批准测试", "resources": []string{"cpu"}, "durationMin": 5,
	})
	if code != 200 {
		t.Fatalf("建任务失败：%d %v", code, body)
	}
	id := body["task"].(map[string]any)["id"].(string)
	code, body = post(t, s, "/api/approve", map[string]any{"id": id, "ttlMin": 5})
	if code != http.StatusOK {
		t.Fatalf("带 TTL 批准失败：%d %v", code, body)
	}
	task := body["task"].(map[string]any)
	if task["approvalTtlMin"] != float64(5) {
		t.Fatalf("approvalTtlMin 应为 5：%v", task)
	}
	st, err := s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	var approved *core.Task
	for i := range st.Tasks {
		if st.Tasks[i].ID == id {
			approved = &st.Tasks[i]
		}
	}
	if approved == nil || approved.ApprovalTTLMin != 5 || approved.ApprovedAt == nil {
		t.Fatalf("状态未记录 TTL 批准：%+v", approved)
	}

	code, body = post(t, s, "/api/approve", map[string]any{"id": id, "ttlMin": 999})
	if code != http.StatusBadRequest {
		t.Fatalf("超范围 TTL 应 400：%d %v", code, body)
	}
}

func TestR1_04_ApprovalLifetime(t *testing.T) {
	for _, mode := range []string{"off", "shadow", "on"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("ARBITER_APPROVAL_MATRIX", mode)
			for _, tc := range []struct {
				name     string
				ttl, age int
				allow    bool
			}{
				{"short_boundary", 5, 5, true}, {"short_expired", 5, 6, false},
				{"extended", 120, 61, true}, {"extended_boundary", 120, 120, true}, {"extended_expired", 120, 121, false},
				{"default_boundary", 0, 60, true}, {"default_expired", 0, 61, false},
				{"legacy_boundary", 0, 60, true}, {"legacy_expired", 0, 61, false},
				{"changed_schedule", 120, 1, false}, {"now_free", 5, 6, true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					s := newTestServer(t, reservedState(), goodProbe())
					s.NotifyEventsSync = true
					// 本用例只验证批准寿命：用锁屏离开对照通过前台闸门（B1 修复后未知前台默认拒绝）。
					idle := int64(3600)
					s.SetForegroundReport(apibase.ForegroundReport{OK: false, Locked: true, IdleSec: &idle})
					id := createForegroundTask(t, s, "scheduled foreground", false)
					if FindTaskForTest(t, s, id).Status != "pending" {
						t.Fatal("expected pending before approval")
					}
					req := map[string]any{"id": id}
					if tc.ttl > 0 {
						req["ttlMin"] = tc.ttl
					}
					code, out := post(t, s, "/api/approve", req)
					if code != 200 {
						t.Fatalf("approve HTTP %d", code)
					}
					ttl := tc.ttl
					if ttl == 0 {
						ttl = 60
					}
					if out["task"].(map[string]any)["approvalTtlMin"] != float64(ttl) {
						t.Fatal("unexpected stored TTL")
					}
					if err := s.Store.Update(func(st *core.State) error {
						a := &st.Tasks[0]
						if a.ID != id || a.ApprovedAt == nil || a.Manual || a.Preapproved || a.ApprovalScope == "" || a.ApprovalTTLMin != ttl {
							t.Fatal("invalid approval fixture")
						}
						switch tc.name {
						case "changed_schedule":
							st.Timetable.Blocks[0].Start = "08:30"
						case "now_free":
							st.Timetable = freeState().Timetable
						case "legacy_boundary", "legacy_expired":
							a.ApprovalTTLMin = 0
						}
						return nil
					}); err != nil {
						t.Fatal(err)
					}
					then := s.Now()
					s.Now = func() time.Time { return then.Add(time.Duration(tc.age) * time.Minute) }
					code, out = post(t, s, "/api/acquire", map[string]any{"id": id})
					t.Logf("ttl=%d age=%d HTTP=%d code=%v", tc.ttl, tc.age, code, out["code"])
					if tc.allow {
						if code != 200 || FindTaskForTest(t, s, id).Status != "running" {
							t.Fatalf("valid approval rejected: %d %v", code, out["error"])
						}
					} else if code != 409 || out["error"] != "reserved_now" || out["code"] != "pending_reserved" || FindTaskForTest(t, s, id).LeaseID != "" {
						t.Fatalf("expected reserved_now without lease, got %d %v", code, out["error"])
					}
				})
			}
		})
	}
}
