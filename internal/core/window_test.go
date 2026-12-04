package core

import (
	"encoding/json"
	"testing"
	"time"
)

func d(y int, m time.Month, day, hh, mm int) time.Time {
	return time.Date(y, m, day, hh, mm, 0, 0, time.Local)
}

func TestParseClock(t *testing.T) {
	cases := []struct {
		in   string
		want int
		ok   bool
	}{
		{"00:00", 0, true},
		{"08:30", 510, true},
		{"23:59", 1439, true},
		{"24:00", 1440, true},
		{"24:01", 0, false},
		{"8:30", 510, true},
		{"08:60", 0, false},
		{"", 0, false},
		{"aa:bb", 0, false},
	}
	for _, c := range cases {
		got, err := ParseClock(c.in)
		if c.ok && (err != nil || got != c.want) {
			t.Errorf("ParseClock(%q) = %d, %v; want %d", c.in, got, err, c.want)
		}
		if !c.ok && err == nil {
			t.Errorf("ParseClock(%q) 应该报错", c.in)
		}
	}
}

func TestWeekOf(t *testing.T) {
	cases := []struct {
		termStart string
		t         time.Time
		want      int
	}{
		{"2026-08-24", d(2026, 8, 24, 10, 0), 1},
		{"2026-08-24", d(2026, 8, 30, 10, 0), 1}, // 周日仍第 1 周
		{"2026-08-24", d(2026, 8, 31, 10, 0), 2},
		{"2026-08-24", d(2026, 11, 30, 10, 0), 15},
		{"", d(2026, 11, 30, 10, 0), 0},
		{"2026-08-24", d(2026, 8, 1, 10, 0), 0}, // 开学前
	}
	for _, c := range cases {
		if got := WeekOf(c.termStart, c.t); got != c.want {
			t.Errorf("WeekOf(%q, %s) = %d; want %d", c.termStart, c.t.Format("2006-01-02"), got, c.want)
		}
	}
}

func TestWeekMatches(t *testing.T) {
	cases := []struct {
		weeks string
		week  int
		want  bool
	}{
		{"", 15, true},
		{"", 0, true}, // 没有学期基准时，"" 仍表示"每周"
		{"1-16", 15, true},
		{"1-16", 17, false},
		{"1-16,18", 18, true},
		{"单周", 15, true},
		{"单周", 16, false},
		{"双周", 16, true},
		{"3", 3, true},
		{"3", 4, false},
	}
	for _, c := range cases {
		if got := WeekMatches(c.weeks, c.week); got != c.want {
			t.Errorf("WeekMatches(%q, %d) = %v; want %v", c.weeks, c.week, got, c.want)
		}
	}
}

func TestBlockActiveAt(t *testing.T) {
	tt := &Timetable{TermStart: "2026-08-24", DefaultPolicy: PolicyFree}
	// 2026-11-30 是周一
	mon := func(hh, mm int) time.Time { return d(2026, 11, 30, hh, mm) }
	tue := func(hh, mm int) time.Time { return d(2026, 12, 1, hh, mm) }

	cases := []struct {
		name  string
		block Block
		at    time.Time
		want  bool
	}{
		{"普通时段内", Block{Days: []int{1}, Start: "08:00", End: "10:00"}, mon(9, 0), true},
		{"普通时段外", Block{Days: []int{1}, Start: "08:00", End: "10:00"}, mon(10, 0), false},
		{"别的星期", Block{Days: []int{2}, Start: "08:00", End: "10:00"}, mon(9, 0), false},
		{"跨零点-当天深夜", Block{Days: []int{1}, Start: "23:00", End: "01:00"}, mon(23, 30), true},
		{"跨零点-次日凌晨", Block{Days: []int{1}, Start: "23:00", End: "01:00"}, tue(0, 30), true},
		{"跨零点-次日白天不算", Block{Days: []int{1}, Start: "23:00", End: "01:00"}, tue(12, 0), false},
		{"缓冲提前生效", Block{Days: []int{1}, Start: "08:00", End: "10:00", BufferBefore: 30}, mon(7, 40), true},
		{"缓冲前仍不生效", Block{Days: []int{1}, Start: "08:00", End: "10:00", BufferBefore: 30}, mon(7, 20), false},
		{"课后缓冲内仍生效", Block{Days: []int{1}, Start: "08:00", End: "10:00", BufferAfter: 30}, mon(10, 20), true},
		{"课后缓冲结束后失效", Block{Days: []int{1}, Start: "08:00", End: "10:00", BufferAfter: 30}, mon(10, 40), false},
		{"周次不匹配", Block{Days: []int{1}, Start: "08:00", End: "10:00", Weeks: WeekSpec("1-10")}, mon(9, 0), false},
		{"周次匹配", Block{Days: []int{1}, Start: "08:00", End: "10:00", Weeks: WeekSpec("15")}, mon(9, 0), true},
		{"时间非法", Block{Days: []int{1}, Start: "aa", End: "bb"}, mon(9, 0), false},
	}
	for _, c := range cases {
		if got := c.block.ActiveAt(tt, c.at); got != c.want {
			t.Errorf("%s: ActiveAt = %v; want %v", c.name, got, c.want)
		}
	}
}

