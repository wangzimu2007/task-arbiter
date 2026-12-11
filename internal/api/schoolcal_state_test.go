package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

func TestStateCurrentWeekUsesSchoolCalendar(t *testing.T) {
	st := freeState()
	st.Timetable.TermStart = "2026-08-24"
	st.Timetable.Blocks = []core.Block{{
		ID: "mon-class", Days: []int{1}, Start: "08:00", End: "10:00",
		Policy: core.PolicyFree, Label: "课", Weeks: core.WeekSpec("1-20"),
	}}
	s := newTestServer(t, st, goodProbe())
	s.DataDir = t.TempDir()
	code, body := doAPI(t, s, http.MethodPut, "/api/calendar", schoolCalPayload, true)
	if code != 200 {
		t.Fatalf("PUT 校历失败：%d %v", code, body)
	}

	s.Now = func() time.Time { return time.Date(2027, 1, 4, 10, 0, 0, 0, time.Local) }
	code, body = doAPI(t, s, http.MethodGet, "/api/state", nil, false)
	if code != 200 {
		t.Fatalf("state 1/4 失败：%d", code)
	}
	if body["currentWeek"] != nil {
		t.Fatalf("1/4 停课 currentWeek 应为 null，实际 %v", body["currentWeek"])
	}
	if body["legacyWeek"] == nil || body["legacyWeek"] == float64(0) {
		t.Fatalf("legacyWeek 应保留旧线性值：%v", body["legacyWeek"])
	}
	sc, _ := body["schoolCalendar"].(map[string]any)
	if sc == nil || sc["inBreak"] != true || sc["isTeachingDay"] != false {
		t.Fatalf("1/4 schoolCalendar 应 inBreak=true/isTeachingDay=false：%v", sc)
	}
	away, _ := body["awayWindows"].([]any)
	if len(away) != 0 {
		t.Fatalf("1/4 停课不应有 awayWindows：%v", away)
	}

	s.Now = func() time.Time { return time.Date(2027, 2, 22, 10, 0, 0, 0, time.Local) }
	code, body = doAPI(t, s, http.MethodGet, "/api/state", nil, false)
	if code != 200 {
		t.Fatalf("state 2/22 失败：%d", code)
	}
	if body["currentWeek"] != float64(1) {
		t.Fatalf("2/22 春季第 1 周，currentWeek 应 1，实际 %v", body["currentWeek"])
	}
	sc, _ = body["schoolCalendar"].(map[string]any)
	if sc == nil || sc["inBreak"] != false || sc["isTeachingDay"] != true {
		t.Fatalf("2/22 schoolCalendar 应教学日：%v", sc)
	}
}
