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
)

// setEmptyDurationDir 把实测耗时目录指到临时空目录，避免测试读到仓库里的 logs/。
func setEmptyDurationDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("ARBITER_LOG_DIR", dir)
	return dir
}

// scheduleState 返回一个「周一 10:00、登记表有 A/B 两项」的固定 state。
func scheduleState() *core.State {
	return &core.State{
		SchemaVersion: 1,
		Resources:     map[string]core.Resource{},
		Settings:      core.Settings{TermStart: "2026-08-24"},
		Timetable:     core.Timetable{TermStart: "2026-08-24", DefaultPolicy: core.PolicyFree},
		Registry: []core.RegistryEntry{
			{Name: "A", Title: "A", Enabled: true},
			{Name: "B", Title: "B", Enabled: true},
			{Name: "Disabled", Title: "Disabled", Enabled: false},
		},
	}
}

func itemsOf(t *testing.T, body map[string]any) []map[string]any {
	t.Helper()
	raw, ok := body["items"].([]any)
	if !ok {
		t.Fatalf("响应缺 items：%v", body)
	}
	out := make([]map[string]any, 0, len(raw))
	for _, it := range raw {
		m, ok := it.(map[string]any)
		if !ok {
			t.Fatalf("items 元素不是对象：%v", it)
		}
		out = append(out, m)
	}
	return out
}

// 没有任何实测样本 → 每条都明确「样本不足」，不能拿默认值冒充。
func TestScheduleSuggestionsInsufficient(t *testing.T) {
	setEmptyDurationDir(t)
	s := newTestServer(t, scheduleState(), core.ProbeResult{})
	code, body := getDesktop(t, s, "/api/schedule/suggestions")
	if code != http.StatusOK {
		t.Fatalf("应 200：%d %v", code, body)
	}
	if body["ok"] != true {
		t.Fatalf("ok 应为 true：%v", body)
	}
	if body["total"] != float64(2) || body["insufficient"] != float64(2) {
		t.Fatalf("total/insufficient 不对：%v", body)
	}
	for _, it := range itemsOf(t, body) {
		if it["insufficient"] != true {
			t.Fatalf("无样本应 insufficient：%v", it)
		}
		if it["reasonCode"] != "no_samples" {
			t.Fatalf("reasonCode 应为 no_samples：%v", it)
		}
		if it["confidence"] != "insufficient" {
			t.Fatalf("confidence 应为 insufficient：%v", it)
		}
		if it["samples"] != float64(0) {
			t.Fatalf("samples 应为 0：%v", it)
		}
		if wins, _ := it["windows"].([]any); len(wins) != 0 {
			t.Fatalf("样本不足不该给时间窗：%v", it)
		}
	}
	if src, _ := body["source"].(string); !strings.Contains(src, "durations.csv") {
		t.Fatalf("source 应指向 durations.csv：%v", body["source"])
	}
}

