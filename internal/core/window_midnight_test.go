package core

import (
	"testing"
	"time"
)

// C1：一次性跨午夜——Date=起始日；ActiveAt 在次日尾段仍生效；ActiveOnDay/SpanOn
// 按午夜拆分；结束时刻不含；后缓冲越界同样拆尾段；优先级裁决用同一套边界。
func TestOneOffCrossMidnight(t *testing.T) {
	tt := Timetable{
		DefaultPolicy: PolicyFree,
		Blocks: []Block{
			{ID: "once-night", Date: "2026-12-17", Start: "23:00", End: "01:00",
				Policy: PolicyFree, Priority: 10},
			// 2026-12-18 是周五（day=5）；低优先级 busy 00:00–02:00。
			{ID: "busy-fri", Days: []int{5}, Start: "00:00", End: "02:00",
				Policy: PolicyBusy, Priority: 1},
		},
	}
	night := tt.Blocks[0]
	at := func(y int, m time.Month, d, hh, mm int) time.Time {
		return time.Date(y, m, d, hh, mm, 0, 0, time.Local)
	}
	for _, c := range []struct {
		name string
		t    time.Time
		want bool
	}{
		{"起始日 22:59 不含", at(2026, 12, 17, 22, 59), false},
		{"起始日 23:30", at(2026, 12, 17, 23, 30), true},
		{"次日 00:00 尾段含", at(2026, 12, 18, 0, 0), true},
		{"次日 00:30", at(2026, 12, 18, 0, 30), true},
		{"次日 01:00 结束不含", at(2026, 12, 18, 1, 0), false},
		{"隔日不生效", at(2026, 12, 19, 0, 30), false},
	} {
		if got := night.ActiveAt(&tt, c.t); got != c.want {
			t.Errorf("ActiveAt(%s)=%v，want %v", c.name, got, c.want)
		}
	}
	for _, c := range []struct {
		day  time.Time
		want bool
	}{
		{at(2026, 12, 17, 0, 0), true},
		{at(2026, 12, 18, 0, 0), true},
		{at(2026, 12, 19, 0, 0), false},
	} {
		if got := night.ActiveOnDay(&tt, c.day); got != c.want {
			t.Errorf("ActiveOnDay(%s)=%v，want %v", c.day.Format("2006-01-02"), got, c.want)
		}
	}
	// 起始日只展开到午夜；次日展开尾段 00:00–01:00（相邻两段不重叠、不重复）。
	s1, e1, ok1 := night.SpanOn(at(2026, 12, 17, 0, 0))
	if !ok1 || !s1.Equal(at(2026, 12, 17, 23, 0)) || !e1.Equal(at(2026, 12, 18, 0, 0)) {
		t.Fatalf("起始日 SpanOn 应为 23:00–次日00:00：%v–%v ok=%v", s1, e1, ok1)
	}
	s2, e2, ok2 := night.SpanOn(at(2026, 12, 18, 0, 0))
	if !ok2 || !s2.Equal(at(2026, 12, 18, 0, 0)) || !e2.Equal(at(2026, 12, 18, 1, 0)) {
		t.Fatalf("次日 SpanOn 应为 00:00–01:00：%v–%v ok=%v", s2, e2, ok2)
	}
	if _, _, ok := night.SpanOn(at(2026, 12, 19, 0, 0)); ok {
		t.Fatal("隔日不应展开")
	}
	// 准入：次日 00:30 一次性 free（priority 10）压过低优先级 busy；01:00 尾段结束后 busy。
	if p, b := tt.PolicyAt(at(2026, 12, 18, 0, 30)); p != PolicyFree || b == nil || b.ID != "once-night" {
		t.Fatalf("次日 00:30 应命中一次性 free：policy=%v block=%+v", p, b)
	}
	if p, b := tt.PolicyAt(at(2026, 12, 18, 1, 0)); p != PolicyBusy || b == nil || b.ID != "busy-fri" {
		t.Fatalf("次日 01:00 一次性 free 已结束，应命中 busy：policy=%v block=%+v", p, b)
	}
	// 优先级对照：一次性 free 优先级低于 busy 时，次日尾段仍由 busy 胜出。
	tt2 := Timetable{DefaultPolicy: PolicyFree, Blocks: []Block{
		{ID: "once-low", Date: "2026-12-17", Start: "23:00", End: "01:00", Policy: PolicyFree, Priority: 0},
		{ID: "busy-high", Days: []int{5}, Start: "00:00", End: "02:00", Policy: PolicyBusy, Priority: 5},
	}}
	if p, b := tt2.PolicyAt(at(2026, 12, 18, 0, 30)); p != PolicyBusy || b == nil || b.ID != "busy-high" {
		t.Fatalf("低优先级一次性 free 不应压过高优先级 busy：policy=%v block=%+v", p, b)
	}
}

