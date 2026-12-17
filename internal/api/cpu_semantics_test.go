package api

import (
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// T45：/api/state 的 CPU 派生字段 + 前台批准语义回归。
//
// 背景见 internal/core/cpu_semantics_test.go 文件头：账面 usage.cpu=1 曾被说成
// 「CPU 1/1 满」，这次在 state 里把「槽位」和「利用率」拆成两组字段，判定口径只有一个。

// t45Lease 造一条未过期的租约（服务端测试时钟固定在 2026-11-30 10:00）。
func t45Lease(id string, res map[string]int) core.Lease {
	return core.Lease{
		ID: id, TaskID: "bg-" + id, Title: "后台任务 " + id, Resources: res,
		StartedAt: core.TimeOf(time.Date(2026, 11, 30, 9, 50, 0, 0, time.Local)),
		ExpiresAt: core.TimeOf(time.Date(2026, 11, 30, 11, 0, 0, 0, time.Local)),
	}
}

func TestStateCPUSlotsAndVerdict(t *testing.T) {
	cases := []struct {
		name        string
		leases      []core.Lease
		util        int
		perCore     []int
		maxCore     int
		wantUsed    int
		wantFree    int
		wantVerdict string
		wantSched   bool
	}{
		{
			name: "cap2/used1/util13 可调度", leases: []core.Lease{t45Lease("l1", map[string]int{"cpu": 1})},
			util: 13, perCore: []int{88, 2, 0, 1}, maxCore: 88,
			wantUsed: 1, wantFree: 1, wantVerdict: "ok", wantSched: true,
		},
		{
			name: "cap2/used2 槽位耗尽", leases: []core.Lease{
				t45Lease("l1", map[string]int{"cpu": 1}), t45Lease("l2", map[string]int{"cpu": 1}),
			},
			util:     13,
			wantUsed: 2, wantFree: 0, wantVerdict: "slots_exhausted", wantSched: false,
		},
		{
			name: "util99 利用率门限", leases: []core.Lease{t45Lease("l1", map[string]int{"cpu": 1})},
			util: 99, wantUsed: 1, wantFree: 1, wantVerdict: "util_gate", wantSched: false,
		},
		{
			name: "util95 边界也是门限", leases: []core.Lease{t45Lease("l1", map[string]int{"cpu": 1})},
			util: 95, wantUsed: 1, wantFree: 1, wantVerdict: "util_gate", wantSched: false,
		},
		{
			name: "util94 在门限下", leases: []core.Lease{t45Lease("l1", map[string]int{"cpu": 1})},
			util: 94, wantUsed: 1, wantFree: 1, wantVerdict: "ok", wantSched: true,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st := freeState()
			st.Leases = c.leases
			p := goodProbe()
			p.CPUUtilPct = c.util
			p.CPUPerCorePct = c.perCore
			p.CPUMaxCorePct = c.maxCore
			s := newTestServer(t, st, p)
			code, body := getDesktop(t, s, "/api/state")
			if code != 200 {
				t.Fatalf("GET /api/state = %d：%v", code, body)
			}

			slots, ok := body["cpuSlots"].(map[string]any)
			if !ok {
				t.Fatalf("state 缺顶层 cpuSlots：%v", body["cpuSlots"])
			}
			if slots["capacity"] != float64(2) || slots["used"] != float64(c.wantUsed) || slots["free"] != float64(c.wantFree) {
				t.Fatalf("cpuSlots 不对：%v（want used=%d free=%d）", slots, c.wantUsed, c.wantFree)
			}

			// 兼容字段不变：usage 仍是各资源的租约槽位计数（不是利用率）。
			usage, _ := body["usage"].(map[string]any)
			if usage["cpu"] != float64(c.wantUsed) {
				t.Fatalf("usage.cpu 应保持 %d：%v", c.wantUsed, usage["cpu"])
			}

			ledger, _ := body["ledger"].(map[string]any)
			cpu, ok := ledger["cpu"].(map[string]any)
			if !ok {
				t.Fatalf("ledger.cpu 缺失：%v", ledger)
			}
			if cpu["ok"] != true {
				t.Fatalf("ledger.cpu.ok 应为 true：%v", cpu["ok"])
			}
			// 兼容：utilPct 与 utilTotalPct 同义。
			if cpu["utilPct"] != float64(c.util) || cpu["utilTotalPct"] != float64(c.util) {
				t.Fatalf("utilPct/utilTotalPct 不对：%v / %v（want %d）", cpu["utilPct"], cpu["utilTotalPct"], c.util)
			}
			if cpu["slotsFree"] != float64(c.wantFree) {
				t.Fatalf("ledger.cpu.slotsFree 不对：%v（want %d）", cpu["slotsFree"], c.wantFree)
			}
			if cpu["gatePct"] != float64(95) {
				t.Fatalf("ledger.cpu.gatePct 不对：%v", cpu["gatePct"])
			}
			if cpu["verdict"] != c.wantVerdict {
				t.Fatalf("verdict 不对：%v（want %s）", cpu["verdict"], c.wantVerdict)
			}
			if cpu["schedulable"] != c.wantSched {
				t.Fatalf("schedulable 不对：%v（want %v）", cpu["schedulable"], c.wantSched)
			}
			// 单核数据：有就带 utilMaxCorePct，没有就明确 null。
			if len(c.perCore) == 0 {
				if cpu["utilMaxCorePct"] != nil {
					t.Fatalf("无单核数据时应为 null：%v", cpu["utilMaxCorePct"])
				}
			} else if cpu["utilMaxCorePct"] != float64(c.maxCore) {
				t.Fatalf("utilMaxCorePct 不对：%v（want %d）", cpu["utilMaxCorePct"], c.maxCore)
			}
		})
	}
}

