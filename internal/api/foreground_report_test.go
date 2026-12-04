package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
)

func TestForegroundReportEndpoint(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	body := []byte(`{"ok":true,"pid":4242,"process":"zenlesszonezero.exe","title":"绝区零","sessionId":1}`)
	req := httptest.NewRequest(http.MethodPost, "/api/foreground/report", bytes.NewReader(body))
	req.RemoteAddr = "127.0.0.1:1234"
	req.Host = "127.0.0.1:8787"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(apibase.HeaderClient, apibase.ClientDesktop)
	req.Header.Set(apibase.HeaderDesktopCap, s.DesktopCapability())
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("provider 上报应 200：%d %s", rec.Code, rec.Body.String())
	}
	rep, ok := s.ForegroundReport()
	if !ok || rep.PID != 4242 || rep.Process != "zenlesszonezero.exe" || rep.Title != "绝区零" {
		t.Fatalf("前台事实未保存：%+v ok=%v", rep, ok)
	}
}