func TestPolicyAt(t *testing.T) {
	tt := &Timetable{
		TermStart:     "2026-08-24",
		DefaultPolicy: PolicyFree,
		Blocks: []Block{
			// 课表：周一 08:00-10:00 可用（v1 的 away），120 分钟
			{ID: "cal", Days: []int{1}, Start: "08:00", End: "10:00", Policy: PolicyFree, Source: "semester"},
			// 保留段：周一到周日 09:00-24:00 保留，900 分钟
			{ID: "resv", Days: []int{1, 2, 3, 4, 5, 6, 7}, Start: "09:00", End: "24:00", Policy: PolicyBusy, Source: "manual"},
		},
	}
	mon := func(hh, mm int) time.Time { return d(2026, 11, 30, hh, mm) }

	// 09:30 两者都命中：等 priority 时更窄的课表块胜（与数组先后无关）
	if p, b := tt.PolicyAt(mon(9, 30)); p != PolicyFree || b == nil || b.ID != "cal" {
		t.Errorf("更窄的课表块应胜出，got policy=%v block=%v", p, b)
	}
	if p, b := tt.PolicyAt(mon(11, 0)); p != PolicyBusy || b == nil || b.ID != "resv" {
		t.Errorf("11:00 应命中保留段，got policy=%v block=%v", p, b)
	}
	if tt.ModeAt(mon(11, 0)) != ModeReserved {
		t.Errorf("保留段 mode 应为 reserved")
	}
	if tt.ModeAt(mon(7, 0)) != ModeAvailable {
		t.Errorf("未覆盖时段默认 free → available")
	}

	empty := &Timetable{}
	if p, b := empty.PolicyAt(mon(9, 0)); p != PolicyFree || b != nil {
		t.Errorf("空课表应返回默认 free，got %v %v", p, b)
	}
	busyDefault := &Timetable{DefaultPolicy: PolicyBusy}
	if busyDefault.ModeAt(mon(9, 0)) != ModeReserved {
		t.Errorf("默认 busy 时 mode 应为 reserved")
	}
}

