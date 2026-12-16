package preempt

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// ---------- T22 抢占阶段 2：进程树归属校验 / 强杀计划的纯函数测试 ----------
//
// 全部用假进程快照，不枚举、更不终止任何真实进程。

// testWrapperPID 是租约上的 holderPid（调用方进程）：T22 加固后 PlanForceKill
// 强制要求它 > 0，且 root 必须是它本身或其后代。
const testWrapperPID = 4000

func at(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.ParseInLocation("2006-01-02T15:04:05", s, time.Local)
	if err != nil {
		t.Fatalf("解析时间失败：%v", err)
	}
	return v
}

func tptr(tm time.Time) *core.Time {
	v := core.TimeOf(tm)
	return &v
}

// mkReport 构造一次进程树上报：root + 子进程引用（不填启动时间时用 nil）。
func mkReport(rootPID int, reportedAt, rootStart time.Time, children ...core.ProcessRef) *core.ProcessReport {
	return &core.ProcessReport{
		TaskID:     "task-1",
		LeaseID:    "lease-1",
		Root:       core.ProcessRef{PID: rootPID, Name: "powershell.exe", StartedAt: tptr(rootStart)},
		Children:   children,
		ReportedAt: core.TimeOf(reportedAt),
	}
}

type procOpt func(*ProcInfo)

func withStart(tm time.Time) procOpt { return func(p *ProcInfo) { p.StartedAt = tm } }

func proc(pid, parent int, name string, opts ...procOpt) ProcInfo {
	p := ProcInfo{PID: pid, ParentPID: parent, Name: name}
	for _, o := range opts {
		o(&p)
	}
	return p
}

// TestPlanForceKillOrder：子进程/孙进程先杀、根进程最后；上报里没列的活子孙也要杀。
func TestPlanForceKillOrder(t *testing.T) {
	reported := at(t, "2026-12-01T10:00:00")
	rootStart := reported.Add(-5 * time.Minute)
	procs := []ProcInfo{
		proc(100, testWrapperPID, "powershell.exe", withStart(rootStart)),
		proc(101, 100, "cmd.exe", withStart(rootStart.Add(time.Second))),
		proc(102, 101, "python.exe", withStart(rootStart.Add(2*time.Second))),
	}
	// 上报只列了 101；102 是通过父 PID 重建出来的活孙进程，同样属于本租约。
	report := mkReport(100, reported, rootStart,
		core.ProcessRef{PID: 101, Name: "cmd.exe", StartedAt: tptr(rootStart.Add(time.Second))})
	plan, err := PlanForceKill(report, procs, nil, 9999, testWrapperPID)
	if err != nil {
		t.Fatalf("应能生成计划：%v", err)
	}
	got := []int{}
	for _, p := range plan.Targets {
		got = append(got, p.PID)
	}
	if len(got) != 3 || got[0] != 102 || got[1] != 101 || got[2] != 100 {
		t.Fatalf("终止顺序应为「深层子进程→子进程→根」，got %v", got)
	}
	if plan.Rejected != nil {
		t.Fatalf("不应有被拒进程：%v", plan.Rejected)
	}
}

// TestPlanForceKillRootOwnership：PID 复用（启动时间对不上）必须拒绝。
func TestPlanForceKillRootOwnership(t *testing.T) {
	reported := at(t, "2026-12-01T10:00:00")
	rootStart := reported.Add(-5 * time.Minute)

	// 1) 上报带启动时间，实测启动时间差 1 小时 → 拒绝。
	report := mkReport(100, reported, rootStart)
	reused := []ProcInfo{proc(100, testWrapperPID, "powershell.exe", withStart(rootStart.Add(time.Hour)))}
	if _, err := PlanForceKill(report, reused, nil, 0, testWrapperPID); !errors.Is(err, ErrRootNotOwned) {
		t.Fatalf("启动时间不符应拒绝，got %v", err)
	}

	// 2) 上报不带启动时间，实测启动时间晚于上报时间 → 说明是上报后新建的进程。
	report2 := mkReport(100, reported, rootStart)
	report2.Root.StartedAt = nil
	newer := []ProcInfo{proc(100, testWrapperPID, "powershell.exe", withStart(reported.Add(10*time.Minute)))}
	if _, err := PlanForceKill(report2, newer, nil, 0, testWrapperPID); !errors.Is(err, ErrRootNotOwned) {
		t.Fatalf("实测启动晚于上报应拒绝，got %v", err)
	}

	// 3) 读不到启动时间 → 无法排除 PID 复用，拒绝（R1-14：未知身份，与「确认不归属」区分）。
	unknown := []ProcInfo{proc(100, testWrapperPID, "powershell.exe")}
	if _, err := PlanForceKill(report, unknown, nil, 0, testWrapperPID); !errors.Is(err, ErrProcessIdentityUnknown) {
		t.Fatalf("启动时间未知应拒绝为 identity unknown，got %v", err)
	}

	// 4) 上报不带启动时间但实测早于上报（正常情况）→ 允许。
	okProcs := []ProcInfo{proc(100, testWrapperPID, "powershell.exe", withStart(rootStart))}
	if _, err := PlanForceKill(report2, okProcs, nil, 0, testWrapperPID); err != nil {
		t.Fatalf("实测早于上报应允许：%v", err)
	}
}

