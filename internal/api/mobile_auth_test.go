package api

// 手机端安全核心（A1）测试：配对码签发/消费、会话 cookie、撤销/过期/重放、
// Host/Origin、审计、失败限流。
//
// 测试约定：
//   - 模拟 Tailscale Serve 的真实形态：RemoteAddr 是 127.0.0.1（回环），Host 是
//     tailnet 主机名（ARBITER_MOBILE_HOSTS 配置）；这样能证明「loopback 不是授权」。
//   - 桌面接口（pairing/revoke）用 newTestServer 默认的 AllowUnverifiedDesktop 过
//     进程身份层，capability 仍必须正确 —— 与仓库其它桌面接口测试同一套口径。
//   - 时钟用可控的 mobileTestClock，避免依赖真实时间做 TTL 断言。

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
)

const (
	// mobileTestHost 是测试用 tailnet 主机名（对应 ARBITER_MOBILE_HOSTS 的配置）。
	mobileTestHost = "node-test.tailnet.ts.net"
	// mobileTestOrigin 是 Serve 终止 HTTPS 后浏览器同源请求带的 Origin。
	mobileTestOrigin = "https://" + mobileTestHost
	// mobileTestWrongCode 是格式合法但从未签发的配对码（64 hex）。
	mobileTestWrongCode = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
)

// mobileTestClock 是可推进的测试时钟。
type mobileTestClock struct{ now time.Time }

func (c *mobileTestClock) Now() time.Time          { return c.now }
func (c *mobileTestClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

// newMobileTestServer 建一个启用了移动 lane 的测试 Server。
//
// ARBITER_MOBILE_HOSTS 在用例内设置（t.Setenv），命名/清理由 testing 负责。
func newMobileTestServer(t *testing.T) (*Server, *mobileTestClock) {
	t.Helper()
	t.Setenv(EnvMobileHosts, mobileTestHost)
	s := newTestServer(t, freeState(), goodProbe())
	clock := &mobileTestClock{now: time.Date(2026, 12, 5, 12, 0, 0, 0, time.Local)}
	s.Now = clock.Now
	return s, clock
}

// mobileReqOpts 描述一次移动请求。
type mobileReqOpts struct {
	method string
	path   string
	// host 是请求 Host；空 = 本机 127.0.0.1:8787（桌面调用/本机测试）。
	host string
	body any
	// rawBody 与 body 二选一：需要发非 JSON 原始体时用。
	rawBody string
	// formContentType=true 时把 Content-Type 换成表单类型（验证 JSON-only 契约）。
	formContentType bool
	headers         map[string]string
	cookie          *http.Cookie
	// remote 空 = 127.0.0.1:54321（Serve 反代后的形态）。
	remote string
}

// doMobileReq 发一次请求（走完整 Handler，含 AccessMiddleware 的移动 lane）。
func doMobileReq(t *testing.T, s *Server, o mobileReqOpts) *httptest.ResponseRecorder {
	t.Helper()
	var rdr io.Reader
	contentType := ""
	switch {
	case o.rawBody != "":
		rdr = strings.NewReader(o.rawBody)
		contentType = "application/json"
	case o.body != nil:
		raw, err := json.Marshal(o.body)
		if err != nil {
			t.Fatalf("序列化请求体失败：%v", err)
		}
		rdr = bytes.NewReader(raw)
		contentType = "application/json"
	}
	req := httptest.NewRequest(o.method, o.path, rdr)
	req.RemoteAddr = "127.0.0.1:54321"
	if o.remote != "" {
		req.RemoteAddr = o.remote
	}
	if o.host != "" {
		req.Host = o.host
	} else {
		req.Host = "127.0.0.1:8787"
	}
	if o.formContentType {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range o.headers {
		req.Header.Set(k, v)
	}
	if o.cookie != nil {
		req.AddCookie(o.cookie)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

// mobileDesktopHeaders 是桌面端（Wails 配对入口）请求头：标记 + capability。
func mobileDesktopHeaders(s *Server) map[string]string {
	return map[string]string{
		apibase.HeaderClient:     apibase.ClientDesktop,
		apibase.HeaderDesktopCap: s.DesktopCapability(),
	}
}

// decodeMobileBody 解 JSON 响应体。
func decodeMobileBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	out := map[string]any{}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是 JSON：%d %q", rec.Code, rec.Body.String())
	}
	return out
}

// mobileErrCode 读响应体里的 error 字段。
func mobileErrCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	code, _ := decodeMobileBody(t, rec)["error"].(string)
	return code
}

// issueMobilePairingCode 以桌面身份签发一个配对码（Host 用本机回环，模拟 Wails 直接调本机）。
func issueMobilePairingCode(t *testing.T, s *Server) string {
	t.Helper()
	rec := doMobileReq(t, s, mobileReqOpts{
		method:  http.MethodPost,
		path:    MobilePairingPath,
		headers: mobileDesktopHeaders(s),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("桌面签发配对码应 200，实际 %d %s", rec.Code, rec.Body.String())
	}
	body := decodeMobileBody(t, rec)
	code, _ := body["code"].(string)
	if len(code) != 64 {
		t.Fatalf("配对码应是 256-bit（64 hex），实际 %q", code)
	}
	return code
}

// sessionCookieFrom 从响应里取出移动会话 cookie。
func sessionCookieFrom(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == mobileCookieName {
			return c
		}
	}
	return nil
}

// pairMobile 用配对码换会话，返回响应与 cookie。
func pairMobile(t *testing.T, s *Server, code string) (*httptest.ResponseRecorder, *http.Cookie) {
	t.Helper()
	rec := doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost,
		path:   MobilePairPath,
		host:   mobileTestHost,
		body:   map[string]any{"code": code},
	})
	return rec, sessionCookieFrom(t, rec)
}

