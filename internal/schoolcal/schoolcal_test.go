package schoolcal

import (
	"testing"
	"time"
)

func testCal(t *testing.T) *Calendar {
	t.Helper()
	raw := []byte(`{
	  "terms":[
	    {"name":"2026-2027 秋季学期","start":"2026-09-14","end":"2027-01-15","teachingStart":"2026-09-14","teachingEnd":"2027-01-03"},
	    {"name":"2026-2027 春季学期","start":"2027-02-22","end":"2027-06-25","teachingStart":"2027-02-22","teachingEnd":"2027-06-25"}
	  ],
	  "holidays":[
	    {"name":"元旦","start":"2027-01-01","end":"2027-01-03","enabled":true},
	    {"name":"停课考试期","start":"2027-01-04","end":"2027-01-15","enabled":true},
	    {"name":"寒假","start":"2027-01-16","end":"2027-02-21","enabled":true}
	  ],
	  "makeupWorkdays":[{"date":"2027-01-31","reason":"春节调休","enabled":true}],
	  "dateOverrides":[]
	}`)
	c, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestAtFallWeekAndBreak(t *testing.T) {
	c := testCal(t)
	got := c.At(date(2026, 12, 11))
	if got.Term != "2026-2027 秋季学期" || got.WeekNo == nil || *got.WeekNo != 13 {
		t.Fatalf("12-11 应为秋季第 13 周：%+v", got)
	}
	if !got.IsTeachingDay || got.InBreak {
		t.Fatalf("12-11 应是教学日：%+v", got)
	}

	got = c.At(date(2027, 1, 4))
	if got.WeekNo != nil || got.IsTeachingDay || !got.InBreak {
		t.Fatalf("1/4 应停课：weekNo=nil isTeaching=false inBreak=true，实际 %+v", got)
	}
	if got.Term != "2026-2027 秋季学期" {
		t.Fatalf("1/4 仍应显示秋季学期：%+v", got)
	}
}

func TestAtSpringWeekOne(t *testing.T) {
	c := testCal(t)
	got := c.At(date(2027, 2, 22))
	if got.Term != "2026-2027 春季学期" || got.WeekNo == nil || *got.WeekNo != 1 {
		t.Fatalf("2/22 应为春季第 1 周：%+v", got)
	}
	if !got.IsTeachingDay || got.InBreak {
		t.Fatalf("2/22 应是教学日：%+v", got)
	}
}

func TestWeekendAndMakeupFacts(t *testing.T) {
	c := testCal(t)
	got := c.At(date(2026, 12, 12))
	if !got.IsWeekend || got.IsMakeupWorkday || !got.IsTeachingDay {
		t.Fatalf("12/12 周六：isWeekend=true,isMakeup=false,isTeachingDay=true，实际 %+v", got)
	}
	got = c.At(date(2027, 1, 31))
	if !got.IsWeekend || !got.IsMakeupWorkday {
		t.Fatalf("1/31 调休周日：isWeekend=true,isMakeup=true，实际 %+v", got)
	}
}

func TestNoTermsFailOpen(t *testing.T) {
	c, err := Parse([]byte(`{"holidays":[{"name":"假","start":"2027-01-01","end":"2027-01-03"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	got := c.At(date(2027, 1, 4))
	if got.HasTerms {
		t.Fatalf("无 terms 不应声明 HasTerms：%+v", got)
	}
}

func TestRejectBadRange(t *testing.T) {
	if _, err := Parse([]byte(`{"terms":[{"start":"2027-02-01","end":"2027-01-01"}]}`)); err == nil {
		t.Fatal("end < start 应拒绝")
	}
}

func date(y int, m time.Month, d int) time.Time {
	return time.Date(y, m, d, 10, 0, 0, 0, time.Local)
}

func TestBoundaryMatrix(t *testing.T) {
	c := testCal(t)
	cases := []struct {
		date              string
		teaching, inBreak bool
		weekZero          bool
	}{
		{"2026-09-13", false, true, true},  // 教学期前一天
		{"2026-09-14", true, false, false}, // 秋季第1周
		{"2027-01-03", false, true, true},  // 教学期末日（元旦假期）
		{"2027-01-04", false, true, true},  // 停课考试首日
		{"2027-01-15", false, true, true},  // 停课考试末日
		{"2027-02-21", false, true, true},  // 寒假末日
		{"2027-02-22", true, false, false}, // 春季第1周
	}
	for _, tc := range cases {
		d, _ := time.ParseInLocation("2006-01-02", tc.date, time.Local)
		got := c.At(d)
		if got.IsTeachingDay != tc.teaching || got.InBreak != tc.inBreak || (got.WeekNo == nil) != tc.weekZero {
			t.Errorf("%s: %+v，期望 teaching=%v break=%v weekNil=%v", tc.date, got, tc.teaching, tc.inBreak, tc.weekZero)
		}
	}
}
