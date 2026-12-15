package api

import (
	"reflect"
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
)

// 用户 manual 租约仍在时，新的 manual 任务可用 handoff 原子接管；旧任务 done，
// 同一时刻只保留一条前台租约，不双持有。
func TestForegroundHandoffReplacesManualLease(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	s.SetForegroundReport(apibase.ForegroundReport{
		OK: true, PID: 4242, Process: "zenlesszonezero.exe", Title: "绝区零",
	})
	oldID := createForegroundTask(t, s, "用户调试", true)
	code, body := post(t, s, "/api/acquire", map[string]any{
		"id": oldID, "ttlMin": 10, "foregroundIntent": "takeover", "targetPid": 4242,
	})
	if code != 200 {
		t.Fatalf("旧 manual 租约应建立：%d %v", code, body)
	}
	oldLease := body["lease"].(map[string]any)["id"].(string)

	newID := createForegroundTask(t, s, "模型接力", true)
	code, body = post(t, s, "/api/acquire", map[string]any{
		"id": newID, "ttlMin": 10, "foregroundIntent": "takeover",
		"targetPid": 4242, "handoffFromTaskId": oldID,
	})
	if code != 200 {
		t.Fatalf("handoff acquire 应成功：%d %v", code, body)
	}
	newLease := body["lease"].(map[string]any)
	if newLease["targetPid"] != float64(4242) || newLease["foregroundMode"] != "takeover" {
		t.Fatalf("新租约字段不对：%v", newLease)
	}
	if newLease["id"] == oldLease {
		t.Fatal("新旧租约不应相同")
	}
	st, err := s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Leases) != 1 || st.Leases[0].TaskID != newID {
		t.Fatalf("handoff 后应只有新租约：%+v", st.Leases)
	}
	old := FindTaskForTest(t, s, oldID)
	if old.Status != "done" || old.LastResult != "handoff" || old.LeaseID != "" {
		t.Fatalf("旧任务收口不对：%+v", old)
	}
}

func FindTaskForTest(t *testing.T, s *Server, id string) *coreTaskView {
	t.Helper()
	st, err := s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	for i := range st.Tasks {
		if st.Tasks[i].ID == id {
			return &coreTaskView{Status: string(st.Tasks[i].Status), LastResult: st.Tasks[i].LastResult, LeaseID: st.Tasks[i].LeaseID}
		}
	}
	t.Fatalf("任务 %s 不存在", id)
	return nil
}

type coreTaskView struct {
	Status     string
	LastResult string
	LeaseID    string
}

func TestR1_01_ForegroundHandoffCommit(t *testing.T) {
	for _, which := range []string{"wrong_target", "ram_denied", "yield", "success"} {
		t.Run(which, func(t *testing.T) {
			s := newTestServer(t, freeState(), goodProbe())
			s.NotifyEventsSync = true
			fg := apibase.ForegroundReport{OK: true, PID: 4242, Process: "game.exe"}
			s.SetForegroundReport(fg)
			a := createForegroundTask(t, s, "owner", true)
			code, out := post(t, s, "/api/acquire", map[string]any{"id": a, "ttlMin": 10, "foregroundIntent": "takeover", "targetPid": 4242})
			if code != 200 {
				t.Fatalf("owner: %d %v", code, out["error"])
			}
			oldID := out["lease"].(map[string]any)["id"].(string)
			resources := map[string]int{"foreground": 1, "cpu": 1}
			var blocker string
			if which == "yield" {
				blocker = createTaskT21(t, s, map[string]any{"title": "background", "resources": []string{"gpu"}, "priority": "P3", "durationMin": 30})
				if c, _ := acquireTaskT21(t, s, blocker); c != 200 {
					t.Fatalf("blocker: %d", c)
				}
				resources["gpu"] = 1
			}
			b := createTaskT21(t, s, map[string]any{"title": "successor", "resources": resources, "manual": true, "priority": "P0", "durationMin": 10})
			before, err := s.Store.Load()
			if err != nil {
				t.Fatal(err)
			}
			owner, successor := findTaskByID(t, s, a), findTaskByID(t, s, b)
			if owner.LeaseID != oldID || owner.Status != "running" || successor.LeaseID != "" {
				t.Fatal("unexpected initial state")
			}
			handoffs := func() int {
				events, err := s.Store.RecentEvents(100)
				if err != nil {
					t.Fatal(err)
				}
				n := 0
				for _, e := range events {
					if e.Kind == "foreground_handoff" {
						n++
					}
				}
				return n
			}
			count := handoffs()
			target := 4242
			if which == "wrong_target" {
				target++
			}
			if which == "ram_denied" {
				p := goodProbe()
				p.RamOK = false
				s.Probes = fakeProbes{p}
			}
			s.SetForegroundReport(fg)
			code, out = post(t, s, "/api/acquire", map[string]any{"id": b, "foregroundIntent": "takeover", "targetPid": target, "handoffFromTaskId": a})
			after, err := s.Store.Load()
			if err != nil {
				t.Fatal(err)
			}
			prev, next := findTaskByID(t, s, a), findTaskByID(t, s, b)
			delta := handoffs() - count
			t.Logf("HTTP=%d error=%v code=%v leases=%d owner=%s events=%d", code, out["error"], out["code"], len(after.Leases), prev.Status, delta)
			if which == "success" {
				if code != 200 || len(after.Leases) != 1 || after.Leases[0].TaskID != b || after.Leases[0].ID == oldID || after.Leases[0].ID != next.LeaseID || next.Status != "running" || prev.Status != "done" || prev.LeaseID != "" || prev.LastResult != "handoff" || delta != 1 {
					t.Fatal("incomplete handoff")
				}
				return
			}
			if code != 409 {
				t.Fatal("expected rejection")
			}
			switch which {
			case "wrong_target":
				if out["code"] != "target_identity_mismatch" {
					t.Fatal("wrong rejection")
				}
			case "ram_denied":
				detail, _ := out["detail"].(string)
				if out["error"] != "resource_busy" || !strings.Contains(detail, "内存探针不可用") {
					t.Fatalf("did not reach RAM check: %s", detail)
				}
			case "yield":
				if out["error"] != "yield_requested" {
					t.Fatal("did not reach yield")
				}
				yielded := false
				for _, l := range after.Leases {
					if l.TaskID == blocker && l.YieldRequested != nil {
						yielded = true
					}
				}
				if !yielded {
					t.Error("lost yield request")
				}
			}
			if delta != 0 || !reflect.DeepEqual(owner, prev) || !reflect.DeepEqual(successor, next) {
				t.Error("failed handoff changed task or recorded success")
			}
			if len(after.Leases) != len(before.Leases) || !reflect.DeepEqual(after.Leases[0], before.Leases[0]) || after.Leases[0].ID != oldID {
				t.Error("failed handoff changed original lease")
			}
		})
	}
}
