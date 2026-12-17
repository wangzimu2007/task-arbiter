package schedule

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// fcNow 是 T88 测试的固定时钟：2026-12-02（周三）10:00。
func fcNow() time.Time { return time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local) }

// fcState 返回一个「周一 10:00、gpu 1 槽 / cpu 2 槽、课表默认可用」的固定 state。
func fcState() *core.State {
	return &core.State{
		SchemaVersion: 1,
		Resources:     map[string]core.Resource{"gpu": {Capacity: 1}, "cpu": {Capacity: 2}},
		Settings:      core.Settings{TermStart: "2026-08-24"},
		Timetable:     core.Timetable{TermStart: "2026-08-24", DefaultPolicy: core.PolicyFree},
	}
}

// fcTask 构造一个候选任务（CreatedAt 固定，便于排序确定）。
func fcTask(id, title string, status core.TaskStatus, dur int, res map[string]int) core.Task {
	return core.Task{
		ID: id, Title: title, Status: status, DurationMin: dur, Resources: res,
		CreatedAt: core.TimeOf(fcNow().Add(-time.Hour)),
	}
}

// findProjected 按任务 id 找推演结果。
func findProjected(t *testing.T, res Forecast, id string) ProjectedTask {
	t.Helper()
	for _, p := range res.Projected {
		if p.TaskID == id {
			return p
		}
	}
	t.Fatalf("projected 里没有 %s：%+v", id, res.Projected)
	return ProjectedTask{}
}

// findFixed 按 kind + sourceId 找固定层条目。
func findFixed(res Forecast, kind, sourceID string) (FixedEntry, bool) {
	for _, f := range res.Fixed {
		if f.Kind == kind && f.SourceID == sourceID {
			return f, true
		}
	}
	return FixedEntry{}, false
}

// hasCode 判断原因码列表里是否包含 code。
func hasCode(codes []string, code string) bool {
	for _, c := range codes {
		if c == code {
			return true
		}
	}
	return false
}

// 规则时间触发进 fixed[]：At 跨天、EveryMin 当天；探针/停用规则不出现。
func TestForecastRulesNextFire(t *testing.T) {
	now := fcNow() // 12-02 周三 10:00
	st := fcState()
	st.Rules = []core.Rule{
		{ID: "r1", Name: "每日检查", Enabled: true, Trigger: core.RuleTrigger{Kind: core.RuleTriggerTime, At: "09:30"}},
		{ID: "r2", Name: "每 15 分钟", Enabled: true, Trigger: core.RuleTrigger{Kind: core.RuleTriggerTime, EveryMin: 15}},
		{ID: "r3", Name: "探针规则", Enabled: true, Trigger: core.RuleTrigger{Kind: core.RuleTriggerProbe, Probe: "vramFreeGB"}},
		{ID: "r4", Name: "停用规则", Enabled: false, Trigger: core.RuleTrigger{Kind: core.RuleTriggerTime, At: "11:00"}},
	}
	res := BuildForecast(st, core.ProbeResult{}, nil, now, 2)

	r1, ok := findFixed(res, FixedKindRule, "r1")
	if !ok {
		t.Fatalf("缺 r1 的规则触发：%+v", res.Fixed)
	}
	wantR1 := time.Date(2026, 12, 3, 9, 30, 0, 0, time.Local) // 今天 09:30 已过 → 明天
	if !r1.Start.Std().Equal(wantR1) {
		t.Fatalf("r1 下次触发应为 %v，实际 %v", wantR1, r1.Start.Std())
	}
	if r1.Confidence != "exact" || r1.Editable {
		t.Fatalf("规则触发应 exact 且不可直接编辑：%+v", r1)
	}
	r2, ok := findFixed(res, FixedKindRule, "r2")
	if !ok || !r2.Start.Std().Equal(time.Date(2026, 12, 2, 10, 15, 0, 0, time.Local)) {
		t.Fatalf("r2（everyMin=15）下次触发应 10:15：%+v", r2)
	}
	if _, ok := findFixed(res, FixedKindRule, "r3"); ok {
		t.Fatalf("探针规则没有精确触发时刻，不应出现在 fixed：%+v", res.Fixed)
	}
	if _, ok := findFixed(res, FixedKindRule, "r4"); ok {
		t.Fatalf("停用规则不应出现：%+v", res.Fixed)
	}
}