// TestPlanForceKillProtected：保护名单/系统关键进程命中 → 整单拒绝，绝不部分执行。
func TestPlanForceKillProtected(t *testing.T) {
	reported := at(t, "2026-12-01T10:00:00")
	rootStart := reported.Add(-5 * time.Minute)
	procs := []ProcInfo{
		proc(100, testWrapperPID, "powershell.exe", withStart(rootStart)),
		proc(101, 100, "RustDesk.exe", withStart(rootStart.Add(time.Second))),
	}
	report := mkReport(100, reported, rootStart)
	enabled := []core.Protected{{ID: "p1", Name: "RustDesk", Match: "rustdesk", Enabled: true}}
	_, err := PlanForceKill(report, procs, enabled, 0, testWrapperPID)
	var perr *ProtectedError
	if !errors.As(err, &perr) {
		t.Fatalf("命中保护名单应返回 ProtectedError，got %v", err)
	}
	if len(perr.Procs) != 1 || perr.Procs[0].PID != 101 {
		t.Fatalf("应报告命中的具体进程：%v", perr.Procs)
	}

	// 条目被禁用 → 不算命中。
	disabled := []core.Protected{{ID: "p1", Name: "RustDesk", Match: "rustdesk", Enabled: false}}
	if _, err := PlanForceKill(report, procs, disabled, 0, testWrapperPID); err != nil {
		t.Fatalf("保护条目禁用时不应拦截：%v", err)
	}

	// 系统关键进程兜底：即使保护名单为空，explorer.exe 也不杀。
	procs[1] = proc(101, 100, "explorer.exe", withStart(rootStart.Add(time.Second)))
	if _, err := PlanForceKill(report, procs, nil, 0, testWrapperPID); !errors.As(err, &perr) {
		t.Fatalf("系统关键进程应整单拒绝，got %v", err)
	}
}

// TestPlanForceKillNoReport / Invalid / NoLive：无法确认归属或已无进程可杀。
func TestPlanForceKillNoReport(t *testing.T) {
	reported := at(t, "2026-12-01T10:00:00")
	if _, err := PlanForceKill(nil, nil, nil, 0, testWrapperPID); !errors.Is(err, ErrProcessReportMissing) {
		t.Fatalf("没有上报应拒绝，got %v", err)
	}
	if _, err := PlanForceKill(&core.ProcessReport{Root: core.ProcessRef{PID: 0}}, nil, nil, 0, testWrapperPID); !errors.Is(err, ErrProcessReportInvalid) {
		t.Fatalf("根 PID 非法应拒绝，got %v", err)
	}
	report := mkReport(100, reported, reported.Add(-time.Minute))
	if _, err := PlanForceKill(report, []ProcInfo{proc(200, testWrapperPID, "other.exe")}, nil, 0, testWrapperPID); !errors.Is(err, ErrNoLiveProcess) {
		t.Fatalf("没有存活进程应返回 ErrNoLiveProcess，got %v", err)
	}
}

