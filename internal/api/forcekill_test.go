package api

import (
	"errors"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/preempt"
)

// ---------- T22 抢占阶段 2：进程树上报 + 扩展后强制终止（端到端） ----------
//
// 全部用假进程控制器：不枚举、更不终止任何真实进程。覆盖验收要求：
// 进程树上报、宽限期后强杀、P-1 专用 + 显式确认、保护名单绝不杀、
// 归属校验（PID 复用）、部分失败 needsManual、恢复排队、重复请求幂等。

// fakeProcController 是可注入的假进程控制器。
//
// Terminate 成功时会从快照里移除该 PID（模拟进程真的被杀），这样「部分失败后重试」
// 能像真实环境一样按剩余进程重新生成计划。
type fakeProcController struct {
	procs      []preempt.ProcInfo
	processErr error
	termErr    map[int]error
	terminated []int
}

func (f *fakeProcController) Processes() ([]preempt.ProcInfo, error) {
	if f.processErr != nil {
		return nil, f.processErr
	}
	return f.procs, nil
}

func (f *fakeProcController) Terminate(pid int) error {
	f.terminated = append(f.terminated, pid)
	if err, ok := f.termErr[pid]; ok && err != nil {
		return err
	}
	kept := f.procs[:0]
	for _, p := range f.procs {
		if p.PID != pid {
			kept = append(kept, p)
		}
	}
	f.procs = kept
	return nil
}

// newForceKillServer 建一个可手动推时钟、带假进程控制器的测试服务器。
func newForceKillServer(t *testing.T) (*Server, *time.Time, *fakeProcController) {
	t.Helper()
	s := newTestServer(t, freeState(), goodProbe())
	clock := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	s.Now = func() time.Time { return clock }
	fc := &fakeProcController{}
	s.Proc = fc
	return s, &clock, fc
}

// fkFixture 是「持有者被 P-1/高优先任务请求让路、宽限期已过」的标准场景。
type fkFixture struct {
	s         *Server
	clock     *time.Time
	fc        *fakeProcController
	holder    string
	requester string
	rootStart time.Time
}

// setupForceKill 建场景：P3 持有者拿租约 → 高优先请求者 acquire 被 409 yield_requested
// →（advance=true 时）推进 181s 让宽限期过期、持有者被标 needsManual
// → 持有者上报进程树（根 5000 / 子 5001；另有一个活孙进程 5002 只存在于真实快照里）。
func setupForceKill(t *testing.T, requesterPriority string, advance bool) *fkFixture {
	t.Helper()
	s, clock, fc := newForceKillServer(t)
	holder := createTaskT21(t, s, map[string]any{
		"title": "低优先持有者", "resources": map[string]int{"gpu": 1},
		"durationMin": 30, "priority": "P3",
	})
	if code, body := acquireTaskT21(t, s, holder); code != 200 {
		t.Fatalf("持有者应拿到租约：%d %v", code, body)
	}
	f := &fkFixture{s: s, clock: clock, fc: fc, holder: holder}
	if requesterPriority != "" {
		f.requester = createTaskT21(t, s, map[string]any{
			"title": "P-1 抢占方", "resources": map[string]int{"gpu": 1},
			"durationMin": 10, "priority": requesterPriority,
		})
		code, body := acquireTaskT21(t, s, f.requester)
		if code != 409 || body["error"] != "yield_requested" {
			t.Fatalf("高优先请求者应先请求让路：%d %v", code, body)
		}
		if advance {
			advanceClock(clock, 181*time.Second)
			code, body = acquireTaskT21(t, s, f.requester)
			if code != 409 || body["error"] != "blocked_by_non_yieldable" {
				t.Fatalf("宽限期过后应 blocked_by_non_yieldable：%d %v", code, body)
			}
		}
	}
	f.rootStart = clock.Add(-10 * time.Minute)
	reportProcessTree(t, s, holder, f.rootStart)
	f.fc.procs = []preempt.ProcInfo{
		{PID: 5000, ParentPID: 1, Name: "powershell.exe", StartedAt: f.rootStart},
		{PID: 5001, ParentPID: 5000, Name: "cmd.exe", StartedAt: f.rootStart.Add(time.Second)},
		{PID: 5002, ParentPID: 5001, Name: "python.exe", StartedAt: f.rootStart.Add(2 * time.Second)},
	}
	return f
}

