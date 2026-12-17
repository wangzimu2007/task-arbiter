package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// forecastState 返回 /api/schedule/forecast 的形状测试状态：
// 周一 10:00（newTestServer 的固定时钟）、保留段 09–12、一条时间规则、一个待跑任务。
func forecastState() *core.State {
	return &core.State{
		SchemaVersion: 1,
		Resources:     map[string]core.Resource{"gpu": {Capacity: 1}, "cpu": {Capacity: 2}},
		Settings:      core.Settings{TermStart: "2026-08-24"},
		Timetable:     core.Timetable{TermStart: "2026-08-24", DefaultPolicy: core.PolicyFree},
		Reserved: []core.Window{{
			ID: "rw", Title: "保留", Days: []int{1}, Start: "09:00", End: "12:00", Enabled: true,
		}},
		Rules: []core.Rule{{
			ID: "r1", Name: "每日检查", Enabled: true,
			Trigger: core.RuleTrigger{Kind: core.RuleTriggerTime, At: "09:30"},
		}},
		Tasks: []core.Task{{
			ID: "t1", Title: "任务一", Status: core.TaskApproved, DurationMin: 30,
			Resources: map[string]int{"gpu": 1},
			CreatedAt: core.TimeOf(time.Date(2026, 11, 30, 9, 0, 0, 0, time.Local)),
		}},
	}
}

// GET 200 + 两层形状齐全；固定层含保留段/规则，推算层含任务预计。
func TestScheduleForecastShape(t *testing.T) {
	setEmptyDurationDir(t)
	s := newTestServer(t, forecastState(), core.ProbeResult{})
	code, body := getDesktop(t, s, "/api/schedule/forecast")
	if code != http.StatusOK {
		t.Fatalf("应 200：%d %v", code, body)
	}
	if body["ok"] != true {
		t.Fatalf("ok 应为 true：%v", body)
	}
	if body["days"] != float64(7) {
		t.Fatalf("默认 days=7：%v", body["days"])
	}
	for _, key := range []string{"generatedAt", "horizonStart", "horizonEnd"} {
		if v, _ := body[key].(string); v == "" {
			t.Fatalf("缺 %s：%v", key, body)
		}
	}
	// 时间格式与 v1 一致：本地 naive ISO8601。
	if start, _ := body["horizonStart"].(string); start != "2026-11-30T10:00:00" {
		t.Fatalf("horizonStart 格式不对：%q", start)
	}

	fixed, ok := body["fixed"].([]any)
	if !ok || len(fixed) < 2 {
		t.Fatalf("fixed 至少应有保留段 + 规则：%v", body["fixed"])
	}
	var hasWindow, hasRule bool
	for _, it := range fixed {
		m := it.(map[string]any)
		if m["kind"] == "window" {
			hasWindow = true
			if m["confidence"] != "exact" {
				t.Fatalf("固定层 confidence 应为 exact：%v", m)
			}
		}
		if m["kind"] == "rule" {
			hasRule = true
			if m["editable"] != false {
				t.Fatalf("规则触发应标记不可直接编辑：%v", m)
			}
		}
	}
	if !hasWindow || !hasRule {
		t.Fatalf("fixed 应含 window 与 rule：%v", fixed)
	}

	projected, ok := body["projected"].([]any)
	if !ok || len(projected) != 1 {
		t.Fatalf("projected 应有一条任务：%v", body["projected"])
	}
	p := projected[0].(map[string]any)
	for _, key := range []string{"taskId", "title", "priority", "tier", "estimatedStart", "estimatedEnd",
		"earliestStart", "latestStart", "confidence", "blockedBy", "reasons", "durationMin", "assumedDuration"} {
		if _, ok := p[key]; !ok {
			t.Fatalf("projected 缺字段 %s：%v", key, p)
		}
	}
	if p["taskId"] != "t1" || p["durationMin"] != float64(30) {
		t.Fatalf("projected 内容不对：%v", p)
	}
	// 保留段 09–12 内，任务应等到 12:00。
	if start, _ := p["estimatedStart"].(string); start != "2026-11-30T12:00:00" {
		t.Fatalf("应跳过保留段从 12:00 开始：%q", start)
	}

	d, ok := body["summary"].(map[string]any)
	if !ok {
		t.Fatalf("缺 summary：%v", body)
	}
	for _, key := range []string{"fixed", "projected", "scheduled", "blocked", "byConfidence", "byReason",
		"freeMinutes", "reservedMinutes", "signinMinutes", "classMinutes"} {
		if _, ok := d[key]; !ok {
			t.Fatalf("summary 缺字段 %s：%v", key, d)
		}
	}
	if d["scheduled"] != float64(1) || d["blocked"] != float64(0) {
		t.Fatalf("summary 计数不对：%v", d)
	}
	if _, ok := body["windows"].([]any); !ok {
		t.Fatalf("windows 应是数组：%v", body["windows"])
	}
	if _, ok := body["conflicts"].([]any); !ok {
		t.Fatalf("conflicts 应是数组：%v", body["conflicts"])
	}
}

