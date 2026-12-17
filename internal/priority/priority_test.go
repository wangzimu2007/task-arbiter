package priority

import (
	"reflect"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// base 返回一个「什么都没加」的任务：分数应当是 0，档位 P3。
func base() core.Task {
	return core.Task{
		ID:          "task-1",
		Title:       "后台批处理",
		Kind:        "file",
		DurationMin: 30,
		CreatedAt:   core.TimeOf(time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)),
	}
}

// at 构造一个固定基准时间（2026-12-02 10:00），aging 用例都以它为准。
func at(minutesAfter int) time.Time {
	return time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local).Add(time.Duration(minutesAfter) * time.Minute)
}

// ---------- 单因子：每个权重各一条，保证改常量时测试会红 ----------

func TestScoreSingleFactors(t *testing.T) {
	cases := []struct {
		name   string
		task   func(core.Task) core.Task
		ctx    Context
		want   int
		reason string // 期望 reasons 里包含的片段
	}{
		{
			name: "签到 kind",
			task: func(t core.Task) core.Task { t.Kind = "signin"; return t },
			ctx:  Context{Now: at(0)},
			want: 50, reason: "签到类 +50",
		},
		{
			// R3-V3 C15：默认标题不再授权签到；保留时段仍按普通任务降权。
			name: "标题含签到（默认不授权）",
			task: func(t core.Task) core.Task { t.Title = "每日签到"; return t },
			ctx:  Context{Now: at(0), Mode: core.ModeReserved},
			want: 0, reason: "保留时段 -10",
		},
		{
			name: "标题含签到（兼容开启）",
			task: func(t core.Task) core.Task { t.Title = "每日签到"; return t },
			ctx:  Context{Now: at(0), SigninTitleCompat: true},
			want: 50, reason: "签到类 +50",
		},
		{
			name: "手动任务",
			task: func(t core.Task) core.Task { t.Manual = true; return t },
			ctx:  Context{Now: at(0)},
			want: 30, reason: "手动任务 +30",
		},
		{
			name: "预批准",
			task: func(t core.Task) core.Task { t.Preapproved = true; return t },
			ctx:  Context{Now: at(0)},
			want: 5, reason: "预批准 +5",
		},
		{
			name: "签到窗口只剩 14 分钟",
			task: func(t core.Task) core.Task { return t },
			ctx:  Context{Now: at(0), SigninWindowRemainingMin: 14},
			want: 25, reason: "签到窗口剩余 14 分钟 +25",
		},
		{
			name: "等待 25 分钟（连续折算 12.5 → 12）",
			task: func(t core.Task) core.Task {
				t.CreatedAt = core.TimeOf(at(-25))
				return t
			},
			ctx:  Context{Now: at(0)},
			want: 12, reason: "等待 25 分钟 +12",
		},
		{
			name: "短任务（9 分钟）",
			task: func(t core.Task) core.Task { t.DurationMin = 9; return t },
			ctx:  Context{Now: at(0)},
			want: 10, reason: "短任务（9 分钟）+10",
		},
		{
			name:   "长任务（61 分钟）",
			task:   func(t core.Task) core.Task { t.DurationMin = 61; return t },
			ctx:    Context{Now: at(0)},
			want:   0, // 负数被裁到 0
			reason: "长任务（61 分钟）-10",
		},
		{
			name:   "告警 2 条",
			task:   func(t core.Task) core.Task { t.Warnings = []string{"上次失败", "超时"}; return t },
			ctx:    Context{Now: at(0)},
			want:   0,
			reason: "告警 2 条 -10",
		},
		{
			name:   "保留时段降权",
			task:   func(t core.Task) core.Task { return t },
			ctx:    Context{Now: at(0), Mode: core.ModeReserved},
			want:   0,
			reason: "保留时段 -10",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			score, reasons := Score(c.task(base()), c.ctx)
			if score != c.want {
				t.Fatalf("score=%d want=%d（reasons=%v）", score, c.want, reasons)
			}
			if !containsReason(reasons, c.reason) {
				t.Fatalf("reasons 应包含 %q，实际 %v", c.reason, reasons)
			}
		})
	}
}

