package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/notifyrelay"
)

// newRelayTestServer 建一个带假 webhook 渠道与有效 relay token 的服务器。
func newRelayTestServer(t *testing.T, perMinute, perDay int) (*Server, *fakeNotifyEndpoint, string) {
	t.Helper()
	s, ep, _ := newNotifyEventServer(t, freeState(), goodProbe())
	store, err := notifyrelay.NewStoreWithOptions(filepath.Join(t.TempDir(), "relay-tokens.json"), notifyrelay.Options{DisableHardening: true})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if _, _, err := store.Create("测试域", perMinute, perDay); err != nil {
		t.Fatalf("Create: %v", err)
	}
	_, plain, _ := store.Create("测试域-2", perMinute, perDay)
	// 用最后创建的 token 做调用（前一个仅用于校验多 token 并存）。
	s.relay = notifyrelay.New(store, s.CurTime, perMinute, perDay, time.Minute)
	return s, ep, plain
}

func doRelay(t *testing.T, s *Server, token string, body any) (int, map[string]any, string) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/notify/relay", bytes.NewReader(raw))
	if token != "" {
		req.Header.Set(HeaderNotifyRelayToken, token)
	}
	rec := httptest.NewRecorder()
	s.ServeNotifyRelay(rec, req)
	out := map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out, rec.Body.String()
}

func TestNotifyRelayAuthAndSend(t *testing.T) {
	s, ep, token := newRelayTestServer(t, 30, 200)
	body := map[string]any{"title": "任务失败", "body": "测试正文", "severity": "warn", "event": "task_failed"}

	var raw string
	code, out, _ := doRelay(t, s, "", body)
	if code != http.StatusUnauthorized || out["status"] != "failed" {
		t.Fatalf("缺 token 应 401，got %d %v", code, out)
	}
	code, out, _ = doRelay(t, s, "arbn_wrong_token", body)
	if code != http.StatusUnauthorized || out["reason"] != "unauthorized" {
		t.Fatalf("错误 token 应 401，got %d %v", code, out)
	}
	code, out, raw = doRelay(t, s, token, body)
	if code != http.StatusOK || out["ok"] != true || out["status"] != "sent" {
		t.Fatalf("有效 token 应发送成功，got %d %v", code, out)
	}
	if strings.Contains(raw, token) {
		t.Fatal("响应里不能出现 token 明文")
	}
	if got := ep.countNow(); got != 1 {
		t.Fatalf("假 provider 应收到 1 条，got %d", got)
	}
	// 同 event 去重：仍返回成功，但不重复发送。
	code, out, _ = doRelay(t, s, token, body)
	if code != http.StatusOK || out["status"] != "sent" {
		t.Fatalf("重复事件应幂等成功，got %d %v", code, out)
	}
	if got := ep.countNow(); got != 1 {
		t.Fatalf("重复事件不应再发，provider 收到 %d 条", got)
	}
}

func TestNotifyRelayValidationAndRateLimit(t *testing.T) {
	s, _, token := newRelayTestServer(t, 1, 200)
	// 超长 body -> 400。
	code, out, _ := doRelay(t, s, token, map[string]any{"title": "t", "body": strings.Repeat("x", relayMaxBodyRunes+1)})
	if code != http.StatusBadRequest || out["reason"] != "body_too_long" {
		t.Fatalf("超长 body 应 400，got %d %v", code, out)
	}
	// 非法 severity -> 400。
	code, out, _ = doRelay(t, s, token, map[string]any{"title": "t", "body": "b", "severity": "fatal"})
	if code != http.StatusBadRequest || out["reason"] != "invalid_severity" {
		t.Fatalf("非法 severity 应 400，got %d %v", code, out)
	}
	// 空消息 -> 400。
	code, out, _ = doRelay(t, s, token, map[string]any{"title": "", "body": ""})
	if code != http.StatusBadRequest || out["reason"] != "empty_message" {
		t.Fatalf("空消息应 400，got %d %v", code, out)
	}
	// 第一次成功，第二次（不同 event）超每分钟 1 次 -> 429。
	code, out, _ = doRelay(t, s, token, map[string]any{"title": "a", "body": "b", "event": "e1"})
	if code != http.StatusOK {
		t.Fatalf("首条应成功，got %d %v", code, out)
	}
	code, out, _ = doRelay(t, s, token, map[string]any{"title": "a", "body": "b", "event": "e2"})
	if code != http.StatusTooManyRequests || out["reason"] != "rate_limited" {
		t.Fatalf("超出限流应 429，got %d %v", code, out)
	}
}

