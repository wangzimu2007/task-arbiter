package api

// T70：可观测性的 API 层测试。
//
// 覆盖：
//   - GET /metrics 的 Prometheus 文本可被解析（逐行正则）、必需指标族齐全、
//     path 标签用路由模板/未命中归一、不泄漏令牌与绝对路径；
//   - request id：生成/回显/非法值替换、缺失时不影响旧行为；
//   - 结构化日志与审计关联：同一请求的日志与审计事件带同一个 requestId；
//   - GET /api/ready：写者锁在/不在、只读实例、目录不可写、DB 关闭、405；
//   - 访问控制：/metrics 与 /api/state 一致（off 档 403；health 豁免）。

import (
	"bytes"
	"encoding/json"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/obslog"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// promSampleLineRe 近似 Prometheus text format 的样本行；注释行单独校验。
var promSampleLineRe = regexp.MustCompile(
	`^[a-zA-Z_:][a-zA-Z0-9_:]*(\{([a-zA-Z_][a-zA-Z0-9_]*="([^"\\]|\\.)*",?)*\})? ` +
		`(-?([0-9]+(\.[0-9]+)?([eE][+-]?[0-9]+)?)|\+Inf|-Inf|NaN)$`)

// requestIDRe 是服务生成/回显的 request id 形状（16 位小写 hex）。
var requestIDRe = regexp.MustCompile(`^[0-9a-f]{16}$`)

// restoreGlobalLogging 恢复 obslog.Init 改掉的全局日志状态。
func restoreGlobalLogging(t *testing.T) {
	t.Helper()
	def := slog.Default()
	out := log.Writer()
	flags := log.Flags()
	t.Cleanup(func() {
		slog.SetDefault(def)
		log.SetOutput(out)
		log.SetFlags(flags)
	})
}

// newLockedTestServer 建一个「持有库写锁」的测试服务端（/api/ready 需要写者锁）。
func newLockedTestServer(t *testing.T, st *core.State) *Server {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "t.db")
	lock, err := store.AcquireLock(dbPath)
	if err != nil {
		t.Fatalf("获取库写锁失败：%v", err)
	}
	t.Cleanup(func() { _ = lock.Release() })
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if st != nil {
		if err := db.Save(st); err != nil {
			t.Fatalf("保存状态失败：%v", err)
		}
	}
	s := New(db, fakeProbes{})
	s.Now = func() time.Time { return time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local) }
	s.Proc = &fakeProcController{}
	s.HolderPIDLookup = func(string) int { return 4000 }
	s.AllowUnverifiedDesktop = true
	return s
}

// doRequest 发一个本机请求并附加自定义头，返回 recorder 供断言响应头/状态码。
func doRequest(t *testing.T, s *Server, method, path string, body any, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	rec := httptest.NewRecorder()
	req := localReq(httptest.NewRequest(method, path, &buf))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	s.Handler().ServeHTTP(rec, req)
	return rec
}

// fetchMetrics 拉一次 /metrics 文本并做基础格式校验。
func fetchMetrics(t *testing.T, s *Server) string {
	t.Helper()
	rec := doRequest(t, s, http.MethodGet, "/metrics", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /metrics 应 200，实际 %d：%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain; version=0.0.4") {
		t.Fatalf("Content-Type 不对：%q", ct)
	}
	assertPromParseable(t, rec.Body.String())
	return rec.Body.String()
}

// assertPromParseable 逐行校验 Prometheus 文本：注释只允许 # HELP/# TYPE，样本行要匹配格式。
func assertPromParseable(t *testing.T, body string) {
	t.Helper()
	for _, line := range strings.Split(strings.TrimRight(body, "\n"), "\n") {
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "# ") {
			if !strings.HasPrefix(line, "# HELP ") && !strings.HasPrefix(line, "# TYPE ") {
				t.Fatalf("非法注释行：%q", line)
			}
			continue
		}
		if !promSampleLineRe.MatchString(line) {
			t.Fatalf("不是合法样本行：%q", line)
		}
	}
}