// 边界：签到窗口恰好 15 分钟 / 0 分钟不触发；时长恰好 10、60 分钟不加不减。
func TestScoreBoundaries(t *testing.T) {
	cases := []struct {
		name string
		task core.Task
		ctx  Context
		want int
	}{
		{"窗口 15 分钟不触发", base(), Context{Now: at(0), SigninWindowRemainingMin: 15}, 0},
		{"窗口 0 分钟不触发", base(), Context{Now: at(0), SigninWindowRemainingMin: 0}, 0},
		{"时长恰好 10 分钟不加分", func() core.Task { t := base(); t.DurationMin = 10; return t }(), Context{Now: at(0)}, 0},
		{"时长恰好 60 分钟不扣分", func() core.Task { t := base(); t.DurationMin = 60; return t }(), Context{Now: at(0)}, 0},
		{"等待 9 分钟连续折算 +4", func() core.Task { t := base(); t.CreatedAt = core.TimeOf(at(-9)); return t }(), Context{Now: at(0)}, 4},
		{"等待 10 分钟一步 +5", func() core.Task { t := base(); t.CreatedAt = core.TimeOf(at(-10)); return t }(), Context{Now: at(0)}, 5},
		{"等待 25 分钟 +12", func() core.Task { t := base(); t.CreatedAt = core.TimeOf(at(-25)); return t }(), Context{Now: at(0)}, 12},
		{"等待 60 分钟封顶 +30", func() core.Task { t := base(); t.CreatedAt = core.TimeOf(at(-60)); return t }(), Context{Now: at(0)}, 30},
		{"等待 180 分钟仍封顶 +30", func() core.Task { t := base(); t.CreatedAt = core.TimeOf(at(-180)); return t }(), Context{Now: at(0)}, 30},
		{"创建时间在未来不产生负分", func() core.Task { t := base(); t.CreatedAt = core.TimeOf(at(30)); return t }(), Context{Now: at(0)}, 0},
		{"零值 Now 不做 aging", base(), Context{}, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if score, reasons := Score(c.task, c.ctx); score != c.want {
				t.Fatalf("score=%d want=%d（reasons=%v）", score, c.want, reasons)
			}
		})
	}
}

// 组合：签到 + 手动 + 预批准 = 85；保留时段对手动/签到不扣分。
func TestScoreCombinations(t *testing.T) {
	task := base()
	task.Kind = "signin"
	task.Manual = true
	task.Preapproved = true
	score, reasons := Score(task, Context{Now: at(0)})
	if score != 85 {
		t.Fatalf("签到+手动+预批准 应 85，got %d（%v）", score, reasons)
	}
	// 手动任务在保留时段不扣（把前台留给用户，手动任务本身就是用户要的）
	manual := base()
	manual.Manual = true
	if got, _ := Score(manual, Context{Now: at(0), Mode: core.ModeReserved}); got != 30 {
		t.Fatalf("手动任务在保留时段不应扣分，got %d", got)
	}
	// 签到任务在保留时段同样不扣（签到永不拦截）
	signin := base()
	signin.Kind = "signin"
	if got, _ := Score(signin, Context{Now: at(0), Mode: core.ModeReserved}); got != 50 {
		t.Fatalf("签到任务在保留时段不应扣分，got %d", got)
	}
	// 告警扣分下限 -20：10 条告警也只扣 20
	warned := base()
	warned.Warnings = make([]string, 10)
	if score, reasons := Score(warned, Context{Now: at(0)}); !containsReason(reasons, "告警 10 条 -20") {
		t.Fatalf("告警扣分应封顶 -20，got %d（%v）", score, reasons)
	}
}