// TestPlanForceKillOrphanChildren：根进程已退出、上报的子进程还活着 → 只杀孤儿子进程。
func TestPlanForceKillOrphanChildren(t *testing.T) {
	reported := at(t, "2026-12-01T10:00:00")
	childStart := reported.Add(-4 * time.Minute)
	report := mkReport(100, reported, reported.Add(-5*time.Minute),
		core.ProcessRef{PID: 201, Name: "python.exe", StartedAt: tptr(childStart)})
	procs := []ProcInfo{proc(201, 100, "python.exe", withStart(childStart))}
	plan, err := PlanForceKill(report, procs, nil, 0, testWrapperPID)
	if err != nil {
		t.Fatalf("孤儿子进程应可终止：%v", err)
	}
	if len(plan.Targets) != 1 || plan.Targets[0].PID != 201 {
		t.Fatalf("应只包含孤儿子进程：%v", plan.Targets)
	}
}

// TestPlanForceKillRejectsReusedChild：上报里已不属于该进程树的 PID（启动时间不符）
// 必须列入 Rejected 且不进入终止计划。
func TestPlanForceKillRejectsReusedChild(t *testing.T) {
	reported := at(t, "2026-12-01T10:00:00")
	rootStart := reported.Add(-5 * time.Minute)
	report := mkReport(100, reported, rootStart,
		core.ProcessRef{PID: 700, Name: "cmd.exe", StartedAt: tptr(rootStart)})
	procs := []ProcInfo{
		proc(100, testWrapperPID, "powershell.exe", withStart(rootStart)),
		// 700 现在是一个不相关的新进程（父进程 1、启动时间在上报之后）。
		proc(700, testWrapperPID, "something.exe", withStart(reported.Add(time.Hour))),
	}
	plan, err := PlanForceKill(report, procs, nil, 0, testWrapperPID)
	if err != nil {
		t.Fatalf("根进程合法时应继续：%v", err)
	}
	if len(plan.Rejected) != 1 || plan.Rejected[0].PID != 700 {
		t.Fatalf("复用 PID 应列入 Rejected：%v", plan.Rejected)
	}
	for _, p := range plan.Targets {
		if p.PID == 700 {
			t.Fatalf("被拒 PID 不能进入终止计划：%v", plan.Targets)
		}
	}
}

// TestPlanForceKillExcludesSelf：本进程自身绝不进入终止计划。
func TestPlanForceKillExcludesSelf(t *testing.T) {
	reported := at(t, "2026-12-01T10:00:00")
	rootStart := reported.Add(-5 * time.Minute)
	procs := []ProcInfo{
		proc(100, testWrapperPID, "powershell.exe", withStart(rootStart)),
		proc(101, 100, "arbiter.exe", withStart(rootStart.Add(time.Second))),
	}
	report := mkReport(100, reported, rootStart)
	plan, err := PlanForceKill(report, procs, nil, 101, testWrapperPID)
	if err != nil {
		t.Fatalf("应能生成计划：%v", err)
	}
	for _, p := range plan.Targets {
		if p.PID == 101 {
			t.Fatalf("不能把本进程自己列进终止计划：%v", plan.Targets)
		}
	}
}

// TestPlanForceKillWrapperAncestry：租约记录了 holderPid（wrap-task 自身）时，
// 根进程必须是 wrapper 本身或它的后代 —— 归属不能只靠客户端上报。
func TestPlanForceKillWrapperAncestry(t *testing.T) {
	reported := at(t, "2026-12-01T10:00:00")
	rootStart := reported.Add(-5 * time.Minute)
	wrapperStart := reported.Add(-6 * time.Minute)
	wrapper := proc(4000, 1, "powershell.exe", withStart(wrapperStart))
	child := proc(100, 4000, "python.exe", withStart(rootStart))
	report := mkReport(100, reported, rootStart)

	// 1) 根是 wrapper 的子进程 → 允许。
	if _, err := PlanForceKill(report, []ProcInfo{wrapper, child}, nil, 0, 4000); err != nil {
		t.Fatalf("wrapper 的后代应允许强杀：%v", err)
	}

	// 2) 根进程父进程链对不上 wrapper（例如上报了别人的 PID）→ 拒绝（不再冒充 NotFound）。
	orphan := proc(100, 1, "python.exe", withStart(rootStart))
	if _, err := PlanForceKill(report, []ProcInfo{wrapper, orphan}, nil, 0, testWrapperPID); !errors.Is(err, ErrRootNotDescendant) {
		t.Fatalf("不属于 wrapper 进程树应拒绝：%v", err)
	}

	// 3) 根就是 wrapper 自己（wrapper 直接执行目标）→ 允许。
	selfReport := mkReport(4000, reported, wrapperStart)
	if _, err := PlanForceKill(selfReport, []ProcInfo{wrapper}, nil, 0, testWrapperPID); err != nil {
		t.Fatalf("root == holderPid 应允许：%v", err)
	}

	// 4) wrapperPID=0（调用方没上报 pid）→ fail-closed：不能把「未知」当成「通过」。
	if _, err := PlanForceKill(report, []ProcInfo{wrapper, orphan}, nil, 0, 0); !errors.Is(err, ErrHolderUnknown) {
		t.Fatalf("没有 holderPid 时必须拒绝：%v", err)
	}
}

