package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	ical "github.com/wangzimu2007/task-arbiter/internal/ics"
)

// icsState 返回一个带「课表 / 保留段 / 跨天块」的固定 state。
func icsState() *core.State {
	return &core.State{
		SchemaVersion: 1,
		Resources:     map[string]core.Resource{},
		Settings:      core.Settings{TermStart: "2026-08-24"},
		Timetable: core.Timetable{
			TermStart:     "2026-08-24",
			DefaultPolicy: core.PolicyFree,
			Blocks: []core.Block{
				{ID: "c1", Days: []int{1}, Start: "08:00", End: "09:40", Policy: core.PolicyFree, Label: "高等代数"},
				{ID: "r1", Days: []int{1, 2, 3, 4, 5, 6, 7}, Start: "19:00", End: "24:00", Policy: core.PolicyBusy, Label: "保留"},
				{ID: "night", Days: []int{1}, Start: "22:00", End: "01:00", Policy: core.PolicyBusy, Label: "跨天块"},
			},
		},
	}
}

func TestICSEndpointReturnsCalendar(t *testing.T) {
	s := newTestServer(t, icsState(), core.ProbeResult{})
	rec := rawGet(t, s, "/api/ics")
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/ics 应 200，实际 %d：%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/calendar") {
		t.Fatalf("Content-Type 应为 text/calendar，实际 %q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "task-arbiter.ics") {
		t.Fatalf("Content-Disposition 应带文件名：%q", cd)
	}
	// 私有订阅：不许被缓存，也不许被收录
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("Cache-Control 应含 no-store：%q", cc)
	}
	if xr := rec.Header().Get("X-Robots-Tag"); !strings.Contains(xr, "noindex") {
		t.Fatalf("X-Robots-Tag 应 noindex：%q", xr)
	}

	body := rec.Body.String()
	if !strings.HasPrefix(body, "BEGIN:VCALENDAR\r\n") || !strings.HasSuffix(body, "END:VCALENDAR\r\n") {
		t.Fatalf("不是合法 VCALENDAR：%.80q", body)
	}
	if !strings.Contains(body, "SUMMARY:高等代数") {
		t.Fatalf("缺课表事件：%s", body)
	}
	if !strings.Contains(body, "SUMMARY:保留") {
		t.Fatalf("缺保留段事件：%s", body)
	}
	if !strings.Contains(body, "CATEGORIES:课表") || !strings.Contains(body, "CATEGORIES:保留段") {
		t.Fatalf("事件类别不对：%s", body)
	}
	// free 块是可用的透明时间，busy 块默认 OPAQUE
	if strings.Count(body, "TRANSP:TRANSPARENT") < 2 { // 课表 + 建议(?)
		t.Fatalf("课表事件应为 TRANSPARENT：%s", body)
	}
	if !strings.Contains(body, "TRANSP:OPAQUE") {
		t.Fatalf("保留段应为 OPAQUE：%s", body)
	}
}

// 跨天块：22:00–次日 01:00 必须在 ICS 里跨到次日（UTC 换算后 DTEND 落在次日凌晨）。
func TestICSSpanCrossDay(t *testing.T) {
	st := icsState()
	s := newTestServer(t, st, core.ProbeResult{})
	rec := rawGet(t, s, "/api/ics?from=2026-11-30&to=2026-12-02")
	if rec.Code != http.StatusOK {
		t.Fatalf("应 200：%d", rec.Code)
	}
	loc := time.Local
	start := time.Date(2026, 11, 30, 22, 0, 0, 0, loc)
	end := time.Date(2026, 12, 1, 1, 0, 0, 0, loc)
	wantStart := "DTSTART:" + ical.FormatUTCTime(start)
	wantEnd := "DTEND:" + ical.FormatUTCTime(end)
	body := rec.Body.String()
	if !strings.Contains(body, wantStart) || !strings.Contains(body, wantEnd) {
		t.Fatalf("跨天块时间不对，want %q / %q：%s", wantStart, wantEnd, body)
	}
}