// TestPrometheusEndpointMetrics：必需指标族齐全、抓取可解析、path 用路由模板。
func TestPrometheusEndpointMetrics(t *testing.T) {
	st := &core.State{
		SchemaVersion: 1,
		Tasks: []core.Task{
			{ID: "task-pending", Title: "p", Status: core.TaskPending},
			{ID: "task-done", Title: "d", Status: core.TaskDone},
		},
	}
	s := newTestServer(t, st, core.ProbeResult{CPUOK: true, RamOK: true, VramOK: true})
	s.StartedAt = time.Date(2026, 11, 30, 9, 58, 30, 0, time.Local) // Now-90s → uptimeSec=90
	// 先制造一个真实请求与一个 404（验证 path 标签：模板 / unmatched）。
	if code, _ := get(t, s, "/api/state"); code != http.StatusOK {
		t.Fatalf("/api/state 应 200：%d", code)
	}
	if code, _ := get(t, s, "/api/no-such-endpoint"); code != http.StatusNotFound {
		t.Fatalf("未知路径应 404：%d", code)
	}
	// 通配路由（/api/tasks/{id}/reset）只接受 POST：GET 回 405，但仍应被计数成模板路径。
	if code, _ := get(t, s, "/api/tasks/some-id/reset"); code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/tasks/{id}/reset 应 405：%d", code)
	}

	body := fetchMetrics(t, s)
	for _, want := range []string{
		"# TYPE arbiter_http_requests_total counter",
		"# TYPE arbiter_http_request_duration_seconds histogram",
		"arbiter_http_requests_in_flight 1", // 抓取时本请求在途
		"# TYPE arbiter_build_info gauge",
		"arbiter_uptime_seconds 90",
		"arbiter_goroutines ",
		"# TYPE arbiter_probe_up gauge",
		`arbiter_probe_up{probe="cpu"} 1`,
		`arbiter_probe_up{probe="ram"} 1`,
		`arbiter_probe_up{probe="vram"} 1`,
		"# TYPE arbiter_tasks gauge",
		`arbiter_tasks{status="pending"} 1`,
		`arbiter_tasks{status="done"} 1`,
		`arbiter_tasks{status="failed"} 0`,
		"arbiter_leases 0",
		"arbiter_pending_approvals 1",
		"arbiter_expired_leases 0",
		"# TYPE arbiter_notify_sent_total counter",
		"# TYPE arbiter_notify_failed_total counter",
		"# TYPE arbiter_notify_skipped_total counter",
		`arbiter_backup_snapshots_total{result="ok"} 0`,
		`arbiter_backup_snapshots_total{result="failed"} 0`,
		"arbiter_audit_chain_ok 1",
		"arbiter_db_size_bytes ",
		"arbiter_log_size_bytes ",
		"arbiter_log_files ",
		"arbiter_state_readable 1",
		`arbiter_http_requests_total{method="GET",path="/api/state",status="200"}`,
		`arbiter_http_requests_total{method="GET",path="unmatched",status="404"}`,
		`arbiter_http_requests_total{method="GET",path="/api/tasks/{id}/reset",status="405"}`,
		`arbiter_http_request_duration_seconds_bucket{method="GET",path="/api/state",le="+Inf"}`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("/metrics 缺 %q\n---- 实际 ----\n%s", want, body)
		}
	}
}

// TestPrometheusNoSensitiveLeak：不泄漏令牌、库路径、渠道密钥。
func TestPrometheusNoSensitiveLeak(t *testing.T) {
	s := newTestServer(t, &core.State{SchemaVersion: 1}, core.ProbeResult{})
	token := s.LANToken()
	if token == "" {
		t.Fatal("测试前置：应能生成令牌")
	}
	dbDir := filepath.Dir(s.Store.Path())
	body := fetchMetrics(t, s)
	for _, forbidden := range []string{token, dbDir, "lan-token", "notify-channels.json", "secret"} {
		if forbidden == "" {
			continue
		}
		if strings.Contains(body, forbidden) {
			t.Fatalf("/metrics 泄漏敏感内容 %q：\n%s", forbidden, body)
		}
	}
}

