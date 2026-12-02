package core

import (
	"strings"
	"testing"
	"time"
)

func TestTimetableFromLegacy(t *testing.T) {
	cal := []LegacyCalendarEvent{
		{ID: "c1", Title: "高数", Days: []int{1}, Start: "08:00", End: "09:40",
			Weeks: WeekSpec("1-16"), BufferBefore: 10, BufferAfter: 20},
	}
	resv := []Window{
		{ID: "r1", Title: "保留", Days: []int{1, 2, 3, 4, 5, 6, 7}, Start: "09:00", End: "24:00", Enabled: true},
		{ID: "r2", Title: "停用", Days: []int{1}, Start: "06:00", End: "07:00", Enabled: false},
	}
	tt := TimetableFromLegacy(cal, resv, "2026-08-24")

	if len(tt.Blocks) != 2 {
		t.Fatalf("停用的保留段不应导入，got %d blocks", len(tt.Blocks))
	}
	if tt.Blocks[0].Policy != PolicyFree || tt.Blocks[0].Source != "semester" {
		t.Fatalf("课表块应在最前且为 free：%+v", tt.Blocks[0])
	}
	if tt.Blocks[0].BufferBefore != 10 || tt.Blocks[0].BufferAfter != 20 {
		t.Fatalf("前后缓冲没保住：%+v", tt.Blocks[0])
	}
	if tt.Blocks[1].Policy != PolicyBusy || tt.Blocks[1].Source != "manual" {
		t.Fatalf("保留段应为 busy：%+v", tt.Blocks[1])
	}
	if tt.DefaultPolicy != PolicyFree {
		t.Fatalf("默认策略应为 free")
	}

	// 课表时段优先于保留段
	at := d(2026, 11, 30, 9, 0) // 周一 09:00，两者都命中
	if p, b := tt.PolicyAt(at); p != PolicyFree || b.ID != "c1" {
		t.Fatalf("课表应优先，got %v %v", p, b)
	}
	// 课后缓冲内仍算课表
	at2 := d(2026, 11, 30, 9, 50)
	if p, b := tt.PolicyAt(at2); p != PolicyFree || b.ID != "c1" {
		t.Fatalf("课后缓冲内仍应命中课表，got %v %v", p, b)
	}
	// 缓冲之外落回保留段
	at3 := d(2026, 11, 30, 10, 30)
	if p, b := tt.PolicyAt(at3); p != PolicyBusy || b.ID != "r1" {
		t.Fatalf("应落回保留段，got %v %v", p, b)
	}
}

func TestBlocksToLegacyRoundTrip(t *testing.T) {
	tt := Timetable{
		DefaultPolicy: PolicyFree,
		Blocks: []Block{
			{ID: "c1", Days: []int{2}, Start: "08:00", End: "10:00", Policy: PolicyFree,
				Weeks: WeekSpec("1-8"), Label: "英语", BufferAfter: 15},
			{ID: "r1", Days: []int{1, 2, 3}, Start: "19:00", End: "24:00", Policy: PolicyBusy, Label: "晚上"},
		},
	}
	cal, resv := BlocksToLegacy(tt)
	if len(cal) != 1 || cal[0].ID != "c1" || cal[0].BufferAfter != 15 {
		t.Fatalf("课表导出不对：%+v", cal)
	}
	if len(resv) != 1 || resv[0].ID != "r1" || !resv[0].Enabled {
		t.Fatalf("保留段导出不对：%+v", resv)
	}
	back := TimetableFromLegacy(cal, resv, "")
	if len(back.Blocks) != 2 {
		t.Fatalf("往返后块数不对：%d", len(back.Blocks))
	}
	if p, _ := back.PolicyAt(d(2026, 12, 1, 8, 30)); p != PolicyFree {
		t.Fatalf("往返后课表应仍为 free")
	}
}