// 有实测样本 → 预计耗时/置信度/时间窗都可解释；未启用登记项不出现。
func TestScheduleSuggestionsWithSamples(t *testing.T) {
	writeDurations(t, `at,title,taskId,startedAt,endedAt,actualMin,result
2026-11-30 09:00:00,"A",t1,2026-11-30 08:00:00,2026-11-30 09:00:00,60.00,ok
2026-11-29 09:00:00,"A",t2,2026-11-29 08:00:00,2026-11-29 09:00:00,50.00,ok
2026-11-28 09:00:00,"A",t3,2026-11-28 08:00:00,2026-11-28 09:00:00,55.00,ok
2026-11-27 09:00:00,"A",t4,2026-11-27 08:00:00,2026-11-27 09:00:00,40.00,ok
2026-11-26 09:00:00,"A",t5,2026-11-26 08:00:00,2026-11-26 09:00:00,45.00,ok
2026-11-30 09:30:00,"b",t6,2026-11-30 09:00:00,2026-11-30 09:30:00,30.00,ok
`)
	s := newTestServer(t, scheduleState(), core.ProbeResult{})
	code, body := getDesktop(t, s, "/api/schedule/suggestions?days=3")
	if code != http.StatusOK {
		t.Fatalf("应 200：%d %v", code, body)
	}
	if body["dayStart"] != "08:00" || body["dayEnd"] != "23:00" {
		t.Fatalf("默认工作时段不对：%v", body)
	}
	items := itemsOf(t, body)
	if len(items) != 2 {
		t.Fatalf("启用的 A/B 两项才该出现，实际 %d：%v", len(items), items)
	}
	a, b := items[0], items[1]
	if a["title"] != "A" || a["kind"] != "registry" {
		t.Fatalf("第一条应是登记项 A：%v", a)
	}
	if a["samples"] != float64(5) || a["confidence"] != "high" {
		t.Fatalf("A 应有 5 个样本、高置信度：%v", a)
	}
	if a["estimateMin"] != float64(72) { // ceil(60*1.2)
		t.Fatalf("A 预计耗时 = 72，实际 %v", a["estimateMin"])
	}
	if a["medianMin"] != float64(50) || a["maxMin"] != float64(60) {
		t.Fatalf("A 中位/最长不对：%v", a)
	}
	if wins, _ := a["windows"].([]any); len(wins) == 0 {
		t.Fatalf("A 应给出建议时间窗：%v", a)
	}
	// B 只有 1 个样本（大小写不同也应按标题匹配）→ 低置信度
	if b["samples"] != float64(1) || b["confidence"] != "low" {
		t.Fatalf("B 应有 1 个样本、低置信度：%v", b)
	}
	if body["insufficient"] != float64(0) {
		t.Fatalf("两项都有样本，insufficient 应为 0：%v", body)
	}
}

// 繁忙时段必须避开：周一 08:00-12:00 保留，now=10:00 → 第一个建议窗从 12:00 起。
func TestScheduleSuggestionsAvoidsBusy(t *testing.T) {
	writeDurations(t, `at,title,taskId,startedAt,endedAt,actualMin,result
2026-11-30 09:00:00,"A",t1,2026-11-30 08:00:00,2026-11-30 09:00:00,30.00,ok
2026-11-30 09:10:00,"A",t2,2026-11-30 08:00:00,2026-11-30 09:10:00,30.00,ok
2026-11-30 09:20:00,"A",t3,2026-11-30 08:00:00,2026-11-30 09:20:00,30.00,ok
`)
	st := scheduleState()
	st.Registry = []core.RegistryEntry{{Name: "A", Title: "A", Enabled: true}}
	st.Timetable.Blocks = []core.Block{{
		ID: "r1", Days: []int{1}, Start: "08:00", End: "12:00", Policy: core.PolicyBusy, Label: "保留",
	}}
	s := newTestServer(t, st, core.ProbeResult{})
	code, body := getDesktop(t, s, "/api/schedule/suggestions?days=2")
	if code != http.StatusOK {
		t.Fatalf("应 200：%d %v", code, body)
	}
	items := itemsOf(t, body)
	wins, _ := items[0]["windows"].([]any)
	if len(wins) == 0 {
		t.Fatalf("应给出时间窗：%v", items[0])
	}
	first := wins[0].(map[string]any)
	start, _ := first["start"].(string)
	if !strings.HasPrefix(start, "2026-11-30T12:00:00") {
		t.Fatalf("应跳过 08:00-12:00 保留段从 12:00 开始，实际 %q", start)
	}
}