// 保留段 + 上课段内不排任务：估算起点跳到两者结束之后，并给出 window_wait。
func TestForecastReservedAndClassWindowWait(t *testing.T) {
	now := fcNow()
	st := fcState()
	st.Reserved = []core.Window{{ID: "rw", Title: "保留", Days: []int{3}, Start: "10:00", End: "12:00", Enabled: true}}
	st.Timetable.Blocks = []core.Block{{ID: "c1", Label: "高数", Days: []int{3}, Start: "12:00", End: "13:00", Policy: core.PolicyBusy}}
	st.Tasks = []core.Task{fcTask("t1", "写报告", core.TaskApproved, 30, nil)}

	res := BuildForecast(st, core.ProbeResult{}, nil, now, 2)
	p := findProjected(t, res, "t1")
	if p.EstimatedStart == nil {
		t.Fatalf("该任务应能排上（只是要等窗口）：%+v", p)
	}
	want := time.Date(2026, 12, 2, 13, 0, 0, 0, time.Local) // 保留到 12:00，上课 12–13，之后才可用
	if !p.EstimatedStart.Std().Equal(want) {
		t.Fatalf("应 13:00 开始，实际 %v（blockedBy=%v reasons=%v）", p.EstimatedStart.Std(), p.BlockedBy, p.Reasons)
	}
	if !hasCode(p.BlockedBy, BlockReasonWindowWait) {
		t.Fatalf("应带 window_wait：%v", p.BlockedBy)
	}
	if len(res.Windows) == 0 {
		t.Fatalf("windows 不该为空")
	}
	var hasReserved, hasClass bool
	for _, w := range res.Windows {
		if w.Type == WindowTypeReserved && w.Title == "保留" {
			hasReserved = true
		}
		if w.Type == WindowTypeClass && w.Title == "高数" {
			hasClass = true
		}
	}
	if !hasReserved || !hasClass {
		t.Fatalf("windows 应含 reserved/class：%+v", res.Windows)
	}
}

// 优先级顺序：P0 先占 GPU 槽位，P2 等待（estimatedStart = P0 的 estimatedEnd）。
func TestForecastPriorityOrder(t *testing.T) {
	now := fcNow()
	st := fcState()
	st.Tasks = []core.Task{
		{
			ID: "low", Title: "低优先级", Status: core.TaskApproved, Priority: "P2", DurationMin: 30,
			Resources: map[string]int{"gpu": 1}, CreatedAt: core.TimeOf(now.Add(-2 * time.Hour)),
		},
		{
			ID: "high", Title: "高优先级", Status: core.TaskApproved, Priority: "P0", DurationMin: 30,
			Resources: map[string]int{"gpu": 1}, CreatedAt: core.TimeOf(now.Add(-1 * time.Hour)),
		},
	}
	res := BuildForecast(st, core.ProbeResult{}, nil, now, 1)
	if len(res.Projected) != 2 {
		t.Fatalf("应有 2 条推演：%+v", res.Projected)
	}
	high := findProjected(t, res, "high")
	low := findProjected(t, res, "low")
	if high.Tier != "P0" || low.Tier != "P2" {
		t.Fatalf("生效档位不对：high=%s low=%s", high.Tier, low.Tier)
	}
	if high.EstimatedStart == nil || low.EstimatedStart == nil {
		t.Fatalf("两条都应排上：%+v / %+v", high, low)
	}
	if res.Projected[0].TaskID != "high" {
		t.Fatalf("高优先级应排前面：%+v", res.Projected)
	}
	if !low.EstimatedStart.Std().Equal(high.EstimatedEnd.Std()) {
		t.Fatalf("低优先级应等 P0 结束：low=%v highEnd=%v", low.EstimatedStart.Std(), high.EstimatedEnd.Std())
	}
	if !hasCode(low.BlockedBy, BlockReasonResourceConflict) {
		t.Fatalf("低优先级应带 resource_conflict：%v", low.BlockedBy)
	}
}

