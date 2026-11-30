package core

import (
	"encoding/json"
	"testing"
	"time"
)

// FuzzParseClock 保证任何字符串都只会返回 (分钟, error)，不会 panic。
func FuzzParseClock(f *testing.F) {
	for _, s := range []string{"00:00", "8:30", "24:00", "24:01", "aa:bb", "", ":30", "12:", "999:00"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		m, err := ParseClock(s)
		if err != nil {
			return
		}
		if m < 0 || m > 24*60 {
			t.Fatalf("解析成功却越界：%q → %d", s, m)
		}
	})
}

// FuzzWeekSet 保证任意 JSON 都不会让 UnmarshalJSON panic；
// 解析成功后 Matches 也不能 panic。
func FuzzWeekSet(f *testing.F) {
	for _, s := range []string{`[1,2,3]`, `"1-16"`, `"单周"`, `null`, `[]`, `"1-16,18"`, `"bad"`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		var w WeekSet
		if err := json.Unmarshal(raw, &w); err != nil {
			return
		}
		for _, week := range []int{0, 1, 7, 15, 99} {
			_ = w.Matches(week)
		}
	})
}

// FuzzBlockActiveAt 保证随意的时间串不会让块判定 panic。
func FuzzBlockActiveAt(f *testing.F) {
	f.Add("08:00", "10:00", 1, 9, 0)
	f.Add("23:00", "01:00", 1, 0, 30)
	f.Add("24:00", "24:00", 7, 23, 59)
	f.Fuzz(func(t *testing.T, start, end string, day, hh, mm int) {
		if day < 1 || day > 7 || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
			return
		}
		b := Block{Days: []int{day}, Start: start, End: end, Policy: PolicyFree}
		tt := &Timetable{Blocks: []Block{b}}
		_, _ = tt.PolicyAt(time.Date(2026, 11, 30, hh, mm, 0, 0, time.Local))
	})
}
