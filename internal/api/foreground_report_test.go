package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

func TestForegroundReportRequiresProviderToken(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	body := []byte(`{"ok":true,"pid":4242,"process":"zenlesszonezero.exe","title":"绝区零"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/foreground/report", bytes.NewReader(body))
	req.RemoteAddr = "127.0.0.1:1234"
	req.Host = "127.0.0.1:8787"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(apibase.HeaderClient, apibase.ClientDesktop)
	req.Header.Set(apibase.HeaderDesktopCap, s.DesktopCapability())
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("无 provider token 应 403，实际 %d %s", rec.Code, rec.Body.String())
	}
}

func TestForegroundReportEndpoint(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	tokenReq := httptest.NewRequest(http.MethodPost, "/api/foreground/provider-token", nil)
	tokenReq.RemoteAddr = "127.0.0.1:1234"
	tokenReq.Host = "127.0.0.1:8787"
	tokenReq.Header.Set(apibase.HeaderClient, apibase.ClientDesktop)
	tokenReq.Header.Set(apibase.HeaderDesktopCap, s.DesktopCapability())
	tokenRec := httptest.NewRecorder()
	s.Handler().ServeHTTP(tokenRec, tokenReq)
	if tokenRec.Code != 200 {
		t.Fatalf("provider token 签发应 200：%d %s", tokenRec.Code, tokenRec.Body.String())
	}
	var tokenBody struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(tokenRec.Body.Bytes(), &tokenBody); err != nil || tokenBody.Token == "" {
		t.Fatalf("provider token 响应无效：%s", tokenRec.Body.String())
	}
	body := []byte(`{"ok":true,"pid":4242,"process":"zenlesszonezero.exe","title":"绝区零","path":"C:\\Games\\ZZZ\\ZenlessZoneZero.exe","sessionId":1,"providerToken":"` + tokenBody.Token + `"}`)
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
	if !ok || rep.PID != 4242 || rep.Process != "zenlesszonezero.exe" || rep.Title != "绝区零" || rep.Path == "" {
		t.Fatalf("前台事实未保存：%+v ok=%v", rep, ok)
	}
}
