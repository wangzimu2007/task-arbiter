package notify

// 华为 Push Kit provider 单测（T44）。
//
// 全部走 httptest 的 TLS 假服务（华为端点只允许 https，TLS 假服务正好覆盖）：
//   - 未配置 / 配置非法：Validate/Send 返回中文错误，且**一次网络请求都不发**；
//   - 正常路径：先换 token（缓存命中不重复取），再发 notification+data，校验
//     Authorization / 请求体形状 / severity→importance 映射；
//   - 失败路径：token 4xx/5xx、push 4xx/5xx、业务错误码、超时、响应体超限；
//   - 所有错误都断言不泄漏 appSecret / deviceToken / access_token / URL。

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testHuaweiAppID       = "691234567890123456"
	testHuaweiAppSecret   = "hw-app-secret-ABCD"
	testHuaweiDeviceToken = "hw-device-token-WXYZ"
	testHuaweiAccessToken = "ACCESS-TOKEN-SECRET-9999"
)

// huaweiPushFake 是华为 token/push 两个端点的假服务。
type huaweiPushFake struct {
	mu sync.Mutex

	tokenCalls int
	pushCalls  int

	tokenStatus int
	pushStatus  int
	tokenBody   string
	pushBody    string
	delay       time.Duration

	lastTokenForm url.Values
	lastTokenCT   string
	lastPushAuth  string
	lastPushPath  string
	lastPushBody  []byte
}