// pairMobileSession 走完整「签发 → 配对」拿到一个有效会话 cookie。
func pairMobileSession(t *testing.T, s *Server) *http.Cookie {
	t.Helper()
	code := issueMobilePairingCode(t, s)
	rec, cookie := pairMobile(t, s, code)
	if rec.Code != http.StatusOK {
		t.Fatalf("配对应 200，实际 %d %s", rec.Code, rec.Body.String())
	}
	if cookie == nil {
		t.Fatalf("配对响应缺少移动会话 cookie：%s", rec.Body.String())
	}
	return cookie
}

// mobileSessionFor 直接调会话校验 helper（不依赖 A2 的 facade 路由）。
func mobileSessionFor(t *testing.T, s *Server, cookie *http.Cookie) (MobileSession, bool) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/mobile/state", nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	return mobileAuthFor(s).sessionFromRequest(req)
}

// ---- 路径判定 ----

func TestMobileLanePathClassification(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{"/m", true},
		{"/m/", true},
		{"/m/app.js", true},
		{"/api/mobile", true},
		{"/api/mobile/pair", true},
		{"/api/mobile/pairing", true},
		{"/api/mobile/state", true},
		{"/api/mobilex", false},
		{"/m2", false},
		{"/api/state", false},
		{"/api/approve", false},
		{"/", false},
	}
	for _, c := range cases {
		if got := apibase.IsMobileLanePath(c.path); got != c.want {
			t.Fatalf("IsMobileLanePath(%q)=%v，期望 %v", c.path, got, c.want)
		}
	}
}

// 没注入移动层时（直接构造 apibase.Server）移动路径要明确 403，不能被"顺带放行"。
func TestMobileLaneDisabledWithoutHandler(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	// 不调用 s.Handler()，AccessMiddleware 拿不到移动层。
	req := httptest.NewRequest(http.MethodGet, MobilePairingPath, nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Host = "127.0.0.1:8787"
	rec := httptest.NewRecorder()
	s.AccessMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apibase.WriteJSON(w, http.StatusOK, map[string]any{"passed": true})
	})).ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || mobileErrCode(t, rec) != "mobile_lane_disabled" {
		t.Fatalf("未注入移动层应 403 mobile_lane_disabled：%d %s", rec.Code, rec.Body.String())
	}
}

// ---- 配对码签发：只有桌面身份链能签发 ----