func TestAdmit(t *testing.T) {
	cfg := DefaultAdmitConfig()
	baseState := func() *State {
		return &State{
			Resources: map[string]Resource{
				"gpu": {Capacity: 1}, "cpu": {Capacity: 2}, "foreground": {Capacity: 1},
			},
		}
	}
	goodProbe := ProbeResult{
		VramTotalGB: 24, VramUsedGB: 4, VramUtilPct: 10, VramOK: true,
		RamTotalGB: 64, RamFreeGB: 48, RamLoadPct: 20, RamOK: true,
		CPUUtilPct: 10, CPUOK: true, Foreground: nil, ForegroundOK: true,
	}
	task := func(kind string, res map[string]int) *Task {
		return &Task{ID: "t", Title: "x", Kind: kind, Resources: res}
	}

	cases := []struct {
		name   string
		st     *State
		task   *Task
		probe  ProbeResult
		ok     bool
		reason string // 期望 reason 包含
	}{
		{"正常放行", baseState(), task("file", map[string]int{"gpu": 1}), goodProbe, true, ""},
		{"槽位不足", func() *State {
			s := baseState()
			s.Leases = []Lease{{ID: "l", Resources: map[string]int{"gpu": 1}}}
			return s
		}(), task("file", map[string]int{"gpu": 1}), goodProbe, false, "GPU 槽位不足"},
		{"前台被游戏占用", baseState(), task("game", map[string]int{"foreground": 1}),
			func() ProbeResult { p := goodProbe; p.Foreground = []string{"yuanshen.exe"}; return p }(),
			false, "前台被占用"},
		{"前台空闲放行", baseState(), task("game", map[string]int{"foreground": 1}), goodProbe, true, ""},
		{"显存不够", baseState(), task("image", map[string]int{"gpu": 1}),
			func() ProbeResult { p := goodProbe; p.VramTotalGB = 12; p.VramUsedGB = 10; return p }(),
			false, "显存不足"},
		{"借出未还要扣掉", func() *State {
			s := baseState()
			s.Debts = []Debt{{ID: "d", Resource: DebtResource{Kind: "vram", AmountGB: 15}, State: DebtOpen}}
			return s
		}(), task("image", map[string]int{"gpu": 1}), goodProbe, false, "显存不足"},
		{"GPU 算力满载", baseState(), task("file", map[string]int{"gpu": 1}),
			func() ProbeResult { p := goodProbe; p.VramUtilPct = 90; return p }(),
			false, "GPU 算力已占"},
		{"算力中线只放小任务", baseState(), func() *Task {
			tt := task("image", map[string]int{"gpu": 1})
			v := 10.0
			tt.VramGB = &v
			return tt
		}(),
			func() ProbeResult { p := goodProbe; p.VramUtilPct = 70; return p }(),
			false, "只放小任务"},
		{"算力中线放小任务", baseState(), task("file", map[string]int{"gpu": 1}),
			func() ProbeResult { p := goodProbe; p.VramUtilPct = 70; return p }(),
			true, ""},
		{"探针降级拒绝", baseState(), task("image", map[string]int{"gpu": 1}),
			func() ProbeResult { p := goodProbe; p.VramOK = false; return p }(),
			false, "探针不可用"},
		{"内存不够", baseState(), task("file", map[string]int{"cpu": 1}),
			func() ProbeResult { p := goodProbe; p.RamFreeGB = 2; return p }(),
			false, "内存不足"},
		{"CPU 满载拒绝", baseState(), task("file", map[string]int{"cpu": 1}),
			func() ProbeResult { p := goodProbe; p.CPUUtilPct = 99; return p }(),
			false, "CPU 利用率"},
	}
	for _, c := range cases {
		ok, why := Admit(c.st, c.task, c.probe, cfg)
		if ok != c.ok {
			t.Errorf("%s: ok=%v want %v (why=%q)", c.name, ok, c.ok, why)
			continue
		}
		if c.ok && why != "" {
			t.Errorf("%s: 放行时不应有原因，got %q", c.name, why)
		}
		if !c.ok && !strings.Contains(why, c.reason) {
			t.Errorf("%s: 原因应含 %q，got %q", c.name, c.reason, why)
		}
	}
}