// TestPrometheusAccessModeMatchesState：off 档下 /metrics 与 /api/state 同样被拦，health 豁免。
func TestPrometheusAccessModeMatchesState(t *testing.T) {
	st := &core.State{SchemaVersion: 1}
	st.Settings.AIAccessMode = "off"
	s := newTestServer(t, st, core.ProbeResult{})

	if code, _ := getWithHeaders(t, s, "/api/state", nil); code != http.StatusForbidden {
		t.Fatalf("off 档 /api/state 应 403：%d", code)
	}
	if code, _ := getWithHeaders(t, s, "/metrics", nil); code != http.StatusForbidden {
		t.Fatalf("off 档 /metrics 应与 /api/state 一致（403）：%d", code)
	}
	if code, _ := get(t, s, "/api/health"); code != http.StatusOK {
		t.Fatalf("health 应始终豁免令牌/访问模式：%d", code)
	}
}

// TestPrometheusMethodNotAllowed：非 GET 405。
func TestPrometheusMethodNotAllowed(t *testing.T) {
	st := &core.State{SchemaVersion: 1}
	st.Settings.AIAccessMode = "readwrite" // 让请求穿过访问模式闸到 handler（405 是 handler 语义）
	s := newTestServer(t, st, core.ProbeResult{})
	rec := doRequest(t, s, http.MethodPost, "/metrics", map[string]any{}, nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /metrics 应 405：%d %s", rec.Code, rec.Body.String())
	}
}

// TestRequestIDHeaderGeneratedAndEchoed：缺失时生成、合法时沿用、非法时替换。
func TestRequestIDHeaderGeneratedAndEchoed(t *testing.T) {
	s := newTestServer(t, &core.State{SchemaVersion: 1}, core.ProbeResult{})

	rec := doRequest(t, s, http.MethodGet, "/api/health", nil, nil)
	got := rec.Header().Get(obslog.HeaderRequestID)
	if !requestIDRe.MatchString(got) {
		t.Fatalf("未带 X-Request-Id 时应生成 16 位 hex，实际 %q", got)
	}

	rec = doRequest(t, s, http.MethodGet, "/api/health", nil, map[string]string{obslog.HeaderRequestID: "caller-42"})
	if got := rec.Header().Get(obslog.HeaderRequestID); got != "caller-42" {
		t.Fatalf("合法 request id 应沿用，实际 %q", got)
	}

	rec = doRequest(t, s, http.MethodGet, "/api/health", nil, map[string]string{obslog.HeaderRequestID: "bad id!"})
	if got := rec.Header().Get(obslog.HeaderRequestID); !requestIDRe.MatchString(got) {
		t.Fatalf("非法 request id 应被替换成新生成值，实际 %q", got)
	}
}