// DAG 链式顺序：A → B → C，前驱完成时间就是后继最早起点。
func TestForecastDependencyChain(t *testing.T) {
	now := fcNow()
	st := fcState()
	st.Tasks = []core.Task{
		fcTask("a", "A", core.TaskApproved, 20, nil),
		fcTask("b", "B", core.TaskApproved, 20, nil),
		fcTask("c", "C", core.TaskApproved, 20, nil),
	}
	st.Tasks[1].DependsOn = []string{"a"}
	st.Tasks[2].DependsOn = []string{"b"}

	res := BuildForecast(st, core.ProbeResult{}, nil, now, 1)
	a := findProjected(t, res, "a")
	b := findProjected(t, res, "b")
	c := findProjected(t, res, "c")
	if a.EstimatedEnd == nil || b.EstimatedStart == nil || c.EstimatedStart == nil {
		t.Fatalf("链上任务都应排上：%+v", res.Projected)
	}
	if !b.EstimatedStart.Std().Equal(a.EstimatedEnd.Std()) {
		t.Fatalf("B 应紧接 A 结束：A end=%v B start=%v", a.EstimatedEnd.Std(), b.EstimatedStart.Std())
	}
	if !c.EstimatedStart.Std().Equal(b.EstimatedEnd.Std()) {
		t.Fatalf("C 应紧接 B 结束：B end=%v C start=%v", b.EstimatedEnd.Std(), c.EstimatedStart.Std())
	}
	// 依赖原因要能解释（不是把它当成资源冲突）。
	if len(b.Reasons) == 0 {
		t.Fatalf("B 应带依赖说明：%+v", b)
	}
}

// 依赖未完成（失败 / 缺失）→ dependency_blocked，不给预计起止。
func TestForecastDependencyBlocked(t *testing.T) {
	now := fcNow()
	st := fcState()
	st.Tasks = []core.Task{
		{ID: "failed", Title: "失败任务", Status: core.TaskFailed, CreatedAt: core.TimeOf(now.Add(-time.Hour))},
		fcTask("b", "B", core.TaskApproved, 10, nil),
		fcTask("c", "C", core.TaskApproved, 10, nil),
	}
	st.Tasks[1].DependsOn = []string{"failed"}
	st.Tasks[2].DependsOn = []string{"nope"}

	res := BuildForecast(st, core.ProbeResult{}, nil, now, 1)
	for _, id := range []string{"b", "c"} {
		p := findProjected(t, res, id)
		if p.EstimatedStart != nil {
			t.Fatalf("%s 不应排上：%+v", id, p)
		}
		if !hasCode(p.BlockedBy, BlockReasonDependencyBlocked) {
			t.Fatalf("%s 应带 dependency_blocked：%v", id, p.BlockedBy)
		}
	}
}

// 已有租约只能用发租时的标记；候选用声明时长，历史估时只决定占用多久。
func TestR1_03_ForecastCPUSlots(t *testing.T) {
	now := fcNow()
	for _, tc := range []struct {
		name     string
		minutes  int
		exempt   bool
		mixed    string
		gpuHeld  bool
		limit    int
		history  float64
		wantWait int
	}{
		{name: "short_under_full_cpu", minutes: 15},
		{name: "old_lease_still_charged", minutes: 16, wantWait: 30},
		{name: "active_exemption", minutes: 16, exempt: true},
		{name: "exempt_still_counts_for_limit", minutes: 15, exempt: true, limit: 1, wantWait: 30},
		{name: "foreground_charged", minutes: 15, mixed: "foreground", wantWait: 30},
		{name: "gpu_free", minutes: 15, mixed: "gpu"},
		{name: "gpu_busy", minutes: 15, mixed: "gpu", exempt: true, gpuHeld: true, wantWait: 30},
		{name: "declared_short_estimated_long", minutes: 15, history: 25},
		{name: "declared_long_estimated_short", minutes: 16, history: 5, wantWait: 30},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := fcState()
			st.Resources["cpu"] = core.Resource{Capacity: 1}
			st.Resources["foreground"] = core.Resource{Capacity: 1}
			st.Settings.MaxConcurrentTasks = tc.limit
			held, requested := map[string]int{"cpu": 1}, map[string]int{"cpu": 1}
			if tc.mixed != "" {
				requested[tc.mixed] = 1
			}
			if tc.gpuHeld {
				held["gpu"] = 1
			}
			st.Leases = []core.Lease{{ID: "active", TaskID: "old", Resources: held, CPUSlotExempt: tc.exempt,
				StartedAt: core.TimeOf(now.Add(-time.Minute)), ExpiresAt: core.TimeOf(now.Add(30 * time.Minute))}}
			st.Tasks = []core.Task{fcTask("next", "next", core.TaskApproved, tc.minutes, requested)}
			var stats map[string]Stat
			if tc.history > 0 {
				stats = map[string]Stat{"next": {Samples: 3, MaxMin: tc.history}}
			}
			p := findProjected(t, BuildForecast(st, core.ProbeResult{}, stats, now, 1), "next")
			want := now.Add(time.Duration(tc.wantWait) * time.Minute)
			if p.EstimatedStart == nil || !p.EstimatedStart.Std().Equal(want) ||
				hasCode(p.BlockedBy, BlockReasonResourceConflict) != (tc.wantWait > 0) {
				t.Fatalf("want start %v, got %v (%v)", want, p.EstimatedStart, p.BlockedBy)
			}
			if tc.history > 0 && p.DurationMin != EstimateMinutes(tc.history) {
				t.Fatalf("history not applied: %d", p.DurationMin)
			}
			if held["cpu"] != 1 || requested["cpu"] != 1 {
				t.Fatal("forecast changed CPU declarations")
			}
		})
	}
}

