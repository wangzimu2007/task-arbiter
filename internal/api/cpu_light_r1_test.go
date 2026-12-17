package api

import (
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// 同时检查准入结果和持久化租约。短任务只免 CPU 槽位，保留资源声明和物理门槛。
func TestR1_03_CPUAdmission(t *testing.T) {
	for _, tc := range []struct {
		name    string
		minutes int
		adjust  func(*core.State, *core.ProbeResult)
		reject  string
	}{
		{"short_low_ram", 15, func(_ *core.State, p *core.ProbeResult) { p.RamFreeGB = 1 }, "内存不足"},
		{"long_low_ram", 16, func(_ *core.State, p *core.ProbeResult) { p.RamFreeGB = 1 }, "内存不足"},
		{"short_ram_unavailable", 15, func(_ *core.State, p *core.ProbeResult) { p.RamOK = false }, "内存探针不可用"},
		{"long_ram_unavailable", 16, func(_ *core.State, p *core.ProbeResult) { p.RamOK = false }, "内存探针不可用"},
		{"short_ram_at_limit", 15, func(_ *core.State, p *core.ProbeResult) { p.RamFreeGB = 6 }, ""},
		{"short_reserved_ram", 15, func(st *core.State, p *core.ProbeResult) {
			p.RamFreeGB = 6
			st.Debts = []core.Debt{{ID: "ram", State: core.DebtOpen, Resource: core.DebtResource{Kind: "ram", AmountGB: 1}}}
		}, "内存不足"},
		{"short_cpu_at_gate", 15, func(_ *core.State, p *core.ProbeResult) { p.CPUUtilPct = 95 }, "CPU 利用率"},
		{"long_cpu_at_gate", 16, func(_ *core.State, p *core.ProbeResult) { p.CPUUtilPct = 95 }, "CPU 利用率"},
		{"short_cpu_below_gate", 15, func(_ *core.State, p *core.ProbeResult) { p.CPUUtilPct = 94 }, ""},
		{"short_cpu_unknown", 15, func(_ *core.State, p *core.ProbeResult) { p.CPUOK = false; p.CPUUtilPct = 99 }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, p := freeState(), goodProbe()
			tc.adjust(st, &p)
			s := newTestServer(t, st, p)
			s.Policy.RamHeadroomGB, s.Policy.CPUGatePct = 2, 95
			id := createR103CPU(t, s, "task", tc.minutes, []string{"cpu"})
			code, body := postAgent(t, s, "/api/acquire", map[string]any{"id": id})
			detail, _ := body["detail"].(string)
			state, err := s.Store.Load()
			if err != nil {
				t.Fatal(err)
			}
			task := findTaskByID(t, s, id)
			if task.DurationMin != tc.minutes || task.RamGB == nil || *task.RamGB != 4 || task.Resources["cpu"] != 1 {
				t.Fatal("task declaration changed")
			}
			if tc.reject != "" {
				if code != 409 || body["error"] != "resource_busy" || !strings.Contains(detail, tc.reject) ||
					len(state.Leases) != 0 || task.LeaseID != "" || task.Status != core.TaskApproved {
					t.Fatalf("want refusal (%s) with no mutation, got HTTP %d detail=%q leases=%d status=%s", tc.reject, code, detail, len(state.Leases), task.Status)
				}
			} else if code != 200 || len(state.Leases) != 1 || state.Leases[0].Resources["cpu"] != 1 {
				t.Fatalf("expected one CPU lease, got HTTP %d detail=%q leases=%d", code, detail, len(state.Leases))
			}
		})
	}
}

func createR103CPU(t *testing.T, s *Server, title string, minutes int, resources []string) string {
	t.Helper()
	code, body := postAgent(t, s, "/api/tasks", map[string]any{
		"title": title, "kind": "file", "resources": resources, "durationMin": minutes, "ramGB": 4,
	})
	if code != 200 {
		t.Fatalf("create failed: HTTP %d", code)
	}
	return body["task"].(map[string]any)["id"].(string)
}

