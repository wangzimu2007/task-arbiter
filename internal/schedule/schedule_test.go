package schedule

import (
	"encoding/json"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// cst 固定东八区，测试不依赖机器时区。
var cst = time.FixedZone("CST", 8*3600)

// baseState 返回一个「周三 08:00、没有课表」的基础状态。
func baseState() *core.State {
	return &core.State{
		SchemaVersion: 1,
		Timetable:     core.Timetable{DefaultPolicy: core.PolicyFree, Blocks: []core.Block{}},
	}
}

// optsAt 返回固定 Now 的默认参数。
func optsAt(days int) Options {
	return Options{
		Now:  time.Date(2026, 12, 2, 8, 0, 0, 0, cst), // 周三
		Days: days,
	}
}

func stats(entries ...Stat) map[string]Stat {
	out := make(map[string]Stat, len(entries))
	for _, e := range entries {
		out[e.Name] = e
	}
	return out
}

func registry(name string, enabled bool) core.RegistryEntry {
	return core.RegistryEntry{Name: name, Title: name, DurationMin: 30, Enabled: enabled}
}

// ---------- 样本不足 / 置信度边界 ----------

func TestBuildNoSamplesInsufficient(t *testing.T) {
	st := baseState()
	st.Registry = []core.RegistryEntry{registry("Daily-All", true)}
	res := Build(st, nil, optsAt(7))
	if len(res.Items) != 1 {
		t.Fatalf("应有 1 个候选，实际 %d", len(res.Items))
	}
	it := res.Items[0]
	if !it.Insufficient || it.Confidence != ConfidenceInsufficient {
		t.Fatalf("无样本应为 insufficient：%+v", it)
	}
	if it.ReasonCode != ReasonNoSamples {
		t.Fatalf("reasonCode 应为 no_samples：%q", it.ReasonCode)
	}
	if it.Samples != 0 || len(it.Windows) != 0 {
		t.Fatalf("无样本不该给时间窗：%+v", it)
	}
	if res.Insufficient != 1 || res.Unscheduled != 0 {
		t.Fatalf("统计不对：insufficient=%d unscheduled=%d", res.Insufficient, res.Unscheduled)
	}
}

func TestBuildSamplesZeroTreatedInsufficient(t *testing.T) {
	st := baseState()
	st.Registry = []core.RegistryEntry{registry("A", true)}
	res := Build(st, stats(Stat{Name: "a", Samples: 0, MedianMin: 10, MaxMin: 20}), optsAt(7))
	if !res.Items[0].Insufficient {
		t.Fatalf("samples=0 必须按样本不足处理，不能用中位数瞎估")
	}
}

func TestConfidenceThresholds(t *testing.T) {
	cases := []struct {
		samples int
		want    string
	}{
		{0, ConfidenceInsufficient},
		{1, ConfidenceLow},
		{2, ConfidenceLow},
		{3, ConfidenceMedium},
		{4, ConfidenceMedium},
		{5, ConfidenceHigh},
		{99, ConfidenceHigh},
	}
	for _, c := range cases {
		if got := confidenceFor(c.samples); got != c.want {
			t.Errorf("confidenceFor(%d) = %q，want %q", c.samples, got, c.want)
		}
	}
}

// 置信度必须带样本数返回（可解释：UI 显示「高置信度 · 8 个样本」）。
func TestBuildCarriesSamplesAndConfidence(t *testing.T) {
	st := baseState()
	st.Registry = []core.RegistryEntry{registry("Daily-All", true)}
	res := Build(st, stats(Stat{Name: "daily-all", Samples: 8, MedianMin: 50, MaxMin: 60}), optsAt(7))
	it := res.Items[0]
	if it.Samples != 8 || it.Confidence != ConfidenceHigh {
		t.Fatalf("样本数/置信度不对：%+v", it)
	}
	if it.EstimateMin != 72 { // ceil(60*1.2) = 72
		t.Fatalf("预计耗时应为 72，实际 %d", it.EstimateMin)
	}
	if it.MedianMin != 50 || it.MaxMin != 60 {
		t.Fatalf("中位/最长应原样带出：%+v", it)
	}
	if len(it.Windows) == 0 {
		t.Fatalf("有样本且空表时应该给时间窗")
	}
	if it.ReasonCode != "" {
		t.Fatalf("给了时间窗就不该有 reasonCode：%q", it.ReasonCode)
	}
}

// ---------- 预计耗时算法与边界 ----------

func TestEstimateMinutesBoundaries(t *testing.T) {
	cases := []struct {
		max  float64
		want int
	}{
		{0, 1},
		{0.17, 1}, // ceil(0.204) = 1
		{0.84, 2}, // ceil(1.008) = 2
		{10, 12},
		{69.5, 84},
		{100, 120},
		{-5, 1},
		{math.NaN(), 1},
		{math.Inf(1), 1},
	}
	for _, c := range cases {
		if got := EstimateMinutes(c.max); got != c.want {
			t.Errorf("EstimateMinutes(%v) = %d，want %d", c.max, got, c.want)
		}
	}
}

// 统计行里的 MaxMin 是 NaN/Inf/负数时不能算建议：按样本不足处理，输出也保持干净。
func TestBuildBadStatValuesTreatedInsufficient(t *testing.T) {
	st := baseState()
	st.Registry = []core.RegistryEntry{registry("A", true)}
	for _, bad := range []float64{math.NaN(), math.Inf(1), -3} {
		res := Build(st, stats(Stat{Name: "a", Samples: 5, MedianMin: 10, MaxMin: bad}), optsAt(7))
		if !res.Items[0].Insufficient {
			t.Fatalf("MaxMin=%v 时应按样本不足处理", bad)
		}
	}
}

// ---------- 空闲窗：课表 / 保留段 / 租约 ----------

func TestBuildAvoidsBusyBlock(t *testing.T) {
	st := baseState()
	st.Registry = []core.RegistryEntry{registry("A", true)}
	// 周三 08:00-12:00 保留（busy）
	st.Timetable.Blocks = []core.Block{{
		ID: "r1", Days: []int{3}, Start: "08:00", End: "12:00", Policy: core.PolicyBusy, Label: "保留",
	}}
	res := Build(st, stats(Stat{Name: "a", Samples: 3, MedianMin: 20, MaxMin: 20}), optsAt(7))
	it := res.Items[0]
	if len(it.Windows) == 0 {
		t.Fatalf("应给出时间窗")
	}
	first := it.Windows[0]
	want := time.Date(2026, 12, 2, 12, 0, 0, 0, cst)
	if !first.Start.Equal(want) {
		t.Fatalf("应跳过保留段从 12:00 开始，实际 %s", first.Start)
	}
}

// 保留段只存在于 st.Reserved（历史数据没同步到 timetable）时也要避开。
func TestBuildAvoidsReservedWindowOnly(t *testing.T) {
	st := baseState()
	st.Registry = []core.RegistryEntry{registry("A", true)}
	st.Reserved = []core.Window{{
		ID: "r1", Title: "保留", Days: []int{3}, Start: "08:00", End: "12:00", Enabled: true,
	}}
	res := Build(st, stats(Stat{Name: "a", Samples: 3, MedianMin: 20, MaxMin: 20}), optsAt(7))
	want := time.Date(2026, 12, 2, 12, 0, 0, 0, cst)
	if len(res.Items[0].Windows) == 0 || !res.Items[0].Windows[0].Start.Equal(want) {
		t.Fatalf("未避开仅在 Reserved 里的保留段：%+v", res.Items[0].Windows)
	}
}

// 停用的保留段不应该挡建议。
func TestBuildIgnoresDisabledReserved(t *testing.T) {
	st := baseState()
	st.Registry = []core.RegistryEntry{registry("A", true)}
	st.Reserved = []core.Window{{
		ID: "r1", Title: "停用", Days: []int{3}, Start: "08:00", End: "12:00", Enabled: false,
	}}
	// timetable 里也没有对应块
	res := Build(st, stats(Stat{Name: "a", Samples: 3, MedianMin: 10, MaxMin: 10}), optsAt(7))
	first := res.Items[0].Windows[0].Start
	if !first.Equal(time.Date(2026, 12, 2, 8, 0, 0, 0, cst)) {
		t.Fatalf("停用的保留段不该挡建议，实际 %s", first)
	}
}

// 租约（正在跑）优先于建议：8:00-13:00 被占，建议从 13:00 开始。
func TestBuildAvoidsActiveLease(t *testing.T) {
	st := baseState()
	st.Registry = []core.RegistryEntry{registry("A", true)}
	st.Leases = []core.Lease{{
		ID:        "l1",
		TaskID:    "other",
		Title:     "other",
		StartedAt: core.TimeOf(time.Date(2026, 12, 2, 8, 0, 0, 0, cst)),
		ExpiresAt: core.TimeOf(time.Date(2026, 12, 2, 13, 0, 0, 0, cst)),
	}}
	res := Build(st, stats(Stat{Name: "a", Samples: 3, MedianMin: 10, MaxMin: 10}), optsAt(7))
	want := time.Date(2026, 12, 2, 13, 0, 0, 0, cst)
	if len(res.Items[0].Windows) == 0 || !res.Items[0].Windows[0].Start.Equal(want) {
		t.Fatalf("没避开租约：%+v", res.Items[0].Windows)
	}
}

// 课表 free（可用）时段可以跑自动化：不应被当成「占用」。
func TestBuildAllowsFreeBlockTime(t *testing.T) {
	st := baseState()
	st.Registry = []core.RegistryEntry{registry("A", true)}
	st.Timetable.Blocks = []core.Block{{
		ID: "c1", Days: []int{3}, Start: "08:00", End: "10:00", Policy: core.PolicyFree, Label: "高等代数",
	}}
	res := Build(st, stats(Stat{Name: "a", Samples: 3, MedianMin: 10, MaxMin: 10}), optsAt(7))
	first := res.Items[0].Windows[0].Start
	if !first.Equal(time.Date(2026, 12, 2, 8, 0, 0, 0, cst)) {
		t.Fatalf("课上（free）应可建议，实际 %s", first)
	}
}

// DefaultPolicy=busy 且没有任何 free 块 → 整个时间轴不可用，应报告没有空闲窗。
func TestBuildNoFreeWindowWhenDefaultBusy(t *testing.T) {
	st := baseState()
	st.Timetable.DefaultPolicy = core.PolicyBusy
	st.Registry = []core.RegistryEntry{registry("A", true)}
	res := Build(st, stats(Stat{Name: "a", Samples: 3, MedianMin: 20, MaxMin: 20}), optsAt(7))
	it := res.Items[0]
	if len(it.Windows) != 0 || it.ReasonCode != ReasonNoFreeWindow || it.Insufficient {
		t.Fatalf("应是无空闲窗（不是样本不足）：%+v", it)
	}
	if res.Unscheduled != 1 {
		t.Fatalf("unscheduled 应为 1，实际 %d", res.Unscheduled)
	}
}

// ---------- 多任务：不重复建议同一时段 + 每个任务窗数上限 ----------

func TestBuildMultipleTasksDoNotOverlap(t *testing.T) {
	st := baseState()
	st.Registry = []core.RegistryEntry{registry("A", true), registry("B", true)}
	res := Build(st, stats(
		Stat{Name: "a", Samples: 5, MedianMin: 30, MaxMin: 30},
		Stat{Name: "b", Samples: 5, MedianMin: 30, MaxMin: 30},
	), optsAt(7))
	if len(res.Items) != 2 {
		t.Fatalf("应有 2 个候选")
	}
	a := res.Items[0].Windows
	b := res.Items[1].Windows
	if len(a) == 0 || len(b) == 0 {
		t.Fatalf("两个任务都应有建议窗：a=%v b=%v", a, b)
	}
	if !b[0].Start.Equal(a[0].End) {
		t.Fatalf("第二个任务的建议窗应紧接第一个（不重叠），a=%v b=%v", a[0], b[0])
	}
}

func TestBuildMaxWindowsPerTask(t *testing.T) {
	st := baseState()
	st.Registry = []core.RegistryEntry{registry("A", true)}
	opts := optsAt(7)
	opts.MaxWindows = 1
	res := Build(st, stats(Stat{Name: "a", Samples: 5, MedianMin: 30, MaxMin: 30}), opts)
	if got := len(res.Items[0].Windows); got != 1 {
		t.Fatalf("MaxWindows=1 应只给 1 个窗，实际 %d", got)
	}
	opts.MaxWindows = 5
	res = Build(st, stats(Stat{Name: "a", Samples: 5, MedianMin: 30, MaxMin: 30}), opts)
	if got := len(res.Items[0].Windows); got != 5 {
		t.Fatalf("MaxWindows=5 应给 5 个窗，实际 %d", got)
	}
	// 上限夹取：传 99 按 5 处理
	opts.MaxWindows = 99
	res = Build(st, stats(Stat{Name: "a", Samples: 5, MedianMin: 30, MaxMin: 30}), opts)
	if got := len(res.Items[0].Windows); got != 5 {
		t.Fatalf("MaxWindows 应夹到 5，实际 %d", got)
	}
}

// 工作时段 08:00–09:00 里放不下 120 分钟的任务 → 无空闲窗（不是样本不足）。
func TestBuildGapTooSmall(t *testing.T) {
	st := baseState()
	st.Registry = []core.RegistryEntry{registry("A", true)}
	opts := optsAt(1)
	opts.HourFrom = 8 * 60
	opts.HourTo = 9 * 60
	res := Build(st, stats(Stat{Name: "a", Samples: 3, MedianMin: 60, MaxMin: 100}), opts)
	if len(res.Items[0].Windows) != 0 || res.Items[0].ReasonCode != ReasonNoFreeWindow {
		t.Fatalf("120 分钟任务塞不进 60 分钟窗：%+v", res.Items[0])
	}
}

// ---------- 候选集合：登记表启停 / 队列 / 去重 / 正在跑 ----------

func TestCandidatesRegistryAndQueue(t *testing.T) {
	st := baseState()
	st.Registry = []core.RegistryEntry{
		registry("Enabled", true),
		registry("Disabled", false),
	}
	st.Tasks = []core.Task{
		{ID: "t1", Title: "QueueOnly", Status: core.TaskPending},
		{ID: "t2", Title: "Approved", Status: core.TaskApproved},
		{ID: "t3", Title: "Running", Status: core.TaskRunning},
		{ID: "t4", Title: "Done", Status: core.TaskDone},
		{ID: "t5", Title: "Enabled", Status: core.TaskPending}, // 与登记表同名 → 去重
	}
	res := Build(st, nil, optsAt(3))
	got := make([]string, 0, len(res.Items))
	for _, it := range res.Items {
		got = append(got, it.Title)
	}
	want := []string{"Enabled", "QueueOnly", "Approved"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("候选集合不对：got %v want %v", got, want)
	}
	if res.Items[0].Kind != KindRegistry || res.Items[1].Kind != KindQueue {
		t.Fatalf("来源标记不对：%+v", res.Items)
	}
}

// 持有租约（正在跑）的任务不再出现在建议里。
func TestCandidatesSkipRunningLease(t *testing.T) {
	st := baseState()
	st.Registry = []core.RegistryEntry{registry("A", true), registry("B", true)}
	st.Leases = []core.Lease{{
		ID:        "l1",
		TaskID:    "task-a",
		Title:     "A",
		StartedAt: core.TimeOf(time.Date(2026, 12, 2, 7, 0, 0, 0, cst)),
		ExpiresAt: core.TimeOf(time.Date(2026, 12, 2, 9, 0, 0, 0, cst)),
	}}
	st.Tasks = []core.Task{{ID: "task-a", Title: "A", Status: core.TaskRunning}}
	res := Build(st, nil, optsAt(3))
	for _, it := range res.Items {
		if it.Title == "A" {
			t.Fatalf("正在跑的 A 不该再被建议：%+v", res.Items)
		}
	}
	if len(res.Items) != 1 || res.Items[0].Title != "B" {
		t.Fatalf("应只剩 B：%+v", res.Items)
	}
}

// 空状态 / nil 状态不能 panic，返回合法空结果。
func TestBuildEmptyState(t *testing.T) {
	res := Build(nil, nil, optionsWithNow(time.Date(2026, 12, 2, 8, 0, 0, 0, cst)))
	if len(res.Items) != 0 {
		t.Fatalf("nil 状态应返回空列表")
	}
	res = Build(baseState(), nil, optionsWithNow(time.Date(2026, 12, 2, 8, 0, 0, 0, cst)))
	if len(res.Items) != 0 {
		t.Fatalf("没有候选时应为空：%+v", res.Items)
	}
	if res.HorizonStart.IsZero() || !res.HorizonEnd.After(res.HorizonStart) {
		t.Fatalf("时间范围不合法：%v → %v", res.HorizonStart, res.HorizonEnd)
	}
}

// option 缺省值归一化（Days / 工作时段 / MaxWindows）。
func TestNormalizeOptions(t *testing.T) {
	now := time.Date(2026, 12, 2, 8, 0, 0, 0, cst)
	o := normalize(Options{Now: now}, now)
	if o.Days != defaultDays || o.HourFrom != defaultHourFrom || o.HourTo != defaultHourTo || o.MaxWindows != defaultMaxWindows {
		t.Fatalf("缺省值不对：%+v", o)
	}
	o = normalize(Options{Now: now, Days: 999, HourFrom: -1, HourTo: 0, MaxWindows: 99}, now)
	if o.Days != maxDays || o.HourFrom != defaultHourFrom || o.HourTo != defaultHourTo || o.MaxWindows != maxMaxWindows {
		t.Fatalf("夹取不对：%+v", o)
	}
	// HourTo <= HourFrom → 回落到默认工作时段
	o = normalize(Options{Now: now, HourFrom: 20 * 60, HourTo: 9 * 60}, now)
	if o.HourFrom != defaultHourFrom || o.HourTo != defaultHourTo {
		t.Fatalf("非法工作时段应回落：%+v", o)
	}
}

// 同一输入两次结果一致（时间窗起点不会因为 now 的秒数而漂移）。
func TestBuildDeterministic(t *testing.T) {
	st := baseState()
	st.Registry = []core.RegistryEntry{registry("A", true)}
	stat := stats(Stat{Name: "a", Samples: 4, MedianMin: 20, MaxMin: 20})
	now := time.Date(2026, 12, 2, 8, 12, 33, 0, cst)
	o := optionsWithNow(now)
	a := Build(st, stat, o)
	b := Build(st, stat, o)
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("同一输入结果不一致")
	}
	// 起点按 5 分钟向上取整到 08:15
	want := time.Date(2026, 12, 2, 8, 15, 0, 0, cst)
	if got := a.Items[0].Windows[0].Start; !got.Equal(want) {
		t.Fatalf("时间窗起点应向上取整到 5 分钟边界，got %s", got)
	}
}

// Build 必须只读：跑完不修改传入的 state（用 JSON 字节比较，时间区名字差异不算改动）。
func TestBuildDoesNotMutateState(t *testing.T) {
	st := baseState()
	st.Registry = []core.RegistryEntry{registry("A", true)}
	st.Reserved = []core.Window{{ID: "r1", Title: "保留", Days: []int{3}, Start: "10:00", End: "11:00", Enabled: true}}
	st.Leases = []core.Lease{{ID: "l1", TaskID: "x", Title: "x",
		StartedAt: core.TimeOf(time.Date(2026, 12, 2, 8, 0, 0, 0, cst)),
		ExpiresAt: core.TimeOf(time.Date(2026, 12, 2, 8, 30, 0, 0, cst))}}
	before, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("序列化失败：%v", err)
	}
	_ = Build(st, stats(Stat{Name: "a", Samples: 3, MedianMin: 10, MaxMin: 10}), optsAt(7))
	after, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("序列化失败：%v", err)
	}
	if string(before) != string(after) {
		t.Fatalf("Build 修改了 state（排期建议必须是只读的）")
	}
}

// ---------- 测试小工具 ----------

func optionsWithNow(now time.Time) Options {
	return Options{Now: now}
}