// TestForegroundApprovalIgnoresCPUNetworkLeases 钉住前台批准链：
// 批准/待批准只由「手动 / 签到 / 预批准 / 保留时段」决定，cpu/network 租约不得把
// 前台任务变成待批准；Admit 的前台占用也只看探针检测到的游戏进程。
func TestForegroundApprovalIgnoresCPUNetworkLeases(t *testing.T) {
	bgLeases := []core.Lease{t45Lease("l-cpu-net", map[string]int{"cpu": 1, "network": 1})}

	// 1) 空闲时段：有 cpu/network 租约，手动前台任务仍 approved 且能 acquire。
	st := freeState()
	st.Leases = append(st.Leases, bgLeases...)
	s := newTestServer(t, st, goodProbe())
	// 本用例只验证 CPU/网络租约不影响批准：用锁屏离开对照通过前台闸门（B1 修复后未知前台默认拒绝）。
	lockIdle := int64(3600)
	s.SetForegroundReport(apibase.ForegroundReport{OK: false, Locked: true, IdleSec: &lockIdle})
	code, body := post(t, s, "/api/tasks", map[string]any{
		"title": "前台任务", "resources": map[string]int{"foreground": 1}, "manual": true,
	})
	if code != 200 {
		t.Fatalf("创建前台任务失败：%d %v", code, body)
	}
	task, _ := body["task"].(map[string]any)
	if task["status"] != "approved" {
		t.Fatalf("手动前台任务应 approved（租约不参与批准）：%v", task["status"])
	}
	if reason, _ := task["reason"].(string); !strings.Contains(reason, "手动") {
		t.Fatalf("批准原因应说明是手动放行：%v", task["reason"])
	}
	code, body = post(t, s, "/api/acquire", map[string]any{"id": task["id"]})
	if code != 200 {
		t.Fatalf("cpu/network 租约存在时前台任务仍应可 acquire：%d %v", code, body)
	}

	// 2) 保留时段：批准规则不变——无 manual 的前台任务 pending（与是否有租约无关）。
	rst := reservedState()
	rst.Leases = append(rst.Leases, bgLeases...)
	rs := newTestServer(t, rst, goodProbe())
	code, body = post(t, rs, "/api/tasks", map[string]any{
		"title": "前台待批", "resources": map[string]int{"foreground": 1},
	})
	if code != 200 {
		t.Fatalf("创建待批任务失败：%d %v", code, body)
	}
	task, _ = body["task"].(map[string]any)
	if task["status"] != "pending" {
		t.Fatalf("保留时段非手动前台任务应 pending：%v", task["status"])
	}
	// 同一保留时段，手动前台任务仍 approved（规则只看 manual，不看租约）。
	code, body = post(t, rs, "/api/tasks", map[string]any{
		"title": "前台手动", "resources": map[string]int{"foreground": 1}, "manual": true,
	})
	if code != 200 {
		t.Fatalf("创建手动前台任务失败：%d %v", code, body)
	}
	task, _ = body["task"].(map[string]any)
	if task["status"] != "approved" {
		t.Fatalf("保留时段手动前台任务应 approved：%v", task["status"])
	}
}