func TestMobilePairingRequiresDesktopIdentity(t *testing.T) {
	s, _ := newMobileTestServer(t)

	cases := []struct {
		name    string
		remote  string
		headers map[string]string
		want    int
		wantErr string
	}{
		{
			name: "无桌面标记（普通本机进程）",
			want: http.StatusForbidden, wantErr: apibase.DesktopCapabilityRequiredError,
		},
		{
			name:    "伪造桌面标记但没有 capability",
			headers: map[string]string{apibase.HeaderClient: apibase.ClientDesktop},
			want:    http.StatusForbidden, wantErr: apibase.DesktopCapabilityRequiredError,
		},
		{
			name: "错误 capability",
			headers: map[string]string{
				apibase.HeaderClient:     apibase.ClientDesktop,
				apibase.HeaderDesktopCap: strings.Repeat("ab", 32),
			},
			want: http.StatusForbidden, wantErr: apibase.DesktopCapabilityRequiredError,
		},
		{
			name:    "非本机来源（手机直接打本机端口的形态）",
			remote:  "192.168.1.50:5000",
			headers: nil, want: http.StatusForbidden, wantErr: "unauthorized",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			headers := c.headers
			if c.remote != "" {
				// 非本机来源的用例要带正确 capability 才会走到 handler 的「回环」判定。
				headers = mobileDesktopHeaders(s)
			}
			rec := doMobileReq(t, s, mobileReqOpts{
				method:  http.MethodPost,
				path:    MobilePairingPath,
				headers: headers,
				remote:  c.remote,
			})
			if rec.Code != c.want || mobileErrCode(t, rec) != c.wantErr {
				t.Fatalf("%s：期望 %d %s，实际 %d %s", c.name, c.want, c.wantErr, rec.Code, rec.Body.String())
			}
		})
	}

	// 桌面身份链齐全 → 签发成功，且码是一次性 256-bit。
	code := issueMobilePairingCode(t, s)
	if len(code) != 64 {
		t.Fatalf("配对码长度应为 64 hex，实际 %q", code)
	}
	if _, err := json.Marshal(code); err != nil {
		t.Fatalf("配对码应可序列化：%v", err)
	}
}

// ---- 配对成功：cookie 属性 + 会话 scope + 响应不泄露 token ----

func TestMobilePairFlowCookieAndSession(t *testing.T) {
	s, _ := newMobileTestServer(t)

	code := issueMobilePairingCode(t, s)
	rec, cookie := pairMobile(t, s, code)
	if rec.Code != http.StatusOK {
		t.Fatalf("配对应 200，实际 %d %s", rec.Code, rec.Body.String())
	}
	if cookie == nil {
		t.Fatalf("配对响应必须下发移动会话 cookie：%s", rec.Body.String())
	}

	// cookie 安全属性（SPEC 2）：HttpOnly + Secure + SameSite=Strict + Path=/api/mobile。
	rawSetCookie := strings.Join(rec.Header().Values("Set-Cookie"), "\n")
	for _, want := range []string{"HttpOnly", "Secure", "SameSite=Strict", "Path=/api/mobile"} {
		if !strings.Contains(rawSetCookie, want) {
			t.Fatalf("Set-Cookie 缺少属性 %q：%s", want, rawSetCookie)
		}
	}
	if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != mobileCookiePath {
		t.Fatalf("cookie 解析后的属性不对：%+v", cookie)
	}
	if len(cookie.Value) != 64 {
		t.Fatalf("会话 token 应是 256-bit（64 hex），实际 %q", cookie.Value)
	}

	// 响应体绝不能回显 token（只回有效期与 scope）。
	if strings.Contains(rec.Body.String(), cookie.Value) {
		t.Fatalf("配对响应泄露了会话 token：%s", rec.Body.String())
	}
	body := decodeMobileBody(t, rec)
	scopes, _ := body["scopes"].([]any)
	if len(scopes) != 2 {
		t.Fatalf("会话 scope 应只有 read/approve 两项：%v", body["scopes"])
	}
	if _, ok := body["token"]; ok {
		t.Fatalf("响应不应有 token 字段：%s", rec.Body.String())
	}

	// 会话校验 helper：token 可换回会话，scope 只有 read/approve。
	sess, ok := mobileSessionFor(t, s, cookie)
	if !ok {
		t.Fatalf("刚配对的会话应有效")
	}
	if !sess.HasScope(MobileScopeRead) || !sess.HasScope(MobileScopeApprove) {
		t.Fatalf("会话应带 read/approve：%+v", sess.Scopes)
	}
	if sess.HasScope("settings") || sess.HasScope("grant") || sess.HasScope("force-kill") {
		t.Fatalf("会话不应带越界 scope：%+v", sess.Scopes)
	}
}

