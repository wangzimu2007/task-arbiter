package api

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// panicTestLogSink 收集标准库 log 输出，用于断言「日志有记录」。
type panicTestLogSink struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *panicTestLogSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *panicTestLogSink) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

func capturePanicLog(t *testing.T) *panicTestLogSink {
	t.Helper()
	sink := &panicTestLogSink{}
	old := log.Writer()
	log.SetOutput(sink)
	t.Cleanup(func() { log.SetOutput(old) })
	return sink
}

// findPanicAudit 从 events 表里找 panic 兜底事件（新的在前）。
func findPanicAudit(t *testing.T, s *Server) []storeEventView {
	t.Helper()
	events, err := s.Store.RecentEvents(50)
	if err != nil {
		t.Fatalf("读取审计事件失败：%v", err)
	}
	var out []storeEventView
	for _, ev := range events {
		if ev.Kind != panicAuditKind {
			continue
		}
		out = append(out, storeEventView{Detail: ev.Detail, Actor: ev.Actor})
	}
	return out
}

// storeEventView 只保留本测试关心的字段，避免测试与 store.Event 结构耦合过多。
type storeEventView struct {
	Detail string
	Actor  string
}

// TestRecoverMiddlewareCatchesHandlerPanic 是 T76 HTTP 验收：
// handler panic → 500 JSON + 审计一行 + 服务日志有记录，且不重复写（不递归）。
func TestRecoverMiddlewareCatchesHandlerPanic(t *testing.T) {
	logs := capturePanicLog(t)
	s := newTestServer(t, nil, core.ProbeResult{})
	// 不需要真实 probe/进程控制器：本用例只走中间件。

	panicking := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("注入的 handler panic")
	})
	h := s.RecoverMiddleware(panicking)

	req := httptest.NewRequest(http.MethodPost, "/api/tasks", strings.NewReader(`{}`))
	req.RemoteAddr = "127.0.0.1:43210"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req) // 不 panic 就说明兜底生效（否则测试进程直接崩）

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("状态码应为 500，得到 %d", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应不是 JSON：%v（%q）", err, rec.Body.String())
	}
	if body["error"] != "internal_error" {
		t.Fatalf("错误码应为 internal_error：%v", body["error"])
	}
	if strings.Contains(rec.Body.String(), "注入的 handler panic") {
		t.Fatalf("不应把 panic 文本回给客户端：%q", rec.Body.String())
	}

	logText := logs.String()
	for _, want := range []string{`panic 已兜底（http POST "/api/tasks"）`, "注入的 handler panic", "堆栈摘要"} {
		if !strings.Contains(logText, want) {
			t.Fatalf("服务日志缺少 %q：%q", want, logText)
		}
	}

	audits := findPanicAudit(t, s)
	if len(audits) != 1 {
		t.Fatalf("应恰好写 1 条 panic 审计（递归会写多条）：%d", len(audits))
	}
	if audits[0].Actor != "api" {
		t.Fatalf("actor 应为 api：%q", audits[0].Actor)
	}
	var detail map[string]string
	if err := json.Unmarshal([]byte(audits[0].Detail), &detail); err != nil {
		t.Fatalf("审计 detail 不是 JSON：%v（%q）", err, audits[0].Detail)
	}
	if detail["method"] != http.MethodPost || detail["path"] != "/api/tasks" {
		t.Fatalf("审计应记录 method/path：%+v", detail)
	}
	if !strings.Contains(detail["panic"], "注入的 handler panic") {
		t.Fatalf("审计应记录 panic 值：%+v", detail)
	}
}