// TestIsSelfOrDescendant：API 层用的父链判定（root 必须等于/后于 holderPid）。
func TestIsSelfOrDescendant(t *testing.T) {
	procs := []ProcInfo{
		proc(4000, 1, "wrap.exe"),
		proc(100, 4000, "python.exe"),
		proc(101, 100, "cmd.exe"),
		proc(900, 1, "unrelated.exe"),
	}
	if !IsSelfOrDescendant(procs, 4000, 4000) {
		t.Fatalf("相等应算「自己」")
	}
	if !IsSelfOrDescendant(procs, 100, 4000) || !IsSelfOrDescendant(procs, 101, 4000) {
		t.Fatalf("直接/间接后代都应通过")
	}
	if IsSelfOrDescendant(procs, 900, 4000) {
		t.Fatalf("无关进程不能通过")
	}
	if IsSelfOrDescendant(procs, 100, 0) || IsSelfOrDescendant(procs, 0, 4000) {
		t.Fatalf("任一侧 <=0 必须 fail-closed 返回 false")
	}
	// 防环：父链成环时不能死循环（深度上限内返回 false）。
	cycle := []ProcInfo{proc(1, 2, "a.exe"), proc(2, 1, "b.exe")}
	if IsSelfOrDescendant(cycle, 1, 9999) {
		t.Fatalf("成环父链不能误判为后代")
	}
}

// TestKillForbiddenReason：签到/游戏/手动/P-1 绝不允许强制终止。
func TestKillForbiddenReason(t *testing.T) {
	cases := []struct {
		name string
		task *core.Task
		want string
	}{
		{"nil", nil, "任务不存在"},
		{"P-1", &core.Task{Priority: "P-1"}, "P-1 任务（人工钦定最高档，绝不终止）"},
		{"手动", &core.Task{Manual: true}, "手动任务"},
		{"签到 kind", &core.Task{Kind: "signin"}, "签到/游戏任务"},
		{"游戏 kind", &core.Task{Kind: "game"}, "签到/游戏任务"},
		{"标题含签到", &core.Task{Title: "早签到窗口"}, "签到类任务"},
		{"普通任务允许", &core.Task{Priority: "P3"}, ""},
		{"needsManual 不是禁止项", &core.Task{Priority: "P3", NeedsManual: true}, ""},
	}
	for _, c := range cases {
		if got := KillForbiddenReason(c.task); got != c.want {
			t.Errorf("%s：got %q want %q", c.name, got, c.want)
		}
	}
}

// TestIsPinnedP1：只有显式 P-1 才算强杀发起方。
func TestIsPinnedP1(t *testing.T) {
	if IsPinnedP1(nil) || IsPinnedP1(&core.Task{Priority: "P0"}) || IsPinnedP1(&core.Task{}) {
		t.Fatalf("非 P-1 不应算 P-1 发起方")
	}
	if !IsPinnedP1(&core.Task{Priority: "P-1"}) {
		t.Fatalf("显式 P-1 应算发起方")
	}
}

