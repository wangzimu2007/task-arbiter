package preempt

import (
	"errors"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// ---------- T22 抢占阶段 2：进程树归属校验 / 强杀计划的纯函数测试 ----------
//
// 全部用假进程快照，不枚举、更不终止任何真实进程。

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
		proc(100, 1, "powershell.exe", withStart(rootStart)),
		proc(101, 100, "cmd.exe", withStart(rootStart.Add(time.Second))),
		proc(102, 101, "python.exe", withStart(rootStart.Add(2*time.Second))),
	}
	// 上报只列了 101；102 是通过父 PID 重建出来的活孙进程，同样属于本租约。
	report := mkReport(100, reported, rootStart,
		core.ProcessRef{PID: 101, Name: "cmd.exe", StartedAt: tptr(rootStart.Add(time.Second))})
	plan, err := PlanForceKill(report, procs, nil, 9999, 0)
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
	reused := []ProcInfo{proc(100, 1, "powershell.exe", withStart(rootStart.Add(time.Hour)))}
	if _, err := PlanForceKill(report, reused, nil, 0, 0); !errors.Is(err, ErrRootNotOwned) {
		t.Fatalf("启动时间不符应拒绝，got %v", err)
	}

	// 2) 上报不带启动时间，实测启动时间晚于上报时间 → 说明是上报后新建的进程。
	report2 := mkReport(100, reported, rootStart)
	report2.Root.StartedAt = nil
	newer := []ProcInfo{proc(100, 1, "powershell.exe", withStart(reported.Add(10*time.Minute)))}
	if _, err := PlanForceKill(report2, newer, nil, 0, 0); !errors.Is(err, ErrRootNotOwned) {
		t.Fatalf("实测启动晚于上报应拒绝，got %v", err)
	}

	// 3) 读不到启动时间 → 无法排除 PID 复用，拒绝。
	unknown := []ProcInfo{proc(100, 1, "powershell.exe")}
	if _, err := PlanForceKill(report, unknown, nil, 0, 0); !errors.Is(err, ErrRootNotOwned) {
		t.Fatalf("启动时间未知应拒绝，got %v", err)
	}

	// 4) 上报不带启动时间但实测早于上报（正常情况）→ 允许。
	okProcs := []ProcInfo{proc(100, 1, "powershell.exe", withStart(rootStart))}
	if _, err := PlanForceKill(report2, okProcs, nil, 0, 0); err != nil {
		t.Fatalf("实测早于上报应允许：%v", err)
	}
}

// TestPlanForceKillProtected：保护名单/系统关键进程命中 → 整单拒绝，绝不部分执行。
func TestPlanForceKillProtected(t *testing.T) {
	reported := at(t, "2026-12-01T10:00:00")
	rootStart := reported.Add(-5 * time.Minute)
	procs := []ProcInfo{
		proc(100, 1, "powershell.exe", withStart(rootStart)),
		proc(101, 100, "RustDesk.exe", withStart(rootStart.Add(time.Second))),
	}
	report := mkReport(100, reported, rootStart)
	enabled := []core.Protected{{ID: "p1", Name: "RustDesk", Match: "rustdesk", Enabled: true}}
	_, err := PlanForceKill(report, procs, enabled, 0, 0)
	var perr *ProtectedError
	if !errors.As(err, &perr) {
		t.Fatalf("命中保护名单应返回 ProtectedError，got %v", err)
	}
	if len(perr.Procs) != 1 || perr.Procs[0].PID != 101 {
		t.Fatalf("应报告命中的具体进程：%v", perr.Procs)
	}

	// 条目被禁用 → 不算命中。
	disabled := []core.Protected{{ID: "p1", Name: "RustDesk", Match: "rustdesk", Enabled: false}}
	if _, err := PlanForceKill(report, procs, disabled, 0, 0); err != nil {
		t.Fatalf("保护条目禁用时不应拦截：%v", err)
	}

	// 系统关键进程兜底：即使保护名单为空，explorer.exe 也不杀。
	procs[1] = proc(101, 100, "explorer.exe", withStart(rootStart.Add(time.Second)))
	if _, err := PlanForceKill(report, procs, nil, 0, 0); !errors.As(err, &perr) {
		t.Fatalf("系统关键进程应整单拒绝，got %v", err)
	}
}