// 错误码配对不能拿到会话，且失败要写审计。
func TestMobilePairWrongCode(t *testing.T) {
	s, _ := newMobileTestServer(t)

	rec, cookie := pairMobile(t, s, mobileTestWrongCode)
	if rec.Code != http.StatusForbidden || mobileErrCode(t, rec) != "invalid_code" {
		t.Fatalf("错误配对码应 403 invalid_code：%d %s", rec.Code, rec.Body.String())
	}
	if cookie != nil {
		t.Fatalf("失败配对不应下发 cookie")
	}
	events := recentEventsByKind(t, s, "mobile_pair_failed")
	if len(events) != 1 || events[0].Actor != "mobile" {
		t.Fatalf("配对失败应写 1 条 actor=mobile 的 mobile_pair_failed：%+v", events)
	}
	if events[0].Fields["reason"] != "invalid_code" {
		t.Fatalf("失败审计应写 reason=invalid_code：%v", events[0].Fields)
	}

	// 表单 content-type 一律拒绝（跨站表单 CSRF 的主要载体）。
	rec = doMobileReq(t, s, mobileReqOpts{
		method:          http.MethodPost,
		path:            MobilePairPath,
		host:            mobileTestHost,
		rawBody:         `{"code":"` + mobileTestWrongCode + `"}`,
		formContentType: true,
	})
	if rec.Code != http.StatusUnsupportedMediaType || mobileErrCode(t, rec) != "json_required" {
		t.Fatalf("表单配对请求应 415 json_required：%d %s", rec.Code, rec.Body.String())
	}
}

// ---- 一次性 / 过期 ----

func TestMobilePairReplayRejected(t *testing.T) {
	s, _ := newMobileTestServer(t)

	code := issueMobilePairingCode(t, s)
	rec, cookie := pairMobile(t, s, code)
	if rec.Code != http.StatusOK || cookie == nil {
		t.Fatalf("首次配对应成功：%d %s", rec.Code, rec.Body.String())
	}
	// 同一个码第二次：一次性，必然失败。
	rec2, cookie2 := pairMobile(t, s, code)
	if rec2.Code != http.StatusForbidden || mobileErrCode(t, rec2) != "invalid_code" {
		t.Fatalf("重放配对码应 403 invalid_code：%d %s", rec2.Code, rec2.Body.String())
	}
	if cookie2 != nil {
		t.Fatalf("重放不应下发 cookie")
	}
}

func TestMobilePairExpiredRejected(t *testing.T) {
	s, clock := newMobileTestServer(t)

	code := issueMobilePairingCode(t, s)
	// 超过 5 分钟 TTL。
	clock.Advance(mobilePairingTTL + time.Second)
	rec, cookie := pairMobile(t, s, code)
	if rec.Code != http.StatusForbidden || mobileErrCode(t, rec) != "invalid_code" {
		t.Fatalf("过期配对码应 403 invalid_code：%d %s", rec.Code, rec.Body.String())
	}
	if cookie != nil {
		t.Fatalf("过期配对不应下发 cookie")
	}
}

// 会话 TTL 到点后立即失效（helper 层直接断言，避免依赖 A2 的 facade 路由）。
func TestMobileSessionExpiresImmediately(t *testing.T) {
	s, clock := newMobileTestServer(t)

	cookie := pairMobileSession(t, s)
	if _, ok := mobileSessionFor(t, s, cookie); !ok {
		t.Fatalf("刚配对的会话应有效")
	}
	clock.Advance(mobileSessionTTL - time.Second)
	if _, ok := mobileSessionFor(t, s, cookie); !ok {
		t.Fatalf("TTL 内会话应仍有效")
	}
	clock.Advance(2 * time.Second)
	if _, ok := mobileSessionFor(t, s, cookie); ok {
		t.Fatalf("超过 24h 的会话必须立即失效")
	}
}

