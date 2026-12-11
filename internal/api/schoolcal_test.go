package api

import (
	"bytes"
	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var schoolCalPayload = map[string]any{
	"terms": []map[string]any{
		{"name": "2026-2027 秋季学期", "start": "2026-09-14", "end": "2027-01-15", "teachingStart": "2026-09-14", "teachingEnd": "2027-01-03"},
		{"name": "2026-2027 春季学期", "start": "2027-02-22", "end": "2027-06-25", "teachingStart": "2027-02-22", "teachingEnd": "2027-06-25"},
	},
	"holidays": []map[string]any{
		{"name": "停课考试期", "start": "2027-01-04", "end": "2027-01-15", "enabled": true},
		{"name": "寒假", "start": "2027-01-16", "end": "2027-02-21", "enabled": true},
	},
}

func TestSchoolCalendarGetPutBackup(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	s.DataDir = t.TempDir()

	code, body := doAPI(t, s, http.MethodPut, "/api/calendar", schoolCalPayload, true)
	if code != 200 || body["ok"] != true {
		t.Fatalf("PUT 校历应 200：%d %v", code, body)
	}
	// PUT 响应日期是当前测试时钟；只校验字段存在，具体周次由 GET 指定日期验证。

	code, body = doAPI(t, s, http.MethodGet, "/api/calendar?date=2027-01-04", nil, false)
	if code != 200 {
		t.Fatalf("GET 校历应 200：%d %v", code, body)
	}
	if body["weekNo"] != nil || body["isTeachingDay"] != false || body["inBreak"] != true {
		t.Fatalf("1/4 应为停课/非教学日：%v", body)
	}
	if body["term"] != "2026-2027 秋季学期" {
		t.Fatalf("1/4 学期不对：%v", body)
	}

	code, body = doAPI(t, s, http.MethodGet, "/api/calendar?date=2026-12-12", nil, false)
	if code != 200 || body["isWeekend"] != true || body["isMakeupWorkday"] != false || body["isTeachingDay"] != true {
		t.Fatalf("12/12 周六事实字段不对：%d %v", code, body)
	}

	code, body = doAPI(t, s, http.MethodGet, "/api/calendar?date=2027-02-22", nil, false)
	if code != 200 || body["weekNo"] != float64(1) || body["isTeachingDay"] != true || body["inBreak"] != false {
		t.Fatalf("2/22 应为春季第 1 周/教学日：%d %v", code, body)
	}

	// 第二次 PUT 必须备份旧版。
	code, body = doAPI(t, s, http.MethodPut, "/api/calendar", schoolCalPayload, true)
	if code != 200 || body["backup"] == "" {
		t.Fatalf("第二次 PUT 应返回 backup：%d %v", code, body)
	}
	backup, _ := body["backup"].(string)
	if !strings.Contains(filepath.Base(backup), "school-calendar.bak-") {
		t.Fatalf("备份文件名不对：%s", backup)
	}
	if _, err := os.Stat(backup); err != nil {
		t.Fatalf("备份文件不存在：%v", err)
	}
}

func TestSchoolCalendarBadJSONRejected(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := doAPI(t, s, http.MethodPut, "/api/calendar", map[string]any{"terms": []any{map[string]any{"start": "bad"}}}, true)
	if code != 400 || body["error"] != "invalid_calendar" {
		t.Fatalf("坏校历应 400 invalid_calendar：%d %v", code, body)
	}
}

func TestSchoolCalendarIfMatch(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	s.DataDir = t.TempDir()
	code, body := doAPI(t, s, http.MethodPut, "/api/calendar", schoolCalPayload, true)
	if code != 200 || body["version"] != float64(1) {
		t.Fatalf("首次 PUT version 应为 1：%d %v", code, body)
	}
	// 旧版本 If-Match 必须 409，不能覆盖。
	req := localReq(httptest.NewRequest(http.MethodPut, "/api/calendar", bytes.NewReader(mustJSON(t, schoolCalPayload))))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(apibase.HeaderClient, apibase.ClientDesktop)
	req.Header.Set(apibase.HeaderDesktopCap, s.DesktopCapability())
	req.Header.Set("If-Match", `"0"`)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("旧 If-Match 应 409，实际 %d %s", rec.Code, rec.Body.String())
	}
}

func TestSchoolCalendarTimezoneMetaRange(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	s.DataDir = t.TempDir()
	payload := map[string]any{
		"timezone": "UTC",
		"terms":    schoolCalPayload["terms"],
		"holidays": schoolCalPayload["holidays"],
	}
	code, body := doAPI(t, s, http.MethodPut, "/api/calendar", payload, true)
	if code != 200 {
		t.Fatalf("PUT: %d %v", code, body)
	}
	// 进程本地是 Asia/Shanghai；查询 date 必须按校历 UTC 解释，不能掉到前一天。
	code, body = doAPI(t, s, http.MethodGet, "/api/calendar?date=2026-12-12", nil, false)
	if code != 200 || body["date"] != "2026-12-12" {
		t.Fatalf("timezone 查询日期错：%d %v", code, body)
	}
	code, meta := doAPI(t, s, http.MethodGet, "/api/calendar/meta", nil, false)
	if code != 200 || meta["configured"] != true || meta["timezone"] != "UTC" {
		t.Fatalf("meta 错：%d %v", code, meta)
	}
	code, rng := doAPI(t, s, http.MethodGet, "/api/calendar?from=2027-01-03&to=2027-01-04", nil, false)
	days, _ := rng["days"].([]any)
	if code != 200 || len(days) != 2 {
		t.Fatalf("range 应 2 天：%d %v", code, rng)
	}
	d1, _ := days[1].(map[string]any)
	if d1["date"] != "2027-01-04" || d1["inBreak"] != true {
		t.Fatalf("1/4 应停课：%v", d1)
	}
}