// C1：后缓冲越过午夜（23:50–24:00 + bufferAfter 30 → 次日 00:00–00:30）：
// ActiveAt/ActiveOnDay/SpanOn 在次日尾段一致；ICS 去缓冲后只展开 23:50–24:00；
// 后缓冲只影响调度/预测，不改变“结束时刻不含”。
func TestOneOffCrossMidnightBufferAfter(t *testing.T) {
	tt := Timetable{DefaultPolicy: PolicyFree, Blocks: []Block{
		{ID: "late", Date: "2026-12-17", Start: "23:50", End: "24:00", BufferAfter: 30,
			Policy: PolicyFree, Priority: 10},
	}}
	b := tt.Blocks[0]
	at := func(d, hh, mm int) time.Time { return time.Date(2026, 12, d, hh, mm, 0, 0, time.Local) }
	if !b.ActiveAt(&tt, at(17, 23, 55)) || !b.ActiveAt(&tt, at(18, 0, 10)) || !b.ActiveAt(&tt, at(18, 0, 29)) {
		t.Fatal("23:50–24:00 + 后缓冲 30 应在 12-18 00:29 前仍生效")
	}
	if b.ActiveAt(&tt, at(18, 0, 30)) {
		t.Fatal("12-18 00:30 结束不含")
	}
	if !b.ActiveOnDay(&tt, at(17, 0, 0)) || !b.ActiveOnDay(&tt, at(18, 0, 0)) || b.ActiveOnDay(&tt, at(19, 0, 0)) {
		t.Fatal("后缓冲跨午夜：ActiveOnDay 应在 12-17 与 12-18 生效、12-19 不生效")
	}
	s1, e1, ok := b.SpanOn(at(17, 0, 0))
	if !ok || !s1.Equal(at(17, 23, 50)) || !e1.Equal(at(18, 0, 0)) {
		t.Fatalf("起始日应展开 23:50–24:00：%v–%v", s1, e1)
	}
	s2, e2, ok := b.SpanOn(at(18, 0, 0))
	if !ok || !s2.Equal(at(18, 0, 0)) || !e2.Equal(at(18, 0, 30)) {
		t.Fatalf("次日应展开 00:00–00:30：%v–%v", s2, e2)
	}
	// ICS 去缓冲（BufferAfter=0）：结束 24:00 不构成尾段 → 只展开 12-17 23:50–24:00。
	ics := b
	ics.BufferAfter = 0
	if ics.ActiveOnDay(&tt, at(18, 0, 0)) {
		t.Fatal("ICS 去缓冲后不应在次日生效")
	}
	s3, e3, ok := ics.SpanOn(at(17, 0, 0))
	if !ok || !s3.Equal(at(17, 23, 50)) || !e3.Equal(at(18, 0, 0)) {
		t.Fatalf("ICS 去缓冲后起始日应为 23:50–24:00：%v–%v", s3, e3)
	}
}