func TestPriorityAndYield(t *testing.T) {
	if PriorityRank("P0") != 0 || PriorityRank("P3") != 3 || PriorityRank("") != 2 {
		t.Fatalf("PriorityRank 不对")
	}
	game := &Task{Kind: "game"}
	signin := &Task{Kind: "signin"}
	manual := &Task{Manual: true}
	imgP3 := &Task{Kind: "image", Priority: "P3"}
	imgP1 := &Task{Kind: "image", Priority: "P1"}

	if IsYieldable(game) || IsYieldable(signin) || IsYieldable(manual) {
		t.Fatalf("game/signin/manual 不应让路")
	}
	if !IsYieldable(imgP3) {
		t.Fatalf("普通任务应可让路")
	}
	if !CanPreempt(manual, imgP3) {
		t.Fatalf("手动任务可抢可让路的")
	}
	if CanPreempt(manual, game) {
		t.Fatalf("手动任务也抢不了游戏")
	}
	if !CanPreempt(imgP1, imgP3) {
		t.Fatalf("P1 可插队 P3")
	}
	if CanPreempt(imgP3, imgP1) {
		t.Fatalf("P3 不能插队 P1")
	}
	if CanPreempt(imgP3, imgP3) {
		t.Fatalf("同优先级不抢")
	}
}

// TestPreemptRulesT21 覆盖 T21 让路规则的边界：P-1 永不让、需人工不再让、
// 档位/机器分/先到先得的比较顺序，以及签到/游戏/手动的既有边界。
func TestPreemptRulesT21(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	earlier := TimeOf(now.Add(-time.Hour))
	later := TimeOf(now.Add(-time.Minute))

	if PriorityRank("P-1") != -1 {
		t.Fatalf("P-1 应排在 P0 之前（rank=-1），got %d", PriorityRank("P-1"))
	}
	if PriorityRank("P0") != 0 || PriorityRank("P3") != 3 || PriorityRank("") != 2 {
		t.Fatalf("P0..P3/空 的 rank 不能漂移")
	}

	// P-1 是人工钦定的最高档：连手动任务都抢不动它。
	p1Holder := &Task{ID: "h", Kind: "image", Priority: "P-1", CreatedAt: earlier}
	if IsYieldable(p1Holder) {
		t.Fatalf("P-1 永远不让路")
	}
	if CanPreemptWith(&Task{ID: "r", Manual: true}, p1Holder, "P-1", "P-1", 0, 0) {
		t.Fatalf("P-1 持有者不会被任何请求方（含手动）让路")
	}

	// 已标需人工处理的任务不再让路：再发请求只会空转。
	manualNeeded := &Task{ID: "m", Kind: "image", NeedsManual: true}
	if IsYieldable(manualNeeded) {
		t.Fatalf("需人工处理的任务不应再被要求让路")
	}

	// 档位不同：更高档可要求更低档让路。
	requester := &Task{ID: "r", Kind: "image", CreatedAt: later}
	holder := &Task{ID: "h", Kind: "image", CreatedAt: earlier}
	if !CanPreemptWith(requester, holder, "P0", "P1", 0, 0) {
		t.Fatalf("P0 应可要求 P1 让路")
	}
	if CanPreemptWith(holder, requester, "P1", "P0", 0, 0) {
		t.Fatalf("P1 不能要求 P0 让路")
	}

	// 同档比机器分。
	if !CanPreemptWith(requester, holder, "P1", "P1", 55, 45) {
		t.Fatalf("同档分高者可要求分低者让路")
	}
	if CanPreemptWith(requester, holder, "P1", "P1", 45, 55) {
		t.Fatalf("同档分低者不能要求分高者让路")
	}

	// 同档同分：先到先得 —— requester 更早创建才要求，否则让持有者继续跑。
	if CanPreemptWith(requester, holder, "P1", "P1", 50, 50) {
		t.Fatalf("同档同分时创建更晚的不能要求让路")
	}
	if !CanPreemptWith(holder, requester, "P1", "P1", 50, 50) {
		t.Fatalf("同档同分时创建更早的应能要求让路")
	}

	// 既有不可让路边界不能被这次改动破坏。
	if !IsYieldable(&Task{Kind: "file"}) {
		t.Fatalf("普通任务应可让路")
	}
	for _, h := range []*Task{
		{Kind: "signin"}, {Kind: "game"}, {Manual: true},
	} {
		if IsYieldable(h) {
			t.Fatalf("签到/游戏/手动不应让路：%+v", h)
		}
	}
	if !CanPreemptWith(&Task{ID: "r", Manual: true}, &Task{ID: "h", Kind: "file"}, "P2", "P3", 0, 0) {
		t.Fatalf("手动任务可要求普通任务让路（v1 语义）")
	}
	if CanPreemptWith(&Task{ID: "r", Manual: true}, &Task{ID: "h", Kind: "game"}, "P2", "P3", 0, 0) {
		t.Fatalf("手动任务也抢不了游戏")
	}

	// 旧入口 CanPreempt 与现规则一致（只差机器分/生效档位）。
	if !CanPreempt(&Task{ID: "r", Priority: "P1"}, &Task{ID: "h", Priority: "P3"}) {
		t.Fatalf("旧入口 P1 应可插队 P3")
	}
	if CanPreempt(&Task{ID: "r", Priority: "P3"}, &Task{ID: "h", Priority: "P1"}) {
		t.Fatalf("旧入口 P3 不能插队 P1")
	}
}

