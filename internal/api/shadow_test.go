package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 影子模式：读放行、写只记录不执行。
func TestShadowHandlerBlocksWrites(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "shadow.log")

	called := 0
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called++
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"real":true}`))
	})
	h := ShadowHandler(inner, logPath)

	// 写请求：不应进业务 handler
	req := httptest.NewRequest(http.MethodPost, "/api/acquire", strings.NewReader(`{"id":"task-1"}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if called != 0 {
		t.Fatalf("写请求不该落到业务 handler，实际被调用 %d 次", called)
	}
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"shadow":true`) {
		t.Fatalf("影子响应不对：%d %s", rec.Code, rec.Body.String())
	}

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("没写影子日志：%v", err)
	}
	text := string(raw)
	for _, want := range []string{"/api/acquire", "task-1", "POST"} {
		if !strings.Contains(text, want) {
			t.Fatalf("影子日志缺 %q：%s", want, text)
		}
	}

	// 读请求：应放行
	req2 := httptest.NewRequest(http.MethodGet, "/api/state", nil)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if called != 1 || !strings.Contains(rec2.Body.String(), `"real":true`) {
		t.Fatalf("读请求应放行：called=%d body=%s", called, rec2.Body.String())
	}
}

// 影子日志落盘失败也不能让请求失败（演练优先于统计）。
func TestShadowHandlerSurvivesBadLogPath(t *testing.T) {
	h := ShadowHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}), "\x00bad\x00/path.log")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/tasks", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("日志写不了也应返回 200 影子响应，实际 %d", rec.Code)
	}
}
