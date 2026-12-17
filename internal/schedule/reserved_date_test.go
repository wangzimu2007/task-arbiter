package schedule

import (
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

func atLocal(y int, m time.Month, d, hh, mm int) time.Time {
	return time.Date(y, m, d, hh, mm, 0, 0, time.Local)
}

// C2：一次性保留段（Date 非空）按日期优先判定，忽略 Days；跨午夜尾段生效。
func TestWindowActiveAtOneOffDate(t *testing.T) {
	withDays := core.Window{ID: "r-date", Date: "2026-12-17", Days: []int{4}, Start: "09:00", End: "10:00", Enabled: true}
	onlyDate := core.Window{ID: "r-date-only", Date: "2026-12-17", Start: "14:00", End: "15:00", Enabled: true}
	cross := core.Window{ID: "r-cross", Date: "2026-12-17", Start: "23:00", End: "01:00", Enabled: true}
	cases := []struct {
		name string
		w    core.Window
		t    time.Time
		want bool
	}{
		{"Date+Days 当日生效", withDays, atLocal(2026, 12, 17, 9, 30), true},
		{"Date+Days 下周同日不生效（不按星期重复）", withDays, atLocal(2026, 12, 24, 9, 30), false},
		{"Date+Days 次日不生效", withDays, atLocal(2026, 12, 18, 9, 30), false},
		{"仅 Date 当日生效", onlyDate, atLocal(2026, 12, 17, 14, 30), true},
		{"仅 Date 下周不生效", onlyDate, atLocal(2026, 12, 24, 14, 30), false},
		{"跨午夜起始日 23:30", cross, atLocal(2026, 12, 17, 23, 30), true},
		{"跨午夜次日 00:30", cross, atLocal(2026, 12, 18, 0, 30), true},
		{"跨午夜次日 01:00 结束不含", cross, atLocal(2026, 12, 18, 1, 0), false},
		{"跨午夜隔日不生效", cross, atLocal(2026, 12, 19, 0, 30), false},
	}
	for _, c := range cases {
		if got := windowActiveAt(c.w, c.t); got != c.want {
			t.Errorf("%s：windowActiveAt=%v，want %v", c.name, got, c.want)
		}
	}
}

// C2：导入/存储的保留段（仅 Date、Date+Days、循环）在可用槽位与 forecast 固定层
// 都按日期优先；Date+Days 不得在下周同一星期重复；仅 Date 也能出现在预测窗口。
func TestBuildSlotsAndForecastReservedOneOffDate(t *testing.T) {
	st := fcState()
	st.Reserved = []core.Window{
		{ID: "r-date", Date: "2026-12-17", Days: []int{4}, Start: "09:00", End: "10:00", Enabled: true},
		{ID: "r-date-only", Date: "2026-12-17", Start: "14:00", End: "15:00", Enabled: true},
		{ID: "r-weekly", Days: []int{4}, Start: "11:00", End: "12:00", Enabled: true},
	}
	opts := Options{Now: atLocal(2026, 12, 16, 10, 0), HourFrom: 0, HourTo: 1440}
	// 可用槽位：12-17 周三的保留段生效；12-24 下周四只有循环段（11:00–12:00）生效，
	// 09:00–10:00 / 14:00–15:00 不应被一次性段误阻。
	for _, c := range []struct {
		name string
		t    time.Time
		want bool
	}{
		{"当日 09:30 被 Date+Days 保留", atLocal(2026, 12, 17, 9, 30), false},
		{"当日 14:30 被仅 Date 保留", atLocal(2026, 12, 17, 14, 30), false},
		{"下周 09:30 不被一次性 Date+Days 误阻", atLocal(2026, 12, 24, 9, 30), true},
		{"下周 14:30 不被仅 Date 误阻", atLocal(2026, 12, 24, 14, 30), true},
		{"循环段 12-17 11:30 仍保留", atLocal(2026, 12, 17, 11, 30), false},
		{"循环段 12-24 11:30 仍保留", atLocal(2026, 12, 24, 11, 30), false},
	} {
		if got := slotFree(st, c.t, 30*time.Minute, opts); got != c.want {
			t.Errorf("%s：slotFree=%v，want %v", c.name, got, c.want)
		}
	}
	res := BuildForecast(st, core.ProbeResult{}, nil, atLocal(2026, 12, 16, 10, 0), 10)
	starts := map[string]int{}
	for _, f := range res.Fixed {
		if f.Kind != FixedKindWindow {
			continue
		}
		if f.SourceID != "r-date" && f.SourceID != "r-date-only" {
			continue
		}
		starts[f.SourceID+"@"+f.Start.Std().Format("2006-01-02")]++
	}
	if starts["r-date@2026-12-17"] != 1 || starts["r-date@2026-12-24"] != 0 {
		t.Fatalf("Date+Days 保留段固定层应只出现 12-17 一次、不出现在 12-24：%v", starts)
	}
	if starts["r-date-only@2026-12-17"] != 1 || starts["r-date-only@2026-12-24"] != 0 {
		t.Fatalf("仅 Date 保留段应出现在 12-17 固定层且下周不重复：%v", starts)
	}
	// res.Windows 同样按日期：12-17 有 reserved 窗，12-24 不应有一次性段（循环 11:00 仍应有）。
	resSeen := map[string]bool{}
	for _, w := range res.Windows {
		if w.Type == WindowTypeReserved {
			resSeen[w.Title+"@"+w.Start.Std().Format("2006-01-02")] = true
		}
	}
	if !resSeen["r-date@2026-12-17"] || !resSeen["r-date-only@2026-12-17"] {
		t.Fatalf("res.Windows 应含 12-17 的一次性保留窗：%v", resSeen)
	}
	if resSeen["r-date@2026-12-24"] || resSeen["r-date-only@2026-12-24"] {
		t.Fatalf("res.Windows 不应在 12-24 重复一次性保留：%v", resSeen)
	}
	// 仅查次日（12-18）：一次性段不应出现（Date 只在 12-17/跨午夜尾段才生效）。
	next := BuildForecast(st, core.ProbeResult{}, nil, atLocal(2026, 12, 18, 0, 0), 1)
	for _, f := range next.Fixed {
		if f.Kind == FixedKindWindow && (f.SourceID == "r-date" || f.SourceID == "r-date-only") {
			t.Fatalf("仅查 12-18 不应出现 12-17 的一次性保留：%+v", f)
		}
	}
}

// C1-A：一次性保留段跨第二个午夜（23:55–23:50 = 23h55m → 次日 23:50）：按完整区间判定，
// 次日 23:49 命中、23:50 不含；第三日不命中；起始日 23:56 命中。
func TestWindowActiveAtCrossSecondMidnight(t *testing.T) {
	w := core.Window{ID: "r-long", Date: "2026-12-17", Start: "23:55", End: "23:50", Enabled: true}
	for _, c := range []struct {
		name string
		t    time.Time
		want bool
	}{
		{"起始日 23:54", atLocal(2026, 12, 17, 23, 54), false},
		{"起始日 23:56", atLocal(2026, 12, 17, 23, 56), true},
		{"次日 12:00", atLocal(2026, 12, 18, 12, 0), true},
		{"次日 23:49", atLocal(2026, 12, 18, 23, 49), true},
		{"次日 23:50 结束不含", atLocal(2026, 12, 18, 23, 50), false},
		{"第三日 00:00 不命中", atLocal(2026, 12, 19, 0, 0), false},
	} {
		if got := windowActiveAt(w, c.t); got != c.want {
			t.Errorf("%s：windowActiveAt=%v，want %v", c.name, got, c.want)
		}
	}
}
