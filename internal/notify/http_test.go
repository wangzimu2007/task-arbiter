package notify

// 渠道发送的 HTTP 安全边界测试（T42）：URL 白名单、状态码分类、错误脱敏、超时。

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestValidateEndpoint(t *testing.T) {
	cases := []struct {
		raw       string
		allowHTTP bool
		ok        bool
	}{
		{"https://example.com/hook", false, true},
		{"https://example.com:8443/path?q=1", false, true},
		{"", false, false},
		{"http://example.com/hook", false, false},
		{"http://example.com/hook", true, false}, // 公网 http 一律拒绝
		{"http://127.0.0.1:8080/hook", true, true},
		{"http://localhost:9999/x", true, true},
		{"http://10.0.0.5:8080/x", true, true},
		{"http://192.168.1.9/x", true, true},
		{"https://user:pass@example.com/hook", false, false},
		{"ftp://example.com/x", false, false},
		{"not a url", false, false},
		{"https://" + strings.Repeat("a", MaxEndpointLen), false, false},
	}
	for _, c := range cases {
		err := ValidateEndpoint(c.raw, c.allowHTTP)
		if (err == nil) != c.ok {
			t.Fatalf("ValidateEndpoint(%q, allowHTTP=%v)=%v，期望 ok=%v", c.raw, c.allowHTTP, err, c.ok)
		}
	}
}

func TestClassifyStatus(t *testing.T) {
	cases := []struct {
		status int
		cat    ErrorCategory
		retry  bool
		cred   bool
	}{
		{500, CategoryTransient, true, false},
		{503, CategoryTransient, true, false},
		{429, CategoryTransient, true, false},
		{400, CategoryPermanent, false, false},
		{404, CategoryPermanent, false, false},
		{302, CategoryPermanent, false, false},
		{401, CategoryCredentials, false, true},
		{403, CategoryCredentials, false, true},
	}
	for _, c := range cases {
		err := classifyStatus(c.status)
		if err.Category != c.cat || IsRetryable(err) != c.retry || IsCredentialError(err) != c.cred {
			t.Fatalf("status %d 分类不对：cat=%v retry=%v cred=%v", c.status, err.Category, IsRetryable(err), IsCredentialError(err))
		}
	}
}

// TestSendHTTPErrorRedaction 钉住：错误文本不含 URL / token / 响应正文。
func TestSendHTTPErrorRedaction(t *testing.T) {
	const secret = "SCT-super-secret-token"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"token ` + secret + ` rejected"}`))
	}))
	defer ts.Close()
	// URL 里也塞一段 token，确认错误里不出现。
	_, err := sendHTTP(context.Background(), ts.Client(), http.MethodPost,
		ts.URL+"/"+secret, nil, []byte(`{"x":1}`))
	if err == nil {
		t.Fatal("500 应返回错误")
	}
	msg := err.Error()
	if strings.Contains(msg, secret) || strings.Contains(msg, ts.URL) {
		t.Fatalf("错误泄漏了 URL/token/响应正文：%q", msg)
	}
	if !IsRetryable(err) {
		t.Fatal("500 应归为可重试")
	}
}

func TestSendHTTPTimeout(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := sendHTTP(ctx, ts.Client(), http.MethodGet, ts.URL, nil, nil)
	if err == nil {
		t.Fatal("超时应返回错误")
	}
	if !IsRetryable(err) || !strings.Contains(err.Error(), "超时") {
		t.Fatalf("超时错误分类不对：%v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("超时没有及时返回：%v", elapsed)
	}
}

func TestSendHTTPNoRedirect(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.example/steal", http.StatusFound)
	}))
	defer ts.Close()
	_, err := sendHTTP(context.Background(), DefaultHTTPClient(), http.MethodGet, ts.URL, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "重定向") {
		t.Fatalf("重定向应返回不可跟随后错误：%v", err)
	}
	var se *SendError
	if !errors.As(err, &se) || se.Category != CategoryPermanent {
		t.Fatalf("重定向应为永久错误：%v", err)
	}
}