func TestNotifyRelayPolicySkipIs200Skipped(t *testing.T) {
	s, ep, token := newRelayTestServer(t, 30, 200)
	// 把唯一 webhook 渠道门槛抬到 critical；relay 默认 severity=warn 应被策略跳过。
	code, out := doAPI(t, s, http.MethodPost, "/api/notify/channels/ch-events",
		map[string]any{"minSeverity": "critical"}, true)
	if code != http.StatusOK {
		t.Fatalf("改渠道门槛失败：%d %v", code, out)
	}
	code, out, raw := doRelay(t, s, token, map[string]any{"title": "t", "body": "b", "severity": "warn", "event": "policy-skip"})
	if code != http.StatusOK {
		t.Fatalf("策略跳过应 200，got %d %v", code, out)
	}
	if out["status"] != "skipped" || out["reason"] != "severity_filtered" || out["ok"] != false {
		t.Fatalf("策略跳过响应不对：%v", out)
	}
	if strings.Contains(raw, "webhook") || strings.Contains(raw, token) {
		t.Fatalf("策略跳过响应泄漏渠道/token：%s", raw)
	}
	if got := ep.countNow(); got != 0 {
		t.Fatalf("策略跳过不应发 provider，got %d", got)
	}
}

func TestNotifyRelayFailedSendDoesNotDedupe(t *testing.T) {
	s, ep, token := newRelayTestServer(t, 30, 200)
	ep.mu.Lock()
	ep.status = http.StatusInternalServerError
	ep.mu.Unlock()
	body := map[string]any{"title": "失败重试", "body": "b", "severity": "warn", "event": "retry-after-fail"}
	code, out, _ := doRelay(t, s, token, body)
	if code != http.StatusBadGateway {
		t.Fatalf("首次失败应 502，got %d %v", code, out)
	}
	ep.mu.Lock()
	ep.status = http.StatusOK
	ep.mu.Unlock()
	code, out, _ = doRelay(t, s, token, body)
	if code != http.StatusOK || out["status"] != "sent" {
		t.Fatalf("失败后同 event 重试应成功，got %d %v", code, out)
	}
	if got := ep.countNow(); got < 2 {
		t.Fatalf("provider 应至少尝试 2 次，got %d", got)
	}
}

func TestNotifyRelayAggregatesSameTaskFailures(t *testing.T) {
	s, ep, token := newRelayTestServer(t, 30, 200)
	body := map[string]any{
		"title": "失败｜Wuwa-Lily-Reforge-Manual", "body": "面板未达标",
		"severity": "critical", "taskId": "task-wuwa-1", "event": "fail-1",
	}
	code, out, _ := doRelay(t, s, token, body)
	if code != http.StatusOK || out["status"] != "sent" {
		t.Fatalf("首条失败通知应发送，got %d %v", code, out)
	}
	if got := ep.countNow(); got != 1 {
		t.Fatalf("首条应发 1 条，got %d", got)
	}
	// 同 taskId 的第二条：窗口内应折叠，不再发 provider。
	body["event"] = "fail-2"
	code, out, _ = doRelay(t, s, token, body)
	if code != http.StatusOK || out["status"] != "skipped" || out["reason"] != "aggregated" {
		t.Fatalf("同任务第二条应 folded，got %d %v", code, out)
	}
	if got := ep.countNow(); got != 1 {
		t.Fatalf("聚合后 provider 不应再收到，got %d", got)
	}
	// 不同 taskId 不能被误折叠。
	body["taskId"] = "task-other"
	body["event"] = "fail-3"
	body["title"] = "失败｜Weekly-Artifact-Scan"
	code, out, _ = doRelay(t, s, token, body)
	if code != http.StatusOK || out["status"] != "sent" {
		t.Fatalf("不同 taskId 应各自发送，got %d %v", code, out)
	}
	if got := ep.countNow(); got != 2 {
		t.Fatalf("不同 taskId 应新增 1 条，got %d", got)
	}
}

func TestNotifyRelayTaskIDTooLong(t *testing.T) {
	s, _, token := newRelayTestServer(t, 30, 200)
	code, out, _ := doRelay(t, s, token, map[string]any{
		"title": "失败", "body": "b", "taskId": strings.Repeat("x", relayMaxTaskIDRunes+1),
	})
	if code != http.StatusBadRequest || out["reason"] != "task_id_too_long" {
		t.Fatalf("超长 taskId 应 400，got %d %v", code, out)
	}
}

func TestNotifyRelayNoChannels(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	store, err := notifyrelay.NewStoreWithOptions(filepath.Join(t.TempDir(), "relay-tokens.json"), notifyrelay.Options{DisableHardening: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Create("无人接收", 30, 200); err != nil {
		t.Fatal(err)
	}
	_, token, _ := store.Create("调用方", 30, 200)
	s.relay = notifyrelay.New(store, s.CurTime, 30, 200, time.Minute)
	code, out, raw := doRelay(t, s, token, map[string]any{"title": "t", "body": "b"})
	if code != http.StatusBadGateway || out["ok"] != false || out["status"] != "failed" {
		t.Fatalf("无渠道应明确失败，got %d %v", code, out)
	}
	if out["reason"] != "no_channels" {
		t.Fatalf("无渠道原因为 no_channels，got %v", out["reason"])
	}
	if strings.Contains(raw, "webhook") || strings.Contains(raw, token) {
		t.Fatalf("失败响应不能泄漏渠道/token：%s", raw)
	}
}
