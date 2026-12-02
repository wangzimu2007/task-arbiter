package api

// T36 补：服务端代发微信推送端点（POST /api/notify/wechat）的 HTTP 层测试。
//
// 背景：settings.notifyWechatURL 脱敏后桌面端读不到 URL，改由服务端发送；
// 桌面端 App.WechatPush 只做转发。这里验端点本身（门禁/限流/跳过/真实 POST），
// 桌面端全链路在 cmd/desktop/notify_test.go 的 TestWechatPushSuccessEndToEnd。

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// wechatTestSettings 造一份带推送 URL 的设置（TLS 假服务的 URL）。
func newWechatFakeServer(t *testing.T) (*httptest.Server, *int32, *string, *string) {
	t.Helper()
	var (
		hits  int32
		title string
		desp  string
	)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		var body struct {
			Title string `json:"title"`
			Desp  string `json:"desp"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		title, desp = body.Title, body.Desp
		_, _ = w.Write([]byte(`{"code":0}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &hits, &title, &desp
}

// newWechatTestServer 起测试 server（临时库 + 固定时钟）并注入假推送服务的 TLS 客户端。
func newWechatTestServer(t *testing.T, settings core.Settings, pushSrv *httptest.Server) *Server {
	t.Helper()
	s := newTestServer(t, &core.State{
		SchemaVersion: 1,
		Settings:      settings,
		Timetable:     core.Timetable{DefaultPolicy: core.PolicyFree},
		Resources:     map[string]core.Resource{},
	}, core.ProbeResult{})
	s.WechatHTTPClient = pushSrv.Client()
	return s
}

// TestNotifyWechatEndpointSends：桌面端 POST → 服务端读库里 URL 真实 POST 到假服务。
func TestNotifyWechatEndpointSends(t *testing.T) {
	pushSrv, hits, title, desp := newWechatFakeServer(t)
	s := newWechatTestServer(t, core.Settings{NotifyWechatURL: pushSrv.URL}, pushSrv)

	code, resp := postAsDesktop(t, s, "/api/notify/wechat", map[string]any{
		"title": "任务完成", "desp": "渲染夜景 已结束",
	})
	if code != http.StatusOK || resp["ok"] != true {
		t.Fatalf("代发应 200 ok:true：%d %v", code, resp)
	}
	if got := atomic.LoadInt32(hits); got != 1 {
		t.Fatalf("应真实 POST 一次到假推送服务，实际 %d", got)
	}
	if *title != "任务完成" || *desp != "渲染夜景 已结束" {
		t.Fatalf("推送内容不对：title=%q desp=%q", *title, *desp)
	}
}

// TestNotifyWechatEndpointSkippedWhenUnconfigured：未配置 → 200 skipped，不发请求。
func TestNotifyWechatEndpointSkippedWhenUnconfigured(t *testing.T) {
	pushSrv, hits, _, _ := newWechatFakeServer(t)
	s := newWechatTestServer(t, core.Settings{}, pushSrv)
	code, resp := postAsDesktop(t, s, "/api/notify/wechat", map[string]any{"title": "t", "desp": "b"})
	if code != http.StatusOK || resp["skipped"] != true {
		t.Fatalf("未配置应 200 skipped：%d %v", code, resp)
	}
	if reason, _ := resp["reason"].(string); !strings.Contains(reason, "未配置") {
		t.Fatalf("跳过原因应说明未配置：%v", resp)
	}
	if got := atomic.LoadInt32(hits); got != 0 {
		t.Fatalf("未配置不该发请求，实际 %d", got)
	}
}

// TestNotifyWechatEndpointQuietSkips：免打扰时段一律不发（即使 URL 已配置）。
func TestNotifyWechatEndpointQuietSkips(t *testing.T) {
	pushSrv, hits, _, _ := newWechatFakeServer(t)
	// 测试时钟固定 2026-11-30 10:00；免打扰 09:00–12:00 覆盖它。
	s := newWechatTestServer(t, core.Settings{
		NotifyWechatURL: pushSrv.URL, QuietFrom: "09:00", QuietTo: "12:00",
	}, pushSrv)
	code, resp := postAsDesktop(t, s, "/api/notify/wechat", map[string]any{"title": "t", "desp": "b"})
	if code != http.StatusOK || resp["skipped"] != true {
		t.Fatalf("免打扰应 200 skipped：%d %v", code, resp)
	}
	if got := atomic.LoadInt32(hits); got != 0 {
		t.Fatalf("免打扰不该发请求，实际 %d", got)
	}
}

// TestNotifyWechatEndpointRequiresDesktop：缺桌面身份头 → 403 desktop_required。
func TestNotifyWechatEndpointRequiresDesktop(t *testing.T) {
	pushSrv, hits, _, _ := newWechatFakeServer(t)
	s := newWechatTestServer(t, core.Settings{NotifyWechatURL: pushSrv.URL}, pushSrv)
	// 直接调 handler：走中间件时只读档会先回 403 read_only（同样是拒绝），
	// 这里专门验 handler 自己的桌面身份门禁。
	rec := httptest.NewRecorder()
	req := localReq(httptest.NewRequest(http.MethodPost, "/api/notify/wechat",
		strings.NewReader(`{"title":"t","desp":"b"}`)))
	s.ServeNotifyWechat(rec, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "desktop_required") {
		t.Fatalf("非桌面身份应 403 desktop_required：%d %s", rec.Code, rec.Body.String())
	}
	if got := atomic.LoadInt32(hits); got != 0 {
		t.Fatalf("被拒请求不该发请求，实际 %d", got)
	}
}

// TestNotifyWechatEndpointDedupe：同 title+body 60s 内只真正发送一次；
// 第 2/3 次返回 skipped（折叠），持久化记录/审计可追溯（P0 2026-12-03）。
func TestNotifyWechatEndpointDedupe(t *testing.T) {
	pushSrv, hits, _, _ := newWechatFakeServer(t)
	s := newWechatTestServer(t, core.Settings{NotifyWechatURL: pushSrv.URL}, pushSrv)
	s.NotifyLogPath = filepath.Join(t.TempDir(), "logs", "notify-deliveries.jsonl")
	s.HolderPIDLookup = func(string) int { return 4321 }

	for i := 0; i < 3; i++ {
		code, resp := postAsDesktop(t, s, "/api/notify/wechat", map[string]any{
			"title": "重复标题", "desp": "重复正文",
		})
		if code != http.StatusOK {
			t.Fatalf("第 %d 次应 200：%d %v", i+1, code, resp)
		}
		if i == 0 && resp["ok"] != true {
			t.Fatalf("首次应真正发送：%v", resp)
		}
		if i > 0 && resp["skipped"] != true {
			t.Fatalf("第 %d 次应跳过（去重）：%v", i+1, resp)
		}
	}
	if got := atomic.LoadInt32(hits); got != 1 {
		t.Fatalf("去重后只应真实发送 1 次，实际 %d", got)
	}
	records := s.NotifyRecords(10)
	if len(records) != 3 {
		t.Fatalf("应有 3 条持久化记录，实际 %d：%+v", len(records), records)
	}
	// 新→旧：deduped, deduped, sent
	if records[0].Status != "deduped" || records[1].Status != "deduped" || records[2].Status != "sent" {
		t.Fatalf("记录状态不对：%+v", records)
	}
	if records[0].CallerPID != 4321 || records[0].Source != "wechat_compat" {
		t.Fatalf("调用方归属没记录：%+v", records[0])
	}
	if got := recentEventsByKind(t, s, "notify_sent"); len(got) != 1 {
		t.Fatalf("应有 1 条 notify_sent 审计，实际 %d", len(got))
	}
	if got := recentEventsByKind(t, s, "notify_deduped"); len(got) != 2 {
		t.Fatalf("应有 2 条 notify_deduped 审计，实际 %d", len(got))
	}
}

// TestNotifyWechatEndpointRateLimited：每分钟最多 6 条，第 7 条 429 且不发。
func TestNotifyWechatEndpointRateLimited(t *testing.T) {
	pushSrv, hits, _, _ := newWechatFakeServer(t)
	s := newWechatTestServer(t, core.Settings{NotifyWechatURL: pushSrv.URL}, pushSrv)
	for i := 0; i < 6; i++ {
		code, resp := postAsDesktop(t, s, "/api/notify/wechat", map[string]any{"title": fmt.Sprintf("t-%d", i), "desp": "b"})
		if code != http.StatusOK || resp["ok"] != true {
			t.Fatalf("第 %d 条应 200 ok:true：%d %v", i+1, code, resp)
		}
	}
	code, resp := postAsDesktop(t, s, "/api/notify/wechat", map[string]any{"title": "t-unique", "desp": "b"})
	if code != http.StatusTooManyRequests || resp["ok"] != false {
		t.Fatalf("第 7 条应 429：%d %v", code, resp)
	}
	if got := atomic.LoadInt32(hits); got != 6 {
		t.Fatalf("限流后的请求不该发出，实际 %d", got)
	}
}

// TestNotifyWechatEndpointBadJSON：坏请求体 → 400，不发送。
func TestNotifyWechatEndpointBadJSON(t *testing.T) {
	pushSrv, hits, _, _ := newWechatFakeServer(t)
	s := newWechatTestServer(t, core.Settings{NotifyWechatURL: pushSrv.URL}, pushSrv)
	rec := httptest.NewRecorder()
	req := localReq(httptest.NewRequest(http.MethodPost, "/api/notify/wechat",
		strings.NewReader(`not-json`)))
	req.Header.Set("X-Arbiter-Client", "desktop")
	s.ServeNotifyWechat(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("坏 JSON 应 400：%d %s", rec.Code, rec.Body.String())
	}
	if got := atomic.LoadInt32(hits); got != 0 {
		t.Fatalf("坏请求不该发请求，实际 %d", got)
	}
}

// TestNotifyWechatEndpointDisabledSkips：服务端也尊重 notifyEnabled 总开关（P3）。
func TestNotifyWechatEndpointDisabledSkips(t *testing.T) {
	pushSrv, hits, _, _ := newWechatFakeServer(t)
	off := false
	s := newWechatTestServer(t, core.Settings{NotifyWechatURL: pushSrv.URL, NotifyEnabled: &off}, pushSrv)
	code, resp := postAsDesktop(t, s, "/api/notify/wechat", map[string]any{"title": "t", "desp": "b"})
	if code != http.StatusOK || resp["skipped"] != true {
		t.Fatalf("通知总开关关闭应 200 skipped：%d %v", code, resp)
	}
	if reason, _ := resp["reason"].(string); !strings.Contains(reason, "总开关") {
		t.Fatalf("跳过原因应说明总开关关闭：%v", resp)
	}
	if got := atomic.LoadInt32(hits); got != 0 {
		t.Fatalf("总开关关闭不该发请求，实际 %d", got)
	}
}

// TestNotifyWechatFailuresDoNotBurnQuota：发送失败不占每分钟配额（P3）。
func TestNotifyWechatFailuresDoNotBurnQuota(t *testing.T) {
	// 假推送服务固定回 500：每次都是失败，不应在 7 次以内被限流成 429。
	pushSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer pushSrv.Close()
	s := newWechatTestServer(t, core.Settings{NotifyWechatURL: pushSrv.URL}, pushSrv)
	for i := 0; i < 8; i++ {
		code, resp := postAsDesktop(t, s, "/api/notify/wechat", map[string]any{"title": "t", "desp": "b"})
		if code != http.StatusBadGateway || resp["ok"] != false {
			t.Fatalf("第 %d 次失败应 502（而不是被限流拍成 429）：%d %v", i+1, code, resp)
		}
	}
}