// 裁剪：上限 100 与下限 0 都要写进 reasons，且明细与最终分数能对上。
func TestScoreClamp(t *testing.T) {
	maxed := base()
	maxed.Kind = "signin"
	maxed.Manual = true
	maxed.Preapproved = true
	maxed.DurationMin = 5
	maxed.CreatedAt = core.TimeOf(at(-120)) // aging 封顶 30
	// 50+30+5+10+30 = 125 → 裁到 100
	score, reasons := Score(maxed, Context{Now: at(0), SigninWindowRemainingMin: 5})
	if score != 100 {
		t.Fatalf("上限裁剪应 100，got %d", score)
	}
	if !containsReason(reasons, "分数裁剪到上限 100") {
		t.Fatalf("上限裁剪要留 reason：%v", reasons)
	}
	if !containsReason(reasons, "签到类 +50") || !containsReason(reasons, "手动任务 +30") || !containsReason(reasons, "预批准 +5") {
		t.Fatalf("裁剪后的明细应保留各因子：%v", reasons)
	}

	// 下限：长任务 + 告警 + 保留时段 = -30 → 裁到 0
	mined := base()
	mined.DurationMin = 90
	mined.Warnings = []string{"a", "b", "c", "d"}
	if score, reasons := Score(mined, Context{Now: at(0), Mode: core.ModeReserved}); score != 0 {
		t.Fatalf("下限裁剪应 0，got %d", score)
	} else if !containsReason(reasons, "分数裁剪到下限 0") {
		t.Fatalf("下限裁剪要留 reason：%v", reasons)
	}
}

// ---------- 档位映射 ----------

func TestTierFor(t *testing.T) {
	cases := map[int]string{
		-5: "P3", 0: "P3", 14: "P3",
		15: "P2", 39: "P2",
		40: "P1", 69: "P1",
		70: "P0", 100: "P0", 999: "P0",
	}
	for score, want := range cases {
		if got := TierFor(score); got != want {
			t.Fatalf("TierFor(%d)=%s want=%s", score, got, want)
		}
	}
	// P-1 永不由分数自动产生
	for score := -100; score <= 200; score++ {
		if got := TierFor(score); got == TierPinned {
			t.Fatalf("TierFor(%d) 不应返回 P-1", score)
		}
	}
}

func TestNormalizeTier(t *testing.T) {
	ok := map[string]string{
		"P-1": "P-1", "p-1": "P-1", " P-1 ": "P-1",
		"P0": "P0", "p0": "P0", " p2 ": "P2",
		"P1": "P1", "P3": "P3",
	}
	for in, want := range ok {
		if got, valid := NormalizeTier(in); !valid || got != want {
			t.Fatalf("NormalizeTier(%q)=(%q,%v) want=(%q,true)", in, got, valid, want)
		}
	}
	for _, in := range []string{"", " ", "P4", "P", "-1", "high", "P-2"} {
		if got, valid := NormalizeTier(in); valid || got != "" {
			t.Fatalf("NormalizeTier(%q) 应非法，got=(%q,%v)", in, got, valid)
		}
	}
}

func TestEffective(t *testing.T) {
	// 显式优先级：原样规范化，source=explicit
	for _, pin := range []string{"P-1", "p0", " P2 ", "P3"} {
		task := base()
		task.Priority = pin
		tier, source := Effective(task, 99)
		if source != SourceExplicit {
			t.Fatalf("Priority=%q 应 explicit，got %s", pin, source)
		}
		want, _ := NormalizeTier(pin)
		if tier != want {
			t.Fatalf("Priority=%q → tier=%q want=%q", pin, tier, want)
		}
	}
	// 空 / 非法值 → 机器判断
	for _, empty := range []string{"", "  ", "P9", "auto", "P-2"} {
		task := base()
		task.Priority = empty
		tier, source := Effective(task, 72)
		if source != SourceAuto || tier != "P0" {
			t.Fatalf("Priority=%q 应走机器：tier=%q source=%q", empty, tier, source)
		}
	}
	// P-1 拒绝自动：高分的自动任务最多 P0
	task := base()
	tier, source := Effective(task, 100)
	if tier == TierPinned || source != SourceAuto {
		t.Fatalf("自动路径不能产生 P-1：tier=%q source=%q", tier, source)
	}
}