// 一个候选排入后，后续任务看到的槽位占用也必须遵守同一规则。
func TestR1_03_ForecastProjectedLease(t *testing.T) {
	now := fcNow()
	for _, tc := range []struct {
		name     string
		first    int
		kind     string
		limit    int
		wantWait int
	}{
		{"short_then_long", 15, "file", 0, 0},
		{"long_then_long", 16, "file", 0, 16},
		{"short_still_counts_for_limit", 15, "file", 1, 15},
		{"signin_is_not_light_cpu", 15, "signin", 0, 15},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := fcState()
			st.Resources["cpu"] = core.Resource{Capacity: 1}
			st.Settings.MaxConcurrentTasks = tc.limit
			first := fcTask("first", "first", core.TaskApproved, tc.first, map[string]int{"cpu": 1})
			second := fcTask("second", "second", core.TaskApproved, 30, map[string]int{"cpu": 1})
			first.Priority, first.Kind, second.Priority = "P0", tc.kind, "P2"
			st.Tasks = []core.Task{first, second}
			f := BuildForecast(st, core.ProbeResult{}, nil, now, 1)
			a, b := findProjected(t, f, "first"), findProjected(t, f, "second")
			if f.Projected[0].TaskID != "first" || a.EstimatedStart == nil || !a.EstimatedStart.Std().Equal(now) {
				t.Fatal("first task did not start first")
			}
			want := now.Add(time.Duration(tc.wantWait) * time.Minute)
			if b.EstimatedStart == nil || !b.EstimatedStart.Std().Equal(want) ||
				hasCode(b.BlockedBy, BlockReasonResourceConflict) != (tc.wantWait > 0) {
				t.Fatalf("want second start %v, got %v (%v)", want, b.EstimatedStart, b.BlockedBy)
			}
		})
	}
}

// 资源争用：GPU 槽位满 → 后一个等待；容量为 0 → 直接资源阻塞。
func TestForecastResourceContention(t *testing.T) {
	now := fcNow()
	st := fcState()
	st.Tasks = []core.Task{
		fcTask("g1", "GPU-1", core.TaskApproved, 45, map[string]int{"gpu": 1}),
		fcTask("g2", "GPU-2", core.TaskApproved, 45, map[string]int{"gpu": 1}),
	}
	res := BuildForecast(st, core.ProbeResult{}, nil, now, 1)
	g1 := findProjected(t, res, "g1")
	g2 := findProjected(t, res, "g2")
	if g1.EstimatedStart == nil || g2.EstimatedStart == nil {
		t.Fatalf("两个都应排上（第二个等）：%+v", res.Projected)
	}
	if !g2.EstimatedStart.Std().Equal(g1.EstimatedEnd.Std()) {
		t.Fatalf("第二个应等第一个结束：g1 end=%v g2 start=%v", g1.EstimatedEnd.Std(), g2.EstimatedStart.Std())
	}
	if !hasCode(g2.BlockedBy, BlockReasonResourceConflict) {
		t.Fatalf("第二个应带 resource_conflict：%v", g2.BlockedBy)
	}

	// 容量 0（资源模板里没有 gpu）→ 永远排不上，且 earliestStart 仍是窗口口径。
	st2 := fcState()
	delete(st2.Resources, "gpu")
	st2.Tasks = []core.Task{fcTask("g3", "GPU-3", core.TaskApproved, 30, map[string]int{"gpu": 1})}
	res2 := BuildForecast(st2, core.ProbeResult{}, nil, now, 1)
	g3 := findProjected(t, res2, "g3")
	if g3.EstimatedStart != nil {
		t.Fatalf("容量为 0 不应排上：%+v", g3)
	}
	if !hasCode(g3.BlockedBy, BlockReasonResourceConflict) {
		t.Fatalf("应带 resource_conflict：%v", g3.BlockedBy)
	}
	if g3.EarliestStart == nil {
		t.Fatalf("排不上时也应给纯窗口口径的 earliestStart：%+v", g3)
	}
}