// reportProcessTree 以持有者身份上报进程树。
func reportProcessTree(t *testing.T, s *Server, taskID string, rootStart time.Time) (int, map[string]any) {
	t.Helper()
	return post(t, s, "/api/processes", map[string]any{
		"taskId":        taskID,
		"rootPid":       5000,
		"rootName":      "powershell.exe",
		"rootStartedAt": core.TimeOf(rootStart),
		"children": []map[string]any{
			{"pid": 5001, "name": "cmd.exe", "startedAt": core.TimeOf(rootStart.Add(time.Second))},
		},
	})
}

func forceKillReq(taskID string, confirm bool) map[string]any {
	return map[string]any{"taskId": taskID, "confirm": confirm}
}

func doForceKill(t *testing.T, s *Server, body map[string]any) (int, map[string]any) {
	t.Helper()
	return post(t, s, "/api/preempt/force-kill", body)
}

// TestProcessReportEndpoint：进程树上报落到租约上，/api/state 能读到。
func TestProcessReportEndpoint(t *testing.T) {
	s, clock, _ := newForceKillServer(t)
	holder := createTaskT21(t, s, map[string]any{
		"title": "要上报进程树的任务", "resources": map[string]int{"gpu": 1},
	})
	if code, _ := acquireTaskT21(t, s, holder); code != 200 {
		t.Fatalf("申请租约失败")
	}
	rootStart := clock.Add(-time.Minute)
	code, body := post(t, s, "/api/processes", map[string]any{
		"taskId":        holder,
		"rootPid":       4321,
		"rootName":      "powershell.exe",
		"rootStartedAt": core.TimeOf(rootStart),
		"children": []map[string]any{
			{"pid": 4322, "name": "cmd.exe", "startedAt": core.TimeOf(rootStart.Add(time.Second))},
			{"pid": 4322, "name": "重复 PID 会被去重"},
			{"pid": 0, "name": "非法 PID 被忽略"},
			{"pid": 4321, "name": "根 PID 不算子进程"},
		},
	})
	if code != 200 {
		t.Fatalf("上报应成功：%d %v", code, body)
	}
	if body["processCount"].(float64) != 2 {
		t.Fatalf("应上报根 + 1 个有效子进程：%v", body["processCount"])
	}
	_, out := get(t, s, "/api/state")
	leases := out["leases"].([]any)
	if len(leases) != 1 {
		t.Fatalf("应只有一条租约：%v", leases)
	}
	rep := leases[0].(map[string]any)["processReport"].(map[string]any)
	if rep["taskId"] != holder || rep["root"].(map[string]any)["pid"].(float64) != 4321 {
		t.Fatalf("上报内容不对：%v", rep)
	}
	if rep["reportedAt"] == nil || rep["source"] != "wrap-task" {
		t.Fatalf("应记录上报时间与来源：%v", rep)
	}
	if children := rep["children"].([]any); len(children) != 1 || children[0].(map[string]any)["pid"].(float64) != 4322 {
		t.Fatalf("子进程列表不对：%v", rep["children"])
	}
	// 参数校验：缺 taskId / rootPid 非法 → 400；没有租约 → 404。
	if code, _ := post(t, s, "/api/processes", map[string]any{"rootPid": 1}); code != 400 {
		t.Fatalf("缺 taskId 应 400，got %d", code)
	}
	if code, _ := post(t, s, "/api/processes", map[string]any{"taskId": holder, "rootPid": 0}); code != 400 {
		t.Fatalf("rootPid 非法应 400，got %d", code)
	}
	other := createTaskT21(t, s, map[string]any{"title": "没有租约", "resources": map[string]int{"cpu": 1}})
	if code, _ := post(t, s, "/api/processes", map[string]any{"taskId": other, "rootPid": 1}); code != 404 {
		t.Fatalf("没有租约应 404，got %d", code)
	}
	// state policy 里声明的强杀边界。
	policy := out["policy"].(map[string]any)
	if policy["forceKillP1Only"] != true || policy["forceKillConfirmRequired"] != true ||
		policy["forceKillRequiresProcessReport"] != true {
		t.Fatalf("state.policy 应声明强制终止边界：%v", policy)
	}
}