// TestPlanForceKillNoReport / Invalid / NoLive：无法确认归属或已无进程可杀。
func TestPlanForceKillNoReport(t *testing.T) {
	reported := at(t, "2026-12-01T10:00:00")
	if _, err := PlanForceKill(nil, nil, nil, 0, 0); !errors.Is(err, ErrProcessReportMissing) {
		t.Fatalf("没有上报应拒绝，got %v", err)
	}
	if _, err := PlanForceKill(&core.ProcessReport{Root: core.ProcessRef{PID: 0}}, nil, nil, 0, 0); !errors.Is(err, ErrProcessReportInvalid) {
		t.Fatalf("根 PID 非法应拒绝，got %v", err)
	}
	report := mkReport(100, reported, reported.Add(-time.Minute))
	if _, err := PlanForceKill(report, []ProcInfo{proc(200, 1, "other.exe")}, nil, 0, 0); !errors.Is(err, ErrNoLiveProcess) {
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
	plan, err := PlanForceKill(report, procs, nil, 0, 0)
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
		proc(100, 1, "powershell.exe", withStart(rootStart)),
		// 700 现在是一个不相关的新进程（父进程 1、启动时间在上报之后）。
		proc(700, 1, "something.exe", withStart(reported.Add(time.Hour))),
	}
	plan, err := PlanForceKill(report, procs, nil, 0, 0)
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
		proc(100, 1, "powershell.exe", withStart(rootStart)),
		proc(101, 100, "arbiter.exe", withStart(rootStart.Add(time.Second))),
	}
	report := mkReport(100, reported, rootStart)
	plan, err := PlanForceKill(report, procs, nil, 101, 0)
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

	// 2) 根进程父进程链对不上 wrapper（例如上报了别人的 PID）→ 拒绝。
	orphan := proc(100, 1, "python.exe", withStart(rootStart))
	if _, err := PlanForceKill(report, []ProcInfo{wrapper, orphan}, nil, 0, 4000); !errors.Is(err, ErrRootNotOwned) {
		t.Fatalf("不属于 wrapper 进程树应拒绝：%v", err)
	}

	// 3) 根就是 wrapper 自己（wrapper 直接执行目标）→ 允许。
	selfReport := mkReport(4000, reported, wrapperStart)
	if _, err := PlanForceKill(selfReport, []ProcInfo{wrapper}, nil, 0, 4000); err != nil {
		t.Fatalf("root == holderPid 应允许：%v", err)
	}

	// 4) wrapperPID=0（调用方没上报 pid）→ 不做这条校验，保持旧行为。
	if _, err := PlanForceKill(report, []ProcInfo{wrapper, orphan}, nil, 0, 0); err != nil {
		t.Fatalf("没有 holderPid 时不应被父链校验拦：%v", err)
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
		Tasks:  []core.Task{{ID: "task-h", Title: "被抢占", Status: core.TaskRunning}},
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

// TestMarkForceKillFailed：部分失败标 needsManual、保留租约、不产生 preempted。
func TestMarkForceKillFailed(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	task := &core.Task{ID: "task-h", Title: "杀不动", Status: core.TaskRunning}
	rec := &core.ForceKillRecord{
		Confirmed: true,
		Killed:    []core.KillResult{{PID: 102, Name: "python.exe"}},
		Failed:    []core.KillResult{{PID: 101, Name: "cmd.exe", Error: "Access denied"}},
	}
	events := MarkForceKillFailed(task, rec, now)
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
}
