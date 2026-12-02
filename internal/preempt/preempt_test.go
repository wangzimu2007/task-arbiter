package preempt

import (
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// fixture 是一个「持有者正在跑、资源是 gpu」的最小状态。
type fixture struct {
	st        *core.State
	holder    *core.Task
	lease     *core.Lease
	requester *core.Task
	now       time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	holder := core.Task{
		ID: "task-holder", Title: "低优先持有者", Kind: "image", Priority: "P3",
		Resources: map[string]int{"gpu": 1}, DurationMin: 30,
		Status: core.TaskRunning, CreatedAt: core.TimeOf(now.Add(-time.Minute)),
	}
	requester := core.Task{
		ID: "task-req", Title: "高优先请求者", Kind: "image", Priority: "P0",
		Resources: map[string]int{"gpu": 1}, DurationMin: 30,
		Status: core.TaskApproved, CreatedAt: core.TimeOf(now),
	}
	lease := core.Lease{
		ID: "lease-1", TaskID: holder.ID, Title: holder.Title,
		Resources: map[string]int{"gpu": 1},
		StartedAt: core.TimeOf(now.Add(-time.Minute)),
		ExpiresAt: core.TimeOf(now.Add(30 * time.Minute)),
	}
	holder.LeaseID = lease.ID
	st := &core.State{
		Resources: map[string]core.Resource{"gpu": {Capacity: 1}},
		Tasks:     []core.Task{holder, requester},
		Leases:    []core.Lease{lease},
	}
	return &fixture{
		st: st, holder: &st.Tasks[0], requester: &st.Tasks[1],
		lease: &st.Leases[0], now: now,
	}
}

func TestRequestYieldGraceAndDebounce(t *testing.T) {
	f := newFixture(t)
	cfg := DefaultConfig()

	if !RequestYield(f.lease, *f.requester, f.now, cfg) {
		t.Fatalf("第一次请求应新建让路请求")
	}
	if f.lease.YieldRequested == nil || f.lease.YieldRequested.Deadline == nil {
		t.Fatalf("让路请求必须带宽限期截止时间：%+v", f.lease.YieldRequested)
	}
	if f.lease.YieldRequested.By != f.requester.ID || f.lease.YieldRequested.ByTitle != f.requester.Title {
		t.Fatalf("请求方信息不对：%+v", f.lease.YieldRequested)
	}
	if got, want := YieldRemaining(f.lease, f.now), DefaultYieldGraceSeconds; got != want {
		t.Fatalf("宽限剩余应为 %d 秒，got %d", want, got)
	}
	firstDeadline := f.lease.YieldRequested.Deadline.Std()

	// 防抖：已有请求不再刷新截止时间（否则请求方每次重试都把宽限期往后推）。
	later := f.now.Add(30 * time.Second)
	if RequestYield(f.lease, *f.requester, later, cfg) {
		t.Fatalf("已有让路请求时不应当成新请求")
	}
	if !f.lease.YieldRequested.Deadline.Std().Equal(firstDeadline) {
		t.Fatalf("重复请求不能刷新宽限期截止时间")
	}
	if got, want := YieldRemaining(f.lease, later), DefaultYieldGraceSeconds-30; got != want {
		t.Fatalf("30 秒后剩余应为 %d 秒，got %d", want, got)
	}
	if YieldExpired(f.lease, later) {
		t.Fatalf("宽限期内不应算超时")
	}
	if !YieldExpired(f.lease, f.now.Add(time.Duration(DefaultYieldGraceSeconds+1)*time.Second)) {
		t.Fatalf("超过宽限期应算超时")
	}
	// 没有截止时间的老数据不算超时。
	legacy := &core.Lease{YieldRequested: &core.YieldRequest{}}
	if YieldExpired(legacy, f.now) || YieldRemaining(legacy, f.now) != 0 {
		t.Fatalf("没有截止时间的老数据按无宽限期处理")
	}
}

func TestSweepLeaseTimeoutMarksManual(t *testing.T) {
	f := newFixture(t)
	cfg := DefaultConfig()
	RequestYield(f.lease, *f.requester, f.now, cfg)

	// 宽限期内：不标记。
	if events, changed := Sweep(f.st, f.now.Add(30*time.Second)); changed || len(events) != 0 {
		t.Fatalf("宽限期内不应有状态变化：%v %v", changed, events)
	}

	after := f.now.Add(time.Duration(DefaultYieldGraceSeconds+1) * time.Second)
	events, changed := Sweep(f.st, after)
	if !changed || len(events) != 1 || events[0].Kind != KindYieldTimeout {
		t.Fatalf("超时应产生一条 task_yield_timeout 事件，got changed=%v events=%+v", changed, events)
	}
	if !f.lease.YieldRequested.TimedOut {
		t.Fatalf("租约的让路请求应标 timedOut")
	}
	if !f.holder.NeedsManual || f.holder.ManualReason == "" {
		t.Fatalf("持有者应标需人工处理并带原因：%+v", f.holder)
	}
	if core.IsYieldable(f.holder) {
		t.Fatalf("需人工处理的任务不应再让路")
	}

	// 幂等：同一超时不重复产生事件。
	if events, changed := Sweep(f.st, after.Add(time.Minute)); changed || len(events) != 0 {
		t.Fatalf("已超时的让路请求不应重复产生事件：%v %v", changed, events)
	}
}

func TestEnterPreemptedSnapshotAndAutoRequeue(t *testing.T) {
	f := newFixture(t)
	cfg := DefaultConfig()
	RequestYield(f.lease, *f.requester, f.now, cfg)

	snap, events := EnterPreempted(f.st, f.holder, f.lease, f.now, cfg)
	if snap == nil {
		t.Fatalf("应生成中断快照")
	}
	// 快照至少记录：task id / lease / yield request / 资源 / 时间点（验收要求）。
	if snap.TaskID != f.holder.ID || snap.LeaseID != "lease-1" || snap.StatusBefore != core.TaskRunning {
		t.Fatalf("快照关键字段不对：%+v", snap)
	}
	if snap.YieldRequested == nil || snap.YieldRequested.By != f.requester.ID {
		t.Fatalf("快照应记录让路请求：%+v", snap.YieldRequested)
	}
	if len(snap.Resources) != 1 || snap.Resources["gpu"] != 1 {
		t.Fatalf("快照应记录资源：%+v", snap.Resources)
	}
	if !snap.At.Std().Equal(f.now) {
		t.Fatalf("快照时间点应为进入 preempted 的时刻：%v", snap.At)
	}
	wantRequeue := f.now.Add(DefaultRequeueDelaySeconds * time.Second)
	if !snap.RequeueAt.Std().Equal(wantRequeue) {
		t.Fatalf("首次让路应按基础冷却重排队：want %v got %v", wantRequeue, snap.RequeueAt)
	}
	if f.holder.Status != core.TaskPreempted || f.holder.LeaseID != "" || f.holder.PreemptCount != 1 {
		t.Fatalf("任务应进入 preempted 并计数：%+v", f.holder)
	}
	if f.holder.PreemptReason == "" || f.holder.PreemptedAt == nil {
		t.Fatalf("任务应带让路原因/时间")
	}
	if len(events) != 1 || events[0].Kind != KindPreempted {
		t.Fatalf("应产生 task_preempted 事件：%+v", events)
	}
	if got := RequeueRemaining(f.holder, f.now); got != DefaultRequeueDelaySeconds {
		t.Fatalf("冷却剩余应为基础冷却，got %d", got)
	}

	// 冷却未到：不自动重排队。
	if events, changed := SweepTasks(f.st, f.now.Add(60*time.Second)); changed || len(events) != 0 {
		t.Fatalf("冷却未到不应重排队：%v %v", changed, events)
	}

	// 冷却到期：自动回到 approved，并记录恢复时间/方式。
	due := f.now.Add(time.Duration(DefaultRequeueDelaySeconds+1) * time.Second)
	events, changed := SweepTasks(f.st, due)
	if !changed || len(events) != 1 || events[0].Kind != KindRequeued {
		t.Fatalf("冷却到期应产生 task_requeued 事件：%v %+v", changed, events)
	}
	if f.holder.Status != core.TaskApproved {
		t.Fatalf("冷却到期应自动重排队（approved），got %s", f.holder.Status)
	}
	if f.holder.Interrupt == nil || f.holder.Interrupt.RecoveredAt == nil {
		t.Fatalf("恢复后快照应带 recoveredAt")
	}
	if f.holder.Interrupt.RequeueReason != RequeueReasonAuto {
		t.Fatalf("恢复方式应为 auto，got %q", f.holder.Interrupt.RequeueReason)
	}
	if RequeueRemaining(f.holder, due) != 0 {
		t.Fatalf("恢复后不应再有剩余冷却")
	}
}

func TestEnterPreemptedIsIdempotent(t *testing.T) {
	f := newFixture(t)
	cfg := DefaultConfig()
	RequestYield(f.lease, *f.requester, f.now, cfg)
	if _, _ = EnterPreempted(f.st, f.holder, f.lease, f.now, cfg); f.holder.PreemptCount != 1 {
		t.Fatalf("首次让路计数应为 1")
	}
	// 重复上报（例如 release 与 yield ack 各来一次）：不重复计数、不刷新快照。
	snap2, events := EnterPreempted(f.st, f.holder, f.lease, f.now.Add(10*time.Second), cfg)
	if snap2 == nil || len(events) != 0 {
		t.Fatalf("重复上报应幂等：snap=%v events=%v", snap2, events)
	}
	if f.holder.PreemptCount != 1 {
		t.Fatalf("重复上报不应重复计数：%d", f.holder.PreemptCount)
	}
}

func TestPreemptLoopGuardNeedsManual(t *testing.T) {
	f := newFixture(t)
	cfg := DefaultConfig()

	// 第 1、2 次让路：自动重排队。
	for i := 1; i <= 2; i++ {
		f.holder.Status = core.TaskRunning
		f.holder.LeaseID = "lease-" + string(rune('0'+i))
		f.lease.YieldRequested = nil
		RequestYield(f.lease, *f.requester, f.now, cfg)
		snap, _ := EnterPreempted(f.st, f.holder, f.lease, f.now, cfg)
		if f.holder.NeedsManual {
			t.Fatalf("第 %d 次让路不该转人工", i)
		}
		// 冷却到期 → 自动重排队，进入下一轮。
		SweepTasks(f.st, snap.RequeueAt.Std().Add(time.Second))
		if f.holder.Status != core.TaskApproved {
			t.Fatalf("第 %d 次让路后应自动重排队，got %s", i, f.holder.Status)
		}
	}

	// 第 3 次（达到 MaxPreemptsBeforeManual）：停止自动重排队、转人工。
	f.holder.Status = core.TaskRunning
	f.holder.LeaseID = "lease-3"
	f.lease.YieldRequested = nil
	RequestYield(f.lease, *f.requester, f.now, cfg)
	_, events := EnterPreempted(f.st, f.holder, f.lease, f.now, cfg)
	if f.holder.PreemptCount != DefaultConfig().MaxPreempts {
		t.Fatalf("应累计到上限次数，got %d", f.holder.PreemptCount)
	}
	if !f.holder.NeedsManual || f.holder.ManualReason == "" {
		t.Fatalf("超过让路上限应转人工：%+v", f.holder)
	}
	if len(events) < 2 || events[len(events)-1].Kind != KindNeedsManual {
		t.Fatalf("应产生 task_preempt_needs_manual 事件：%+v", events)
	}
	// 需人工后不再自动重排队（即使过了很久）。
	if events, changed := SweepTasks(f.st, f.now.Add(24*time.Hour)); changed || len(events) != 0 {
		t.Fatalf("需人工的任务不应被自动重排队：%v %+v", changed, events)
	}
	if f.holder.Status != core.TaskPreempted {
		t.Fatalf("需人工时状态应停在 preempted，got %s", f.holder.Status)
	}
	if core.IsYieldable(f.holder) {
		t.Fatalf("需人工处理的任务不应再被要求让路")
	}

	// 人工 resume：清计数/清需人工、立即回到 approved。
	resumed, resumeEvents, ok := Resume(f.st, f.holder.ID, f.now.Add(25*time.Hour))
	if !ok || resumed == nil {
		t.Fatalf("人工恢复应成功")
	}
	if resumed.Status != core.TaskApproved || resumed.NeedsManual || resumed.PreemptCount != 0 {
		t.Fatalf("人工恢复应回到可排队状态并清计数：%+v", resumed)
	}
	if resumed.Interrupt == nil || resumed.Interrupt.RequeueReason != RequeueReasonManual {
		t.Fatalf("人工恢复应在快照里记 manual")
	}
	if len(resumeEvents) != 1 || resumeEvents[0].Kind != KindResumed {
		t.Fatalf("应产生 task_resumed 事件：%+v", resumeEvents)
	}
}

func TestRequeueDelayBackoffAndCap(t *testing.T) {
	cfg := DefaultConfig()
	base := time.Duration(DefaultRequeueDelaySeconds) * time.Second
	cases := []struct {
		count int
		want  time.Duration
	}{
		{0, base}, // 非法计数按第一次算
		{1, base},
		{2, 2 * base},
		{3, 4 * base},
		{4, time.Duration(MaxRequeueDelaySeconds) * time.Second}, // 8×基础冷却超过上限，封顶
		{9, time.Duration(MaxRequeueDelaySeconds) * time.Second},
	}
	for _, c := range cases {
		if got := RequeueDelay(c.count, cfg); got != c.want {
			t.Errorf("count=%d: got %v want %v", c.count, got, c.want)
		}
	}
	// 零值 Config 自动补默认值，不会出现 0 秒宽限/冷却。
	zero := Config{}
	if got := RequeueDelay(1, zero); got != base {
		t.Fatalf("零值 Config 应回落默认冷却，got %v", got)
	}
}

func TestResumeRejectsNonPreempted(t *testing.T) {
	f := newFixture(t)
	if _, _, ok := Resume(f.st, f.holder.ID, f.now); ok {
		t.Fatalf("running 任务不能被 resume")
	}
	if _, _, ok := Resume(f.st, "task-nope", f.now); ok {
		t.Fatalf("不存在的任务不能被 resume")
	}
}

// TestSweepDirtyPreemptedRecovers 防止脏数据（preempted 但没有快照）把任务永久卡死。
func TestSweepDirtyPreemptedRecovers(t *testing.T) {
	f := newFixture(t)
	f.holder.Status = core.TaskPreempted
	f.holder.Interrupt = nil
	if events, changed := SweepTasks(f.st, f.now); !changed || f.holder.Status != core.TaskApproved {
		t.Fatalf("没有快照的 preempted 应保守恢复：changed=%v events=%v status=%s", changed, events, f.holder.Status)
	}
}

// TestOrphanYieldRequestIsCleared：请求方被删/已完成时，遗留让路请求不能把持有者标成人工。
func TestOrphanYieldRequestIsCleared(t *testing.T) {
	f := newFixture(t)
	if !RequestYield(f.lease, *f.requester, f.now, DefaultConfig()) {
		t.Fatalf("应建立让路请求")
	}
	// 模拟请求方放弃/被删：只留租约上的 yieldRequested。
	f.st.Tasks = f.st.Tasks[:1]
	// 即使还没到宽限期，也应立即清掉死请求（不能等过期才清）。
	events, changed := SweepLeases(f.st, f.now.Add(30*time.Second))
	if !changed {
		t.Fatalf("清掉孤儿请求应报告状态变化")
	}
	if len(events) != 0 {
		t.Fatalf("孤儿请求不应产生超时事件：%+v", events)
	}
	if f.lease.YieldRequested != nil {
		t.Fatalf("孤儿请求应被清掉：%+v", f.lease.YieldRequested)
	}
	if f.holder.NeedsManual {
		t.Fatalf("孤儿请求不应把持有者标成 needsManual")
	}
}

// TestRuleYieldRequestLifecycle（T24）：规则发起的让路请求只在规则「存在且启用」时有效。
//
// 规则不是任务（没有 task 记录），判定改读 core.State.Rules：规则被停用或删除后，
// 遗留的 yieldRequested 必须立即失效 —— 否则规则关掉了，持有者仍会被要求让路、
// 甚至被标成 needsManual（P2 review 指出过的永久有效问题）。
func TestRuleYieldRequestLifecycle(t *testing.T) {
	f := newFixture(t)
	rule := core.Rule{
		ID: "rule-yield", Name: "让路规则", Enabled: true,
		Trigger: core.RuleTrigger{Kind: core.RuleTriggerEvent, Event: core.RuleEventAcquire},
		Action:  core.RuleAction{Kind: core.RuleActionYield},
	}
	f.st.Rules = []core.Rule{rule}
	ruleRequester := core.Task{ID: RequesterRulePrefix + rule.ID, Title: rule.Name}

	// 1) 规则存在且启用 → 请求有效，sweep 不会清掉
	if !RequestYield(f.lease, ruleRequester, f.now, DefaultConfig()) {
		t.Fatalf("规则应能建立让路请求")
	}
	if !YieldRequesterLive(f.st, f.lease) {
		t.Fatalf("规则存在且启用时让路请求应有效")
	}
	if _, changed := SweepLeases(f.st, f.now.Add(10*time.Second)); changed {
		t.Fatalf("有效规则的让路请求不应被清掉")
	}
	if f.lease.YieldRequested == nil {
		t.Fatalf("有效规则的让路请求被误清")
	}

	// 2) 停用规则 → 请求失效；sweep 立即清掉，且不产生超时事件/needsManual
	f.st.Rules[0].Enabled = false
	if YieldRequesterLive(f.st, f.lease) {
		t.Fatalf("规则停用后让路请求应失效")
	}
	events, changed := SweepLeases(f.st, f.now.Add(20*time.Second))
	if !changed {
		t.Fatalf("停用规则的遗留请求应报告状态变化")
	}
	if len(events) != 0 {
		t.Fatalf("清理失效请求不应产生超时事件：%+v", events)
	}
	if f.lease.YieldRequested != nil {
		t.Fatalf("停用规则后遗留请求应被清掉：%+v", f.lease.YieldRequested)
	}
	if f.holder.NeedsManual {
		t.Fatalf("规则停用不应把持有者标成 needsManual")
	}

	// 3) 删除规则 → 同样失效
	f.st.Rules[0].Enabled = true
	if !RequestYield(f.lease, ruleRequester, f.now, DefaultConfig()) {
		t.Fatalf("规则重新启用后应能再次建立请求")
	}
	f.st.Rules = nil
	if YieldRequesterLive(f.st, f.lease) {
		t.Fatalf("规则删除后让路请求应失效")
	}
	if _, changed := SweepLeases(f.st, f.now.Add(30*time.Second)); !changed {
		t.Fatalf("删除规则的遗留请求应被清掉")
	}
	if f.lease.YieldRequested != nil {
		t.Fatalf("删除规则后遗留请求应被清掉")
	}

	// 4) 边界：指向不存在规则的请求 / nil state 一律按 stale（保守清理）
	f.st.Rules = nil
	if !RequestYield(f.lease, core.Task{ID: RequesterRulePrefix + "rule-nope"}, f.now, DefaultConfig()) {
		t.Fatalf("应能建立指向不存在规则的请求（用于测试 stale）")
	}
	if YieldRequesterLive(f.st, f.lease) {
		t.Fatalf("指向不存在规则的请求应视为 stale")
	}
	if YieldRequesterLive(nil, f.lease) {
		t.Fatalf("nil state 应视为 stale")
	}
}

// TestResumeClearsManualOnRunning：运行中被标 needsManual 必须有解除路径。
func TestResumeClearsManualOnRunning(t *testing.T) {
	f := newFixture(t)
	f.holder.Status = core.TaskRunning
	f.holder.NeedsManual = true
	f.holder.ManualReason = "让路超时"
	resumed, events, ok := Resume(f.st, f.holder.ID, f.now)
	if !ok || resumed == nil {
		t.Fatalf("running + needsManual 应允许人工清除标记")
	}
	if resumed.Status != core.TaskRunning || resumed.NeedsManual || resumed.ManualReason != "" {
		t.Fatalf("只应清标记，不应改任务状态：%+v", resumed)
	}
	if len(events) != 1 || events[0].Kind != KindResumed || events[0].Detail["mode"] != "clear_manual" {
		t.Fatalf("应记录 clear_manual 恢复事件：%+v", events)
	}
}

// TestYieldRemainingRoundsUp：最后一个不到 1s 的窗口也应返回 1，不能退回 graceSec。
func TestYieldRemainingRoundsUp(t *testing.T) {
	f := newFixture(t)
	if !RequestYield(f.lease, *f.requester, f.now, Config{YieldGrace: 500 * time.Millisecond}) {
		t.Fatalf("应建立让路请求")
	}
	if got := YieldRemaining(f.lease, f.now); got != 1 {
		t.Fatalf("不足 1s 的剩余应向上取整为 1，got %d", got)
	}
}