// TestApplyForceKill：强杀成功后任务进 preempted、快照带 forceKilled、事件齐全。
func TestApplyForceKill(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	st := &core.State{
		Tasks:  []core.Task{{ID: "task-h", Title: "被抢占", Status: core.TaskRunning, LeaseID: "lease-1"}},
		Leases: []core.Lease{{ID: "lease-1", TaskID: "task-h", Title: "被抢占", Resources: map[string]int{"gpu": 1}}},
	}
	st.Leases[0].YieldRequested = &core.YieldRequest{
		By: "task-p1", ByTitle: "P-1 任务", At: core.TimeOf(now.Add(-5 * time.Minute)),
		Deadline: tptr(now.Add(-2 * time.Minute)), TimedOut: true,
	}
	rec := &core.ForceKillRecord{
		ByTaskID: "task-p1", ByTitle: "P-1 任务", Confirmed: true,
		Killed: []core.KillResult{{PID: 101, Name: "cmd.exe"}, {PID: 100, Name: "powershell.exe"}},
	}
	events, ok := ApplyForceKill(st, &st.Tasks[0], &st.Leases[0], rec, now, DefaultConfig())
	if !ok {
		t.Fatalf("强杀成功应推进状态机")
	}
	task := st.Tasks[0]
	if task.Status != core.TaskPreempted || task.Interrupt == nil {
		t.Fatalf("任务应进入 preempted 且带快照：%+v", task)
	}
	if !task.Interrupt.ForceKilled || task.Interrupt.ForceKill == nil {
		t.Fatalf("快照应标记强杀：%+v", task.Interrupt)
	}
	if task.PreemptedAt == nil || task.Interrupt.RequeueAt.Std().Before(now) {
		t.Fatalf("应记录中断时间与自动重排队时间：%+v", task.Interrupt)
	}
	if rec.At.Std() != now {
		t.Fatalf("应记录强杀时间，got %v", rec.At)
	}
	kinds := map[string]bool{}
	for _, ev := range events {
		kinds[ev.Kind] = true
	}
	if !kinds[KindPreempted] || !kinds[KindForceKilled] {
		t.Fatalf("应产生 preempted + force_killed 事件：%v", kinds)
	}
}

// TestApplyForceKillCASRefusesTerminal：任务已 done/租约已换时，CAS 必须拒绝迁移，
// 不能把终态覆盖成 preempted（review P1-1）。
func TestApplyForceKillCASRefusesTerminal(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	rec := &core.ForceKillRecord{Confirmed: true, Killed: []core.KillResult{{PID: 101}}}
	lease := &core.Lease{ID: "lease-1", TaskID: "task-h"}
	cfg := DefaultConfig()

	// 1) 任务已 done（强杀执行期间 release 成功）→ 不改状态。
	done := &core.Task{ID: "task-h", Status: core.TaskDone}
	st := &core.State{Tasks: []core.Task{*done}}
	if events, ok := ApplyForceKill(st, &st.Tasks[0], lease, rec, now, cfg); ok || events != nil {
		t.Fatalf("done 任务不应被推进 preempted：ok=%v events=%v", ok, events)
	}
	if st.Tasks[0].Status != core.TaskDone || st.Tasks[0].Interrupt != nil || st.Tasks[0].ForceKill != nil {
		t.Fatalf("done 任务不应被改写：%+v", st.Tasks[0])
	}

	// 2) 任务仍在 running，但已经进入下一轮（租约 id 不同）→ 拒绝。
	next := &core.Task{ID: "task-h", Status: core.TaskRunning, LeaseID: "lease-2"}
	st2 := &core.State{Tasks: []core.Task{*next}}
	if _, ok := ApplyForceKill(st2, &st2.Tasks[0], lease, rec, now, cfg); ok {
		t.Fatalf("换租约后的新一轮运行不应被旧强杀结果改写")
	}
	if st2.Tasks[0].Status != core.TaskRunning || st2.Tasks[0].LeaseID != "lease-2" {
		t.Fatalf("新一轮运行状态被改写：%+v", st2.Tasks[0])
	}
}