// 历史样本 vs 任务声明 vs 30 分钟兜底：耗时与置信度都要可解释。
func TestForecastDurationBasis(t *testing.T) {
	now := fcNow()
	st := fcState()
	st.Tasks = []core.Task{
		fcTask("a", "A", core.TaskApproved, 10, nil),
		fcTask("b", "B", core.TaskApproved, 25, nil),
		fcTask("c", "C", core.TaskApproved, 0, nil),
		fcTask("d", "D", core.TaskApproved, 0, nil),
	}
	stats := map[string]Stat{
		"a": {Name: "A", Samples: 5, MaxMin: 60, MedianMin: 50},
		"d": {Name: "D", Samples: 1, MaxMin: 40, MedianMin: 40},
	}
	res := BuildForecast(st, core.ProbeResult{}, stats, now, 1)

	a := findProjected(t, res, "a")
	if a.DurationMin != 72 || a.AssumedDuration != DurationSourceHistory || a.Confidence != ConfidenceHigh {
		t.Fatalf("A 应按历史最长×1.2=72、history、high：%+v", a)
	}
	b := findProjected(t, res, "b")
	if b.DurationMin != 25 || b.AssumedDuration != DurationSourceFallback || b.Confidence != ConfidenceMedium {
		t.Fatalf("B 应按声明 25 分钟、fallback、medium：%+v", b)
	}
	c := findProjected(t, res, "c")
	if c.DurationMin != ForecastFallbackMinutes || c.AssumedDuration != DurationSourceFallback || c.Confidence != ConfidenceLow {
		t.Fatalf("C 应无声明 → 30 分钟兜底、low：%+v", c)
	}
	if !hasCode(c.BlockedBy, BlockReasonInsufficientHistory) {
		t.Fatalf("C 应带 insufficient_history：%v", c.BlockedBy)
	}
	d := findProjected(t, res, "d")
	if d.DurationMin != 48 || d.AssumedDuration != DurationSourceHistory || d.Confidence != ConfidenceLow {
		t.Fatalf("D 应按 1 个样本（40×1.2=48）、history、low：%+v", d)
	}
}

// 签到窗口只给签到类：非签到任务等到窗口结束，签到任务可以立即开始。
func TestForecastSigninWindow(t *testing.T) {
	now := fcNow()
	st := fcState()
	st.SigninWindows = []core.Window{{ID: "s1", Title: "签到", Days: []int{3}, Start: "09:00", End: "11:00", Enabled: true}}
	t2 := fcTask("t2", "每日签到", core.TaskApproved, 10, nil)
	t2.Kind = "signin" // R3-V3 C15：默认只有显式 kind=signin 才算签到
	t3 := fcTask("t3", "每日签到-非signin", core.TaskApproved, 10, nil) // 仅标题含“签到”：默认不算
	st.Tasks = []core.Task{
		fcTask("t1", "渲染视频", core.TaskApproved, 30, nil),
		t2,
		t3,
	}
	res := BuildForecast(st, core.ProbeResult{}, nil, now, 1)
	nonSignin := findProjected(t, res, "t1")
	if nonSignin.EstimatedStart == nil || !nonSignin.EstimatedStart.Std().Equal(time.Date(2026, 12, 2, 11, 0, 0, 0, time.Local)) {
		t.Fatalf("非签到任务应等到 11:00：%+v", nonSignin)
	}
	if !hasCode(nonSignin.BlockedBy, BlockReasonSigninWindow) || !hasCode(nonSignin.BlockedBy, BlockReasonWindowWait) {
		t.Fatalf("应带 signin_window + window_wait：%v", nonSignin.BlockedBy)
	}
	signin := findProjected(t, res, "t2")
	if signin.EstimatedStart == nil || !signin.EstimatedStart.Std().Equal(now) {
		t.Fatalf("显式 kind=signin 应可立即开始：%+v", signin)
	}
	// 仅标题含“签到”的普通任务（兼容默认关闭）：预测与普通任务一致，不得立即开始。
	titleOnly := findProjected(t, res, "t3")
	if titleOnly.EstimatedStart == nil || !titleOnly.EstimatedStart.Std().Equal(time.Date(2026, 12, 2, 11, 0, 0, 0, time.Local)) ||
		!hasCode(titleOnly.BlockedBy, BlockReasonSigninWindow) {
		t.Fatalf("仅标题含签到（默认关闭兼容）不应享受签到窗口：%+v", titleOnly)
	}
}