func TestBlockers(t *testing.T) {
	ls := []Lease{
		{ID: "b", Resources: map[string]int{"cpu": 1}},
		{ID: "a", Resources: map[string]int{"gpu": 1}},
		{ID: "c", Resources: map[string]int{"network": 1}},
	}
	got := Blockers(ls, map[string]int{"gpu": 1})
	if len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("应只命中 gpu 租约：%+v", got)
	}
	got = Blockers(ls, map[string]int{"gpu": 1, "cpu": 1})
	if len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" {
		t.Fatalf("应按 id 排序返回两条：%+v", got)
	}
	if got := Blockers(ls, map[string]int{"foreground": 1}); len(got) != 0 {
		t.Fatalf("无冲突应返回空")
	}
}

func TestDefaultAdmitConfigMatchesV1(t *testing.T) {
	// 这些数值是从 v1 的 POLICY 里抄下来的，钉住防止以后漂移。
	cfg := DefaultAdmitConfig()
	want := map[string]Need{
		"game": {8, 12}, "game-bg": {10, 12}, "model": {22, 16},
		"image": {20, 16}, "video": {22, 16}, "audio": {8, 8},
		"network": {0, 4}, "content": {0, 4}, "file": {0, 2},
		"verify": {0, 2}, "signin": {0, 4}, "default": {0, 4},
	}
	if len(cfg.NeedDefaults) != len(want) {
		t.Fatalf("kind 数量不一致：v2=%d v1=%d", len(cfg.NeedDefaults), len(want))
	}
	for k, w := range want {
		if got := cfg.NeedDefaults[k]; got != w {
			t.Errorf("%s: v2=%+v v1=%+v", k, got, w)
		}
	}
	if cfg.VramHeadroomGB != 2 || cfg.RamHeadroomGB != 2 {
		t.Errorf("headroom 应为 2/2，got %v/%v", cfg.VramHeadroomGB, cfg.RamHeadroomGB)
	}
	if cfg.GPUExclusiveLinePct != 60 || cfg.GPUShareCeilingPct != 85 {
		t.Errorf("算力线应为 60/85，got %d/%d", cfg.GPUExclusiveLinePct, cfg.GPUShareCeilingPct)
	}
	if cfg.SmallTaskMaxVramGB != 6 || cfg.CPUGatePct != 95 {
		t.Errorf("小任务 6GB / CPU 95%%，got %v/%d", cfg.SmallTaskMaxVramGB, cfg.CPUGatePct)
	}
}