// 默认策略 busy 且没有 free 块 → 没有可用时间：unscheduled，而不是谎报样本不足。
func TestScheduleSuggestionsNoFreeWindow(t *testing.T) {
	writeDurations(t, `at,title,taskId,startedAt,endedAt,actualMin,result
2026-11-30 09:00:00,"A",t1,2026-11-30 08:00:00,2026-11-30 09:00:00,30.00,ok
2026-11-30 09:10:00,"A",t2,2026-11-30 08:00:00,2026-11-30 09:10:00,30.00,ok
2026-11-30 09:20:00,"A",t3,2026-11-30 08:00:00,2026-11-30 09:20:00,30.00,ok
`)
	st := scheduleState()
	st.Registry = []core.RegistryEntry{{Name: "A", Title: "A", Enabled: true}}
	st.Timetable.DefaultPolicy = core.PolicyBusy
	s := newTestServer(t, st, core.ProbeResult{})
	code, body := getDesktop(t, s, "/api/schedule/suggestions")
	if code != http.StatusOK {
		t.Fatalf("应 200：%d %v", code, body)
	}
	items := itemsOf(t, body)
	if items[0]["reasonCode"] != "no_free_window" {
		t.Fatalf("应是 no_free_window：%v", items[0])
	}
	if items[0]["insufficient"] != false {
		t.Fatalf("有样本但不是样本不足：%v", items[0])
	}
	if body["unscheduled"] != float64(1) {
		t.Fatalf("unscheduled 应为 1：%v", body)
	}
}

// 参数校验：非法值一律 400 invalid_param。
func TestScheduleSuggestionsInvalidParams(t *testing.T) {
	setEmptyDurationDir(t)
	s := newTestServer(t, scheduleState(), core.ProbeResult{})
	cases := []string{
		"/api/schedule/suggestions?days=0",
		"/api/schedule/suggestions?days=61",
		"/api/schedule/suggestions?days=abc",
		"/api/schedule/suggestions?hourFrom=25:00",
		"/api/schedule/suggestions?hourFrom=abc",
		"/api/schedule/suggestions?hourFrom=20:00&hourTo=09:00",
		"/api/schedule/suggestions?maxWindows=0",
		"/api/schedule/suggestions?maxWindows=9",
	}
	for _, path := range cases {
		code, body := getDesktop(t, s, path)
		if code != http.StatusBadRequest {
			t.Fatalf("%s 应 400，实际 %d %v", path, code, body)
		}
		if body["error"] != "invalid_param" {
			t.Fatalf("%s 应 invalid_param：%v", path, body)
		}
	}
}

// 自定义工作时段/窗数会体现在响应里（前端用 dayStart/dayEnd 显示口径）。
func TestScheduleSuggestionsCustomWindow(t *testing.T) {
	setEmptyDurationDir(t)
	s := newTestServer(t, scheduleState(), core.ProbeResult{})
	code, body := getDesktop(t, s, "/api/schedule/suggestions?hourFrom=09:30&hourTo=18:00&maxWindows=3&days=4")
	if code != http.StatusOK {
		t.Fatalf("应 200：%d %v", code, body)
	}
	if body["dayStart"] != "09:30" || body["dayEnd"] != "18:00" {
		t.Fatalf("工作时段没带出来：%v", body)
	}
	if body["days"] != nil { // 响应里没有 days 字段（horizon 已表达），这里只是防回归
		t.Fatalf("不该出现 days 字段：%v", body)
	}
}