// days 边界：0/负数 → 默认 7；31 → 夹到 30；空 state 返回空数组不 panic。
func TestForecastDaysClampAndEmpty(t *testing.T) {
	now := fcNow()
	for _, days := range []int{0, -5} {
		res := BuildForecast(fcState(), core.ProbeResult{}, nil, now, days)
		if res.Days != ForecastDefaultDays {
			t.Fatalf("days=%d 应回默认 %d，实际 %d", days, ForecastDefaultDays, res.Days)
		}
		want := now.AddDate(0, 0, ForecastDefaultDays)
		if !res.HorizonEnd.Std().Equal(want) {
			t.Fatalf("horizonEnd 不对：%v vs %v", res.HorizonEnd.Std(), want)
		}
	}
	res31 := BuildForecast(fcState(), core.ProbeResult{}, nil, now, ForecastMaxDays+1)
	if res31.Days != ForecastMaxDays {
		t.Fatalf("days=31 应夹到 %d，实际 %d", ForecastMaxDays, res31.Days)
	}

	// nil state：不 panic，四个数组都是 []（不是 nil）。
	nilRes := BuildForecast(nil, core.ProbeResult{}, nil, now, 7)
	if nilRes.Fixed == nil || nilRes.Projected == nil || nilRes.Windows == nil || nilRes.Conflicts == nil {
		t.Fatalf("nil state 也应是空数组：%+v", nilRes)
	}
	// 空 state：没有任务/规则/窗口 → 固定层/推算层/冲突为空。
	// windows 例外：默认策略 free，整段时间本来就是「可排期」，所以会有一条 full free 带
	// （这是正确的可用性表达，不是 bug）。
	empty := BuildForecast(&core.State{}, core.ProbeResult{}, nil, now, 7)
	if len(empty.Fixed) != 0 || len(empty.Projected) != 0 || len(empty.Conflicts) != 0 {
		t.Fatalf("空 state 不该有固定层/推算层/冲突：%+v", empty)
	}
	for _, w := range empty.Windows {
		if w.Type != WindowTypeFree {
			t.Fatalf("空 state 的 windows 只应是 free：%+v", empty.Windows)
		}
	}
	if empty.Summary.Projected != 0 || empty.Summary.Scheduled != 0 || empty.Summary.Blocked != 0 {
		t.Fatalf("空 state summary 计数应为 0：%+v", empty.Summary)
	}
	for _, k := range []string{ConfidenceHigh, ConfidenceMedium, ConfidenceLow} {
		if _, ok := empty.Summary.ByConfidence[k]; !ok {
			t.Fatalf("byConfidence 应恒含 %s：%+v", k, empty.Summary.ByConfidence)
		}
	}
}