// TestPolicyAtOverlapRules 表驱动覆盖重叠裁决的每条显式规则：
// priority → 窄块 → busy → 晚开始，以及默认策略、跨零点、数组顺序无关。
func TestPolicyAtOverlapRules(t *testing.T) {
	mon := func(hh, mm int) time.Time { return d(2026, 11, 30, hh, mm) } // 周一
	tue := func(hh, mm int) time.Time { return d(2026, 12, 1, hh, mm) }  // 周二
	all := []int{1, 2, 3, 4, 5, 6, 7}
	blk := func(id string, days []int, start, end string, p Policy, prio int) Block {
		return Block{ID: id, Days: days, Start: start, End: end, Policy: p, Priority: prio}
	}
	focused := func(id string, days []int, start, end string, p Policy) Block {
		return blk(id, days, start, end, p, 0)
	}

	cases := []struct {
		name   string
		blocks []Block
		def    Policy // "" = free
		at     time.Time
		want   Policy
		wantID string // "" = 未命中（块指针应为 nil）
	}{
		// a. 等 priority、课表块更窄 → free 胜（"上课时电脑可自动用"的典型配置）
		{"等priority窄课表free胜", []Block{
			focused("cal", []int{1}, "08:00", "10:00", PolicyFree),
			focused("resv", all, "09:00", "24:00", PolicyBusy),
		}, "", mon(9, 30), PolicyFree, "cal"},
		// b. 等 priority、保留段更窄 → busy 胜
		{"等priority窄保留busy胜", []Block{
			focused("cal", all, "08:00", "24:00", PolicyFree),
			focused("resv", []int{1}, "09:00", "10:00", PolicyBusy),
		}, "", mon(9, 30), PolicyBusy, "resv"},
		// c. 等 priority、等宽 → busy 胜（保守）
		{"等priority等宽busy胜", []Block{
			focused("cal", []int{1}, "09:00", "11:00", PolicyFree),
			focused("resv", []int{1}, "10:00", "12:00", PolicyBusy),
		}, "", mon(10, 30), PolicyBusy, "resv"},
		// d. 同宽同 priority 且同类策略 → 晚开始胜
		{"同宽同priority晚开始胜", []Block{
			focused("early", []int{1}, "08:00", "10:00", PolicyFree),
			focused("late", []int{1}, "09:00", "11:00", PolicyFree),
		}, "", mon(9, 30), PolicyFree, "late"},
		// d2. 数组顺序反过来，结论不变：不再依赖"谁先定义"
		{"同宽同priority晚开始胜_反序", []Block{
			focused("late", []int{1}, "09:00", "11:00", PolicyFree),
			focused("early", []int{1}, "08:00", "10:00", PolicyFree),
		}, "", mon(9, 30), PolicyFree, "late"},
		// e. priority 压过宽度与 busy 保守
		{"保留段priority高busy胜", []Block{
			focused("cal", []int{1}, "08:00", "10:00", PolicyFree),
			blk("resv", all, "09:00", "24:00", PolicyBusy, 5),
		}, "", mon(9, 30), PolicyBusy, "resv"},
		{"课表priority高free胜", []Block{
			blk("cal", []int{1}, "08:00", "10:00", PolicyFree, 5),
			focused("resv", all, "09:00", "24:00", PolicyBusy),
		}, "", mon(9, 30), PolicyFree, "cal"},
		{"负priority让路给0", []Block{
			blk("cal", []int{1}, "08:00", "10:00", PolicyFree, -3),
			focused("resv", all, "09:00", "24:00", PolicyBusy),
		}, "", mon(9, 30), PolicyBusy, "resv"},
		// f. 三块重叠：priority 最高的即使最宽也胜（priority 先于窄块比较）
		{"三块priority最高最宽仍胜", []Block{
			blk("wide", all, "08:00", "10:00", PolicyBusy, 7),
			focused("narrow", []int{1}, "09:00", "09:10", PolicyFree),
			blk("mid", []int{1}, "09:05", "09:06", PolicyFree, 3),
		}, "", mon(9, 5), PolicyBusy, "wide"},
		// f2. 三块同 priority → 最窄的胜
		{"三块同priority最窄胜", []Block{
			focused("wide", all, "08:00", "12:00", PolicyBusy),
			focused("narrow", []int{1}, "09:00", "09:10", PolicyFree),
			focused("mid", []int{1}, "08:30", "10:30", PolicyFree),
		}, "", mon(9, 5), PolicyFree, "narrow"},
		// g. 无命中 → DefaultPolicy（free / busy 两种）
		{"无命中free默认", []Block{
			focused("cal", []int{2}, "08:00", "10:00", PolicyFree),
		}, "", mon(9, 0), PolicyFree, ""},
		{"无命中busy默认", []Block{
			focused("cal", []int{2}, "08:00", "10:00", PolicyFree),
		}, PolicyBusy, mon(9, 0), PolicyBusy, ""},
		// h. 跨零点块参与裁决
		{"跨零点窄busy胜", []Block{
			focused("cross", []int{1}, "23:00", "01:00", PolicyFree),
			focused("resv", []int{1}, "23:30", "24:00", PolicyBusy),
		}, "", mon(23, 45), PolicyBusy, "resv"},
		{"跨零点次日凌晨生效", []Block{
			focused("cross", []int{1}, "23:00", "01:00", PolicyFree),
			focused("resv", []int{1}, "23:30", "24:00", PolicyBusy),
		}, "", tue(0, 30), PolicyFree, "cross"},
		{"跨零点priority胜", []Block{
			focused("cal", []int{1}, "22:00", "23:30", PolicyFree),
			blk("cross", []int{1}, "23:00", "01:00", PolicyBusy, 9),
		}, "", mon(23, 15), PolicyBusy, "cross"},
		// i. 空 policy 按 v1 语义归一成 free
		{"空policy归一free", []Block{
			focused("implicit", []int{1}, "08:00", "09:00", ""),
			focused("resv", all, "08:00", "24:00", PolicyBusy),
		}, "", mon(8, 30), PolicyFree, "implicit"},
	}

	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			tt := &Timetable{DefaultPolicy: c.def, Blocks: c.blocks}
			p, b := tt.PolicyAt(c.at)
			if p != c.want {
				t.Fatalf("策略 = %v；期望 %v", p, c.want)
			}
			if c.wantID == "" {
				if b != nil {
					t.Fatalf("不该命中块，却返回 %+v", b)
				}
				return
			}
			if b == nil || b.ID != c.wantID {
				t.Fatalf("命中块 = %v；期望 %q", b, c.wantID)
			}
		})
	}
}