// ---------- 排序 ----------

func TestSortTasks(t *testing.T) {
	created := func(min int) core.Time { return core.TimeOf(at(-min)) }
	mk := func(id string, priority string, createdMin int) core.Task {
		return core.Task{ID: id, Title: id, Priority: priority, CreatedAt: created(createdMin)}
	}
	// scores：a=20 p2, b=90 p0, c=50 p1, d=45 p1, e 钉住 P-1, f 非法优先级走机器
	tasks := []core.Task{
		mk("a", "", 10),
		mk("b", "", 20),
		mk("c", "", 5),
		mk("d", "", 5),
		mk("e", "P-1", 30),
		mk("f", "bogus", 1),
	}
	scores := map[string]int{"a": 20, "b": 90, "c": 50, "d": 45, "e": 0, "f": 20}
	got := SortTasks(tasks, scores)
	var ids []string
	for _, x := range got {
		ids = append(ids, x.ID)
	}
	// e 钉住 P-1 最前；b=90 P0；c=50 > d=45（同 P1）；a 与 f 同分 P2，a 创建更早（先到先得）。
	want := []string{"e", "b", "c", "d", "a", "f"}
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("排序结果 %v want %v", ids, want)
	}
	// 不改原切片顺序
	var orig []string
	for _, x := range tasks {
		orig = append(orig, x.ID)
	}
	if !reflect.DeepEqual(orig, []string{"a", "b", "c", "d", "e", "f"}) {
		t.Fatalf("SortTasks 不得改动传入切片：%v", orig)
	}
	// 空输入返回空切片（不是 nil panic）
	if out := SortTasks(nil, nil); len(out) != 0 {
		t.Fatalf("nil 输入应返回空切片，got %v", out)
	}
}

// 同档同分同创建时间时按传入顺序（确定性，便于测试与复现）。
func TestSortTasksStableTie(t *testing.T) {
	mk := func(id string) core.Task {
		return core.Task{ID: id, CreatedAt: core.TimeOf(at(0))}
	}
	tasks := []core.Task{mk("x"), mk("y"), mk("z")}
	got := SortTasks(tasks, map[string]int{})
	var ids []string
	for _, x := range got {
		ids = append(ids, x.ID)
	}
	if !reflect.DeepEqual(ids, []string{"x", "y", "z"}) {
		t.Fatalf("完全同分时应保持传入顺序，got %v", ids)
	}
}

// ---------- Enrich ----------

func TestEnrich(t *testing.T) {
	task := base()
	task.Manual = true
	out := Enrich(task, Context{Now: at(0)})
	if out.PriorityScore != WManual {
		t.Fatalf("PriorityScore=%d want=%d", out.PriorityScore, WManual)
	}
	if out.PriorityTier != "P2" { // 30 分 → P2
		t.Fatalf("PriorityTier=%q want=P2", out.PriorityTier)
	}
	if out.PrioritySource != SourceAuto {
		t.Fatalf("PrioritySource=%q want=auto", out.PrioritySource)
	}
	if len(out.PriorityReasons) == 0 || out.PriorityReasons[0] != "手动任务 +30" {
		t.Fatalf("PriorityReasons=%v", out.PriorityReasons)
	}
	// 原任务不被修改（Enrich 是纯的）
	if task.PriorityScore != 0 || task.PriorityTier != "" || task.PriorityReasons != nil {
		t.Fatalf("Enrich 不应改写入参：%+v", task)
	}
	// 钉住的任务：tier 用 Priority，但 score/reasons 照样给出
	task.Priority = "P-1"
	out = Enrich(task, Context{Now: at(0)})
	if out.PriorityTier != "P-1" || out.PrioritySource != SourceExplicit {
		t.Fatalf("钉住任务 Enrich 错：tier=%q source=%q", out.PriorityTier, out.PrioritySource)
	}
	if out.PriorityScore != WManual {
		t.Fatalf("钉住任务仍应有机器分，got %d", out.PriorityScore)
	}
}