// 伪造/篡改的 cookie 不能通过校验（哈希恒定时间比较）。
func TestMobileSessionForgedCookieRejected(t *testing.T) {
	s, _ := newMobileTestServer(t)
	cookie := pairMobileSession(t, s)

	forged := &http.Cookie{Name: mobileCookieName, Value: strings.Repeat("ab", 32)} //nolint:gosec // 测试 Cookie 故意省略 Secure
	if _, ok := mobileSessionFor(t, s, forged); ok {
		t.Fatalf("伪造 token 不应通过会话校验")
	}
	// 少一位（长度不对）也拒绝。
	short := &http.Cookie{Name: mobileCookieName, Value: cookie.Value[:len(cookie.Value)-1]} //nolint:gosec // 测试 Cookie 故意省略 Secure
	if _, ok := mobileSessionFor(t, s, short); ok {
		t.Fatalf("非法长度 token 不应通过会话校验")
	}
	if _, ok := mobileSessionFor(t, s, nil); ok {
		t.Fatalf("没有 cookie 不应通过会话校验")
	}
}

// ---- 撤销 ----

func TestMobileRevokeAllAndOne(t *testing.T) {
	s, _ := newMobileTestServer(t)

	c1 := pairMobileSession(t, s)
	c2 := pairMobileSession(t, s)
	s1, ok := mobileSessionFor(t, s, c1)
	if !ok {
		t.Fatalf("会话 1 应有效")
	}
	s2, ok := mobileSessionFor(t, s, c2)
	if !ok {
		t.Fatalf("会话 2 应有效")
	}

	// 只撤一条：c1 立即失效，c2 不受影响。
	rec := doMobileReq(t, s, mobileReqOpts{
		method:  http.MethodPost,
		path:    MobileRevokePath,
		headers: mobileDesktopHeaders(s),
		body:    map[string]any{"sessionId": s1.ID},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("按会话撤销应 200：%d %s", rec.Code, rec.Body.String())
	}
	if _, ok := mobileSessionFor(t, s, c1); ok {
		t.Fatalf("被撤销的会话必须立即失效")
	}
	if _, ok := mobileSessionFor(t, s, c2); !ok {
		t.Fatalf("撤销一条不应影响其它会话")
	}

	// 全部撤销（空 body）。
	rec = doMobileReq(t, s, mobileReqOpts{
		method:  http.MethodPost,
		path:    MobileRevokePath,
		headers: mobileDesktopHeaders(s),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("全部撤销应 200：%d %s", rec.Code, rec.Body.String())
	}
	if _, ok := mobileSessionFor(t, s, c2); ok {
		t.Fatalf("全部撤销后所有会话都应失效")
	}

	// 未知 sessionId → 404。
	rec = doMobileReq(t, s, mobileReqOpts{
		method:  http.MethodPost,
		path:    MobileRevokePath,
		headers: mobileDesktopHeaders(s),
		body:    map[string]any{"sessionId": s2.ID},
	})
	if rec.Code != http.StatusNotFound || mobileErrCode(t, rec) != "session_not_found" {
		t.Fatalf("撤销不存在的会话应 404 session_not_found：%d %s", rec.Code, rec.Body.String())
	}

	// 撤销是桌面操作：非桌面身份 403。
	rec = doMobileReq(t, s, mobileReqOpts{method: http.MethodPost, path: MobileRevokePath})
	if rec.Code != http.StatusForbidden || mobileErrCode(t, rec) != apibase.DesktopCapabilityRequiredError {
		t.Fatalf("非桌面撤销应 403：%d %s", rec.Code, rec.Body.String())
	}
}

// ---- Host / Origin ----

func TestMobileHostAndOrigin(t *testing.T) {
	s, _ := newMobileTestServer(t)

	cases := []struct {
		name    string
		host    string
		origin  string
		path    string
		method  string
		want    int
		wantErr string
	}{
		{"未配置 Host 一律 421", "evil.example.com", "", "/m", http.MethodGet, http.StatusMisdirectedRequest, "bad_host"},
		{"本机回环 Host 放行", "127.0.0.1:8787", "", "/m", http.MethodGet, http.StatusOK, ""},
		{"localhost 放行", "localhost:8787", "", "/m", http.MethodGet, http.StatusOK, ""},
		{"tailnet Host 放行 /m", mobileTestHost, "", "/m", http.MethodGet, http.StatusOK, ""},
		{"tailnet Host + 同源 https Origin 放行", mobileTestHost, mobileTestOrigin, "/m", http.MethodGet, http.StatusOK, ""},
		{"Origin 与 Host 不同源拒绝", mobileTestHost, "https://evil.example.com", "/m", http.MethodGet, http.StatusForbidden, "bad_origin"},
		{"tailnet 上 http Origin 拒绝", mobileTestHost, "http://" + mobileTestHost, "/m", http.MethodGet, http.StatusForbidden, "bad_origin"},
		{"Origin=null 拒绝", mobileTestHost, "null", "/m", http.MethodGet, http.StatusForbidden, "bad_origin"},
		{"本机 http Origin 放行", "127.0.0.1:8787", "http://127.0.0.1:8787", "/m", http.MethodGet, http.StatusOK, ""},
		// 移动接口同样过 Host/Origin 闸门（不是只有静态页）。
		{"未配置 Host 打配对接口也 421", "evil.example.com", "", MobilePairPath, http.MethodPost, http.StatusMisdirectedRequest, "bad_host"},
		{"跨源 Origin 打配对接口也 403", mobileTestHost, "https://evil.example.com", MobilePairPath, http.MethodPost, http.StatusForbidden, "bad_origin"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			headers := map[string]string{}
			if c.origin != "" {
				headers["Origin"] = c.origin
			}
			rec := doMobileReq(t, s, mobileReqOpts{
				method:  c.method,
				path:    c.path,
				host:    c.host,
				headers: headers,
			})
			if rec.Code != c.want {
				t.Fatalf("%s：期望 %d，实际 %d %s", c.name, c.want, rec.Code, rec.Body.String())
			}
			if c.wantErr != "" && mobileErrCode(t, rec) != c.wantErr {
				t.Fatalf("%s：期望错误码 %q，实际 %q", c.name, c.wantErr, mobileErrCode(t, rec))
			}
		})
	}

	// 没配置 ARBITER_MOBILE_HOSTS 时 tailnet Host 应被拒（默认只允许本机）——
	// 单独建一个不带环境变量的 Server 断言。
	t.Setenv(EnvMobileHosts, "")
	s2 := newTestServer(t, freeState(), goodProbe())
	rec := doMobileReq(t, s2, mobileReqOpts{method: http.MethodGet, path: "/m", host: mobileTestHost})
	if rec.Code != http.StatusMisdirectedRequest {
		t.Fatalf("默认配置下 tailnet Host 应 421，实际 %d %s", rec.Code, rec.Body.String())
	}
}

// ---- 会话闸门 + CSRF 头（对未注册的 /api/mobile/* 也生效） ----

func TestMobileUnknownPathRequiresSession(t *testing.T) {
	s, _ := newMobileTestServer(t)

	// 没有会话：401（而不是 404 —— 不给未认证请求枚举移动路径）。
	rec := doMobileReq(t, s, mobileReqOpts{method: http.MethodGet, path: "/api/mobile/__unknown__", host: mobileTestHost})
	if rec.Code != http.StatusUnauthorized || mobileErrCode(t, rec) != "unauthorized" {
		t.Fatalf("未配对访问移动接口应 401：%d %s", rec.Code, rec.Body.String())
	}
	// 失效 cookie 会顺手被清掉（Set-Cookie 过期）。
	rawSetCookie := strings.Join(rec.Header().Values("Set-Cookie"), "\n")
	if !strings.Contains(rawSetCookie, mobileCookieName) || !strings.Contains(rawSetCookie, "Max-Age=0") {
		t.Fatalf("无效会话应清理 cookie：%q", rawSetCookie)
	}

	cookie := pairMobileSession(t, s)
	// 有会话：未注册路径 404，说明已通过会话闸门。
	rec = doMobileReq(t, s, mobileReqOpts{
		method: http.MethodGet, path: "/api/mobile/__unknown__", host: mobileTestHost, cookie: cookie,
	})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("已认证访问未注册移动路径应 404，实际 %d %s", rec.Code, rec.Body.String())
	}

	// 写接口必须带 X-Arbiter-Mobile: 1（lane 统一强制，A2 facade 不用各自重复）。
	rec = doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost, path: "/api/mobile/__unknown__", host: mobileTestHost, cookie: cookie,
		body: map[string]any{"id": "task-1"},
	})
	if rec.Code != http.StatusForbidden || mobileErrCode(t, rec) != "csrf_header_required" {
		t.Fatalf("移动写接口缺自定义头应 403 csrf_header_required：%d %s", rec.Code, rec.Body.String())
	}
	rec = doMobileReq(t, s, mobileReqOpts{
		method:  http.MethodPost,
		path:    "/api/mobile/__unknown__",
		host:    mobileTestHost,
		cookie:  cookie,
		headers: map[string]string{HeaderMobileClient: MobileClientValue},
		body:    map[string]any{"id": "task-1"},
	})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("带头后应越过 CSRF 闸门（未注册路由 → 404），实际 %d %s", rec.Code, rec.Body.String())
	}
}