func (f *huaweiPushFake) handler(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/oauth2/v3/token":
		raw, _ := io.ReadAll(r.Body)
		form, _ := url.ParseQuery(string(raw))
		f.mu.Lock()
		f.tokenCalls++
		f.lastTokenForm = form
		f.lastTokenCT = r.Header.Get("Content-Type")
		status, body, delay := f.tokenStatus, f.tokenBody, f.delay
		f.mu.Unlock()
		if delay > 0 {
			time.Sleep(delay)
		}
		if status != 0 {
			w.WriteHeader(status)
		}
		if body != "" {
			_, _ = w.Write([]byte(body))
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"` + testHuaweiAccessToken + `","expires_in":3600}`))
	case strings.HasPrefix(r.URL.Path, "/v1/") && strings.HasSuffix(r.URL.Path, "/messages:send"):
		raw, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.pushCalls++
		f.lastPushAuth = r.Header.Get("Authorization")
		f.lastPushPath = r.URL.Path
		f.lastPushBody = raw
		status, body, delay := f.pushStatus, f.pushBody, f.delay
		f.mu.Unlock()
		if delay > 0 {
			time.Sleep(delay)
		}
		if status != 0 {
			w.WriteHeader(status)
		}
		if body != "" {
			_, _ = w.Write([]byte(body))
			return
		}
		_, _ = w.Write([]byte(`{"code":"80000000","msg":"Success"}`))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// newHuaweiPushFake 起 TLS 假服务，返回 fake + server + 可信任的 context。
func newHuaweiPushFake(t *testing.T) (*huaweiPushFake, *httptest.Server, context.Context) {
	t.Helper()
	f := &huaweiPushFake{}
	ts, ctx := tlsTestContext(t, f.handler)
	return f, ts, ctx
}

// huaweiPushTestConfig 组装测试配置（pushurl 带 {appId} 占位符，顺带验证替换）。
func huaweiPushTestConfig(base string) map[string]string {
	return map[string]string{
		"appid":       testHuaweiAppID,
		"appsecret":   testHuaweiAppSecret,
		"devicetoken": testHuaweiDeviceToken,
		"tokenurl":    base + "/oauth2/v3/token",
		"pushurl":     base + "/v1/{appId}/messages:send",
	}
}

// resetHuaweiCacheForTest 每个用例前后清空 token 缓存，避免用例互相影响。
func resetHuaweiCacheForTest(t *testing.T) {
	t.Helper()
	resetHuaweiPushTokenCache()
	t.Cleanup(resetHuaweiPushTokenCache)
}

// assertNoSecretLeak 断言错误文本不含任何密钥/URL。
func assertNoSecretLeak(t *testing.T, err error, base string) {
	t.Helper()
	if err == nil {
		t.Fatal("应返回错误")
	}
	msg := err.Error()
	for _, banned := range []string{testHuaweiAppSecret, testHuaweiDeviceToken, testHuaweiAccessToken, base} {
		if strings.Contains(msg, banned) {
			t.Fatalf("错误文本泄漏敏感值 %q：%q", banned, msg)
		}
	}
}

func TestHuaweiPushRegistryAndValidate(t *testing.T) {
	provider, ok := ProviderFor("huaweipush")
	if !ok {
		t.Fatal("huaweipush provider 未注册")
	}
	if provider.Kind() != "huaweipush" {
		t.Fatalf("Kind 不对：%q", provider.Kind())
	}
	found := false
	for _, typ := range SupportedTypes() {
		if typ == "huaweipush" {
			found = true
		}
	}
	if !found {
		t.Fatalf("SupportedTypes 应含 huaweipush：%v", SupportedTypes())
	}

	valid := map[string]string{
		"appid":       testHuaweiAppID,
		"appsecret":   testHuaweiAppSecret,
		"devicetoken": testHuaweiDeviceToken,
	}
	if err := provider.Validate(valid); err != nil {
		t.Fatalf("最小必填配置应通过（URL 可留空用官方默认）：%v", err)
	}

	cases := []struct {
		name string
		cfg  map[string]string
		want string
	}{
		{"完全空", map[string]string{}, "未配置"},
		{"缺 appId", map[string]string{"appsecret": "s", "devicetoken": "t"}, "未配置"},
		{"缺 appSecret", map[string]string{"appid": "123", "devicetoken": "t"}, "未配置"},
		{"缺 deviceToken", map[string]string{"appid": "123", "appsecret": "s"}, "未配置"},
		{"appId 非数字", map[string]string{"appid": "12ab", "appsecret": "s", "devicetoken": "t"}, "appId 必须是数字"},
		{"tokenURL 非 https", map[string]string{"appid": "123", "appsecret": "s", "devicetoken": "t", "tokenurl": "http://example.com/token"}, "tokenURL 不合法"},
		{"pushURL 非 https", map[string]string{"appid": "123", "appsecret": "s", "devicetoken": "t", "pushurl": "http://example.com/push"}, "pushURL 不合法"},
		{"未知配置键", map[string]string{"appid": "123", "appsecret": "s", "devicetoken": "t", "token": "x"}, "未知的配置项"},
	}
	for _, tc := range cases {
		err := provider.Validate(tc.cfg)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s：错误应含 %q，实际 %v", tc.name, tc.want, err)
		}
	}
}

func TestHuaweiPushNotConfiguredMakesNoRequest(t *testing.T) {
	resetHuaweiCacheForTest(t)
	f, ts, ctx := newHuaweiPushFake(t)
	provider, _ := ProviderFor("huaweipush")

	// 即使提供了指向假服务的 URL，缺必填项也必须在发请求前短路。
	cases := []map[string]string{
		{"tokenurl": ts.URL + "/oauth2/v3/token", "pushurl": ts.URL + "/v1/{appId}/messages:send"},
		{"appid": testHuaweiAppID, "tokenurl": ts.URL + "/oauth2/v3/token"},
		{"appid": testHuaweiAppID, "appsecret": testHuaweiAppSecret, "devicetoken": "  ", "tokenurl": ts.URL + "/oauth2/v3/token"},
	}
	for _, cfg := range cases {
		if err := provider.Validate(cfg); err == nil || !strings.Contains(err.Error(), "华为 Push Kit 未配置") {
			t.Fatalf("Validate 应返回未配置错误：%v", err)
		}
		err := provider.Send(ctx, cfg, testNotifyMessage())
		if err == nil || !strings.Contains(err.Error(), "华为 Push Kit 未配置") {
			t.Fatalf("Send 应返回未配置错误：%v", err)
		}
		if !IsRetryable(err) {
			// 未配置是永久错误，重试没有意义。
			var se *SendError
			if !errors.As(err, &se) || se.Category != CategoryPermanent {
				t.Fatalf("未配置应为永久错误：%v", err)
			}
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tokenCalls != 0 || f.pushCalls != 0 {
		t.Fatalf("未配置时不得发起任何网络请求：token=%d push=%d", f.tokenCalls, f.pushCalls)
	}
}

func TestHuaweiPushSendFlowAndTokenCache(t *testing.T) {
	resetHuaweiCacheForTest(t)
	f, ts, ctx := newHuaweiPushFake(t)
	provider, _ := ProviderFor("huaweipush")
	cfg := huaweiPushTestConfig(ts.URL)

	msg := testNotifyMessage()
	if err := provider.Send(ctx, cfg, msg); err != nil {
		t.Fatalf("发送失败：%v", err)
	}
	// 第二次：token 应命中缓存，不再请求 token 端点。
	if err := provider.Send(ctx, cfg, msg); err != nil {
		t.Fatalf("第二次发送失败：%v", err)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tokenCalls != 1 {
		t.Fatalf("token 应只取 1 次（缓存），实际 %d", f.tokenCalls)
	}
	if f.pushCalls != 2 {
		t.Fatalf("push 应发 2 次，实际 %d", f.pushCalls)
	}
	// 1) OAuth2 client_credentials 表单。
	if f.lastTokenCT != "application/x-www-form-urlencoded; charset=utf-8" {
		t.Fatalf("token Content-Type 不对：%q", f.lastTokenCT)
	}
	if got := f.lastTokenForm.Get("grant_type"); got != "client_credentials" {
		t.Fatalf("grant_type 不对：%q", got)
	}
	if got := f.lastTokenForm.Get("client_id"); got != testHuaweiAppID {
		t.Fatalf("client_id 不对：%q", got)
	}
	if got := f.lastTokenForm.Get("client_secret"); got != testHuaweiAppSecret {
		t.Fatalf("client_secret 不对：%q", got)
	}
	// 2) push 请求：路径替换 {appId}、Bearer 头、消息体形状。
	if f.lastPushPath != "/v1/"+testHuaweiAppID+"/messages:send" {
		t.Fatalf("push 路径不对（{appId} 未替换）：%q", f.lastPushPath)
	}
	if f.lastPushAuth != "Bearer "+testHuaweiAccessToken {
		t.Fatalf("Authorization 头不对：%q", f.lastPushAuth)
	}
	var payload struct {
		ValidateOnly bool `json:"validate_only"`
		Message      struct {
			Notification struct {
				Title string `json:"title"`
				Body  string `json:"body"`
			} `json:"notification"`
			Data    string   `json:"data"`
			Token   []string `json:"token"`
			Android struct {
				Notification struct {
					Importance string `json:"importance"`
				} `json:"notification"`
			} `json:"android"`
		} `json:"message"`
	}
	if err := json.Unmarshal(f.lastPushBody, &payload); err != nil {
		t.Fatalf("push 请求体不是合法 JSON：%v", err)
	}
	if payload.Message.Notification.Title != msg.Title || payload.Message.Notification.Body != msg.Body {
		t.Fatalf("notification 不对：%+v", payload.Message.Notification)
	}
	if len(payload.Message.Token) != 1 || payload.Message.Token[0] != testHuaweiDeviceToken {
		t.Fatalf("token 目标不对：%v", payload.Message.Token)
	}
	if payload.Message.Android.Notification.Importance != "NORMAL" {
		t.Fatalf("warn 的 importance 应为 NORMAL：%q", payload.Message.Android.Notification.Importance)
	}
	var data map[string]string
	if err := json.Unmarshal([]byte(payload.Message.Data), &data); err != nil {
		t.Fatalf("data 必须是 JSON 字符串：%v", err)
	}
	if data["severity"] != SeverityWarn || data["event"] != "task_done" {
		t.Fatalf("data 内容不对：%v", data)
	}
}

func TestHuaweiPushTokenCacheExpires(t *testing.T) {
	resetHuaweiCacheForTest(t)
	f, ts, ctx := newHuaweiPushFake(t)
	provider, _ := ProviderFor("huaweipush")
	cfg := huaweiPushTestConfig(ts.URL)
	if err := provider.Send(ctx, cfg, testNotifyMessage()); err != nil {
		t.Fatalf("发送失败：%v", err)
	}
	// 手动把缓存改成已过期（模拟有效期到点），应重新取 token。
	huaweiPushTokenCache.mu.Lock()
	for k, tok := range huaweiPushTokenCache.items {
		tok.expiresAt = time.Now().Add(-time.Second)
		huaweiPushTokenCache.items[k] = tok
	}
	huaweiPushTokenCache.mu.Unlock()
	if err := provider.Send(ctx, cfg, testNotifyMessage()); err != nil {
		t.Fatalf("过期后发送失败：%v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tokenCalls != 2 {
		t.Fatalf("token 过期后应重新获取，实际 %d 次", f.tokenCalls)
	}
}

func TestHuaweiPushTokenEndpointFailures(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		body       string
		retry      bool
		credential bool
		want       string
	}{
		{"token 400", http.StatusBadRequest, `{"error":1101,"error_description":"bad SECRET"}`, false, false, "HTTP 400"},
		{"token 401", http.StatusUnauthorized, `{"error":"invalid_client","error_description":"` + testHuaweiAppSecret + `"}`, false, true, "凭据被拒绝"},
		{"token 500", http.StatusInternalServerError, "boom " + testHuaweiAppSecret, true, false, "HTTP 500"},
		{"token 200 无 access_token", 0, `{"expires_in":3600}`, false, false, "token 响应格式不正确"},
		{"token 200 非 JSON", 0, "not-json", false, false, "token 响应格式不正确"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetHuaweiCacheForTest(t)
			f, ts, ctx := newHuaweiPushFake(t)
			f.tokenStatus = tc.status
			f.tokenBody = tc.body
			provider, _ := ProviderFor("huaweipush")
			err := provider.Send(ctx, huaweiPushTestConfig(ts.URL), testNotifyMessage())
			assertNoSecretLeak(t, err, ts.URL)
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("错误应含 %q：%v", tc.want, err)
			}
			if IsRetryable(err) != tc.retry || IsCredentialError(err) != tc.credential {
				t.Fatalf("分类不对：retry=%v cred=%v err=%v", IsRetryable(err), IsCredentialError(err), err)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.pushCalls != 0 {
				t.Fatalf("token 失败时不应发 push：%d", f.pushCalls)
			}
		})
	}
}

func TestHuaweiPushEndpointFailures(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		body       string
		retry      bool
		credential bool
		want       string
	}{
		{"push 400", http.StatusBadRequest, `{"code":"80300007","msg":"invalid ` + testHuaweiDeviceToken + `"}`, false, false, "HTTP 400"},
		{"push 401", http.StatusUnauthorized, `{"code":"80200001"}`, false, true, "凭据被拒绝"},
		{"push 500", http.StatusInternalServerError, "boom", true, false, "HTTP 500"},
		{"push 业务错误码", 0, `{"code":"80300007","msg":"Invalid token ` + testHuaweiDeviceToken + `"}`, false, false, "80300007"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetHuaweiCacheForTest(t)
			f, ts, ctx := newHuaweiPushFake(t)
			f.pushStatus = tc.status
			f.pushBody = tc.body
			provider, _ := ProviderFor("huaweipush")
			err := provider.Send(ctx, huaweiPushTestConfig(ts.URL), testNotifyMessage())
			assertNoSecretLeak(t, err, ts.URL)
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("错误应含 %q：%v", tc.want, err)
			}
			if IsRetryable(err) != tc.retry || IsCredentialError(err) != tc.credential {
				t.Fatalf("分类不对：retry=%v cred=%v err=%v", IsRetryable(err), IsCredentialError(err), err)
			}
		})
	}
}

func TestHuaweiPushRespBodyOverLimit(t *testing.T) {
	big := strings.Repeat("x", MaxRespBytes+1024)
	// token 响应超限。
	t.Run("token", func(t *testing.T) {
		resetHuaweiCacheForTest(t)
		f, ts, ctx := newHuaweiPushFake(t)
		f.tokenBody = big
		provider, _ := ProviderFor("huaweipush")
		err := provider.Send(ctx, huaweiPushTestConfig(ts.URL), testNotifyMessage())
		assertNoSecretLeak(t, err, ts.URL)
		if !strings.Contains(err.Error(), "token 响应体超过上限") {
			t.Fatalf("token 超限错误不对：%v", err)
		}
	})
	// push 响应超限。
	t.Run("push", func(t *testing.T) {
		resetHuaweiCacheForTest(t)
		f, ts, ctx := newHuaweiPushFake(t)
		f.pushBody = big
		provider, _ := ProviderFor("huaweipush")
		err := provider.Send(ctx, huaweiPushTestConfig(ts.URL), testNotifyMessage())
		assertNoSecretLeak(t, err, ts.URL)
		if !strings.Contains(err.Error(), "响应体超过上限") {
			t.Fatalf("push 超限错误不对：%v", err)
		}
	})
}

func TestHuaweiPushTimeout(t *testing.T) {
	resetHuaweiCacheForTest(t)
	f := &huaweiPushFake{delay: 500 * time.Millisecond}
	ts := httptest.NewTLSServer(http.HandlerFunc(f.handler))
	t.Cleanup(ts.Close)
	client := ts.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	// 用 150ms 的客户端超时，避免测试等满 8s。
	client.Timeout = 150 * time.Millisecond
	ctx := withHTTPClient(context.Background(), client)

	provider, _ := ProviderFor("huaweipush")
	err := provider.Send(ctx, huaweiPushTestConfig(ts.URL), testNotifyMessage())
	assertNoSecretLeak(t, err, ts.URL)
	if err == nil || !strings.Contains(err.Error(), "超时") {
		t.Fatalf("应返回超时错误：%v", err)
	}
	if !IsRetryable(err) {
		t.Fatalf("超时应可重试：%v", err)
	}
}

// TestHuaweiPushDefaultEnabled 覆盖「可选启用」的默认值语义（API 与 UI 共用口径）。
func TestHuaweiPushDefaultEnabled(t *testing.T) {
	if DefaultEnabled("huaweipush") {
		t.Fatal("huaweipush 新建时默认不应启用")
	}
	for _, kind := range []string{"webhook", "smtp", "telegram", "serverchan"} {
		if !DefaultEnabled(kind) {
			t.Fatalf("%s 的历史默认值应为启用", kind)
		}
	}
}

func TestHuaweiPushChannelSummaryAndHint(t *testing.T) {
	cfg := map[string]string{
		"appid":       testHuaweiAppID,
		"appsecret":   testHuaweiAppSecret,
		"devicetoken": testHuaweiDeviceToken,
	}
	ch := Channel{ID: "ch-hw", Type: "huaweipush", Name: "鸿蒙推送", Enabled: false, Config: cfg}
	normalized, err := ch.Validate()
	if err != nil {
		t.Fatalf("渠道校验应通过：%v", err)
	}
	if normalized.Type != "huaweipush" {
		t.Fatalf("类型不对：%q", normalized.Type)
	}
	summary := normalized.Summary()
	if !summary.Configured {
		t.Fatal("配置完整时 Summary.Configured 应为 true")
	}
	if strings.Contains(summary.Hint, testHuaweiAppSecret) || strings.Contains(summary.Hint, testHuaweiDeviceToken) {
		t.Fatalf("hint 不得含密钥：%q", summary.Hint)
	}
	if !strings.Contains(summary.Hint, testHuaweiAppID) {
		t.Fatalf("hint 应给 appId 供核对：%q", summary.Hint)
	}
	// 默认禁用：Validate/Summary 不会替用户打开 enabled。
	if summary.Enabled {
		t.Fatal("默认不应启用")
	}
}