// 只读：BuildForecast 前后 state 的 JSON 深比较必须相等。
func TestForecastDoesNotMutateState(t *testing.T) {
	now := fcNow()
	st := fcState()
	st.Reserved = []core.Window{{ID: "rw", Title: "保留", Days: []int{3}, Start: "09:00", End: "12:00", Enabled: true}}
	st.SigninWindows = []core.Window{{ID: "s1", Title: "签到", Days: []int{3}, Start: "07:20", End: "07:40", Enabled: true}}
	st.Timetable.Blocks = []core.Block{{ID: "c1", Label: "高数", Days: []int{3}, Start: "12:00", End: "13:00", Policy: core.PolicyBusy}}
	st.Rules = []core.Rule{{ID: "r1", Name: "检查", Enabled: true, Trigger: core.RuleTrigger{Kind: core.RuleTriggerTime, At: "09:30"}}}
	st.Tasks = []core.Task{
		fcTask("a", "A", core.TaskPending, 30, map[string]int{"gpu": 1}),
		fcTask("b", "B", core.TaskApproved, 60, nil),
	}
	st.Tasks[1].DependsOn = []string{"a"}
	st.Leases = []core.Lease{{
		ID: "l1", TaskID: "a", Title: "A", Resources: map[string]int{"gpu": 1},
		StartedAt: core.TimeOf(now.Add(-10 * time.Minute)), ExpiresAt: core.TimeOf(now.Add(20 * time.Minute)),
	}}
	before, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("marshal 失败：%v", err)
	}
	_ = BuildForecast(st, core.ProbeResult{}, map[string]Stat{"b": {Name: "B", Samples: 2, MaxMin: 50}}, now, 2)
	after, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("marshal 失败：%v", err)
	}
	if string(before) != string(after) {
		t.Fatalf("BuildForecast 修改了状态：\nbefore=%s\nafter=%s", before, after)
	}
}

// 课表块的映射与去重：课表导入 → calendar、手工 → away；保留段的 busy 镜像不重复列；
// 被保留段覆盖的 busy 不进 windows class（正常配置下 class 通常为空）。
func TestForecastFixedCalendarAwayAndReservedMirror(t *testing.T) {
	now := time.Date(2026, 12, 2, 6, 0, 0, 0, time.Local) // 周三 06:00
	st := fcState()
	st.Reserved = []core.Window{{ID: "resv-1", Title: "晚自习保留", Days: []int{3}, Start: "09:00", End: "24:00", Enabled: true}}
	st.Timetable.Blocks = []core.Block{
		{ID: "course-1", Label: "数学分析", Days: []int{3}, Start: "08:00", End: "10:00", Policy: core.PolicyFree, Source: "semester"},
		{ID: "course-2", Label: "导入课表", Days: []int{3}, Start: "10:10", End: "11:00", Policy: core.PolicyFree, Source: "import"},
		{ID: "manual-1", Label: "手工可用", Days: []int{3}, Start: "06:30", End: "07:00", Policy: core.PolicyFree, Source: "manual"},
		// 保留段镜像：POST /api/reserved 会同时写这条 busy 块（同 ID）。
		{ID: "resv-1", Label: "晚自习保留", Days: []int{3}, Start: "09:00", End: "24:00", Policy: core.PolicyBusy, Source: "manual"},
	}
	res := BuildForecast(st, core.ProbeResult{}, nil, now, 1)

	cal, ok := findFixed(res, FixedKindCalendar, "course-1")
	if !ok || cal.Title != "数学分析" || !cal.Editable {
		t.Fatalf("课表导入块应进 calendar：%+v（fixed=%+v）", cal, res.Fixed)
	}
	if _, ok := findFixed(res, FixedKindCalendar, "course-2"); !ok {
		t.Fatalf("CSV/ICS 导入块（source=import）也应进 calendar：%+v", res.Fixed)
	}
	away, ok := findFixed(res, FixedKindAway, "manual-1")
	if !ok || away.Title != "手工可用" {
		t.Fatalf("手工可用块应进 away：%+v", away)
	}
	if _, ok := findFixed(res, FixedKindWindow, "resv-1"); !ok {
		t.Fatalf("保留段应进 window：%+v", res.Fixed)
	}
	// 保留段的 busy 镜像不能再以 calendar 出现（否则同一条保留段报两次）。
	if _, ok := findFixed(res, FixedKindCalendar, "resv-1"); ok {
		t.Fatalf("保留段镜像不该重复进 calendar：%+v", res.Fixed)
	}
	// windows.away 应收录三份可用块（semester + import + manual），class 因 busy 被保留
	// 覆盖而为空。
	var awayCount int
	for _, w := range res.Windows {
		switch w.Type {
		case WindowTypeAway:
			awayCount++
		case WindowTypeClass:
			t.Fatalf("busy 已被保留段覆盖，不该出现 class 时间带：%+v", w)
		}
	}
	if awayCount != 3 {
		t.Fatalf("windows.away 应有 3 条（semester+import+manual），实际 %d：%+v", awayCount, res.Windows)
	}
}

