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
			// 课表在前：周一 08:00-10:00 可用（v1 的 away）
			{ID: "cal", Days: []int{1}, Start: "08:00", End: "10:00", Policy: PolicyFree, Source: "semester"},
			// 保留段在后：周一到周日 09:00-24:00 保留
			{ID: "resv", Days: []int{1, 2, 3, 4, 5, 6, 7}, Start: "09:00", End: "24:00", Policy: PolicyBusy, Source: "manual"},
		},
	}
	mon := func(hh, mm int) time.Time { return d(2026, 11, 30, hh, mm) }

	if p, b := tt.PolicyAt(mon(9, 30)); p != PolicyFree || b == nil || b.ID != "cal" {
		t.Errorf("课表应优先于保留段，got policy=%v block=%v", p, b)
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