// TestCheckForceKillCAS：CAS 判定的四种结果。
func TestCheckForceKillCAS(t *testing.T) {
	running := &core.Task{ID: "task-h", Status: core.TaskRunning, LeaseID: "lease-1"}

	// 可落库。
	if verdict, _ := CheckForceKillCAS(running, "lease-1", nil); verdict != ForceKillCASApply {
		t.Fatalf("running + 同一租约应允许落库，got %v", verdict)
	}

	// 成功结果已落库（preempted + 中断快照同一租约）→ 幂等命中。
	preempted := &core.Task{ID: "task-h", Status: core.TaskPreempted, Interrupt: &core.InterruptSnapshot{
		LeaseID: "lease-1", ForceKilled: true, ForceKill: &core.ForceKillRecord{Success: true},
	}}
	if verdict, _ := CheckForceKillCAS(preempted, "lease-1", nil); verdict != ForceKillCASAlready {
		t.Fatalf("已成功强杀应返回 Already，got %v", verdict)
	}

	// 同一租约记录了逐 PID 相同的失败结果 → Duplicate；不同失败结果 = 重试，允许落库。
	failedRunning := &core.Task{ID: "task-h", Status: core.TaskRunning, LeaseID: "lease-1",
		ForceKill: &core.ForceKillRecord{Failed: []core.KillResult{{PID: 7, Error: "Access denied"}}}}
	same := &core.ForceKillRecord{Failed: []core.KillResult{{PID: 7, Error: "Access denied"}}}
	if verdict, _ := CheckForceKillCAS(failedRunning, "lease-1", same); verdict != ForceKillCASDuplicate {
		t.Fatalf("相同失败结果应返回 Duplicate，got %v", verdict)
	}
	changed := &core.ForceKillRecord{Failed: []core.KillResult{{PID: 7, Error: "still busy"}, {PID: 8, Error: "Access denied"}}}
	if verdict, _ := CheckForceKillCAS(failedRunning, "lease-1", changed); verdict != ForceKillCASApply {
		t.Fatalf("失败集合变化的重试应允许落库，got %v", verdict)
	}

	// 终态 / 租约变更 / 任务不存在 → Superseded。
	for _, tc := range []struct {
		name  string
		task  *core.Task
		lease string
	}{
		{"done", &core.Task{ID: "task-h", Status: core.TaskDone}, "lease-1"},
		{"approved", &core.Task{ID: "task-h", Status: core.TaskApproved}, "lease-1"},
		{"换租约", &core.Task{ID: "task-h", Status: core.TaskRunning, LeaseID: "lease-2"}, "lease-1"},
		{"运行中但租约已释放", &core.Task{ID: "task-h", Status: core.TaskRunning}, "lease-1"},
		{"任务不存在", nil, "lease-1"},
		{"空租约 id", running, ""},
	} {
		if verdict, _ := CheckForceKillCAS(tc.task, tc.lease, nil); verdict != ForceKillCASSuperseded {
			t.Fatalf("%s：应 Superseded，got %v", tc.name, verdict)
		}
	}
}

// TestMarkForceKillFailed：部分失败标 needsManual、保留租约、不产生 preempted。
func TestMarkForceKillFailed(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	task := &core.Task{ID: "task-h", Title: "杀不动", Status: core.TaskRunning, LeaseID: "lease-1"}
	lease := &core.Lease{ID: "lease-1", TaskID: "task-h"}
	rec := &core.ForceKillRecord{
		Confirmed: true,
		Killed:    []core.KillResult{{PID: 102, Name: "python.exe"}},
		Failed:    []core.KillResult{{PID: 101, Name: "cmd.exe", Error: "Access denied"}},
	}
	events, ok := MarkForceKillFailed(task, lease, rec, now)
	if !ok {
		t.Fatalf("running + 同一租约应允许标 needsManual")
	}
	if task.Status != core.TaskRunning {
		t.Fatalf("失败不应改任务状态（租约还在）：%v", task.Status)
	}
	if !task.NeedsManual || task.ManualReason == "" {
		t.Fatalf("部分失败应标 needsManual：%+v", task)
	}
	if rec.Success || !rec.Partial {
		t.Fatalf("记录应标 success=false partial=true：%+v", rec)
	}
	if len(events) != 1 || events[0].Kind != KindForceKillFailed {
		t.Fatalf("应产生 task_force_kill_failed 事件：%v", events)
	}

	// 任务已 done（强杀期间 release 成功）→ 失败路径也必须 CAS 拒绝，不能标 needsManual。
	done := &core.Task{ID: "task-h", Title: "已结束", Status: core.TaskDone}
	rec2 := &core.ForceKillRecord{Failed: []core.KillResult{{PID: 101, Error: "Access denied"}}}
	events, ok = MarkForceKillFailed(done, lease, rec2, now)
	if ok || events != nil {
		t.Fatalf("done 任务不应被标 needsManual：ok=%v events=%v", ok, events)
	}
	if done.NeedsManual || done.ForceKill != nil {
		t.Fatalf("done 任务被失败路径改写：%+v", done)
	}
}