// ---- 配对失败限流 ----

func TestMobilePairFailureRateLimit(t *testing.T) {
	s, clock := newMobileTestServer(t)

	// 同一 Host + 同一错误码连续尝试：Host/码维度阈值 5，第 6 次应 429。
	var last *httptest.ResponseRecorder
	for i := 0; i < mobilePairHostFailureMax; i++ {
		last, _ = pairMobile(t, s, mobileTestWrongCode)
		if last.Code != http.StatusForbidden {
			t.Fatalf("第 %d 次错误配对应 403，实际 %d %s", i+1, last.Code, last.Body.String())
		}
	}
	rec, _ := pairMobile(t, s, mobileTestWrongCode)
	if rec.Code != http.StatusTooManyRequests || mobileErrCode(t, rec) != "too_many_requests" {
		t.Fatalf("超过失败阈值应 429 too_many_requests：%d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Fatalf("429 应带 Retry-After")
	}
	// 限流期间即使拿正确码也不放行（避免用 429/403 区分码真假）。
	code := issueMobilePairingCode(t, s)
	rec, _ = pairMobile(t, s, code)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("限流窗口内正确码也应 429，实际 %d %s", rec.Code, rec.Body.String())
	}

	// 窗口（2 分钟）过后自动恢复：正确码可以配对成功。
	clock.Advance(mobilePairFailureWindow + time.Second)
	rec, cookie := pairMobile(t, s, code)
	if rec.Code != http.StatusOK || cookie == nil {
		t.Fatalf("限流窗口过后应恢复：%d %s", rec.Code, rec.Body.String())
	}

	// 限流也写审计（量由限流本身约束）。
	rateLimited := 0
	for _, e := range recentEventsByKind(t, s, "mobile_pair_failed") {
		if e.Fields["reason"] == "rate_limited" {
			rateLimited++
		}
	}
	if rateLimited == 0 {
		t.Fatalf("限流拒绝应写 mobile_pair_failed（reason=rate_limited）")
	}
}