// 时间区间过滤：默认从 now 起；显式 from/to 只输出区间内的事件。
func TestICSRangeFilter(t *testing.T) {
	s := newTestServer(t, icsState(), core.ProbeResult{})
	// now = 2026-11-30 10:00（周一）。这个窗口里没有周一 08:00 的课了；
	// 12-07 才是下周一。
	rec := rawGet(t, s, "/api/ics?from=2026-12-07&to=2026-12-08")
	body := rec.Body.String()
	if !strings.Contains(body, "SUMMARY:高等代数") {
		t.Fatalf("应包含 12-07 的课：%s", body)
	}
	// 同一天 12-08 是周二，没有高等代数（days=[1]）
	rec = rawGet(t, s, "/api/ics?from=2026-12-08&to=2026-12-09")
	if body = rec.Body.String(); strings.Contains(body, "SUMMARY:高等代数") {
		t.Fatalf("12-08 不该有周一课：%s", body)
	}
}

// include 过滤：只要课表 / 只要任务。
func TestICSIncludeFilter(t *testing.T) {
	s := newTestServer(t, icsState(), core.ProbeResult{})
	rec := rawGet(t, s, "/api/ics?from=2026-12-07&to=2026-12-08&include=calendar")
	body := rec.Body.String()
	if !strings.Contains(body, "SUMMARY:高等代数") {
		t.Fatalf("include=calendar 应有课表：%s", body)
	}
	if strings.Contains(body, "SUMMARY:保留") {
		t.Fatalf("include=calendar 不该有保留段：%s", body)
	}
	rec = rawGet(t, s, "/api/ics?from=2026-12-07&to=2026-12-08&include=reserved")
	body = rec.Body.String()
	if strings.Contains(body, "SUMMARY:高等代数") {
		t.Fatalf("include=reserved 不该有课表：%s", body)
	}
	if !strings.Contains(body, "SUMMARY:保留") {
		t.Fatalf("include=reserved 应有保留段：%s", body)
	}
}

// 参数错误必须 400 invalid_param，不能悄悄给一份"看起来正常"的日历。
func TestICSInvalidParams(t *testing.T) {
	s := newTestServer(t, icsState(), core.ProbeResult{})
	cases := []string{
		"/api/ics?from=2026-12-10&to=2026-12-01",
		"/api/ics?from=不是日期",
		"/api/ics?days=0",
		"/api/ics?days=367",
		"/api/ics?days=abc",
		"/api/ics?include=bogus",
		"/api/ics?include=,,,",
		"/api/ics?from=2025-01-01&to=2026-12-01", // 超过 366 天
	}
	// 注意：include= 空串等价于"未指定"（回退默认三类），不算错误 —— 前端拼参数时
	// 空值很常见，没必要因此打 400。
	for _, path := range cases {
		rec := rawGet(t, s, path)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s 应 400，实际 %d %s", path, rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["error"] != "invalid_param" {
			t.Fatalf("%s 应返回 invalid_param JSON：%s", path, rec.Body.String())
		}
	}
}

