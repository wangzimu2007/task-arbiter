package apibase

import (
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

func TestAwayWindowsSchoolCalendarFiltersBreak(t *testing.T) {
	raw := []byte(`{
	  "terms":[
	    {"name":"秋季","start":"2026-09-14","end":"2027-01-15","teachingStart":"2026-09-14","teachingEnd":"2027-01-03"},
	    {"name":"春季","start":"2027-02-22","end":"2027-06-25","teachingStart":"2027-02-22","teachingEnd":"2027-06-25"}
	  ],
	  "holidays":[{"name":"停课考试期","start":"2027-01-04","end":"2027-01-15","enabled":true}]
	}`)
	st := &core.State{
		Settings: core.Settings{SchoolCalendar: raw},
		Timetable: core.Timetable{
			DefaultPolicy: core.PolicyFree,
			TermStart:     "2026-09-14",
			Blocks: []core.Block{{
				ID: "b", Days: []int{1}, Start: "08:00", End: "10:00",
				Policy: core.PolicyFree, Weeks: core.WeekSpec(""),
			}},
		},
	}
	breakDay := time.Date(2027, 1, 4, 8, 30, 0, 0, time.Local) // 周一，停课
	if got := AwayWindows(st, breakDay); len(got) != 0 {
		t.Fatalf("1/4 停课不应生成 awayWindows，实际 %v", got)
	}
	springDay := time.Date(2027, 2, 22, 8, 30, 0, 0, time.Local) // 春季第 1 周周一
	if got := AwayWindows(st, springDay); len(got) == 0 {
		t.Fatalf("2/22 教学日应生成 awayWindows")
	}
}
