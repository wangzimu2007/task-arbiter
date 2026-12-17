package api

import (
	"errors"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/preempt"
)

func r112LeaseExists(t *testing.T, s *Server, leaseID string) bool {
	t.Helper()
	_, st := getDesktop(t, s, "/api/state")
	for _, raw := range st["leases"].([]any) {
		if raw.(map[string]any)["id"] == leaseID {
			return true
		}
	}
	return false
}

func r112Terminated(fc *fakeProcController, pid int) bool {
	for _, p := range fc.terminated {
		if p == pid {
			return true
		}
	}
	return false
}

// R1-12：显式 leaseId 对应的旧租约消失（换轮）后，绝不回退到当前 HolderLease；
// 只检查准备阶段（不进入实际终止），新轮任务/租约保持。
func TestR1_12_ExplicitLeaseGoneDoesNotFallbackToNewRound(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	oldLease := f.lease
	newLease := "lease-r112-new-round"
	if err := f.s.Store.Update(func(st *core.State) error {
		for i := range st.Leases {
			if st.Leases[i].ID == oldLease {
				st.Leases[i].ID = newLease
			}
		}
		for i := range st.Tasks {
			if st.Tasks[i].ID == f.holder {
				st.Tasks[i].LeaseID = newLease
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	code, body := doForceKill(t, f.s, map[string]any{
		"taskId": f.holder, "leaseId": oldLease, "confirm": true,
	})
	if code != 409 || body["error"] != "lease_superseded" {
		t.Fatalf("旧租约消失/已换轮应 409 lease_superseded（不得回退新轮）：%d %v", code, body)
	}
	if len(f.fc.terminated) != 0 {
		t.Fatalf("准备阶段拒绝时绝不能终止任何进程：%v", f.fc.terminated)
	}
	if !r112LeaseExists(t, f.s, newLease) || r112LeaseExists(t, f.s, oldLease) {
		t.Fatalf("新轮租约应保留、旧租约不应复活")
	}
	task := stateTaskT21(t, f.s, f.holder)
	if task["status"] != string(core.TaskRunning) || task["leaseId"] != newLease || task["forceKill"] != nil {
		t.Fatalf("新轮任务不应被旧确认影响：%v", task)
	}
}

// R1-12：显式 taskId 不存在时必须拒绝，禁止借 leaseId 反查其他任务（Codex 必改）。
func TestR1_12_ExplicitTaskMissingDoesNotUseLeaseOwner(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	code, body := doForceKill(t, f.s, map[string]any{
		"taskId": "task-r112-does-not-exist", "leaseId": f.lease, "confirm": true,
	})
	if code != 404 || body["error"] != "task_not_found" {
		t.Fatalf("显式 taskId 不存在应 404 task_not_found（不得反查 lease 所属任务）：%d %v", code, body)
	}
	if len(f.fc.terminated) != 0 || !r112LeaseExists(t, f.s, f.lease) {
		t.Fatalf("拒绝时不得终止或改动持有者租约：terminated=%v lease=%v", f.fc.terminated, f.lease)
	}
}

// R1-12：只传失效 leaseId（taskId 为空）→ 404 lease_not_found，不再误报 task_not_found。
func TestR1_12_LeaseOnlyInvalidReturnsLeaseNotFound(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	code, body := doForceKill(t, f.s, map[string]any{
		"leaseId": "lease-r112-does-not-exist", "confirm": true,
	})
	if code != 404 || body["error"] != "lease_not_found" {
		t.Fatalf("仅传失效 leaseId 应 404 lease_not_found：%d %v", code, body)
	}
	if len(f.fc.terminated) != 0 {
		t.Fatalf("不得终止任何进程：%v", f.fc.terminated)
	}
}

// R1-12：旧轮强杀成功 → 新轮正常让路（EnterPreempted 覆盖快照为 L2、ForceKilled=false）；
// 旧 leaseId 重试必须 superseded，不能借旧 ForceKill.Success 把新轮当已强杀或再杀。
func TestR1_12_OldRoundForceKillThenNewRoundNormalYield(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	body := map[string]any{"taskId": f.holder, "leaseId": f.lease, "confirm": true}
	if code, out := doForceKill(t, f.s, body); code != 200 || out["preempted"] != true {
		t.Fatalf("旧轮强杀应成功：%d %v", code, out)
	}
	calls := len(f.fc.terminated)
	newLease := "lease-r112-L2"
	now := time.Now()
	if err := f.s.Store.Update(func(st *core.State) error {
		for i := range st.Tasks {
			t := &st.Tasks[i]
			if t.ID != f.holder {
				continue
			}
			t.Status = core.TaskPreempted
			t.LeaseID = ""
			t.Interrupt = &core.InterruptSnapshot{
				TaskID: t.ID, LeaseID: newLease, ForceKilled: false,
				At: core.TimeOf(now), RequeueAt: core.TimeOf(now.Add(time.Minute)),
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	code, out := doForceKill(t, f.s, body)
	if code != 409 || out["error"] != "lease_superseded" {
		t.Fatalf("旧 L1 在新轮正常让路后应 409 lease_superseded：%d %v", code, out)
	}
	// 新轮 L2 正常让路后重试 L2：同样必须 409 lease_superseded（不能借旧轮成功记录）
	code, out = doForceKill(t, f.s, map[string]any{"taskId": f.holder, "leaseId": newLease, "confirm": true})
	if code != 409 || out["error"] != "lease_superseded" {
		t.Fatalf("新轮 L2 正常让路后重试 L2 应 409 lease_superseded：%d %v", code, out)
	}
	if len(f.fc.terminated) != calls {
		t.Fatalf("不得再次终止进程：before=%d after=%d", calls, len(f.fc.terminated))
	}
	task := stateTaskT21(t, f.s, f.holder)
	if task["status"] != string(core.TaskPreempted) {
		t.Fatalf("新轮预抢占状态不应被旧确认改写：%v", task["status"])
	}
}

// R1-12：跨轮幂等按 force.go:202 同一快照判断：旧轮快照仍 ForceKilled(L1) 时，
// 即使当前 t.ForceKill 被新轮失败记录覆盖，旧 L1 重试仍返回 alreadyKilled（不杀新轮）。
func TestR1_12_OldRoundIdempotencyUsesSnapshot(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	body := map[string]any{"taskId": f.holder, "leaseId": f.lease, "confirm": true}
	if code, out := doForceKill(t, f.s, body); code != 200 || out["preempted"] != true {
		t.Fatalf("旧轮强杀应成功：%d %v", code, out)
	}
	calls := len(f.fc.terminated)
	// 先记下 L1 原成功结果（任务级 forceKill 此时仍是 L1 成功记录）。
	oldFK, _ := stateTaskT21(t, f.s, f.holder)["forceKill"].(map[string]any)
	if oldFK == nil || oldFK["success"] != true {
		t.Fatalf("L1 成功应落库 forceKill.success=true：%v", oldFK)
	}
	oldKilled, _ := oldFK["killed"].([]any)
	if len(oldKilled) == 0 {
		t.Fatalf("L1 成功记录应含 killed 明细：%v", oldFK)
	}
	newLease := "lease-r112-L2"
	if err := f.s.Store.Update(func(st *core.State) error {
		for i := range st.Tasks {
			t := &st.Tasks[i]
			if t.ID != f.holder {
				continue
			}
			// 新轮运行中：旧 Interrupt 快照保留，t.ForceKill 被新轮失败记录覆盖。
			t.Status = core.TaskRunning
			t.LeaseID = newLease
			t.ForceKill = &core.ForceKillRecord{Success: false, Failed: []core.KillResult{{PID: 5001, Error: "new-round failure"}}}
		}
		st.Leases = append(st.Leases, core.Lease{ID: newLease, TaskID: f.holder, Title: "L2", Resources: map[string]int{"gpu": 1}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	code, out := doForceKill(t, f.s, body)
	if code != 200 || out["alreadyKilled"] != true {
		t.Fatalf("旧 L1 快照已成功应幂等 alreadyKilled：%d %v", code, out)
	}
	// R1-12 P2：旧轮成功响应必须带命中快照（L1）的明细，不能串到新轮失败记录。
	fk, _ := out["forceKill"].(map[string]any)
	if fk == nil {
		t.Fatalf("alreadyKilled 响应应带 forceKill（L1 快照）：%v", out)
	}
	if fk["success"] != true {
		t.Fatalf("旧 L1 成功响应 forceKill.success 应为 true（不得串新轮失败）：%v", fk)
	}
	if failed, has := fk["failed"]; has && failed != nil {
		t.Fatalf("旧 L1 成功响应不应带新轮 failed 明细：%v", fk["failed"])
	}
	if killed, _ := fk["killed"].([]any); len(killed) != len(oldKilled) {
		t.Fatalf("旧 L1 成功响应 killed 明细应与原成功一致：want %d got %v", len(oldKilled), killed)
	}
	if fk["at"] != oldFK["at"] {
		t.Fatalf("旧 L1 成功响应应取原 L1 快照记录：want at=%v got %v", oldFK["at"], fk["at"])
	}
	if len(f.fc.terminated) != calls {
		t.Fatalf("幂等重试不得再次终止：before=%d after=%d", calls, len(f.fc.terminated))
	}
	if !r112LeaseExists(t, f.s, newLease) {
		t.Fatalf("新轮租约不得被旧轮幂等响应影响")
	}
	task := stateTaskT21(t, f.s, f.holder)
	if task["status"] != string(core.TaskRunning) || task["leaseId"] != newLease {
		t.Fatalf("新轮运行状态/租约不应被旧确认改写：%v", task)
	}
}

// R1-13：计划后 1 秒内 PID 快速复用（落在旧 ±2s 容差内）也必须拒绝，不能误杀新进程。
func TestR1_13_FastReuseWithinOldToleranceRejected(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	mutated := false
	f.fc.onTerminate = func(pid int) {
		if pid != 5002 || mutated {
			return
		}
		mutated = true
		for i := range f.fc.procs {
			if f.fc.procs[i].PID == 5001 {
				f.fc.procs[i].StartedAt = f.rootStart.Add(time.Second + time.Second) // 原 rootStart+1s → +2s，仅差 1s
			}
		}
	}
	code, body := doForceKill(t, f.s, map[string]any{"taskId": f.holder, "confirm": true})
	if code != 409 || body["error"] != "force_kill_failed" || body["needsManual"] != true {
		t.Fatalf("1 秒内快速复用应失败并 needsManual：%d %v", code, body)
	}
	if r112Terminated(f.fc, 5001) {
		t.Fatalf("快速复用的 5001 不得被终止：%v", f.fc.terminated)
	}
}

// R1-13：旧父子关系（子进程创建时间早于当前根进程）不得被当作根的子进程终止；
// 只列 Rejected、不杀，其余可信目标（根）照常。
func TestR1_13_OldParentRelationNotKilled(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	// 5001 现在是一个早于根 5000 的旧进程，ParentPID 仍指向 5000（旧父子关系/PID 复用）。
	f.fc.procs = []preempt.ProcInfo{
		{PID: 5000, ParentPID: 4000, Name: "powershell.exe", StartedAt: f.rootStart},
		{PID: 5001, ParentPID: 5000, Name: "cmd.exe", StartedAt: f.rootStart.Add(-time.Minute)},
	}
	code, body := doForceKill(t, f.s, map[string]any{"taskId": f.holder, "confirm": true})
	if code != 200 || body["preempted"] != true {
		t.Fatalf("旧父子关系只应拒绝该目标，根仍可强杀：%d %v", code, body)
	}
	if r112Terminated(f.fc, 5001) {
		t.Fatalf("旧父子关系的 5001 不得被终止：%v", f.fc.terminated)
	}
	if !r112Terminated(f.fc, 5000) {
		t.Fatalf("已确认的根 5000 应被终止：%v", f.fc.terminated)
	}
	rejected, _ := body["rejected"].([]any)
	found := false
	for _, raw := range rejected {
		if int(raw.(map[string]any)["pid"].(float64)) == 5001 {
			found = true
		}
	}
	if !found {
		t.Fatalf("rejected 应包含旧父子关系 5001：%v", body["rejected"])
	}
}

// R1-13 P1：根存活 + 旧子树孙节点（C 早于根、G 是 C 的子进程且晚于根启动）——
// G 不能被上报回填进终止目标；C/G 都只列 Rejected，根照常终止。
func TestR1_13_OldSubtreeGrandchildNotBackfilledWhenRootLive(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	// 旧上报仍含 5001/5002（模拟历史报告）；当前快照里 5001 早于根（旧父子关系），5002 是 5001 的子。
	f.fc.procs = []preempt.ProcInfo{
		{PID: 5000, ParentPID: 4000, Name: "powershell.exe", StartedAt: f.rootStart},
		{PID: 5001, ParentPID: 5000, Name: "cmd.exe", StartedAt: f.rootStart.Add(-time.Minute)},
		{PID: 5002, ParentPID: 5001, Name: "python.exe", StartedAt: f.rootStart.Add(2 * time.Second)},
	}
	code, body := doForceKill(t, f.s, map[string]any{"taskId": f.holder, "confirm": true})
	if code != 200 || body["preempted"] != true {
		t.Fatalf("旧子树孙节点只应拒绝，根仍可强杀：%d %v", code, body)
	}
	for _, pid := range []int{5001, 5002} {
		if r112Terminated(f.fc, pid) {
			t.Fatalf("旧子树 %d 不得被终止（不得经上报回填）：%v", pid, f.fc.terminated)
		}
	}
	if !r112Terminated(f.fc, 5000) {
		t.Fatalf("已确认的根 5000 应被终止：%v", f.fc.terminated)
	}
	rejected, _ := body["rejected"].([]any)
	seen := map[int]bool{}
	for _, raw := range rejected {
		seen[int(raw.(map[string]any)["pid"].(float64))] = true
	}
	if !seen[5001] || !seen[5002] {
		t.Fatalf("rejected 应同时包含旧父子 5001 与其孙 5002：%v", body["rejected"])
	}
}

// R1-13 P1：根已退出 + 历史报告含旧子树（C 早于根、G 是 C 的子）——两者都不得被回填终止；
// 无可信存活目标 → 409 no_live_process、零终止、保留租约/任务。
func TestR1_13_OldSubtreeOrphanRootGoneNotKilled(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	oldC := f.rootStart.Add(-time.Minute)
	oldG := f.rootStart.Add(2 * time.Second)
	// 模拟历史报告：C/G 引用与当前快照同身份（启动时间一致），但 C 早于上报根。
	cRef, gRef := core.TimeOf(oldC), core.TimeOf(oldG)
	if err := f.s.Store.Update(func(st *core.State) error {
		for i := range st.Leases {
			l := &st.Leases[i]
			if l.ID != f.lease || l.ProcessReport == nil {
				continue
			}
			l.ProcessReport.Children = []core.ProcessRef{
				{PID: 5001, Name: "cmd.exe", StartedAt: &cRef},
				{PID: 5002, Name: "python.exe", StartedAt: &gRef},
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// 根 5000 已退出；C/G 仍存活，ParentPID 链仍指向死根。
	f.fc.procs = []preempt.ProcInfo{
		{PID: 5001, ParentPID: 5000, Name: "cmd.exe", StartedAt: oldC},
		{PID: 5002, ParentPID: 5001, Name: "python.exe", StartedAt: oldG},
	}
	code, body := doForceKill(t, f.s, map[string]any{"taskId": f.holder, "confirm": true})
	if code != 409 || body["error"] != "no_live_process" {
		t.Fatalf("根退出+旧子树应拒绝且无可信目标（no_live_process）：%d %v", code, body)
	}
	if len(f.fc.terminated) != 0 {
		t.Fatalf("旧子树 C/G 不得被终止：%v", f.fc.terminated)
	}
	if !r112LeaseExists(t, f.s, f.lease) {
		t.Fatalf("拒绝时必须保留租约")
	}
	task := stateTaskT21(t, f.s, f.holder)
	if task["status"] != string(core.TaskRunning) || task["forceKill"] != nil {
		t.Fatalf("不得改写任务/写强杀记录：%v", task)
	}
}

// R1-13 对照：根退出但 C/G 是合法孤儿（C 晚于根、G 晚于 C）——仍应经上报回填终止，不误伤。
func TestR1_13_LegalOrphanBackfillStillKilled(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	cStart, gStart := f.rootStart.Add(time.Second), f.rootStart.Add(2*time.Second)
	f.fc.procs = []preempt.ProcInfo{
		{PID: 5001, ParentPID: 5000, Name: "cmd.exe", StartedAt: cStart},
		{PID: 5002, ParentPID: 5001, Name: "python.exe", StartedAt: gStart},
	}
	code, body := doForceKill(t, f.s, map[string]any{"taskId": f.holder, "confirm": true})
	if code != 200 || body["preempted"] != true {
		t.Fatalf("合法孤儿应照常回填终止：%d %v", code, body)
	}
	for _, pid := range []int{5001, 5002} {
		if !r112Terminated(f.fc, pid) {
			t.Fatalf("合法孤儿 %d 应被终止：%v", pid, f.fc.terminated)
		}
	}
}

// R1-14：根已退出、存活孤儿缺少创建时间（身份未知）→ 不能只列 Rejected 后宣告成功；
// 应 409 process_identity_unknown、零终止、租约/任务保留。
func TestR1_14_UnknownIdentityOrphanKeepsLease(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	// 根 5000 已退出；5001/5002 仍存活但读不到创建时间（StartedAt 零值）。
	f.fc.procs = []preempt.ProcInfo{
		{PID: 5001, ParentPID: 5000, Name: "cmd.exe"},
		{PID: 5002, ParentPID: 5001, Name: "python.exe"},
	}
	code, body := doForceKill(t, f.s, map[string]any{"taskId": f.holder, "confirm": true})
	if code != 409 || body["error"] != "process_identity_unknown" {
		t.Fatalf("未知身份存活孤儿应 409 process_identity_unknown：%d %v", code, body)
	}
	if len(f.fc.terminated) != 0 {
		t.Fatalf("身份未知时绝不能终止任何进程：%v", f.fc.terminated)
	}
	if !r112LeaseExists(t, f.s, f.lease) {
		t.Fatalf("身份未知时必须保留租约")
	}
	task := stateTaskT21(t, f.s, f.holder)
	if task["status"] != string(core.TaskRunning) || task["forceKill"] != nil {
		t.Fatalf("身份未知不应宣告成功/写强杀记录：%v", task)
	}
}

// R1-14：根仍存活但树中子进程缺少创建时间（身份未知）→ 整单拒绝、保留租约。
func TestR1_14_UnknownIdentityTreeChildKeepsLease(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	for i := range f.fc.procs {
		if f.fc.procs[i].PID == 5002 {
			f.fc.procs[i].StartedAt = time.Time{}
		}
	}
	code, body := doForceKill(t, f.s, map[string]any{"taskId": f.holder, "confirm": true})
	if code != 409 || body["error"] != "process_identity_unknown" {
		t.Fatalf("未知身份树子进程应 409 process_identity_unknown：%d %v", code, body)
	}
	if len(f.fc.terminated) != 0 || !r112LeaseExists(t, f.s, f.lease) {
		t.Fatalf("身份未知时不得终止/必须保留租约：terminated=%v", f.fc.terminated)
	}
}

// R1-12：显式 leaseId 仍存在但属于其他任务 → 拒绝（不得按当前任务/其他租约继续）。
func TestR1_12_ExplicitLeaseOfOtherTaskRejected(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	if err := f.s.Store.Update(func(st *core.State) error {
		st.Leases = append(st.Leases, core.Lease{
			ID: "lease-r112-other-task", TaskID: "task-r112-other",
			Resources: map[string]int{"gpu": 1},
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	code, body := doForceKill(t, f.s, map[string]any{
		"taskId": f.holder, "leaseId": "lease-r112-other-task", "confirm": true,
	})
	if code != 404 || body["error"] != "lease_not_found" {
		t.Fatalf("显式 lease 属于其他任务应 404 lease_not_found：%d %v", code, body)
	}
	if len(f.fc.terminated) != 0 {
		t.Fatalf("拒绝时不得终止任何进程：%v", f.fc.terminated)
	}
}

// R1-12：同一租约已成功强杀后，显式旧 leaseId 重试仍幂等返回 alreadyKilled，不重复终止。
func TestR1_12_SameLeaseRetryIsIdempotent(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	body := map[string]any{"taskId": f.holder, "leaseId": f.lease, "confirm": true}
	code, out := doForceKill(t, f.s, body)
	if code != 200 || out["preempted"] != true {
		t.Fatalf("首次强杀应成功：%d %v", code, out)
	}
	calls := len(f.fc.terminated)
	code, out = doForceKill(t, f.s, body)
	if code != 200 || out["alreadyApplied"] != true || out["alreadyKilled"] != true {
		t.Fatalf("同租约重试应幂等 alreadyKilled：%d %v", code, out)
	}
	if len(f.fc.terminated) != calls {
		t.Fatalf("幂等重试不得再次终止：before=%d after=%d", calls, len(f.fc.terminated))
	}
}

// R1-13：计划生成后、执行到下一目标前，该目标 PID 被复用（启动时间变化）→
// 拒绝终止该目标、记 failed→needsManual、租约保留；不能把整树当已停止。
func TestR1_13_IdentityChangedAfterPlanIsRejected(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	mutated := false
	f.fc.onTerminate = func(pid int) {
		if pid != 5002 || mutated {
			return
		}
		mutated = true
		// 模拟计划生成后 5001 退出、PID 被另一个新进程复用。
		for i := range f.fc.procs {
			if f.fc.procs[i].PID == 5001 {
				f.fc.procs[i].StartedAt = f.rootStart.Add(time.Hour)
			}
		}
	}

	code, body := doForceKill(t, f.s, map[string]any{"taskId": f.holder, "confirm": true})
	if code != 409 || body["error"] != "force_kill_failed" || body["needsManual"] != true {
		t.Fatalf("身份变化应失败并 needsManual：%d %v", code, body)
	}
	if r112Terminated(f.fc, 5001) {
		t.Fatalf("身份不符的 5001 不得被终止：%v", f.fc.terminated)
	}
	failed, _ := body["failed"].([]any)
	found := false
	for _, raw := range failed {
		if int(raw.(map[string]any)["pid"].(float64)) == 5001 {
			found = true
		}
	}
	if !found {
		t.Fatalf("failed 应包含 5001：%v", body["failed"])
	}
	if !r112LeaseExists(t, f.s, f.lease) {
		t.Fatalf("失败后租约应保留")
	}
	task := stateTaskT21(t, f.s, f.holder)
	if task["status"] == string(core.TaskPreempted) || task["needsManual"] != true {
		t.Fatalf("失败后不得进入 preempted，应 needsManual：%v", task)
	}
}

// R1-14：退出确认失败（Terminate 返回 error）→ 不能算整树已停止；needsManual、租约保留。
func TestR1_14_ExitUnconfirmedIsFailure(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	f.fc.termErr = map[int]error{5001: errors.New("终止请求已发出，但等待退出失败（无法确认已退出）")}
	code, body := doForceKill(t, f.s, map[string]any{"taskId": f.holder, "confirm": true})
	if code != 409 || body["error"] != "force_kill_failed" || body["needsManual"] != true {
		t.Fatalf("退出未确认应 409 force_kill_failed/needsManual：%d %v", code, body)
	}
	if !r112LeaseExists(t, f.s, f.lease) {
		t.Fatalf("退出未确认时租约应保留")
	}
	task := stateTaskT21(t, f.s, f.holder)
	if task["status"] == string(core.TaskPreempted) || task["needsManual"] != true {
		t.Fatalf("退出未确认不得进入 preempted：%v", task)
	}
}

// R1-14：进程枚举失败/不完整（error）→ 500、零终止、零状态变更；不能把部分快照当全量。
func TestR1_14_EnumerationFailureDoesNotKillOrClaimSuccess(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	f.fc.processErr = errors.New("进程枚举超时（500ms），快照不完整")
	code, body := doForceKill(t, f.s, map[string]any{"taskId": f.holder, "confirm": true})
	if code != 500 || body["error"] != "process_scan_failed" {
		t.Fatalf("枚举失败应 500 process_scan_failed：%d %v", code, body)
	}
	if len(f.fc.terminated) != 0 {
		t.Fatalf("枚举失败时绝不能终止进程：%v", f.fc.terminated)
	}
	if !r112LeaseExists(t, f.s, f.lease) {
		t.Fatalf("枚举失败时租约应保留")
	}
	task := stateTaskT21(t, f.s, f.holder)
	if task["status"] != string(core.TaskRunning) || task["leaseId"] != f.lease || task["forceKill"] != nil {
		t.Fatalf("枚举失败不应改变任务/写强杀记录：%v", task)
	}
}
