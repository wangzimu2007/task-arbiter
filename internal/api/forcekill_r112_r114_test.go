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
	_, st := get(t, s, "/api/state")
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
