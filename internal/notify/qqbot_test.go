package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestQQBotValidate(t *testing.T) {
	p := qqbotProvider{}
	if err := p.Validate(map[string]string{}); err == nil {
		t.Fatal("empty config should fail")
	}
	base := map[string]string{
		"appid": "123", "secret": "s", "targettype": "group", "targetid": "G1",
	}
	if err := p.Validate(base); err != nil {
		t.Fatalf("valid config: %v", err)
	}
	for _, bad := range []map[string]string{
		{"appid": "123", "secret": "s", "targettype": "bad", "targetid": "G1"},
		{"appid": "123", "secret": "s", "targettype": "group"},
		{"appid": "123", "secret": "s", "targettype": "group", "targetid": "G1", "tokenurl": "http://x"},
		{"appid": "123", "secret": "s", "targettype": "group", "targetid": "G1", "unknown": "x"},
	} {
		if err := p.Validate(bad); err == nil {
			t.Fatalf("bad config should fail: %v", bad)
		}
	}
}

func TestQQBotSendGroup(t *testing.T) {
	var tokenCalls, sendCalls int
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			tokenCalls++
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["appId"] != "123" || body["clientSecret"] != "secret" {
				t.Errorf("token body wrong: %v", body)
			}
			_, _ = w.Write([]byte(`{"access_token":"tok-1","expires_in":7200}`))
		case "/v2/groups/G1/messages":
			sendCalls++
			if got := r.Header.Get("Authorization"); got != "QQBot tok-1" {
				t.Errorf("auth header = %q", got)
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if !strings.Contains(body["content"].(string), "标题") {
				t.Errorf("content = %v", body["content"])
			}
			_, _ = w.Write([]byte(`{"id":"m1"}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()
	ctx := withHTTPClient(context.Background(), ts.Client())
	p := qqbotProvider{}
	cfg := map[string]string{
		"appid": "123", "secret": "secret", "targettype": "group", "targetid": "G1",
		"tokenurl": ts.URL + "/token", "apibase": ts.URL,
	}
	msg := Message{Severity: SeverityCritical, Title: "标题", Body: "正文", Event: "test"}
	if err := p.Send(ctx, cfg, msg); err != nil {
		t.Fatalf("send: %v", err)
	}
	if tokenCalls != 1 || sendCalls != 1 {
		t.Fatalf("calls token=%d send=%d", tokenCalls, sendCalls)
	}
	// 第二次应命中 token 缓存，只增加发送次数。
	if err := p.Send(ctx, cfg, msg); err != nil {
		t.Fatalf("second send: %v", err)
	}
	if tokenCalls != 1 || sendCalls != 2 {
		t.Fatalf("token cache miss: token=%d send=%d", tokenCalls, sendCalls)
	}
}

func TestQQBotSendBusinessError(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":7200}`))
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"err_code":40034005,"message":"bad"}`))
	}))
	defer ts.Close()
	p := qqbotProvider{}
	err := p.Send(withHTTPClient(context.Background(), ts.Client()), map[string]string{
		"appid": "err-app", "secret": "s", "targettype": "user", "targetid": "U1",
		"tokenurl": ts.URL + "/token", "apibase": ts.URL,
	}, Message{Severity: SeverityCritical, Title: "t", Body: "b"})
	if err == nil || !strings.Contains(err.Error(), "HTTP 400") {
		t.Fatalf("expected business error, got %v", err)
	}
}
