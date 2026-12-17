package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

func TestCalendarCRUD(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := post(t, s, "/api/calendar", map[string]any{
		"title": "高数", "days": []int{1}, "start": "08:00", "end": "09:40",
		"weeks": []int{15, 16}, "bufferBefore": 10, "bufferAfter": 20,
	})
	if code != 200 {
		t.Fatalf("新建课表失败：%d %v", code, body)
	}
	ev := body["event"].(map[string]any)
	// v1 形状：title / type / allowAutomation，而不是内部的 label / policy
	if ev["title"] != "高数" || ev["type"] != "away" {
		t.Fatalf("课表块字段不对：%v", ev)
	}
	if ev["allowAutomation"] != true {
		t.Fatalf("allowAutomation 应为 true：%v", ev["allowAutomation"])
	}
	id := ev["id"].(string)

	// 10:00 周一：08:00-09:40 + 20 分钟课后缓冲 = 10:00 整，边界不含
	_, st := getDesktop(t, s, "/api/state")
	if _, ok := st["calendar"]; !ok {
		t.Fatalf("state 缺 calendar")
	}
	if code, body = post(t, s, "/api/calendar/delete", map[string]any{"id": id}); code != 200 {
		t.Fatalf("删除失败：%d %v", code, body)
	}
	_, st = getDesktop(t, s, "/api/state")
	if len(st["timetable"].(map[string]any)["blocks"].([]any)) != 0 {
		t.Fatalf("删除后不该有块")
	}
}

func TestCalendarValidation(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	cases := []map[string]any{
		{"title": "", "days": []int{1}, "start": "08:00", "end": "09:00"},
		{"title": "x", "days": []int{}, "start": "08:00", "end": "09:00"},
		{"title": "x", "days": []int{9}, "start": "08:00", "end": "09:00"},
		{"title": "x", "days": []int{1}, "start": "aa", "end": "09:00"},
		{"title": "x", "days": []int{1}, "start": "08:00", "end": "24:00"}, // calendar 不允许 24:00
		{"title": "x", "days": []int{1}, "start": "08:00", "end": "09:00", "bufferBefore": -1},
	}
	for _, c := range cases {
		if code, body := post(t, s, "/api/calendar", c); code != 400 {
			t.Errorf("应 400：%v → %d %v", c, code, body)
		}
	}
}

func TestReservedAffectsMode(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := post(t, s, "/api/reserved", map[string]any{
		"title": "晚上保留", "days": []int{1, 2, 3, 4, 5, 6, 7},
		"start": "09:00", "end": "24:00",
	})
	if code != 200 {
		t.Fatalf("新建保留段失败：%d %v", code, body)
	}
	_, st := getDesktop(t, s, "/api/state")
	if st["mode"] != "reserved" {
		t.Fatalf("10:00 应在保留时段，mode=%v", st["mode"])
	}
	reserved := st["reserved"].([]any)
	if len(reserved) != 1 || reserved[0].(map[string]any)["enabled"] != true {
		t.Fatalf("保留段没落库：%v", reserved)
	}
	id := reserved[0].(map[string]any)["id"].(string)

	if code, body = post(t, s, "/api/reserved/delete", map[string]any{"id": id}); code != 200 {
		t.Fatalf("删除失败：%d %v", code, body)
	}
	_, st = getDesktop(t, s, "/api/state")
	if st["mode"] != "available" {
		t.Fatalf("删除后应变 available，got %v", st["mode"])
	}
}

func TestSettings(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	if code, body := post(t, s, "/api/settings", map[string]any{"termStart": "not-a-date"}); code != 400 {
		t.Fatalf("非法日期应 400：%d %v", code, body)
	}
	if code, body := post(t, s, "/api/settings", map[string]any{"termStart": "2026-08-24"}); code != 200 {
		t.Fatalf("合法日期应 200：%d %v", code, body)
	}
	_, st := getDesktop(t, s, "/api/state")
	if st["termStart"] != "2026-08-24" {
		t.Fatalf("termStart 没保存：%v", st["termStart"])
	}
	if st["currentWeek"] != float64(15) {
		t.Fatalf("当前周应为 15，got %v", st["currentWeek"])
	}
}

func TestYieldEndpoint(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	_, body := post(t, s, "/api/tasks", map[string]any{
		"title": "占用", "resources": map[string]int{"gpu": 1}, "durationMin": 30,
	})
	holder := body["task"].(map[string]any)["id"].(string)
	if code, _ := post(t, s, "/api/acquire", map[string]any{"id": holder}); code != 200 {
		t.Fatalf("持有者申请失败")
	}
	// 没有让路请求时
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, localReq(httptest.NewRequest(http.MethodGet, "/api/yield?taskId="+holder, nil)))
	if rec.Code != 200 || !containsAll(rec.Body.String(), `"yield":false`) {
		t.Fatalf("应返回 yield=false：%s", rec.Body.String())
	}
	// 发起让路
	_, body = post(t, s, "/api/tasks", map[string]any{
		"title": "抢的", "resources": map[string]int{"gpu": 1}, "manual": true,
	})
	reqID := body["task"].(map[string]any)["id"].(string)
	if code, _ := post(t, s, "/api/acquire", map[string]any{"id": reqID}); code != 409 {
		t.Fatalf("应 409 请求让路")
	}
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, localReq(httptest.NewRequest(http.MethodGet, "/api/yield?taskId="+holder, nil)))
	if !containsAll(rec.Body.String(), `"yield":true`, reqID) {
		t.Fatalf("应返回 yield=true 且带请求者：%s", rec.Body.String())
	}
}

func containsAll(s string, subs ...string) bool {
	for _, x := range subs {
		if !contains(s, x) {
			return false
		}
	}
	return true
}

func contains(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

var _ = core.PolicyFree