// 只读：调用前后 state 字节完全不变，也不能凭空创建任务。
func TestScheduleSuggestionsReadOnly(t *testing.T) {
	writeDurations(t, `at,title,taskId,startedAt,endedAt,actualMin,result
2026-11-30 09:00:00,"A",t1,2026-11-30 08:00:00,2026-11-30 09:00:00,30.00,ok
2026-11-30 09:10:00,"A",t2,2026-11-30 08:00:00,2026-11-30 09:10:00,30.00,ok
2026-11-30 09:20:00,"A",t3,2026-11-30 08:00:00,2026-11-30 09:20:00,30.00,ok
`)
	s := newTestServer(t, scheduleState(), core.ProbeResult{})
	before, err := s.Store.Load()
	if err != nil {
		t.Fatalf("读 state 失败：%v", err)
	}
	beforeJSON, _ := json.Marshal(before)
	for i := 0; i < 3; i++ {
		if code, body := getDesktop(t, s, "/api/schedule/suggestions"); code != http.StatusOK {
			t.Fatalf("应 200：%d %v", code, body)
		}
	}
	after, err := s.Store.Load()
	if err != nil {
		t.Fatalf("读 state 失败：%v", err)
	}
	afterJSON, _ := json.Marshal(after)
	if string(beforeJSON) != string(afterJSON) {
		t.Fatalf("建议端点修改了状态（必须只读）")
	}
	if len(after.Tasks) != 0 {
		t.Fatalf("建议端点不该创建任务：%v", after.Tasks)
	}
}

// 非本机无令牌 → 403；带令牌 → 200（复用通用访问控制）。
func TestScheduleSuggestionsAccessControl(t *testing.T) {
	setEmptyDurationDir(t)
	s := newTestServer(t, scheduleState(), core.ProbeResult{})
	tok := s.LANToken()

	call := func(path, token string) *httptest.ResponseRecorder {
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
	if rec := call("/api/schedule/suggestions", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("非本机无令牌应 403：%d", rec.Code)
	}
	if rec := call("/api/schedule/suggestions", tok); rec.Code != http.StatusOK {
		t.Fatalf("带令牌应 200：%d %s", rec.Code, rec.Body.String())
	}
}

// 方法不对 → 405（桌面端豁免访问模式后测得到 handler 层）。
func TestScheduleSuggestionsMethodNotAllowed(t *testing.T) {
	setEmptyDurationDir(t)
	s := newTestServer(t, scheduleState(), core.ProbeResult{})
	rec := httptest.NewRecorder()
	req := localReq(httptest.NewRequest(http.MethodPost, "/api/schedule/suggestions", nil))
	req.Header.Set(apibase.HeaderClient, apibase.ClientDesktop)
	// T22 复审 A：凡带桌面标记的请求都要正确 capability（这里验的是 405，不是豁免）。
	req.Header.Set(apibase.HeaderDesktopCap, s.DesktopCapability())
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST 应 405，实际 %d", rec.Code)
	}
}

// HEAD 返回头不返回 body。
func TestScheduleSuggestionsHead(t *testing.T) {
	setEmptyDurationDir(t)
	s := newTestServer(t, scheduleState(), core.ProbeResult{})
	rec := httptest.NewRecorder()
	req := localReq(httptest.NewRequest(http.MethodHead, "/api/schedule/suggestions", nil))
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("HEAD 应 200：%d", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("HEAD 不该有 body：%q", rec.Body.String())
	}
}

// 队列里 pending/approved 的任务也会被建议；running 的不建议。
func TestScheduleSuggestionsQueueTasks(t *testing.T) {
	setEmptyDurationDir(t)
	st := scheduleState()
	st.Registry = nil
	st.Tasks = []core.Task{
		{ID: "t1", Title: "Pending", Status: core.TaskPending, CreatedAt: core.TimeOf(time.Now())},
		{ID: "t2", Title: "Approved", Status: core.TaskApproved, CreatedAt: core.TimeOf(time.Now())},
		{ID: "t3", Title: "Running", Status: core.TaskRunning, CreatedAt: core.TimeOf(time.Now())},
	}
	s := newTestServer(t, st, core.ProbeResult{})
	code, body := getDesktop(t, s, "/api/schedule/suggestions")
	if code != http.StatusOK {
		t.Fatalf("应 200：%d %v", code, body)
	}
	items := itemsOf(t, body)
	if len(items) != 2 {
		t.Fatalf("只该建议 pending/approved，实际 %d：%v", len(items), items)
	}
	if items[0]["kind"] != "queue" {
		t.Fatalf("队列任务 kind 应为 queue：%v", items[0])
	}
}
