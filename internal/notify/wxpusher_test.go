package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWxPusherValidate(t *testing.T) {
	p := wxpusherProvider{}
	if err := p.Validate(map[string]string{}); err == nil {
		t.Fatal("empty should fail")
	}
	if err := p.Validate(map[string]string{"apptoken": "AT_x", "uids": "UID_1"}); err != nil {
		t.Fatalf("valid: %v", err)
	}
	if err := p.Validate(map[string]string{"apptoken": "AT_x", "topicids": "123"}); err != nil {
		t.Fatalf("topic valid: %v", err)
	}
	if err := p.Validate(map[string]string{"apptoken": "AT_x"}); err == nil {
		t.Fatal("need uid/topic")
	}
	if err := p.Validate(map[string]string{"apptoken": "AT_x", "uids": "UID_1", "unknown": "x"}); err == nil {
		t.Fatal("unknown key should fail")
	}
}

func TestWxPusherSend(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["appToken"] != "AT_test" {
			t.Errorf("appToken = %v", body["appToken"])
		}
		if !strings.Contains(body["content"].(string), "标题") {
			t.Errorf("content = %v", body["content"])
		}
		uids, _ := body["uids"].([]any)
		if len(uids) != 2 || uids[0] != "UID_1" || uids[1] != "UID_2" {
			t.Errorf("uids = %v", body["uids"])
		}
		_, _ = w.Write([]byte(`{"code":1000,"msg":"处理成功","success":true}`))
	}))
	defer ts.Close()
	p := wxpusherProvider{}
	err := p.Send(withHTTPClient(context.Background(), ts.Client()), map[string]string{
		"apptoken": "AT_test", "uids": "UID_1,UID_2", "apiurl": ts.URL,
	}, Message{Severity: SeverityCritical, Title: "标题", Body: "正文"})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
}

func TestWxPusherBusinessError(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":1001,"msg":"内容超长"}`))
	}))
	defer ts.Close()
	p := wxpusherProvider{}
	err := p.Send(withHTTPClient(context.Background(), ts.Client()), map[string]string{
		"apptoken": "AT_test", "uids": "UID_1", "apiurl": ts.URL,
	}, Message{Severity: SeverityCritical, Title: "t", Body: "b"})
	if err == nil || !strings.Contains(err.Error(), "WxPusher") {
		t.Fatalf("expected error, got %v", err)
	}
}