// TestBuildProcessTree：服务端自行枚举进程树（P1-2 的核心纯函数）。
//
// 客户端上报的 children 一律不信任：服务端只拿 rootPid 在真实快照里按 PPID 重建。
func TestBuildProcessTree(t *testing.T) {
	start := at(t, "2026-12-01T10:00:00")
	procs := []ProcInfo{
		proc(300, 1, "unrelated.exe", withStart(start)),
		proc(100, testWrapperPID, "powershell.exe", withStart(start)),
		proc(102, 100, "b.exe", withStart(start)),
		proc(101, 100, "a.exe", withStart(start)),
		proc(103, 101, "grandchild.exe", withStart(start)),
	}
	tree, err := BuildProcessTree(procs, 100, 0)
	if err != nil {
		t.Fatalf("应能枚举进程树：%v", err)
	}
	if tree.Root.PID != 100 || tree.Total != 4 {
		t.Fatalf("根/总数不对：%+v", tree)
	}
	got := make([]int, 0, len(tree.Children))
	for _, c := range tree.Children {
		got = append(got, c.PID)
	}
	// BFS + 同一父进程按 PID 升序：101、102、103；无关进程 300 不能混进来。
	if len(got) != 3 || got[0] != 101 || got[1] != 102 || got[2] != 103 {
		t.Fatalf("子树不对（应只含 PPID 后代、BFS 有序）：%v", got)
	}
	if tree.Truncated {
		t.Fatalf("4 个节点不应截断")
	}

	// 根不存在 → ErrRootNotFound；rootPid 非法 → ErrProcessReportInvalid。
	if _, err := BuildProcessTree(procs, 999, 0); !errors.Is(err, ErrRootNotFound) {
		t.Fatalf("根不存在应 ErrRootNotFound，got %v", err)
	}
	if _, err := BuildProcessTree(procs, 0, testWrapperPID); !errors.Is(err, ErrProcessReportInvalid) {
		t.Fatalf("rootPid<=0 应 ErrProcessReportInvalid，got %v", err)
	}

	// 截断：上限 1 时只收录 1 个子进程，但 Total 仍数全。
	tree, err = BuildProcessTree(procs, 100, 1)
	if err != nil {
		t.Fatalf("截断场景不应报错：%v", err)
	}
	if !tree.Truncated || len(tree.Children) != 1 || tree.Total != 4 {
		t.Fatalf("截断标记不对：%+v", tree)
	}

	// 上限默认值：600 个子进程 → 只保留 500 个、标 Truncated、Total 仍是 601。
	big := []ProcInfo{proc(500, 1, "root.exe", withStart(start))}
	for i := 0; i < 600; i++ {
		big = append(big, proc(1000+i, 500, "child.exe", withStart(start)))
	}
	tree, err = BuildProcessTree(big, 500, 0)
	if err != nil {
		t.Fatalf("大树不应报错：%v", err)
	}
	if !tree.Truncated || len(tree.Children) != MaxServerTreeChildren || tree.Total != 601 {
		t.Fatalf("500 上限截断不对：children=%d total=%d truncated=%v",
			len(tree.Children), tree.Total, tree.Truncated)
	}

	// 父 PID 成环：不能死循环，同一 PID 只出现一次。
	cyclic := []ProcInfo{
		proc(10, 11, "a.exe", withStart(start)),
		proc(11, 10, "b.exe", withStart(start)),
	}
	tree, err = BuildProcessTree(cyclic, 10, 0)
	if err != nil {
		t.Fatalf("成环快照不应报错（应靠 visited 终止）：%v", err)
	}
	if tree.Total != 2 || len(tree.Children) != 1 || tree.Children[0].PID != 11 {
		t.Fatalf("成环场景树不对：%+v", tree)
	}
}

// R1-13：上报建树时排除时序矛盾的父子关系（子早于父）及其后代；合法子进程保留。
func TestBuildProcessTreeSkipsOldParentSubtree(t *testing.T) {
	rootStart := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	procs := []ProcInfo{
		proc(100, 999, "powershell.exe", withStart(rootStart)),
		// 旧父子：C 早于根 1 分钟；G 是 C 的子（虽晚于根，也不得被收录）。
		proc(101, 100, "cmd.exe", withStart(rootStart.Add(-time.Minute))),
		proc(102, 101, "python.exe", withStart(rootStart.Add(time.Second))),
		// 合法子：晚于根启动，应保留。
		proc(103, 100, "node.exe", withStart(rootStart.Add(2*time.Second))),
	}
	tree, err := BuildProcessTree(procs, 100, 0)
	if err != nil {
		t.Fatalf("BuildProcessTree 应成功：%v", err)
	}
	if tree.Total != 2 || len(tree.Children) != 1 || tree.Children[0].PID != 103 {
		t.Fatalf("旧父子 C 及其孙 G 应被排除，只留合法子 103：total=%d children=%+v", tree.Total, tree.Children)
	}
	for _, p := range tree.Children {
		if p.PID == 101 || p.PID == 102 {
			t.Fatalf("旧子树节点 %d 不应进入上报树：%+v", p.PID, tree.Children)
		}
	}
}