// ---------- 辅助 ----------

func containsReason(reasons []string, want string) bool {
	for _, r := range reasons {
		if r == want {
			return true
		}
	}
	return false
}

// TestCanPreemptUsesEffectiveTier 是 T21 的让路判定：用**生效档位 + 机器分**
// （T20 的结果）比较，而不是裸 task.priority 字段。
func TestCanPreemptUsesEffectiveTier(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)
	ctx := Context{Now: now}
	// 同一资源、30 分钟、刚创建（aging=0）的任务；用显式 priority 控制档位。
	task := func(id, tier string) core.Task {
		return core.Task{
			ID: id, Title: id, Kind: "image", Priority: tier,
			Resources: map[string]int{"gpu": 1}, DurationMin: 30,
			CreatedAt: core.TimeOf(now.Add(-time.Minute)),
		}
	}

	// 高优先级可要求低优先级让路。
	if !CanPreempt(task("r", "P0"), task("h", "P2"), ctx) {
		t.Fatalf("P0 应可要求 P2 让路")
	}
	if CanPreempt(task("r", "P2"), task("h", "P0"), ctx) {
		t.Fatalf("P2 不能要求 P0 让路")
	}

	// P-1 只能人工钉住，因此它作为持有者时永远不让（连手动请求方也不行）。
	p1Holder := task("h", "P-1")
	if CanPreempt(task("r", "P0"), p1Holder, ctx) {
		t.Fatalf("P-1 持有者永远不让路")
	}
	manualReq := task("r", "P2")
	manualReq.Manual = true
	if CanPreempt(manualReq, p1Holder, ctx) {
		t.Fatalf("手动任务也抢不动 P-1 持有者")
	}

	// 签到 / 游戏 / 手动持有者仍不可让路（既有边界）。
	signinHolder := task("h", "P3")
	signinHolder.Kind = "signin"
	if CanPreempt(task("r", "P0"), signinHolder, ctx) {
		t.Fatalf("签到类不可被要求让路")
	}
	gameHolder := task("h", "P3")
	gameHolder.Kind = "game"
	if CanPreempt(task("r", "P0"), gameHolder, ctx) {
		t.Fatalf("游戏类不可被要求让路")
	}
	manualHolder := task("h", "P3")
	manualHolder.Manual = true
	if CanPreempt(task("r", "P0"), manualHolder, ctx) {
		t.Fatalf("手动任务不可被要求让路")
	}

	// 都走自动档时：预批准 +5 分的请求方（同档 P3）分更高，可要求 0 分的持有者让路。
	requesterWithPre := task("r", "")
	requesterWithPre.Preapproved = true
	holderPlain := task("h", "")
	if !CanPreempt(requesterWithPre, holderPlain, ctx) {
		t.Fatalf("同档时机器分更高的请求方应可要求让路")
	}
	if CanPreempt(holderPlain, requesterWithPre, ctx) {
		t.Fatalf("同档时机器分更低的不能要求让路")
	}

	// 同档同分：创建更晚的不能要求创建更早的让路（先到先得）。
	later := task("r", "")
	later.CreatedAt = core.TimeOf(now.Add(-time.Second))
	if CanPreempt(later, holderPlain, ctx) {
		t.Fatalf("同档同分时创建更晚的不能要求让路")
	}

	// 已标需人工处理的任务不再被要求让路。
	needsManual := task("h", "P3")
	needsManual.NeedsManual = true
	if CanPreempt(task("r", "P0"), needsManual, ctx) {
		t.Fatalf("需人工处理的任务不应再被要求让路")
	}
}