// ---- 审计：事件齐全、actor 正确、绝不写 token/配对码明文 ----

func TestMobileAuditEvents(t *testing.T) {
	s, _ := newMobileTestServer(t)

	code := issueMobilePairingCode(t, s)
	// 先错一次（写 mobile_pair_failed），再成功。
	if rec, _ := pairMobile(t, s, mobileTestWrongCode); rec.Code != http.StatusForbidden {
		t.Fatalf("错误码配对应 403：%d", rec.Code)
	}
	rec, cookie := pairMobile(t, s, code)
	if rec.Code != http.StatusOK || cookie == nil {
		t.Fatalf("配对应成功：%d %s", rec.Code, rec.Body.String())
	}
	// 撤销一次（写 mobile_revoked）。
	revoke := doMobileReq(t, s, mobileReqOpts{
		method:  http.MethodPost,
		path:    MobileRevokePath,
		headers: mobileDesktopHeaders(s),
	})
	if revoke.Code != http.StatusOK {
		t.Fatalf("撤销应 200：%d %s", revoke.Code, revoke.Body.String())
	}

	events, err := s.Store.RecentEvents(100)
	if err != nil {
		t.Fatalf("读审计事件失败：%v", err)
	}
	want := map[string]string{
		"mobile_pairing_issued": "desktop",
		"mobile_pair_failed":    "mobile",
		"mobile_paired":         "mobile",
		"mobile_revoked":        "desktop",
	}
	seen := map[string]string{}
	for _, e := range events {
		if !strings.HasPrefix(e.Kind, "mobile_") {
			continue
		}
		seen[e.Kind] = e.Actor
		// actor 只用 desktop/mobile（SPEC 8）。
		if e.Actor != "desktop" && e.Actor != "mobile" {
			t.Fatalf("%s 的 actor 应为 desktop/mobile，实际 %q", e.Kind, e.Actor)
		}
		// 任何 token/配对码明文都不允许进审计（SPEC 8 / BRIEF）。
		for _, secret := range []string{code, cookie.Value, mobileTestWrongCode} {
			if secret != "" && strings.Contains(e.Detail, secret) {
				t.Fatalf("%s 审计泄露了凭证明文：%s", e.Kind, e.Detail)
			}
		}
	}
	for kind, actor := range want {
		gotActor, ok := seen[kind]
		if !ok {
			t.Fatalf("缺少审计事件 %s：%v", kind, seen)
		}
		if gotActor != actor {
			t.Fatalf("%s 的 actor 应为 %q，实际 %q", kind, actor, gotActor)
		}
	}
}