// R1-13 同秒精度（Codex 建议的模拟验证）：历史报告只保留整秒；旧子（100ms）与
// 新根（900ms）在同一秒。根已退出时，读回的根时间被截断为 0ms，当前早于判断
// 识别不出倒序，可能把旧子/孙回填进终止目标。应按“归属无法确认”拒绝（fail-closed）。
func TestR1_13_HistoricalReportSameSecondOldSubtree(t *testing.T) {
	rootReal := time.Date(2026, 12, 16, 10, 0, 0, 900_000_000, time.Local)
	oldChild := time.Date(2026, 12, 16, 10, 0, 0, 100_000_000, time.Local) // 比根早 800ms、同秒
	grand := rootReal.Add(2 * time.Second)
	report := mkReport(100, rootReal.Add(5*time.Second), rootReal,
		core.ProcessRef{PID: 101, Name: "cmd.exe", StartedAt: tptr(oldChild)},
		core.ProcessRef{PID: 102, Name: "python.exe", StartedAt: tptr(grand)},
	)
	// 模拟租约 JSON 落库/读回：core.Time 只保留整秒（根 900ms→0ms；旧子 100ms→0ms）。
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var loaded core.ProcessReport
	if err := json.Unmarshal(raw, &loaded); err != nil {
		t.Fatal(err)
	}
	procs := []ProcInfo{
		proc(101, 100, "cmd.exe", withStart(oldChild)),
		proc(102, 101, "python.exe", withStart(grand)),
	}
	plan, err := PlanForceKill(&loaded, procs, nil, 0, testWrapperPID)
	if !errors.Is(err, ErrProcessIdentityUnknown) {
		t.Fatalf("同秒历史报告无法确认归属，应 ErrProcessIdentityUnknown 保留租约；got err=%v targets=%v", err, plan.Targets)
	}
	if len(plan.Targets) != 0 {
		t.Fatalf("旧子树不得进入终止目标：%v", plan.Targets)
	}
}

// R1-13 同秒精度对照：合法子（950ms，晚于根 900ms）与根同秒；历史报告截断后
// 无法证明先后 → 同样 fail-closed（不误杀），但下一整秒的合法孤儿仍照常回填
// （见 TestR1_13_LegalOrphanBackfillStillKilled），不是“一律拒绝全部合法孤儿”。
func TestR1_13_HistoricalReportSameSecondLegalOrphanIsUnknown(t *testing.T) {
	rootReal := time.Date(2026, 12, 16, 10, 0, 0, 900_000_000, time.Local)
	legalChild := time.Date(2026, 12, 16, 10, 0, 0, 950_000_000, time.Local) // 晚于根 50ms、同秒
	grand := rootReal.Add(2 * time.Second)
	report := mkReport(100, rootReal.Add(5*time.Second), rootReal,
		core.ProcessRef{PID: 101, Name: "cmd.exe", StartedAt: tptr(legalChild)},
		core.ProcessRef{PID: 102, Name: "python.exe", StartedAt: tptr(grand)},
	)
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var loaded core.ProcessReport
	if err := json.Unmarshal(raw, &loaded); err != nil {
		t.Fatal(err)
	}
	procs := []ProcInfo{
		proc(101, 100, "cmd.exe", withStart(legalChild)),
		proc(102, 101, "python.exe", withStart(grand)),
	}
	plan, err := PlanForceKill(&loaded, procs, nil, 0, testWrapperPID)
	if !errors.Is(err, ErrProcessIdentityUnknown) {
		t.Fatalf("同秒截断的合法孤儿无法证明先后，应 fail-closed 未知；got err=%v targets=%v", err, plan.Targets)
	}
	if len(plan.Targets) != 0 {
		t.Fatalf("归属不明时不得进入终止目标：%v", plan.Targets)
	}
}