// 空 state 也要输出合法空日历（订阅端不应报错）。
func TestICSEmptyStateValid(t *testing.T) {
	s := newTestServer(t, &core.State{SchemaVersion: 1}, core.ProbeResult{})
	rec := rawGet(t, s, "/api/ics")
	if rec.Code != http.StatusOK {
		t.Fatalf("应 200：%d", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "BEGIN:VEVENT") {
		t.Fatalf("空 state 不该有事件：%s", body)
	}
	if !strings.Contains(body, "VERSION:2.0") || !strings.Contains(body, "END:VCALENDAR") {
		t.Fatalf("空日历结构不合法：%s", body)
	}
}

// 任务排期部分：运行中的租约 + 带样本的排期建议（TENTATIVE，只读）。
func TestICSTaskScheduleEvents(t *testing.T) {
	st := icsState()
	started := core.TimeOf(time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local))
	expires := core.TimeOf(time.Date(2026, 11, 30, 11, 0, 0, 0, time.Local))
	st.Leases = []core.Lease{{
		ID: "lease-1", TaskID: "task-1", Title: "每日一龙", Resources: map[string]int{"gpu": 1},
		StartedAt: started, ExpiresAt: expires,
	}}
	st.Registry = []core.RegistryEntry{{Name: "Daily-All", Title: "Daily-All", Enabled: true}}
	writeDurations(t, `at,title,taskId,startedAt,endedAt,actualMin,result
2026-11-29 09:00:00,"Daily-All",t1,2026-11-29 08:00:00,2026-11-29 09:00:00,60.00,ok
2026-11-28 09:00:00,"Daily-All",t2,2026-11-28 08:00:00,2026-11-28 09:00:00,50.00,ok
2026-11-27 09:00:00,"Daily-All",t3,2026-11-27 08:00:00,2026-11-27 09:00:00,55.00,ok
2026-11-26 09:00:00,"Daily-All",t4,2026-11-26 08:00:00,2026-11-26 09:00:00,40.00,ok
2026-11-25 09:00:00,"Daily-All",t5,2026-11-25 08:00:00,2026-11-25 09:00:00,45.00,ok
`)
	s := newTestServer(t, st, core.ProbeResult{})
	rec := rawGet(t, s, "/api/ics?from=2026-11-30&to=2026-12-03")
	body := rec.Body.String()
	if !strings.Contains(body, "SUMMARY:运行中：每日一龙") {
		t.Fatalf("缺运行中事件：%s", body)
	}
	if !strings.Contains(body, "SUMMARY:建议：Daily-All") {
		t.Fatalf("缺排期建议事件：%s", body)
	}
	if !strings.Contains(body, "STATUS:TENTATIVE") {
		t.Fatalf("建议事件必须是 TENTATIVE：%s", body)
	}
	if !strings.Contains(body, "CATEGORIES:排期建议") {
		t.Fatalf("建议事件类别不对：%s", body)
	}
}

// 非本机请求：没有令牌 403，且响应里不能出现任何日历内容；带 ?token= 才 200。
func TestICSTokenGateAtHTTPLayer(t *testing.T) {
	s := newTestServer(t, icsState(), core.ProbeResult{})
	tok := s.LANToken()

	request := func(path, token string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "192.168.1.50:5000"
		req.Host = "127.0.0.1:8787"
		if token != "" {
			req.Header.Set(apibase.HeaderLANToken, token)
		}
		s.Handler().ServeHTTP(rec, req)
		return rec
	}

	rec := request("/api/ics", "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("非本机无令牌应 403：%d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "BEGIN:VCALENDAR") {
		t.Fatalf("403 响应泄露了日历内容：%s", rec.Body.String())
	}
	rec = request("/api/ics?token="+tok, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("带 query 令牌应 200：%d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "BEGIN:VCALENDAR") {
		t.Fatalf("带令牌应返回日历：%s", rec.Body.String())
	}
	// 错误令牌 → 403
	rec = request("/api/ics?token=deadbeef", "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("错误令牌应 403：%d", rec.Code)
	}
}

func TestICSMethodNotAllowed(t *testing.T) {
	s := newTestServer(t, icsState(), core.ProbeResult{})
	rec := httptest.NewRecorder()
	req := localReq(httptest.NewRequest(http.MethodPost, "/api/ics", nil))
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/ics 应 405，实际 %d", rec.Code)
	}
}

// HEAD 只返回头，不返回 body（日历客户端探测用）。
func TestICSHeadNoBody(t *testing.T) {
	s := newTestServer(t, icsState(), core.ProbeResult{})
	rec := httptest.NewRecorder()
	req := localReq(httptest.NewRequest(http.MethodHead, "/api/ics", nil))
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("HEAD 应 200：%d", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("HEAD 不该有 body：%q", rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/calendar") {
		t.Fatalf("HEAD 也要有 Content-Type：%q", ct)
	}
}