// C1-A：跨第二个午夜（起始 23:55、结束 23:50 → 次日 23:50；后缓冲 30 → 第三日 00:20）。
// 先算完整区间再与查询日求交：第三日 00:10 仍命中、00:20 不含；仅查第三日也能展开 00:00–00:20；
// ICS 去缓冲后仍在次日 23:50 结束、不展第三日；逐日展开不重叠。
func TestOneOffCrossSecondMidnight(t *testing.T) {
	tt := Timetable{DefaultPolicy: PolicyFree, Blocks: []Block{
		{ID: "long", Date: "2026-12-17", Start: "23:55", End: "23:50", BufferAfter: 30,
			Policy: PolicyFree, Priority: 10},
	}}
	b := tt.Blocks[0]
	at := func(d, hh, mm int) time.Time { return time.Date(2026, 12, d, hh, mm, 0, 0, time.Local) }
	for _, c := range []struct {
		name string
		t    time.Time
		want bool
	}{
		{"起始日 23:54 不含", at(17, 23, 54), false},
		{"起始日 23:56", at(17, 23, 56), true},
		{"次日 12:00", at(18, 12, 0), true},
		{"次日 23:49（原结束前）", at(18, 23, 49), true},
		{"次日 23:51（后缓冲内）", at(18, 23, 51), true},
		{"第三日 00:10（后缓冲尾段）", at(19, 0, 10), true},
		{"第三日 00:19", at(19, 0, 19), true},
		{"第三日 00:20 结束不含", at(19, 0, 20), false},
		{"第四日不生效", at(20, 0, 10), false},
	} {
		if got := b.ActiveAt(&tt, c.t); got != c.want {
			t.Errorf("ActiveAt(%s)=%v，want %v", c.name, got, c.want)
		}
	}
	for _, c := range []struct {
		day  int
		want bool
	}{
		{17, true}, {18, true}, {19, true}, {20, false},
	} {
		if got := b.ActiveOnDay(&tt, at(c.day, 0, 0)); got != c.want {
			t.Errorf("ActiveOnDay(12-%02d)=%v，want %v", c.day, got, c.want)
		}
	}
	// 逐日展开：12-17 23:55–次日00:00、12-18 00:00–次日00:00、12-19 00:00–00:20；相邻不重叠。
	s17, e17, ok17 := b.SpanOn(at(17, 0, 0))
	if !ok17 || !s17.Equal(at(17, 23, 55)) || !e17.Equal(at(18, 0, 0)) {
		t.Fatalf("12-17 应展开 23:55–次日00:00：%v–%v", s17, e17)
	}
	s18, e18, ok18 := b.SpanOn(at(18, 0, 0))
	if !ok18 || !s18.Equal(at(18, 0, 0)) || !e18.Equal(at(19, 0, 0)) {
		t.Fatalf("12-18 应展开 00:00–次日00:00：%v–%v", s18, e18)
	}
	s19, e19, ok19 := b.SpanOn(at(19, 0, 0))
	if !ok19 || !s19.Equal(at(19, 0, 0)) || !e19.Equal(at(19, 0, 20)) {
		t.Fatalf("12-19 应展开 00:00–00:20：%v–%v", s19, e19)
	}
	if _, _, ok := b.SpanOn(at(20, 0, 0)); ok {
		t.Fatal("第四日不应展开")
	}
	// 仅查第三日：ActiveOnDay/SpanOn 仍返回 00:00–00:20（不因起始日不在查询范围而漏）。
	s, e, ok := b.SpanOn(at(19, 0, 0))
	if !ok || !s.Equal(at(19, 0, 0)) || !e.Equal(at(19, 0, 20)) {
		t.Fatalf("仅查第三日应展开 00:00–00:20：%v–%v ok=%v", s, e, ok)
	}
	// ICS 去缓冲后：原结束 12-18 23:50；不展第三日，SpanOn(12-18)=00:00–23:50。
	ics := b
	ics.BufferAfter = 0
	if ics.ActiveAt(&tt, at(19, 0, 10)) {
		t.Fatal("ICS 去缓冲后第三日 00:10 不应命中")
	}
	if ics.ActiveOnDay(&tt, at(19, 0, 0)) {
		t.Fatal("ICS 去缓冲后第三日不应生效")
	}
	s, e, ok = ics.SpanOn(at(18, 0, 0))
	if !ok || !s.Equal(at(18, 0, 0)) || !e.Equal(at(18, 23, 50)) {
		t.Fatalf("ICS 去缓冲后 12-18 应展开 00:00–23:50：%v–%v", s, e)
	}
}