// TestForceKillRequiresExplicitConfirm：没有显式确认 / 缺定位参数 → 拒绝且不杀。
func TestForceKillRequiresExplicitConfirm(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	if code, body := doForceKill(t, f.s, forceKillReq(f.holder, false)); code != 400 ||
		body["error"] != "confirmation_required" {
		t.Fatalf("没有 confirm=true 应 400 confirmation_required：%d %v", code, body)
	}
	if len(f.fc.terminated) != 0 {
		t.Fatalf("未确认时绝不能终止任何进程：%v", f.fc.terminated)
	}
	if code, _ := doForceKill(t, f.s, map[string]any{"confirm": true}); code != 400 {
		t.Fatalf("缺 taskId/leaseId 应 400，got %d", code)
	}
	// 租约与任务状态都没被改。
	if code, _ := acquireTaskT21(t, f.s, f.holder); code != 409 {
		t.Fatalf("持有者租约应仍在（不应被未确认的请求释放）")
	}
}

// TestForceKillOnlyForP1：只有人工钉住的 P-1 能发起强杀。
func TestForceKillOnlyForP1(t *testing.T) {
	f := setupForceKill(t, "P0", true)
	code, body := doForceKill(t, f.s, forceKillReq(f.holder, true))
	if code != 409 || body["error"] != "not_p1" {
		t.Fatalf("P0 请求方不能强制终止：%d %v", code, body)
	}
	if len(f.fc.terminated) != 0 {
		t.Fatalf("非 P-1 请求不得终止任何进程：%v", f.fc.terminated)
	}
	// byTaskId 与租约上的让路请求方不一致 → 400。
	if code, body := doForceKill(t, f.s, map[string]any{
		"taskId": f.holder, "confirm": true, "byTaskId": "task-other",
	}); code != 400 || body["error"] != "invalid_param" {
		t.Fatalf("byTaskId 不一致应 400：%d %v", code, body)
	}
}

// TestForceKillP1HolderNeverKilled：持有者本身是 P-1 / 签到类 → 绝不杀。
func TestForceKillP1HolderNeverKilled(t *testing.T) {
	s, clock, fc := newForceKillServer(t)
	holder := createTaskT21(t, s, map[string]any{
		"title": "P-1 持有者", "resources": map[string]int{"gpu": 1}, "priority": "P-1",
	})
	if code, _ := acquireTaskT21(t, s, holder); code != 200 {
		t.Fatalf("P-1 持有者应拿到租约")
	}
	req := createTaskT21(t, s, map[string]any{
		"title": "普通请求者", "resources": map[string]int{"gpu": 1}, "priority": "P0",
	})
	if code, body := acquireTaskT21(t, s, req); code != 409 || body["error"] != "blocked_by_non_yieldable" {
		t.Fatalf("P-1 持有者不可让路：%d %v", code, body)
	}
	reportProcessTree(t, s, holder, clock.Add(-time.Minute))
	fc.procs = []preempt.ProcInfo{{PID: 5000, ParentPID: 1, Name: "powershell.exe", StartedAt: clock.Add(-time.Minute)}}
	code, body := doForceKill(t, s, map[string]any{"taskId": holder, "confirm": true})
	if code != 409 || body["error"] != "kill_forbidden" {
		t.Fatalf("P-1 持有者绝不能被强制终止：%d %v", code, body)
	}
	if len(fc.terminated) != 0 {
		t.Fatalf("P-1 持有者不得被终止：%v", fc.terminated)
	}

	// 签到类持有者同理。
	s2, clock2, fc2 := newForceKillServer(t)
	signin := createTaskT21(t, s2, map[string]any{
		"title": "签到持有者", "kind": "signin", "resources": map[string]int{"gpu": 1},
	})
	if code, _ := acquireTaskT21(t, s2, signin); code != 200 {
		t.Fatalf("签到任务应拿到租约")
	}
	req2 := createTaskT21(t, s2, map[string]any{
		"title": "P-1 请求者", "resources": map[string]int{"gpu": 1}, "priority": "P-1",
	})
	if code, body := acquireTaskT21(t, s2, req2); code != 409 || body["error"] != "blocked_by_non_yieldable" {
		t.Fatalf("签到持有者不可让路：%d %v", code, body)
	}
	reportProcessTree(t, s2, signin, clock2.Add(-time.Minute))
	fc2.procs = []preempt.ProcInfo{{PID: 5000, ParentPID: 1, Name: "powershell.exe", StartedAt: clock2.Add(-time.Minute)}}
	if code, body := doForceKill(t, s2, map[string]any{"taskId": signin, "confirm": true}); code != 409 || body["error"] != "kill_forbidden" {
		t.Fatalf("签到类持有者绝不能被强制终止：%d %v", code, body)
	}
	if len(fc2.terminated) != 0 {
		t.Fatalf("签到类任务不得被终止：%v", fc2.terminated)
	}
}