// days 参数：合法值回填；0/负数/31/非数字 → 400 invalid_param。
func TestScheduleForecastDaysParam(t *testing.T) {
	setEmptyDurationDir(t)
	s := newTestServer(t, forecastState(), core.ProbeResult{})

	if code, body := getDesktop(t, s, "/api/schedule/forecast?days=3"); code != http.StatusOK || body["days"] != float64(3) {
		t.Fatalf("days=3 应 200 且 days=3：%d %v", code, body)
	}
	if code, body := getDesktop(t, s, "/api/schedule/forecast?days=30"); code != http.StatusOK || body["days"] != float64(30) {
		t.Fatalf("days=30 应 200：%d %v", code, body)
	}
	for _, raw := range []string{"0", "-1", "31", "abc", "1.5"} {
		code, body := getDesktop(t, s, "/api/schedule/forecast?days="+raw)
		if code != http.StatusBadRequest {
			t.Fatalf("days=%s 应 400，实际 %d %v", raw, code, body)
		}
		if body["error"] != "invalid_param" {
			t.Fatalf("days=%s 应 invalid_param：%v", raw, body)
		}
	}
}

// HEAD 只回头；POST 等方法 405（桌面端豁免 AI 访问模式后测 handler 层）。
func TestScheduleForecastHeadAndMethod(t *testing.T) {
	setEmptyDurationDir(t)
	s := newTestServer(t, forecastState(), core.ProbeResult{})

	rec := httptest.NewRecorder()
	req := localReq(httptest.NewRequest(http.MethodHead, "/api/schedule/forecast", nil))
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("HEAD 应 200：%d", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("HEAD 不该有 body：%q", rec.Body.String())
	}

	rec = httptest.NewRecorder()
	req = localReq(httptest.NewRequest(http.MethodPost, "/api/schedule/forecast", nil))
	req.Header.Set(apibase.HeaderClient, apibase.ClientDesktop)
	req.Header.Set(apibase.HeaderDesktopCap, s.DesktopCapability())
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST 应 405，实际 %d", rec.Code)
	}
}

// 只读：反复调用前后 state 深比较相等，且不创建任务。
func TestScheduleForecastReadOnly(t *testing.T) {
	setEmptyDurationDir(t)
	s := newTestServer(t, forecastState(), core.ProbeResult{})
	before, err := s.Store.Load()
	if err != nil {
		t.Fatalf("读 state 失败：%v", err)
	}
	beforeJSON, _ := json.Marshal(before)
	for i := 0; i < 3; i++ {
		if code, body := getDesktop(t, s, "/api/schedule/forecast?days=2"); code != http.StatusOK {
			t.Fatalf("应 200：%d %v", code, body)
		}
	}
	after, err := s.Store.Load()
	if err != nil {
		t.Fatalf("读 state 失败：%v", err)
	}
	afterJSON, _ := json.Marshal(after)
	if string(beforeJSON) != string(afterJSON) {
		t.Fatalf("预测端点修改了状态（必须只读）")
	}
	if len(after.Tasks) != 1 {
		t.Fatalf("预测端点不该创建/删除任务：%v", after.Tasks)
	}
}

// 访问控制与 /api/state 一致：非本机无令牌 403，带令牌 200。
func TestScheduleForecastAccessControl(t *testing.T) {
	setEmptyDurationDir(t)
	s := newTestServer(t, forecastState(), core.ProbeResult{})
	tok := s.LANToken()

	call := func(token string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/schedule/forecast", nil)
		req.RemoteAddr = "192.168.1.50:5000"
		req.Host = "127.0.0.1:8787"
		if token != "" {
			req.Header.Set(apibase.HeaderLANToken, token)
		}
		s.Handler().ServeHTTP(rec, req)
		return rec
	}
	if rec := call(""); rec.Code != http.StatusForbidden {
		t.Fatalf("非本机无令牌应 403：%d", rec.Code)
	}
	if rec := call(tok); rec.Code != http.StatusOK {
		t.Fatalf("带令牌应 200：%d %s", rec.Code, rec.Body.String())
	}
}