// TestStructuredLogAndAuditCorrelation：同一请求的日志与审计事件带同一个 requestId。
func TestStructuredLogAndAuditCorrelation(t *testing.T) {
	restoreGlobalLogging(t)
	var buf bytes.Buffer
	if err := obslog.Init(obslog.FormatJSON, &buf); err != nil {
		t.Fatalf("Init: %v", err)
	}

	st := &core.State{
		SchemaVersion: 1,
		Tasks:         []core.Task{{ID: "task-corr", Title: "对拍用", Status: core.TaskPending}},
	}
	st.Settings.AIAccessMode = "readwrite"
	s := newTestServer(t, st, core.ProbeResult{})

	const rid = "req-corr-1"
	rec := doRequest(t, s, http.MethodPost, "/api/approve", map[string]any{"id": "task-corr"}, map[string]string{
		apibase.HeaderClient:     apibase.ClientDesktop,
		apibase.HeaderDesktopCap: s.DesktopCapability(),
		obslog.HeaderRequestID:   rid,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("批准应 200，实际 %d：%s", rec.Code, rec.Body.String())
	}

	// 1) 结构化日志里能找到同一 requestId + taskId 的行。
	var found bool
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("日志行不是合法 JSON：%v（%q）", err, line)
		}
		if obj["msg"] == "task approved" {
			if obj["requestId"] != rid || obj["taskId"] != "task-corr" {
				t.Fatalf("日志关联字段不对：%v", obj)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("日志里没有 task approved 行：\n%s", buf.String())
	}

	// 2) 审计事件里也带同一个 requestId（与日志按 id 对上）。
	events := recentEventsByKind(t, s, "task_approved")
	if len(events) != 1 {
		t.Fatalf("应写 1 条 task_approved，实际 %d", len(events))
	}
	if events[0].Fields["id"] != "task-corr" || events[0].Fields["requestId"] != rid {
		t.Fatalf("审计事件关联字段不对：%v", events[0].Fields)
	}
}

// TestRequestWithoutIDKeepsLegacyBehavior：不带 request id 的旧客户端行为不变。
func TestRequestWithoutIDKeepsLegacyBehavior(t *testing.T) {
	st := &core.State{SchemaVersion: 1}
	st.Settings.AIAccessMode = "readwrite"
	s := newTestServer(t, st, core.ProbeResult{})
	rec := doRequest(t, s, http.MethodPost, "/api/tasks", map[string]any{"title": "无 request id", "resources": map[string]any{"cpu": 1}}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("不带 X-Request-Id 的旧请求应照常成功，实际 %d：%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get(obslog.HeaderRequestID); got == "" {
		t.Fatal("响应仍应回写服务端生成的 X-Request-Id")
	}
}

// TestReadyOKWithWriterLock：写者实例持锁 → 200 且各项检查通过。
func TestReadyOKWithWriterLock(t *testing.T) {
	s := newLockedTestServer(t, &core.State{SchemaVersion: 1})
	rec := doRequest(t, s, http.MethodGet, "/api/ready", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("ready 应 200，实际 %d：%s", rec.Code, rec.Body.String())
	}
	var body readyResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("解析 ready 响应失败：%v", err)
	}
	if !body.OK || !body.Ready || len(body.Reasons) != 0 {
		t.Fatalf("ready 响应不对：%+v", body)
	}
	if !body.Checks.DB.OK || !body.Checks.DB.Readable || !body.Checks.DB.Healthy {
		t.Fatalf("DB 检查应全绿：%+v", body.Checks.DB)
	}
	if !body.Checks.WriterLock.OK || !body.Checks.WriterLock.Required || !body.Checks.WriterLock.HeldByUs {
		t.Fatalf("写者锁检查应通过且 required=true：%+v", body.Checks.WriterLock)
	}
	if body.Checks.WriterLock.Role != "writer" || body.Checks.WriterLock.PID == 0 {
		t.Fatalf("写者锁角色/PID 不对：%+v", body.Checks.WriterLock)
	}
	if !body.Checks.Dirs.Data.OK || !body.Checks.Dirs.Logs.OK {
		t.Fatalf("目录检查应可写：%+v", body.Checks.Dirs)
	}
}

// TestReadyNotReadyWithoutWriterLock：可写实例拿不到自己的锁 → 503 + writer_lock_not_held。
func TestReadyNotReadyWithoutWriterLock(t *testing.T) {
	s := newTestServer(t, &core.State{SchemaVersion: 1}, core.ProbeResult{})
	rec := doRequest(t, s, http.MethodGet, "/api/ready", nil, nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("无写者锁应 503，实际 %d：%s", rec.Code, rec.Body.String())
	}
	var body readyResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("解析 ready 响应失败：%v", err)
	}
	if body.OK || body.Ready {
		t.Fatalf("未就绪时 ok/ready 应为 false：%+v", body)
	}
	if !containsString(body.Reasons, readyReasonWriterLock) {
		t.Fatalf("reasons 应含 %s：%v", readyReasonWriterLock, body.Reasons)
	}
	if body.Checks.WriterLock.HeldByUs {
		t.Fatalf("不应声称持有写者锁：%+v", body.Checks.WriterLock)
	}
}