// 冲突：规则触发落在保留段 → rule_in_reserved；两条规则同一分钟 → rule_collision。
func TestForecastConflicts(t *testing.T) {
	now := time.Date(2026, 12, 2, 8, 0, 0, 0, time.Local)
	st := fcState()
	st.Reserved = []core.Window{{ID: "rw", Title: "保留", Days: []int{3}, Start: "09:00", End: "12:00", Enabled: true}}
	st.Rules = []core.Rule{
		{ID: "r1", Name: "规则一", Enabled: true, Trigger: core.RuleTrigger{Kind: core.RuleTriggerTime, At: "09:30"}},
		{ID: "r2", Name: "规则二", Enabled: true, Trigger: core.RuleTrigger{Kind: core.RuleTriggerTime, At: "09:30"}},
	}
	res := BuildForecast(st, core.ProbeResult{}, nil, now, 1)
	var inReserved, collision bool
	for _, c := range res.Conflicts {
		switch c.Kind {
		case "rule_in_reserved":
			inReserved = true
		case "rule_collision":
			collision = true
		}
	}
	if !inReserved || !collision {
		t.Fatalf("conflicts 应含 rule_in_reserved 与 rule_collision：%+v", res.Conflicts)
	}
}

// windows 类型齐全：free/class/reserved/signin/away，且都在预测区间内。
func TestForecastWindowsTypes(t *testing.T) {
	now := time.Date(2026, 12, 2, 6, 0, 0, 0, time.Local) // 周三 06:00
	st := fcState()
	st.Reserved = []core.Window{{ID: "rw", Title: "保留", Days: []int{3}, Start: "09:00", End: "12:00", Enabled: true}}
	st.SigninWindows = []core.Window{{ID: "s1", Title: "签到", Days: []int{3}, Start: "07:20", End: "07:40", Enabled: true}}
	st.Timetable.Blocks = []core.Block{
		{ID: "free1", Label: "可用", Days: []int{3}, Start: "08:00", End: "09:00", Policy: core.PolicyFree},
		{ID: "busy1", Label: "高数", Days: []int{3}, Start: "12:00", End: "14:00", Policy: core.PolicyBusy},
	}
	res := BuildForecast(st, core.ProbeResult{}, nil, now, 1)
	got := map[string]ForecastWindow{}
	for _, w := range res.Windows {
		got[w.Type] = w
		if !w.End.Std().After(w.Start.Std()) {
			t.Fatalf("窗口区间非法：%+v", w)
		}
		if w.Start.Std().Before(now) || w.End.Std().After(now.AddDate(0, 0, 1)) {
			t.Fatalf("窗口超出预测区间：%+v", w)
		}
	}
	for _, kind := range []string{WindowTypeFree, WindowTypeClass, WindowTypeReserved, WindowTypeSignin, WindowTypeAway} {
		if _, ok := got[kind]; !ok {
			t.Fatalf("windows 缺 %s：%+v", kind, res.Windows)
		}
	}
	if got[WindowTypeClass].Title != "高数" {
		t.Fatalf("class 标题应取课表 label：%+v", got[WindowTypeClass])
	}
	if got[WindowTypeAway].Title != "可用" {
		t.Fatalf("away 标题应取课表 label：%+v", got[WindowTypeAway])
	}
	if got[WindowTypeReserved].Title != "保留" || got[WindowTypeSignin].Title != "签到" {
		t.Fatalf("reserved/signin 标题不对：%+v / %+v", got[WindowTypeReserved], got[WindowTypeSignin])
	}
}

// earliestStart/latestStart 是纯窗口口径：任务时长越界时 latestStart 落在区间尾部。
func TestForecastEarliestLatest(t *testing.T) {
	now := fcNow()
	st := fcState()
	st.Tasks = []core.Task{fcTask("t1", "长任务", core.TaskApproved, 60, nil)}
	res := BuildForecast(st, core.ProbeResult{}, nil, now, 1)
	p := findProjected(t, res, "t1")
	if p.EarliestStart == nil || !p.EarliestStart.Std().Equal(now) {
		t.Fatalf("earliestStart 应为 now：%+v", p)
	}
	wantLatest := now.AddDate(0, 0, 1).Add(-60 * time.Minute)
	if p.LatestStart == nil || !p.LatestStart.Std().Equal(wantLatest) {
		t.Fatalf("latestStart 应为区间尾部减 60 分钟：%v vs %v", p.LatestStart, wantLatest)
	}
}