// TestForceKillGraceNotExpired：宽限期没过 → 只能等，不杀。
func TestForceKillGraceNotExpired(t *testing.T) {
	f := setupForceKill(t, "P-1", false)
	code, body := doForceKill(t, f.s, forceKillReq(f.holder, true))
	if code != 409 || body["error"] != "grace_not_expired" {
		t.Fatalf("宽限期内不能强杀：%d %v", code, body)
	}
	if len(f.fc.terminated) != 0 {
		t.Fatalf("宽限期内不得终止进程：%v", f.fc.terminated)
	}
}

// TestForceKillOwnershipRejectsPIDReuse：根进程启动时间与上报不符（PID 复用）→ 拒绝。
func TestForceKillOwnershipRejectsPIDReuse(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	// 真实快照里的 5000 是一个「上报之后才创建」的进程 —— 不可能是当初的根进程。
	f.fc.procs[0].StartedAt = f.rootStart.Add(time.Hour)
	code, body := doForceKill(t, f.s, forceKillReq(f.holder, true))
	if code != 409 || body["error"] != "process_not_owned" {
		t.Fatalf("PID 复用应拒绝强杀：%d %v", code, body)
	}
	if len(f.fc.terminated) != 0 {
		t.Fatalf("归属不明时绝不能终止进程：%v", f.fc.terminated)
	}

	// 租约记录了 holderPid（wrapper）时，根进程还必须在 wrapper 的父进程链上：
	// 上例根进程的父 PID 是 1、不在 wrapper 树下 → 即使启动时间对得上也拒绝。
	f2 := setupForceKill(t, "P-1", true)
	if err := f2.s.Store.Update(func(st *core.State) error {
		for i := range st.Leases {
			if st.Leases[i].TaskID == f2.holder {
				st.Leases[i].HolderPID = 4000
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("写 holderPid 失败：%v", err)
	}
	if code, body := doForceKill(t, f2.s, forceKillReq(f2.holder, true)); code != 409 ||
		body["error"] != "process_not_owned" {
		t.Fatalf("根进程不属于 holderPid 进程树应拒绝：%d %v", code, body)
	}
	if len(f2.fc.terminated) != 0 {
		t.Fatalf("父进程链对不上时绝不能终止进程：%v", f2.fc.terminated)
	}
}

// TestForceKillProtectedProcessNeverKilled：进程树里有保护名单成员 → 整单拒绝。
func TestForceKillProtectedProcessNeverKilled(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	if err := f.s.Store.Update(func(st *core.State) error {
		st.Protected = []core.Protected{
			{ID: "prot-rustdesk", Name: "RustDesk", Match: "rustdesk", Enabled: true},
		}
		return nil
	}); err != nil {
		t.Fatalf("写保护名单失败：%v", err)
	}
	f.fc.procs = append(f.fc.procs, preempt.ProcInfo{
		PID: 5003, ParentPID: 5000, Name: "RustDesk.exe", StartedAt: f.rootStart.Add(3 * time.Second),
	})
	code, body := doForceKill(t, f.s, forceKillReq(f.holder, true))
	if code != 409 || body["error"] != "protected_process" {
		t.Fatalf("保护名单命中应整单拒绝：%d %v", code, body)
	}
	if procs := body["processes"].([]any); len(procs) != 1 || procs[0].(map[string]any)["pid"].(float64) != 5003 {
		t.Fatalf("应报告命中的保护进程：%v", body["processes"])
	}
	if len(f.fc.terminated) != 0 {
		t.Fatalf("保护名单成员绝不终止（不杀一半）：%v", f.fc.terminated)
	}
}

// TestForceKillNoReport / NoLive / ControllerError：无法确认归属时不假装成功。
func TestForceKillNoReportNoLiveAndControllerError(t *testing.T) {
	// 没有进程树上报。
	s, clock, _ := newForceKillServer(t)
	holder := createTaskT21(t, s, map[string]any{"title": "没上报", "resources": map[string]int{"gpu": 1}, "priority": "P3"})
	acquireTaskT21(t, s, holder)
	req := createTaskT21(t, s, map[string]any{"title": "P-1", "resources": map[string]int{"gpu": 1}, "priority": "P-1"})
	if code, _ := acquireTaskT21(t, s, req); code != 409 {
		t.Fatalf("应先请求让路")
	}
	advanceClock(clock, 181*time.Second)
	acquireTaskT21(t, s, req)
	if code, body := doForceKill(t, s, forceKillReq(holder, true)); code != 409 || body["error"] != "no_process_report" {
		t.Fatalf("没有上报应 no_process_report：%d %v", code, body)
	}

	// 上报了进程树，但进程已经全部退出。
	f := setupForceKill(t, "P-1", true)
	f.fc.procs = nil
	if code, body := doForceKill(t, f.s, forceKillReq(f.holder, true)); code != 409 || body["error"] != "no_live_process" {
		t.Fatalf("进程已退出应 no_live_process：%d %v", code, body)
	}

	// 进程枚举失败：500，不改变状态、不假装成功。
	f2 := setupForceKill(t, "P-1", true)
	f2.fc.processErr = errors.New("snapshot failed")
	code, body := doForceKill(t, f2.s, forceKillReq(f2.holder, true))
	if code != 500 || body["error"] != "process_scan_failed" {
		t.Fatalf("枚举失败应 500 process_scan_failed：%d %v", code, body)
	}
	if len(f2.fc.terminated) != 0 {
		t.Fatalf("枚举失败时不得终止任何进程：%v", f2.fc.terminated)
	}
	if got := stateTaskT21(t, f2.s, f2.holder); got["status"] != "running" {
		t.Fatalf("枚举失败不应改任务状态：%v", got["status"])
	}
}

// TestForceKillSuccessPreemptsAndRequeues：成功 → preempted（快照/审计）→ 自动重排队；
// 重复请求幂等；P-1 请求方立即拿到资源。
func TestForceKillSuccessPreemptsAndRequeues(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	code, body := doForceKill(t, f.s, forceKillReq(f.holder, true))
	if code != 200 || body["preempted"] != true {
		t.Fatalf("强杀成功应 200 + preempted：%d %v", code, body)
	}
	// 终止顺序：孙进程 → 子进程 → 根。
	killed := body["killed"].([]any)
	got := make([]int, 0, len(killed))
	for _, raw := range killed {
		got = append(got, int(raw.(map[string]any)["pid"].(float64)))
	}
	if len(got) != 3 || got[0] != 5002 || got[1] != 5001 || got[2] != 5000 {
		t.Fatalf("终止顺序应为 5002→5001→5000，got %v", got)
	}
	if len(stateLeasesT21(t, f.s)) != 0 {
		t.Fatalf("强杀成功后租约应释放")
	}
	task := stateTaskT21(t, f.s, f.holder)
	if task["status"] != "preempted" {
		t.Fatalf("任务应进入 preempted，got %v", task["status"])
	}
	if task["needsManual"] == true {
		t.Fatalf("强杀成功不应再标 needsManual（超时的人工标记应被清除）：%v", task)
	}
	rec := task["forceKill"].(map[string]any)
	if rec["success"] != true || rec["confirmed"] != true || rec["byTaskId"] != f.requester {
		t.Fatalf("强杀记录不完整：%v", rec)
	}
	snap := task["interrupt"].(map[string]any)
	if snap["forceKilled"] != true || snap["requeueAt"] == nil {
		t.Fatalf("中断快照应标记强杀与重排队时间：%v", snap)
	}
	if rep := snap["processReport"].(map[string]any); rep["root"].(map[string]any)["pid"].(float64) != 5000 {
		t.Fatalf("快照应带强杀时的进程树：%v", rep)
	}
	kinds := eventKindsT21(t, f.s)
	for _, want := range []string{"task_preempted", "task_force_killed"} {
		if !kinds[want] {
			t.Fatalf("应写入审计事件 %s，实际：%v", want, kinds)
		}
	}

	// 重复请求幂等：返回 alreadyKilled，不重复杀。
	before := len(f.fc.terminated)
	if code, body := doForceKill(t, f.s, forceKillReq(f.holder, true)); code != 200 || body["alreadyKilled"] != true {
		t.Fatalf("重复强杀应幂等返回 alreadyKilled：%d %v", code, body)
	}
	if len(f.fc.terminated) != before {
		t.Fatalf("重复请求不应再终止进程：%v", f.fc.terminated)
	}

	// 资源已释放：P-1 请求方立即能拿到租约。
	if code, body := acquireTaskT21(t, f.s, f.requester); code != 200 {
		t.Fatalf("强杀后请求方应能拿到资源：%d %v", code, body)
	}
	if code, _ := releaseTaskT21(t, f.s, f.requester, "ok"); code != 200 {
		t.Fatalf("释放请求方失败")
	}
	// 冷却到期 → 被强杀的持有者自动重排队（强杀不把任务卡死在 needsManual）。
	advanceClock(f.clock, 121*time.Second)
	if code, body := acquireTaskT21(t, f.s, f.holder); code != 200 {
		t.Fatalf("冷却到期后持有者应自动重排队并拿到租约：%d %v", code, body)
	}
	if got := stateTaskT21(t, f.s, f.holder); got["status"] != "running" {
		t.Fatalf("重排队后应可再次运行，got %v", got["status"])
	}
}

// TestForceKillPartialFailureNeedsManual：部分失败标 needsManual、保留租约；
// 修好后重试可成功 —— 全程不假装成功。
func TestForceKillPartialFailureNeedsManual(t *testing.T) {
	f := setupForceKill(t, "P-1", true)
	f.fc.termErr = map[int]error{5001: errors.New("Access denied")}
	code, body := doForceKill(t, f.s, forceKillReq(f.holder, true))
	if code != 409 || body["error"] != "force_kill_failed" || body["needsManual"] != true {
		t.Fatalf("部分失败应 409 force_kill_failed + needsManual：%d %v", code, body)
	}
	task := stateTaskT21(t, f.s, f.holder)
	if task["status"] != "running" || task["needsManual"] != true {
		t.Fatalf("部分失败应保持 running + needsManual：%v", task)
	}
	rec := task["forceKill"].(map[string]any)
	if rec["success"] == true || rec["partial"] != true {
		t.Fatalf("记录应 success=false partial=true：%v", rec)
	}
	if len(stateLeasesT21(t, f.s)) != 1 {
		t.Fatalf("部分失败应保留租约（资源可能仍被占）")
	}
	if !eventKindsT21(t, f.s)["task_force_kill_failed"] {
		t.Fatalf("应写入 task_force_kill_failed 审计事件")
	}
	// 仍有失败进程：P-1 请求方依旧拿不到资源。
	if code, _ := acquireTaskT21(t, f.s, f.requester); code != 409 {
		t.Fatalf("部分失败后请求方不应拿到资源，got %d", code)
	}

	// 修好后重试：只剩 5001（根与 5002 已在上次成功终止）。
	delete(f.fc.termErr, 5001)
	code, body = doForceKill(t, f.s, forceKillReq(f.holder, true))
	if code != 200 || body["preempted"] != true {
		t.Fatalf("重试应成功进入 preempted：%d %v", code, body)
	}
	if got := stateTaskT21(t, f.s, f.holder); got["status"] != "preempted" {
		t.Fatalf("重试成功后应 preempted：%v", got["status"])
	}
}