// TestReadyReadOnlyInstance：只读实例不要求写者锁（桌面默认只读回退）。
func TestReadyReadOnlyInstance(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "ro.db")
	w, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("建库失败：%v", err)
	}
	if err := w.Save(&core.State{SchemaVersion: 1}); err != nil {
		t.Fatalf("写状态失败：%v", err)
	}
	_ = w.Close()

	ro, err := store.OpenReadOnly(dbPath)
	if err != nil {
		t.Fatalf("只读打开失败：%v", err)
	}
	t.Cleanup(func() { _ = ro.Close() })
	s := New(ro, fakeProbes{})
	s.Now = func() time.Time { return time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local) }
	s.Proc = &fakeProcController{}
	s.HolderPIDLookup = func(string) int { return 4000 }
	s.AllowUnverifiedDesktop = true

	rec := doRequest(t, s, http.MethodGet, "/api/ready", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("只读实例 ready 应 200，实际 %d：%s", rec.Code, rec.Body.String())
	}
	var body readyResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("解析 ready 响应失败：%v", err)
	}
	if body.Checks.WriterLock.Required || !body.Checks.WriterLock.OK || body.Checks.WriterLock.Role != "readonly" {
		t.Fatalf("只读实例写者锁语义不对：%+v", body.Checks.WriterLock)
	}
}

// TestReadyLogDirNotWritable：日志目录不可写 → 503 + log_dir_not_writable。
func TestReadyLogDirNotWritable(t *testing.T) {
	s := newLockedTestServer(t, &core.State{SchemaVersion: 1})
	// 指向一个「父路径是普通文件」的 CSV：MkdirAll 必然失败。
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatalf("建阻断文件失败：%v", err)
	}
	s.MetricsLog = filepath.Join(blocker, "metrics.csv")

	rec := doRequest(t, s, http.MethodGet, "/api/ready", nil, nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("日志目录不可写应 503，实际 %d：%s", rec.Code, rec.Body.String())
	}
	var body readyResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("解析 ready 响应失败：%v", err)
	}
	if !containsString(body.Reasons, readyReasonLogDir) {
		t.Fatalf("reasons 应含 %s：%v", readyReasonLogDir, body.Reasons)
	}
}

// TestReadyDBClosed：库关掉后 ready 503（且不回显错误原文/绝对路径）。
func TestReadyDBClosed(t *testing.T) {
	s := newLockedTestServer(t, &core.State{SchemaVersion: 1})
	dbDir := filepath.Dir(s.Store.Path())
	if err := s.Store.Close(); err != nil {
		t.Fatalf("关闭库失败：%v", err)
	}
	rec := doRequest(t, s, http.MethodGet, "/api/ready", nil, nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("库关闭后 ready 应 503，实际 %d：%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{readyReasonDBHealthyFailed, readyReasonStateUnreadable} {
		if !strings.Contains(body, want) {
			t.Fatalf("reasons 应含 %s：%s", want, body)
		}
	}
	if strings.Contains(body, dbDir) {
		t.Fatalf("ready 响应不应包含本机绝对路径：%s", body)
	}
}

// TestReadyMethodNotAllowed：非 GET/HEAD 405。
func TestReadyMethodNotAllowed(t *testing.T) {
	st := &core.State{SchemaVersion: 1}
	st.Settings.AIAccessMode = "readwrite"
	s := newLockedTestServer(t, st)
	rec := doRequest(t, s, http.MethodPost, "/api/ready", map[string]any{}, nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/ready 应 405：%d", rec.Code)
	}
}

// containsString 判断切片包含字符串。
func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