// TestPolicyAtNilTimetable 钉住 nil 时间表的既有语义。
func TestPolicyAtNilTimetable(t *testing.T) {
	var tt *Timetable
	if p, b := tt.PolicyAt(d(2026, 11, 30, 9, 0)); p != PolicyFree || b != nil {
		t.Fatalf("nil 时间表应返回 free, nil：got %v %v", p, b)
	}
}

func TestWeekSet(t *testing.T) {
	// v1 实际数据：具体周次数组
	var a struct {
		W WeekSet `json:"w"`
	}
	if err := json.Unmarshal([]byte(`{"w":[15,16,17,18,19]}`), &a); err != nil {
		t.Fatalf("数组形式解析失败：%v", err)
	}
	if len(a.W.List) != 5 || !a.W.Matches(15) || a.W.Matches(14) {
		t.Fatalf("数组形式不对：%+v", a.W)
	}
	// 规则字符串
	var b struct {
		W WeekSet `json:"w"`
	}
	if err := json.Unmarshal([]byte(`{"w":"1-16"}`), &b); err != nil {
		t.Fatalf("字符串形式解析失败：%v", err)
	}
	if !b.W.Matches(10) || b.W.Matches(17) {
		t.Fatalf("字符串形式不对：%+v", b.W)
	}
	// 空值 = 不限
	var c struct {
		W WeekSet `json:"w"`
	}
	if err := json.Unmarshal([]byte(`{"w":null}`), &c); err != nil {
		t.Fatalf("null 应容忍：%v", err)
	}
	if !c.W.IsEmpty() || !c.W.Matches(3) {
		t.Fatalf("空集合应匹配所有周：%+v", c.W)
	}
	// 回写保持原形状
	out, _ := json.Marshal(a)
	if string(out) != `{"w":[15,16,17,18,19]}` {
		t.Fatalf("数组回写不对：%s", out)
	}
	out, _ = json.Marshal(b)
	if string(out) != `{"w":"1-16"}` {
		t.Fatalf("字符串回写不对：%s", out)
	}
}
func TestBlockDateOnly(t *testing.T) {
	b := Block{Date: "2026-12-04", Start: "09:00", End: "10:00", Policy: PolicyFree}
	at := func(y, m, d, hh, mm int) time.Time {
		return time.Date(y, time.Month(m), d, hh, mm, 0, 0, time.Local)
	}
	if !b.ActiveAt(nil, at(2026, 12, 4, 9, 30)) {
		t.Fatal("date 事件应在当日 09:30 生效")
	}
	if b.ActiveAt(nil, at(2026, 12, 3, 9, 30)) {
		t.Fatal("date 事件不应在前一天生效")
	}
	if b.ActiveAt(nil, at(2026, 12, 5, 9, 30)) {
		t.Fatal("date 事件不应在次日生效")
	}
	if b.ActiveAt(nil, at(2026, 12, 4, 10, 0)) {
		t.Fatal("date 事件应在结束时刻失效")
	}
}