// ---- 辅助 helper 单测（A2 facade 契约） ----

func TestMobileScopeAndWriteHeaderHelpers(t *testing.T) {
	// 读请求不需要自定义头；写请求必须精确等于 1。
	req := httptest.NewRequest(http.MethodGet, "/api/mobile/state", nil)
	if !isMobileReadMethod(req.Method) {
		t.Fatalf("GET 应视为读方法")
	}
	req.Header.Set(HeaderMobileClient, MobileClientValue)
	if !mobileWriteHeaderOK(req) {
		t.Fatalf("X-Arbiter-Mobile: 1 应通过")
	}
	req.Header.Set(HeaderMobileClient, "true")
	if mobileWriteHeaderOK(req) {
		t.Fatalf("非 1 的取值不应通过")
	}

	// RequireMobileScope：会话缺 scope 时 403，有 scope 时放行。
	sess := MobileSession{ID: "ms-test", Scopes: []string{MobileScopeRead}}
	ctx := contextWithMobileSession(sess)
	r := httptest.NewRequest(http.MethodGet, "/api/mobile/state", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	if _, ok := RequireMobileScope(rec, r, MobileScopeRead); !ok {
		t.Fatalf("read scope 应放行：%d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	if _, ok := RequireMobileScope(rec, r, MobileScopeApprove); ok {
		t.Fatalf("approve scope 不应放行")
	}
	if rec.Code != http.StatusForbidden || mobileErrCode(t, rec) != "mobile_scope_denied" {
		t.Fatalf("缺 scope 应 403 mobile_scope_denied：%d %s", rec.Code, rec.Body.String())
	}

	// 没有会话上下文：401。
	rec = httptest.NewRecorder()
	r = httptest.NewRequest(http.MethodGet, "/api/mobile/state", nil)
	if _, ok := RequireMobileScope(rec, r, MobileScopeRead); ok {
		t.Fatalf("无会话上下文不应放行")
	}
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("无会话上下文应 401，实际 %d", rec.Code)
	}
}

// ---- 测试内小工具 ----

// contextWithMobileSession 构造带会话的请求上下文（模拟 lane 注入后的 handler 环境）。
func contextWithMobileSession(sess MobileSession) context.Context {
	return context.WithValue(context.Background(), mobileSessionCtxKey{}, sess)
}