func TestR1_03_CPUSlotOrder(t *testing.T) {
	for _, tc := range []struct {
		name                           string
		first, second                  int
		wantCode, wantLeases, wantUsed int
	}{
		{"short_before_long", 15, 16, 200, 2, 1},
		{"long_before_short", 16, 15, 200, 2, 1},
		{"short_before_short", 15, 10, 200, 2, 0},
		{"long_before_long", 16, 60, 409, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := freeState()
			st.Resources["cpu"] = core.Resource{Capacity: 1}
			st.Settings.MaxConcurrentTasks = 0
			s := newTestServer(t, st, goodProbe())
			acquire := func(title string, minutes int) int {
				id := createR103CPU(t, s, title, minutes, []string{"cpu"})
				code, _ := postAgent(t, s, "/api/acquire", map[string]any{"id": id})
				return code
			}
			if code := acquire("first", tc.first); code != 200 {
				t.Fatalf("first HTTP %d", code)
			}
			code := acquire("second", tc.second)
			state, err := s.Store.Load()
			if err != nil {
				t.Fatal(err)
			}
			for _, l := range state.Leases {
				if l.Resources["cpu"] != 1 {
					t.Fatal("CPU declaration lost")
				}
			}
			slots := core.SlotsOf(state.Leases, core.CapacityOf(state), "cpu")
			blockers := core.Blockers(state.Leases, map[string]int{"cpu": 1})
			if code != tc.wantCode || len(state.Leases) != tc.wantLeases || slots.Used != tc.wantUsed || slots.Free != 1-tc.wantUsed || len(blockers) != tc.wantUsed {
				t.Errorf("HTTP=%d leases=%d slots=%+v blockers=%d", code, len(state.Leases), slots, len(blockers))
			}
			for _, l := range blockers {
				if findTaskByID(t, s, l.TaskID).DurationMin <= 15 {
					t.Error("short task listed as CPU blocker")
				}
			}
		})
	}
}

func TestR1_03_StateUsesDeclaredDuration(t *testing.T) {
	for _, tc := range []struct {
		name                string
		duration, ttl, used int
	}{
		{"short_long_ttl", 15, 60, 0},
		{"long_short_ttl", 16, 5, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := freeState()
			st.Resources["cpu"] = core.Resource{Capacity: 1}
			s := newTestServer(t, st, goodProbe())
			id := createR103CPU(t, s, "duration", tc.duration, []string{"cpu"})
			if code, _ := postAgent(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": tc.ttl}); code != 200 {
				t.Fatalf("acquire HTTP %d", code)
			}
			code, body := getDesktop(t, s, "/api/state")
			if code != 200 {
				t.Fatalf("state HTTP %d", code)
			}
			usage := body["usage"].(map[string]any)
			slots := body["cpuSlots"].(map[string]any)
			ledger := body["ledger"].(map[string]any)["cpu"].(map[string]any)
			code, free := getDesktop(t, s, "/api/free-slots")
			if code != 200 {
				t.Fatalf("free-slots HTTP %d", code)
			}
			view := free["slots"].(map[string]any)["cpu"].(map[string]any)
			used, remaining := float64(tc.used), float64(1-tc.used)
			if usage["cpu"] != used || slots["used"] != used || slots["free"] != remaining ||
				ledger["slotsFree"] != remaining || view["used"] != used || view["free"] != remaining {
				t.Fatalf("usage.cpu=%v cpuSlots=%v ledger free=%v free-slots=%v", usage["cpu"], slots, ledger["slotsFree"], view)
			}
		})
	}
}

func TestR1_03_NonCPUSlots(t *testing.T) {
	for _, res := range []string{"gpu", "foreground"} {
		t.Run(res, func(t *testing.T) {
			s := newTestServer(t, freeState(), goodProbe())
			r3fixAway(s)
			id := createR103CPU(t, s, "mixed", 15, []string{"cpu", res})
			code, b := postAgent(t, s, "/api/acquire", map[string]any{"id": id})
			if code != 200 {
				t.Fatalf("mixed HTTP %d error=%v", code, b["error"])
			}
			state, err := s.Store.Load()
			if err != nil {
				t.Fatal(err)
			}
			usage := core.Usage(state.Leases)
			wantCPU := 0
			if res == "foreground" {
				wantCPU = 1
			}
			if usage["cpu"] != wantCPU || usage[res] != 1 || len(core.Blockers(state.Leases, map[string]int{res: 1})) != 1 {
				t.Fatalf("mixed resource usage=%v, want cpu=%d %s=1 and a blocker", usage, wantCPU, res)
			}
		})
	}
}
