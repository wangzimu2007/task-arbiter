package notify

// 8 个内置 Provider 的发送/校验测试（T42）。
//
// 用 httptest 的 TLS 服务模拟各渠道端点（webhook 只允许 https，TLS 服务正好覆盖）；
// 需要固定第三方地址的 provider（pushplus / telegram / bark）都提供了可覆盖的
// server/apiBase 配置，测试不用真的发外网。

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// tlsTestContext 起一个 TLS 测试服务并把「信任其证书」的客户端放进 context。
func tlsTestContext(t *testing.T, handler http.HandlerFunc) (*httptest.Server, context.Context) {
	t.Helper()
	ts := httptest.NewTLSServer(handler)
	t.Cleanup(ts.Close)
	client := ts.Client()
	// 与生产一致：不跟随重定向。
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client.Timeout = 3 * time.Second
	return ts, withHTTPClient(context.Background(), client)
}

// testNotifyMessage 是测试消息（正文含引号/换行，顺带验证 JSON 模板转义）。
func testNotifyMessage() Message {
	return Message{
		Severity: SeverityWarn,
		Title:    `任务 "渲染" 完成`,
		Body:     "第一行\n第二行",
		Event:    "task_done",
		Time:     time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local),
	}
}

func mustJSONBody(t *testing.T, r *http.Request) map[string]any {
	t.Helper()
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatalf("读取请求体失败：%v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("请求体不是合法 JSON：%v（%s）", err, raw)
	}
	return m
}

func TestProviderSendSuccess(t *testing.T) {
	cases := []struct {
		name   string
		kind   string
		cfg    func(base string) map[string]string
		handle func(t *testing.T, w http.ResponseWriter, r *http.Request)
	}{
		{
			name: "通用 webhook",
			kind: "webhook",
			cfg:  func(base string) map[string]string { return map[string]string{"url": base + "/hook"} },
			handle: func(t *testing.T, w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/hook" {
					t.Errorf("请求不对：%s %s", r.Method, r.URL.Path)
				}
				body := mustJSONBody(t, r)
				if body["title"] != `任务 "渲染" 完成` || body["severity"] != SeverityWarn {
					t.Errorf("webhook 请求体不对：%v", body)
				}
				w.WriteHeader(http.StatusOK)
			},
		},
		{
			name: "企业微信预设",
			kind: "wecom",
			cfg:  func(base string) map[string]string { return map[string]string{"url": base + "/wecom"} },
			handle: func(t *testing.T, w http.ResponseWriter, r *http.Request) {
				body := mustJSONBody(t, r)
				text := body["text"].(map[string]any)["content"].(string)
				if !strings.Contains(text, `任务 "渲染" 完成`) || !strings.Contains(text, "第一行\n第二行") {
					t.Errorf("企业微信 content 不对：%q", text)
				}
				_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
			},
		},
		{
			name: "飞书预设（type=webhook+preset）",
			kind: "webhook",
			cfg: func(base string) map[string]string {
				return map[string]string{"url": base + "/feishu", "preset": "feishu"}
			},
			handle: func(t *testing.T, w http.ResponseWriter, r *http.Request) {
				body := mustJSONBody(t, r)
				if _, ok := body["msg_type"]; !ok {
					t.Errorf("飞书预设请求体不对：%v", body)
				}
				_, _ = w.Write([]byte(`{"code":0}`))
			},
		},
		{
			name: "Server酱",
			kind: "serverchan",
			cfg:  func(base string) map[string]string { return map[string]string{"url": base + "/SCT-key.send"} },
			handle: func(t *testing.T, w http.ResponseWriter, r *http.Request) {
				body := mustJSONBody(t, r)
				if body["title"] == "" || body["desp"] == "" {
					t.Errorf("Server酱请求体缺字段：%v", body)
				}
				_, _ = w.Write([]byte(`{"code":0}`))
			},
		},
		{
			name: "PushPlus",
			kind: "pushplus",
			cfg: func(base string) map[string]string {
				return map[string]string{"token": "tok-push", "server": base + "/send"}
			},
			handle: func(t *testing.T, w http.ResponseWriter, r *http.Request) {
				body := mustJSONBody(t, r)
				if body["token"] != "tok-push" || body["title"] == "" {
					t.Errorf("PushPlus 请求体不对：%v", body)
				}
				_, _ = w.Write([]byte(`{"code":200}`))
			},
		},
		{
			name: "ntfy",
			kind: "ntfy",
			cfg: func(base string) map[string]string {
				return map[string]string{"server": base, "topic": "alerts", "token": "tok-ntfy"}
			},
			handle: func(t *testing.T, w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/alerts" {
					t.Errorf("ntfy 路径不对：%s", r.URL.Path)
				}
				if r.Header.Get("Authorization") != "Bearer tok-ntfy" {
					t.Errorf("ntfy token 头不对：%q", r.Header.Get("Authorization"))
				}
				if r.Header.Get("Title") == "" || r.Header.Get("Priority") != "high" {
					t.Errorf("ntfy 头不对：title=%q priority=%q", r.Header.Get("Title"), r.Header.Get("Priority"))
				}
				w.WriteHeader(http.StatusOK)
			},
		},
		{
			name: "Gotify",
			kind: "gotify",
			cfg:  func(base string) map[string]string { return map[string]string{"server": base, "token": "tok-gotify"} },
			handle: func(t *testing.T, w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/message" || r.Header.Get("X-Gotify-Key") != "tok-gotify" {
					t.Errorf("Gotify 请求不对：%s %q", r.URL.Path, r.Header.Get("X-Gotify-Key"))
				}
				body := mustJSONBody(t, r)
				if body["priority"] != float64(6) {
					t.Errorf("Gotify 优先级不对：%v", body["priority"])
				}
			},
		},
		{
			name: "Bark",
			kind: "bark",
			cfg:  func(base string) map[string]string { return map[string]string{"server": base, "key": "bark-key"} },
			handle: func(t *testing.T, w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/push" {
					t.Errorf("Bark 路径不对：%s", r.URL.Path)
				}
				body := mustJSONBody(t, r)
				if body["device_key"] != "bark-key" {
					t.Errorf("Bark key 不对：%v", body["device_key"])
				}
				_, _ = w.Write([]byte(`{"code":200}`))
			},
		},
		{
			name: "Telegram",
			kind: "telegram",
			cfg: func(base string) map[string]string {
				return map[string]string{"bottoken": "123:ABC", "chatid": "42", "apibase": base}
			},
			handle: func(t *testing.T, w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/bot123:ABC/sendMessage" {
					t.Errorf("Telegram 路径不对：%s", r.URL.Path)
				}
				body := mustJSONBody(t, r)
				if body["chat_id"] != "42" || !strings.Contains(body["text"].(string), "任务") {
					t.Errorf("Telegram 请求体不对：%v", body)
				}
				_, _ = w.Write([]byte(`{"ok":true}`))
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ts, ctx := tlsTestContext(t, func(w http.ResponseWriter, r *http.Request) {
				tc.handle(t, w, r)
			})
			provider, ok := ProviderFor(tc.kind)
			if !ok {
				t.Fatalf("provider %q 未注册", tc.kind)
			}
			cfg := tc.cfg(ts.URL)
			if err := provider.Validate(cfg); err != nil {
				t.Fatalf("配置校验失败：%v", err)
			}
			if err := provider.Send(ctx, cfg, testNotifyMessage()); err != nil {
				t.Fatalf("发送失败：%v", err)
			}
		})
	}
}