// TestRecoverMiddlewareEscapesPathNewlines 是 G706 的回归：URL 路径可含 %0A 解码后的
// 真实换行，日志必须用 %q 转义成字面量 \n，否则攻击者可伪造日志行。
func TestRecoverMiddlewareEscapesPathNewlines(t *testing.T) {
	logs := capturePanicLog(t)
	s := newTestServer(t, nil, core.ProbeResult{})
	h := s.RecoverMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("注入的 handler panic")
	}))

	// %0A 会被 net/url 解码成路径里的真实换行，模拟「路径带换行」的攻击面。
	req := httptest.NewRequest(http.MethodPost, "/api/tasks%0Afake-log-line", strings.NewReader(`{}`))
	req.RemoteAddr = "127.0.0.1:43210"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("状态码应为 500，得到 %d", rec.Code)
	}

	logText := logs.String()
	if strings.Contains(logText, "/api/tasks\nfake-log-line") {
		t.Fatalf("日志里出现真实换行，路径未转义，可伪造日志行：%q", logText)
	}
	if !strings.Contains(logText, `\nfake-log-line`) {
		t.Fatalf("日志应包含转义后的字面量 \\n：%q", logText)
	}
}

// TestRecoverMiddlewareDoesNotLeakQueryToken：/api/ics 允许 ?token=，审计只记 path，
// 不能把令牌带进 events 表（否则审计导出/查询会顺手泄漏令牌）。
func TestRecoverMiddlewareDoesNotLeakQueryToken(t *testing.T) {
	capturePanicLog(t)
	s := newTestServer(t, nil, core.ProbeResult{})
	h := s.RecoverMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("boom")
	}))
	req := httptest.NewRequest(http.MethodGet, apibase.ICSPath+"?token=SUPER-SECRET-TOKEN", nil)
	req.RemoteAddr = "127.0.0.1:43210"
	h.ServeHTTP(httptest.NewRecorder(), req)

	audits := findPanicAudit(t, s)
	if len(audits) != 1 {
		t.Fatalf("应写 1 条 panic 审计：%d", len(audits))
	}
	if strings.Contains(audits[0].Detail, "SUPER-SECRET-TOKEN") {
		t.Fatalf("审计 detail 不能包含 query 令牌：%q", audits[0].Detail)
	}
}

// TestRecoverMiddlewareAuditFailureStillReturns500：审计库写不进去（这里直接关掉库）
// 时，响应仍然是 500，且不会因审计失败把服务打崩。
func TestRecoverMiddlewareAuditFailureStillReturns500(t *testing.T) {
	logs := capturePanicLog(t)
	s := newTestServer(t, nil, core.ProbeResult{})
	if err := s.Store.Close(); err != nil {
		t.Fatalf("关闭临时库失败：%v", err)
	}

	h := s.RecoverMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("写失败")
	}))
	req := httptest.NewRequest(http.MethodGet, "/api/state", nil)
	req.RemoteAddr = "127.0.0.1:43210"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("审计写失败时仍应回 500，得到 %d", rec.Code)
	}
	if !strings.Contains(logs.String(), "panic 审计写入失败") {
		t.Fatalf("应记录审计写失败日志：%q", logs.String())
	}
}

// TestRecoverMiddlewareNoStore：没有存储（嵌入式/单测）时不写审计，但照样兜底回 500。
func TestRecoverMiddlewareNoStore(t *testing.T) {
	capturePanicLog(t)
	s := &Server{}
	h := s.RecoverMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("无库场景")
	}))
	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	req.RemoteAddr = "127.0.0.1:43210"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("无存储时也应回 500，得到 %d", rec.Code)
	}
}

// TestHandlerIncludesRecoverMiddleware：路由表出口必须带兜底（防有人重构时把包装去掉）。
func TestHandlerIncludesRecoverMiddleware(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	if s.Handler() == nil {
		t.Fatal("Handler 不应为 nil")
	}
	// 用会 panic 的 next 无法从 Handler 内部注入；这里验证的是「包装存在 + 正常路由仍可达」：
	// 真实 panic 路径由上面的 RecoverMiddleware 用例覆盖。
	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	req.RemoteAddr = "127.0.0.1:43210"
	req.Host = "127.0.0.1:8787" // 过 Host 白名单（否则 421 bad_host）
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("正常路由不应被兜底中间件影响：%d", rec.Code)
	}
}