func TestProviderErrorClassification(t *testing.T) {
	cases := []struct {
		status     int
		retry      bool
		credential bool
	}{
		{http.StatusInternalServerError, true, false},
		{http.StatusTooManyRequests, true, false},
		{http.StatusBadRequest, false, false},
		{http.StatusNotFound, false, false},
		{http.StatusUnauthorized, false, true},
		{http.StatusForbidden, false, true},
	}
	for _, tc := range cases {
		ts, ctx := tlsTestContext(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(`{"error":"SECRET-TOKEN-IN-BODY"}`))
		})
		provider, _ := ProviderFor("serverchan")
		cfg := map[string]string{"url": ts.URL + "/SCT-SECRET-IN-URL.send"}
		err := provider.Send(ctx, cfg, testNotifyMessage())
		if err == nil {
			t.Fatalf("HTTP %d 应返回错误", tc.status)
		}
		if IsRetryable(err) != tc.retry || IsCredentialError(err) != tc.credential {
			t.Fatalf("HTTP %d 分类不对：retry=%v cred=%v err=%v", tc.status, IsRetryable(err), IsCredentialError(err), err)
		}
		if strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), ts.URL) {
			t.Fatalf("HTTP %d 错误泄漏密钥/URL：%q", tc.status, err.Error())
		}
	}
}

func TestWebhookBusinessErrorCode(t *testing.T) {
	ts, ctx := tlsTestContext(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"errcode":93000,"errmsg":"invalid webhook token"}`))
	})
	provider, _ := ProviderFor("wecom")
	if err := provider.Send(ctx, map[string]string{"url": ts.URL + "/hook"}, testNotifyMessage()); err == nil {
		t.Fatal("业务错误码应返回错误")
	} else if !strings.Contains(err.Error(), "93000") || IsRetryable(err) {
		t.Fatalf("业务错误码应记永久错误：%v", err)
	}
}

func TestProviderValidateRejectsBadConfig(t *testing.T) {
	cases := []struct {
		kind string
		cfg  map[string]string
	}{
		{"webhook", map[string]string{"url": "http://public.example/hook"}},
		{"webhook", map[string]string{"url": "https://example.com/h", "method": "PATCH"}},
		{"webhook", map[string]string{"url": "https://example.com/h", "unknown": "x"}},
		{"serverchan", map[string]string{}},
		{"pushplus", map[string]string{}},
		{"ntfy", map[string]string{"server": "https://ntfy.sh"}},
		{"gotify", map[string]string{"server": "https://gotify.example"}},
		{"bark", map[string]string{}},
		{"telegram", map[string]string{"bottoken": "bad token", "chatid": "1"}},
		{"smtp", map[string]string{"host": "smtp.example", "to": "not-an-email"}},
	}
	for _, tc := range cases {
		provider, ok := ProviderFor(tc.kind)
		if !ok {
			t.Fatalf("provider %q 未注册", tc.kind)
		}
		if err := provider.Validate(tc.cfg); err == nil {
			t.Fatalf("%s 配置 %v 应校验失败", tc.kind, tc.cfg)
		}
	}
}

func TestWebhookGETSendsQuery(t *testing.T) {
	var gotQuery map[string]string
	ts, ctx := tlsTestContext(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("应为 GET：%s", r.Method)
		}
		gotQuery = map[string]string{}
		for k, v := range r.URL.Query() {
			gotQuery[k] = v[0]
		}
		w.WriteHeader(http.StatusOK)
	})
	provider, _ := ProviderFor("webhook")
	cfg := map[string]string{"url": ts.URL + "/hook", "method": "GET"}
	if err := provider.Send(ctx, cfg, testNotifyMessage()); err != nil {
		t.Fatalf("GET webhook 发送失败：%v", err)
	}
	if gotQuery["title"] != `任务 "渲染" 完成` || gotQuery["severity"] != SeverityWarn {
		t.Fatalf("GET 查询参数不对：%v", gotQuery)
	}
}
