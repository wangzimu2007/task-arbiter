package api

// 手机端安全攻击面测试（T1，2026-12-05）。
//
// 目标：把 SPEC/BRIEF 里的安全边界逐条变成可执行断言，而不只是复测正常流程：
//  1. Tailscale Serve 反代形态（RemoteAddr=127.0.0.1 + tailnet Host + 同源 https
//     Origin + X-Forwarded-Proto）下 /m 与 /api/mobile/* 可用；错误 Host/Origin 拒绝；
//  2. cookie/会话：伪造、截断、跨进程重放、过期、撤销后立即 401；scope 不能提升；
//  3. CSRF：缺/错 X-Arbiter-Mobile、表单/非 JSON content-type、错误/缺失 Origin；
//  4. 配对码：错误/过期/重放/格式错、三维限流（全局 / Host / 码）、未用码上限、审计；
//  5. state 白名单：原始 JSON 不含 settings/notifyChannels/devices/秘密 URL 等；
//     approve 只对 pending 生效、非 pending 无副作用、写 mobile_approve 审计；
//  6. 移动凭证不能访问桌面端点（settings/grants/force-kill/approve），路径穿越拒绝；
//  7. 桌面 /api/approve 语义不变（仍要求桌面 capability + 只批 pending），移动 approve
//     不能借用它；移动会话也不是桌面授权。
//
// 测试约定（与 A1/A2 测试一致）：
//   - 所有请求都走完整 s.Handler()（含 AccessMiddleware 的 mobile lane），不跳过中间件；
//   - Serve 模拟：RemoteAddr 固定回环，Host 用 ARBITER_MOBILE_HOSTS 里配置的 tailnet
//     主机名，Origin 为同源 https —— 证明「loopback 不是授权、cookie 才是凭证」；
//   - 失败消息**只**打印状态码/错误码，绝不打印配对码或会话 token（测试输出同样是
//     泄露面）；断言响应体只做字段名/布尔比较；
//   - 时间用可控的 mobileTestClock：TTL/限流窗口靠推进时钟验证，不 sleep。
//
// 这些用例全部只读实现、只新增本文件，不修改 A1/A2 的实现或既有测试。

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// ---- Serve 反代模拟与请求构造 ----

// mobileSecurityServeHeaders 是 Tailscale Serve 终止 TLS 后浏览器带来的头。
//
// X-Forwarded-Proto 只是**模拟**真实链路：实现刻意不信任它（SPEC 7），所以它可以
// 与真实 scheme 不一致也不该改变判定（有一个反向用例子专门验证这一点）。
func mobileSecurityServeHeaders(origin string) map[string]string {
	h := map[string]string{"X-Forwarded-Proto": "https"}
	if origin != "" {
		h["Origin"] = origin
	}
	return h
}

// mobileSecurityMerge 合并多组请求头（后面的覆盖前面的）。
func mobileSecurityMerge(kv ...map[string]string) map[string]string {
	out := map[string]string{}
	for _, m := range kv {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

// mobileSecurityRawReq 发一个可精确控制 Content-Type / 原始请求体的请求。
//
// doMobileReq 会给所有带 body 的请求自动加 application/json，这里需要发「表单 /
// multipart / text-plain / 无 Content-Type」这些 CSRF 载体，所以单独构造。
func mobileSecurityRawReq(t *testing.T, s *Server, method, path, host string, cookie *http.Cookie, headers map[string]string, contentType, rawBody string) *httptest.ResponseRecorder {
	t.Helper()
	var rdr io.Reader
	if rawBody != "" {
		rdr = strings.NewReader(rawBody)
	}
	req := httptest.NewRequest(method, path, rdr)
	// Serve 反代后来源永远是回环：loopback 不能当授权，凭证只有 cookie。
	req.RemoteAddr = "127.0.0.1:54321"
	if host == "" {
		host = "127.0.0.1:8787"
	}
	req.Host = host
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

// mobileSecurityPairViaServe 模拟手机经 Serve 提交配对码（同源 https Origin、无
// X-Arbiter-Mobile —— 按契约配对接口豁免自定义头，靠 JSON-only + Host/Origin 防护）。
func mobileSecurityPairViaServe(t *testing.T, s *Server, code string) (*httptest.ResponseRecorder, *http.Cookie) {
	t.Helper()
	rec := doMobileReq(t, s, mobileReqOpts{
		method:  http.MethodPost,
		path:    MobilePairPath,
		host:    mobileTestHost,
		headers: mobileSecurityServeHeaders(mobileTestOrigin),
		body:    map[string]any{"code": code},
	})
	return rec, sessionCookieFrom(t, rec)
}

// mobileSecurityStateReq 是「手机经 Serve 读 state」的标准请求。
func mobileSecurityStateReq(t *testing.T, s *Server, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	return doMobileReq(t, s, mobileReqOpts{
		method:  http.MethodGet,
		path:    MobileStatePath,
		host:    mobileTestHost,
		cookie:  cookie,
		headers: mobileSecurityServeHeaders(mobileTestOrigin),
	})
}

// ---- 断言 helper（失败消息不带任何凭证明文） ----

// mobileSecurityErrorCode 只解析响应体里的 error 字段；解析失败返回空串。
func mobileSecurityErrorCode(rec *httptest.ResponseRecorder) string {
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		return ""
	}
	code, _ := body["error"].(string)
	return code
}

// mobileSecurityWant 断言状态码；失败消息只打状态码与错误码（不回显响应体）。
func mobileSecurityWant(t *testing.T, label string, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("%s：期望 HTTP %d，实际 %d（错误码 %q）", label, want, rec.Code, mobileSecurityErrorCode(rec))
	}
}

// mobileSecurityWantErr 断言「状态码 + 错误码」；失败消息同样不回显响应体。
func mobileSecurityWantErr(t *testing.T, label string, rec *httptest.ResponseRecorder, wantStatus int, wantErr string) {
	t.Helper()
	gotErr := mobileSecurityErrorCode(rec)
	if rec.Code != wantStatus || gotErr != wantErr {
		t.Fatalf("%s：期望 %d/%s，实际 %d/%s", label, wantStatus, wantErr, rec.Code, gotErr)
	}
}

// mobileSecurityNoSecret 断言响应/审计里没有凭证明文；失败消息只说第几个，不回显值。
func mobileSecurityNoSecret(t *testing.T, label, raw string, secrets ...string) {
	t.Helper()
	for i, secret := range secrets {
		if secret == "" {
			continue
		}
		if strings.Contains(raw, secret) {
			t.Fatalf("%s：出现第 %d 个凭证明文（按约束不回显）", label, i+1)
		}
	}
}

// mobileSecurityNoCORS 断言响应没有开放跨源读取：手机接口没有任何 CORS 头。
func mobileSecurityNoCORS(t *testing.T, label string, rec *httptest.ResponseRecorder) {
	t.Helper()
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("%s：不应返回 Access-Control-Allow-Origin", label)
	}
}

// mobileSecurityWantKeys 断言对象的键集合恰好等于白名单。
func mobileSecurityWantKeys(t *testing.T, label string, obj map[string]any, want []string) {
	t.Helper()
	got := make(map[string]bool, len(obj))
	for k := range obj {
		got[k] = true
	}
	wantSet := make(map[string]bool, len(want))
	for _, k := range want {
		wantSet[k] = true
	}
	var missing, extra []string
	for k := range wantSet {
		if !got[k] {
			missing = append(missing, k)
		}
	}
	for k := range got {
		if !wantSet[k] {
			extra = append(extra, k)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing) > 0 || len(extra) > 0 {
		t.Fatalf("%s：白名单不符（缺 %v，多 %v）", label, missing, extra)
	}
}

// mobileSecurityWantKeysSubset 断言对象里没有白名单之外的键（允许省略字段）。
func mobileSecurityWantKeysSubset(t *testing.T, label string, obj map[string]any, allowed []string) {
	t.Helper()
	ok := make(map[string]bool, len(allowed))
	for _, k := range allowed {
		ok[k] = true
	}
	var extra []string
	for k := range obj {
		if !ok[k] {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	if len(extra) > 0 {
		t.Fatalf("%s：出现白名单之外字段 %v", label, extra)
	}
}

// mobileSecurityStringSlice 把 JSON 数组转成字符串切片。
func mobileSecurityStringSlice(v any) []string {
	items, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		s, _ := it.(string)
		out = append(out, s)
	}
	return out
}

// mobileSecuritySameScopes 判断 scope 集合是否完全一致（顺序固定：read, approve）。
func mobileSecuritySameScopes(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// mobileSecurityEventsDetailJSON 把一条审计事件的 detail 拼成 JSON 文本（断言不含秘密）。
func mobileSecurityEventsDetailJSON(t *testing.T, fields map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("审计 detail 序列化失败：%v", err)
	}
	return string(raw)
}

// ============================================================================
// 1) Tailscale Serve 反代模拟
// ============================================================================

// TestMobileSecurityServeProxySimulation 验证手机经 Serve 进来的真实形态可用，
// 且 Host/Origin/X-Forwarded-* 的错误组合全部拒绝、被拒请求没有副作用。
func TestMobileSecurityServeProxySimulation(t *testing.T) {
	s, _ := newMobileFacadeServer(t)
	serve := mobileSecurityServeHeaders(mobileTestOrigin)
	csrf := mobileApproveHeaders()

	// (a) /m 经 Serve 可打开（配对页本身不需要会话）。
	rec := doMobileReq(t, s, mobileReqOpts{method: http.MethodGet, path: "/m", host: mobileTestHost, headers: serve})
	mobileSecurityWant(t, "Serve 形态打开 /m", rec, http.StatusOK)
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("手机页 Content-Type 应为 text/html，实际 %q", ct)
	}
	page := rec.Body.String()
	if !strings.Contains(page, `id="pairForm"`) {
		t.Fatalf("手机页缺少配对入口")
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Fatalf("手机页应禁止被嵌套（CSP frame-ancestors）")
	}
	// 页面是静态壳，不能带出任何桌面凭证（capability 由服务启动生成）。
	mobileSecurityNoSecret(t, "手机页", page, s.DesktopCapability())

	// (b) 桌面端在本机签发一次性码，手机经 Serve 换会话。
	code := issueMobilePairingCode(t, s)
	pairRec, cookie := mobileSecurityPairViaServe(t, s, code)
	mobileSecurityWant(t, "手机经 Serve 配对", pairRec, http.StatusOK)
	if cookie == nil {
		t.Fatalf("配对应下发移动会话 cookie")
	}
	rawSetCookie := strings.Join(pairRec.Header().Values("Set-Cookie"), "\n")
	for _, want := range []string{"HttpOnly", "Secure", "SameSite=Strict", "Path=/api/mobile"} {
		if !strings.Contains(rawSetCookie, want) {
			t.Fatalf("Set-Cookie 缺少属性 %q", want)
		}
	}
	// 配对成功响应不能回显 token 或配对码。
	mobileSecurityNoSecret(t, "配对响应", pairRec.Body.String(), cookie.Value, code)

	// (c) 会话经 Serve 可读 state / calendar。
	stateRec := mobileSecurityStateReq(t, s, cookie)
	mobileSecurityWant(t, "手机经 Serve 读 state", stateRec, http.StatusOK)
	stateBody := decodeMobileBody(t, stateRec)
	pending, _ := stateBody["pending"].([]any)
	if len(pending) != 1 {
		t.Fatalf("state.pending 应有 1 条")
	}
	mobileSecurityNoSecret(t, "state 响应", stateRec.Body.String(), cookie.Value)
	mobileSecurityNoCORS(t, "state 响应", stateRec)

	calRec := doMobileReq(t, s, mobileReqOpts{
		method: http.MethodGet, path: MobileCalendarPath, host: mobileTestHost,
		cookie: cookie, headers: serve,
	})
	mobileSecurityWant(t, "手机经 Serve 读 calendar", calRec, http.StatusOK)
	if calRec.Body.String() == "" {
		t.Fatalf("calendar 响应不应为空")
	}

	// (d) Host/Origin 错误矩阵：全部拒绝，且目录内容一个字节都不返回。
	badHostCases := []struct {
		name   string
		host   string
		method string
		path   string
	}{
		{"未配置 Host 打开 /m", "evil.example.com", http.MethodGet, "/m"},
		{"未配置 Host 读 state", "evil.example.com", http.MethodGet, MobileStatePath},
		{"未配置 Host 审批", "evil.example.com", http.MethodPost, MobileApprovePath},
		{"X-Forwarded-Host 伪造不能救坏 Host", "evil.example.com", http.MethodGet, MobileStatePath},
	}
	for _, c := range badHostCases {
		headers := mobileSecurityMerge(serve, csrf)
		if c.name == "X-Forwarded-Host 伪造不能救坏 Host" {
			// 伪造可被请求方控制的代理头：实现必须只看真实 Host（SPEC 7）。
			headers["X-Forwarded-Host"] = mobileTestHost
		}
		var body any
		if c.method == http.MethodPost {
			body = map[string]any{"taskId": "t-pending"}
		}
		rec := doMobileReq(t, s, mobileReqOpts{
			method: c.method, path: c.path, host: c.host, cookie: cookie, headers: headers, body: body,
		})
		mobileSecurityWantErr(t, c.name, rec, http.StatusMisdirectedRequest, "bad_host")
	}

	badOriginCases := []struct {
		name   string
		origin string
	}{
		{"跨源 Origin", "https://evil.example.com"},
		{"tailnet Host 上 http Origin（链路被降级）", "http://" + mobileTestHost},
		{"Origin=null（file:// / sandbox iframe）", "null"},
		{"Origin 指向本机回环但与 tailnet Host 不同源", "http://127.0.0.1:8787"},
	}
	for _, c := range badOriginCases {
		headers := mobileSecurityMerge(serve, csrf, map[string]string{"Origin": c.origin})
		// /m、state、approve 三个入口都要拒绝。
		for _, target := range []struct {
			method string
			path   string
		}{
			{http.MethodGet, "/m"},
			{http.MethodGet, MobileStatePath},
			{http.MethodPost, MobileApprovePath},
		} {
			var body any
			if target.method == http.MethodPost {
				body = map[string]any{"taskId": "t-pending"}
			}
			rec := doMobileReq(t, s, mobileReqOpts{
				method: target.method, path: target.path, host: mobileTestHost,
				cookie: cookie, headers: headers, body: body,
			})
			mobileSecurityWantErr(t, c.name+" → "+target.path, rec, http.StatusForbidden, "bad_origin")
		}
	}

	// 被拒绝的审批不能有副作用。
	if got := findTaskByID(t, s, "t-pending"); got == nil || got.Status != core.TaskPending {
		t.Fatalf("Host/Origin 拒绝后任务不应被批准")
	}
	if got := recentEventsByKind(t, s, KindMobileApprove); len(got) != 0 {
		t.Fatalf("Host/Origin 拒绝不应写 mobile_approve 审计")
	}

	// (e) 伪造的 X-Forwarded-Proto 不影响判定：判定依据是 Host + Origin。
	//     （反例：serve 头写 https、这里故意写 http —— 请求仍按 Host/Origin 放行。）
	spoofed := mobileSecurityMerge(serve, map[string]string{"X-Forwarded-Proto": "http"})
	rec = doMobileReq(t, s, mobileReqOpts{
		method: http.MethodGet, path: MobileStatePath, host: mobileTestHost, cookie: cookie, headers: spoofed,
	})
	mobileSecurityWant(t, "伪造 X-Forwarded-Proto 不改变 Host/Origin 判定", rec, http.StatusOK)

	// (f) 经 Serve 审批 pending：写 mobile_approve 审计且任务状态正确迁移。
	approveRec := doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost, path: MobileApprovePath, host: mobileTestHost,
		cookie: cookie, headers: mobileSecurityMerge(serve, csrf),
		body: map[string]any{"taskId": "t-pending"},
	})
	mobileSecurityWant(t, "手机经 Serve 审批 pending", approveRec, http.StatusOK)
	approveBody := decodeMobileBody(t, approveRec)
	if approveBody["status"] != string(core.TaskApproved) {
		t.Fatalf("审批响应 status 应为 approved")
	}
	if got := findTaskByID(t, s, "t-pending"); got == nil || got.Status != core.TaskApproved {
		t.Fatalf("审批后任务状态应为 approved")
	}
	mobileSecurityNoSecret(t, "审批响应", approveRec.Body.String(), cookie.Value)
	mobileSecurityNoCORS(t, "审批响应", approveRec)
	approveEvents := recentEventsByKind(t, s, KindMobileApprove)
	if len(approveEvents) != 1 || approveEvents[0].Actor != "mobile" {
		t.Fatalf("移动审批应写 1 条 actor=mobile 的 mobile_approve")
	}

	// (g) 经 Serve 但没有会话：401，不能读数据。
	noCookieRec := doMobileReq(t, s, mobileReqOpts{
		method: http.MethodGet, path: MobileStatePath, host: mobileTestHost, headers: serve,
	})
	mobileSecurityWantErr(t, "无会话经 Serve 读 state", noCookieRec, http.StatusUnauthorized, "unauthorized")
	if strings.Contains(noCookieRec.Body.String(), "pending") {
		t.Fatalf("401 响应不应包含任何状态数据")
	}
}

// ============================================================================
// 2) cookie / 会话攻击面
// ============================================================================

// TestMobileSecuritySessionTokenAttacks 覆盖会话 cookie 的伪造/截断/跨进程重放/
// 过期/撤销后重放，以及「cookie 不是可解析的自描述凭证」（塞 scope 无效）。
func TestMobileSecuritySessionTokenAttacks(t *testing.T) {
	t.Run("伪造/截断/篡改 cookie", func(t *testing.T) {
		s, _ := newMobileFacadeServer(t)
		cookie := pairMobileSession(t, s)

		forged := []struct {
			name  string
			value string
		}{
			{"随机 64 hex", strings.Repeat("ab", 32)},
			{"少一位", cookie.Value[:len(cookie.Value)-1]},
			{"多一位", cookie.Value + "a"},
			{"大写变体", strings.ToUpper(cookie.Value)},
			{"空值", ""},
			{"在 token 后追加 scope", cookie.Value + ",settings,grant"},
		}
		for _, c := range forged {
			rec := mobileSecurityStateReq(t, s, &http.Cookie{Name: mobileCookieName, Value: c.value}) //nolint:gosec // 测试 Cookie 故意省略 Secure
			mobileSecurityWantErr(t, c.name, rec, http.StatusUnauthorized, "unauthorized")
			if strings.Contains(rec.Body.String(), "pending") {
				t.Fatalf("%s：401 响应不应包含状态数据", c.name)
			}
		}
		// 用别的 cookie 名放置有效 token 也不认（只看 arbiter_mobile）。
		rec := mobileSecurityStateReq(t, s, &http.Cookie{Name: "arbiter_session", Value: cookie.Value}) //nolint:gosec // 测试 Cookie 故意省略 Secure
		mobileSecurityWantErr(t, "错误 cookie 名", rec, http.StatusUnauthorized, "unauthorized")
	})

	t.Run("跨进程重放（模拟服务重启后内存会话失效）", func(t *testing.T) {
		s1, _ := newMobileTestServer(t)
		cookie := pairMobileSession(t, s1)
		if rec := mobileSecurityStateReq(t, s1, cookie); rec.Code != http.StatusOK {
			t.Fatalf("原进程会话应有效")
		}
		// 另一个进程（另一个 Server/内存表）不认前一个进程的 cookie。
		s2, _ := newMobileTestServer(t)
		rec := mobileSecurityStateReq(t, s2, cookie)
		mobileSecurityWantErr(t, "跨进程重放", rec, http.StatusUnauthorized, "unauthorized")
	})

	t.Run("撤销后立即 401 且旧 cookie 不能重放", func(t *testing.T) {
		s, _ := newMobileTestServer(t)
		cookie := pairMobileSession(t, s)
		sess, ok := mobileSessionFor(t, s, cookie)
		if !ok {
			t.Fatalf("测试会话应有效")
		}
		if rec := mobileSecurityStateReq(t, s, cookie); rec.Code != http.StatusOK {
			t.Fatalf("撤销前会话应有效")
		}
		revoke := doMobileReq(t, s, mobileReqOpts{
			method: http.MethodPost, path: MobileRevokePath,
			headers: mobileDesktopHeaders(s), body: map[string]any{"sessionId": sess.ID},
		})
		mobileSecurityWant(t, "桌面撤销移动会话", revoke, http.StatusOK)
		if got := decodeMobileBody(t, revoke)["revoked"]; got != float64(1) {
			t.Fatalf("撤销条数应为 1")
		}

		rec := mobileSecurityStateReq(t, s, cookie)
		mobileSecurityWantErr(t, "撤销后立即 401", rec, http.StatusUnauthorized, "unauthorized")
		// 失效 cookie 会顺手被清掉，缩小继续被携带的窗口。
		rawSetCookie := strings.Join(rec.Header().Values("Set-Cookie"), "\n")
		if !strings.Contains(rawSetCookie, mobileCookieName) || !strings.Contains(rawSetCookie, "Max-Age=0") {
			t.Fatalf("失效会话应清理 cookie")
		}
		// 重放同一旧 cookie：仍然 401（不是靠客户端删 cookie 才失效）。
		replay := mobileSecurityStateReq(t, s, cookie)
		mobileSecurityWantErr(t, "撤销后重放旧 cookie", replay, http.StatusUnauthorized, "unauthorized")
	})

	t.Run("过期后立即 401", func(t *testing.T) {
		s, clock := newMobileTestServer(t)
		cookie := pairMobileSession(t, s)
		if rec := mobileSecurityStateReq(t, s, cookie); rec.Code != http.StatusOK {
			t.Fatalf("TTL 内会话应有效")
		}
		clock.Advance(mobileSessionTTL - time.Second)
		if rec := mobileSecurityStateReq(t, s, cookie); rec.Code != http.StatusOK {
			t.Fatalf("TTL 边界前会话应仍有效")
		}
		clock.Advance(2 * time.Second)
		rec := mobileSecurityStateReq(t, s, cookie)
		mobileSecurityWantErr(t, "超过 24h 立即 401", rec, http.StatusUnauthorized, "unauthorized")
	})
}

// TestMobileSecurityScopeCannotEscalate 验证移动会话 scope 固定为 read/approve，
// 既不能被伪造/追加，也不能被查询参数或请求体「提升」成 grant/settings/force-kill。
func TestMobileSecurityScopeCannotEscalate(t *testing.T) {
	s, _ := newMobileFacadeServer(t)
	cookie := pairMobileSession(t, s)
	serve := mobileSecurityServeHeaders(mobileTestOrigin)
	csrf := mobileApproveHeaders()

	wantScopes := []string{MobileScopeRead, MobileScopeApprove}
	if got := mobileSessionScopes(); !mobileSecuritySameScopes(got, wantScopes) {
		t.Fatalf("会话 scope 应固定为 %v", wantScopes)
	}
	sess, ok := mobileSessionFor(t, s, cookie)
	if !ok {
		t.Fatalf("测试会话应有效")
	}
	if !mobileSecuritySameScopes(sess.Scopes, wantScopes) {
		t.Fatalf("会话 scope 应只有 read/approve，实际 %v", sess.Scopes)
	}

	// state 里返回的 scope 与之一致，不能出现越界 scope 名。
	stateRec := mobileSecurityStateReq(t, s, cookie)
	mobileSecurityWant(t, "读 state", stateRec, http.StatusOK)
	stateBody := decodeMobileBody(t, stateRec)
	sessionObj, _ := stateBody["session"].(map[string]any)
	if sessionObj == nil {
		t.Fatalf("state.session 缺失")
	}
	if got := mobileSecurityStringSlice(sessionObj["scopes"]); !mobileSecuritySameScopes(got, wantScopes) {
		t.Fatalf("state.session.scopes 应只有 read/approve，实际 %v", got)
	}
	rawState := stateRec.Body.String()
	for _, bad := range []string{"settings", "grant", "force-kill", "delete"} {
		if strings.Contains(rawState, bad) {
			t.Fatalf("state 响应不应出现越界 scope/能力名 %q", bad)
		}
	}

	// 查询参数不能「要求更多」：仍是同一白名单投影。
	escalateRec := doMobileReq(t, s, mobileReqOpts{
		method: http.MethodGet, path: MobileStatePath + "?include=settings&scope=settings&scopes=grant,force-kill",
		host: mobileTestHost, cookie: cookie, headers: serve,
	})
	mobileSecurityWant(t, "带 include/scope 查询参数的 state", escalateRec, http.StatusOK)
	if strings.Contains(escalateRec.Body.String(), "settings") {
		t.Fatalf("查询参数不应扩大 state 投影")
	}

	// 直接问 scope 闸门要越界能力：一律 403 mobile_scope_denied。
	r := httptest.NewRequest(http.MethodGet, MobileStatePath, nil).WithContext(contextWithMobileSession(sess))
	for _, scope := range []string{"settings", "grant", "force-kill", "delete", "write", "admin"} {
		rec := httptest.NewRecorder()
		if _, ok := RequireMobileScope(rec, r, scope); ok {
			t.Fatalf("会话不应具备 scope=%q", scope)
		}
		mobileSecurityWantErr(t, "越界 scope="+scope, rec, http.StatusForbidden, "mobile_scope_denied")
	}

	// 反面：会话缺 read scope 时读 state 被拒（闸门不会被"默认放行"绕过）。
	ma := mobileAuthFor(s)
	noRead := httptest.NewRequest(http.MethodGet, MobileStatePath, nil).
		WithContext(contextWithMobileSession(MobileSession{ID: "ms-no-read", Scopes: []string{MobileScopeApprove}}))
	rec := httptest.NewRecorder()
	ma.handleMobileState(rec, noRead)
	mobileSecurityWantErr(t, "缺 read scope 读 state", rec, http.StatusForbidden, "mobile_scope_denied")

	// 请求体不能夹带状态/scope 字段（DisallowUnknownFields）。
	smuggle := doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost, path: MobileApprovePath, host: mobileTestHost, cookie: cookie,
		headers: mobileSecurityMerge(serve, csrf),
		body: map[string]any{
			"taskId": "t-pending", "status": "approved", "manual": true,
			"preapproved": true, "scopes": []string{"settings", "grant"},
		},
	})
	mobileSecurityWantErr(t, "approve 夹带提升字段", smuggle, http.StatusBadRequest, "invalid_param")
	if got := findTaskByID(t, s, "t-pending"); got == nil || got.Status != core.TaskPending {
		t.Fatalf("夹带字段的请求不应有副作用")
	}
}

// ============================================================================
// 3) CSRF / Host / Origin / content-type
// ============================================================================

// TestMobileSecurityCSRF 覆盖写接口的三层防护：SameSite（cookie 属性）、Origin 同源、
// 自定义头 X-Arbiter-Mobile + JSON-only；并确认响应不开放 CORS。
func TestMobileSecurityCSRF(t *testing.T) {
	s, _ := newMobileFacadeServer(t)
	cookie := pairMobileSession(t, s)
	serve := mobileSecurityServeHeaders(mobileTestOrigin)
	withCSRF := mobileSecurityMerge(serve, mobileApproveHeaders())

	// (1) 缺 X-Arbiter-Mobile：lane 层 403，不进入 handler。
	rec := doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost, path: MobileApprovePath, host: mobileTestHost,
		cookie: cookie, headers: serve, body: map[string]any{"taskId": "t-pending"},
	})
	mobileSecurityWantErr(t, "缺 X-Arbiter-Mobile", rec, http.StatusForbidden, "csrf_header_required")

	// (2) 错误的 X-Arbiter-Mobile 取值。
	for _, v := range []string{"true", "0", "yes", "2", ""} {
		bad := mobileSecurityMerge(serve, map[string]string{HeaderMobileClient: v})
		rec := doMobileReq(t, s, mobileReqOpts{
			method: http.MethodPost, path: MobileApprovePath, host: mobileTestHost,
			cookie: cookie, headers: bad, body: map[string]any{"taskId": "t-pending"},
		})
		mobileSecurityWantErr(t, "错误 X-Arbiter-Mobile="+v, rec, http.StatusForbidden, "csrf_header_required")
	}

	// 上述失败全部无副作用。
	if got := findTaskByID(t, s, "t-pending"); got == nil || got.Status != core.TaskPending {
		t.Fatalf("CSRF 拒绝后任务不应被批准")
	}
	if got := recentEventsByKind(t, s, KindMobileApprove); len(got) != 0 {
		t.Fatalf("CSRF 拒绝不应写 mobile_approve 审计")
	}

	// (3) 写接口只收 JSON：表单 / multipart / text-plain / 无 Content-Type 一律 415。
	nonJSON := []struct {
		name        string
		contentType string
		body        string
	}{
		{"urlencoded 表单", "application/x-www-form-urlencoded", "taskId=t-pending"},
		{"multipart 表单", "multipart/form-data; boundary=x", "--x\r\nContent-Disposition: form-data; name=\"taskId\"\r\n\r\nt-pending\r\n--x--\r\n"},
		{"text/plain", "text/plain", `{"taskId":"t-pending"}`},
		{"缺 Content-Type", "", ""},
	}
	for _, c := range nonJSON {
		rec := mobileSecurityRawReq(t, s, http.MethodPost, MobileApprovePath, mobileTestHost, cookie, withCSRF, c.contentType, c.body)
		mobileSecurityWantErr(t, c.name, rec, http.StatusUnsupportedMediaType, "json_required")
	}

	// (4) 错误 Origin：跨源 / 降级 http / null 一律 403；Origin 优先于自定义头被检查。
	for _, origin := range []string{"https://evil.example.com", "http://" + mobileTestHost, "null", "http://127.0.0.1:8787"} {
		bad := mobileSecurityMerge(serve, mobileApproveHeaders(), map[string]string{"Origin": origin})
		rec := doMobileReq(t, s, mobileReqOpts{
			method: http.MethodPost, path: MobileApprovePath, host: mobileTestHost,
			cookie: cookie, headers: bad, body: map[string]any{"taskId": "t-pending"},
		})
		mobileSecurityWantErr(t, "错误 Origin="+origin, rec, http.StatusForbidden, "bad_origin")
	}

	// (5) 浏览器 CORS 预检：不带 cookie 时 401（预检不带凭证，拿不到会话）；
	//     带 cookie 时 405，且任何响应都不含 Access-Control-Allow-Origin。
	preflight := doMobileReq(t, s, mobileReqOpts{
		method: http.MethodOptions, path: MobileApprovePath, host: mobileTestHost, headers: serve,
	})
	mobileSecurityWantErr(t, "无凭证 OPTIONS 预检", preflight, http.StatusUnauthorized, "unauthorized")
	mobileSecurityNoCORS(t, "OPTIONS 预检", preflight)
	preflightAuthed := doMobileReq(t, s, mobileReqOpts{
		method: http.MethodOptions, path: MobileApprovePath, host: mobileTestHost, cookie: cookie, headers: serve,
	})
	mobileSecurityWant(t, "带会话 OPTIONS 预检", preflightAuthed, http.StatusMethodNotAllowed)
	mobileSecurityNoCORS(t, "带会话 OPTIONS 预检", preflightAuthed)

	// (6) 配对接口按契约豁免自定义头：只收 JSON + Host/Origin 同源。
	formPair := mobileSecurityRawReq(t, s, http.MethodPost, MobilePairPath, mobileTestHost, nil, serve,
		"application/x-www-form-urlencoded", "code=whatever")
	mobileSecurityWantErr(t, "配对接口表单 content-type", formPair, http.StatusUnsupportedMediaType, "json_required")
	multipartPair := mobileSecurityRawReq(t, s, http.MethodPost, MobilePairPath, mobileTestHost, nil, serve,
		"multipart/form-data; boundary=x", "--x--\r\n")
	mobileSecurityWantErr(t, "配对接口 multipart content-type", multipartPair, http.StatusUnsupportedMediaType, "json_required")
	badOriginPair := doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost, path: MobilePairPath, host: mobileTestHost,
		headers: mobileSecurityServeHeaders("https://evil.example.com"), body: map[string]any{"code": "x"},
	})
	mobileSecurityWantErr(t, "配对接口跨源 Origin", badOriginPair, http.StatusForbidden, "bad_origin")
	nullOriginPair := doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost, path: MobilePairPath, host: mobileTestHost,
		headers: mobileSecurityServeHeaders("null"), body: map[string]any{"code": "x"},
	})
	mobileSecurityWantErr(t, "配对接口 Origin=null", nullOriginPair, http.StatusForbidden, "bad_origin")

	// 跨源尝试不能「烧掉」有效配对码：Host/Origin 在移动 lane 层先被拒，handler 不会
	// 消费码；否则攻击者可以用一个跨站请求把用户手上的码作废（DoS）。
	riskCode := issueMobilePairingCode(t, s)
	burnAttempt := doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost, path: MobilePairPath, host: mobileTestHost,
		headers: mobileSecurityServeHeaders("https://evil.example.com"),
		body:    map[string]any{"code": riskCode},
	})
	mobileSecurityWantErr(t, "跨源尝试配对", burnAttempt, http.StatusForbidden, "bad_origin")
	stillGood, stillCookie := mobileSecurityPairViaServe(t, s, riskCode)
	mobileSecurityWant(t, "跨源尝试后有效码仍可配对", stillGood, http.StatusOK)
	if stillCookie == nil {
		t.Fatalf("跨源尝试后正常配对应下发 cookie")
	}

	// (7) Referer 不是授权输入。
	//     实现只信 Origin（以及写接口的自定义头）：浏览器跨站请求必带 Origin 且
	//     不可伪造；Referer 可被抑制/伪造，因此不能作为 CSRF 判定依据。
	//     a) 同源 Referer 救不了跨源 Origin。
	refA := mobileSecurityMerge(serve, mobileApproveHeaders(), map[string]string{
		"Origin":  "https://evil.example.com",
		"Referer": mobileTestOrigin,
	})
	rec = doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost, path: MobileApprovePath, host: mobileTestHost,
		cookie: cookie, headers: refA, body: map[string]any{"taskId": "t-pending"},
	})
	mobileSecurityWantErr(t, "同源 Referer + 跨源 Origin", rec, http.StatusForbidden, "bad_origin")

	//     b) 无 Origin 时恶意 Referer 不能替代自定义头这个硬闸。
	refB := map[string]string{"Referer": "https://evil.example.com/attack"}
	rec = doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost, path: MobileApprovePath, host: mobileTestHost,
		cookie: cookie, headers: refB, body: map[string]any{"taskId": "t-pending"},
	})
	mobileSecurityWantErr(t, "无 Origin + 恶意 Referer + 缺自定义头", rec, http.StatusForbidden, "csrf_header_required")

	//     c) Origin 缺失（CLI/同源导航形态）+ 合法自定义头：请求被处理。这是实现
	//        契约：CSRF 边界是 Origin+SameSite+自定义头，不是 Referer（文档 §6.2）。
	refC := mobileSecurityMerge(refB, mobileApproveHeaders())
	rec = doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost, path: MobileApprovePath, host: mobileTestHost,
		cookie: cookie, headers: refC, body: map[string]any{"taskId": "t-pending"},
	})
	mobileSecurityWant(t, "无 Origin + 合法自定义头（Referer 不参与判定）", rec, http.StatusOK)
	if got := findTaskByID(t, s, "t-pending"); got == nil || got.Status != core.TaskApproved {
		t.Fatalf("通过 Origin/自定义头的请求应真的完成审批")
	}
	mobileSecurityNoCORS(t, "审批成功响应", rec)
}

// ============================================================================
// 4) 配对码攻击面
// ============================================================================

// TestMobileSecurityPairingAttackSurface 覆盖错误/过期/已用/格式错配对码、手输容错、
// 三维失败限流（Host / 全局）、未使用码上限，以及「手机经 Serve 不能自己签发配对码」。
func TestMobileSecurityPairingAttackSurface(t *testing.T) {
	t.Run("错误配对码", func(t *testing.T) {
		s, _ := newMobileTestServer(t)
		rec, cookie := pairMobile(t, s, mobileTestWrongCode)
		mobileSecurityWantErr(t, "错误配对码", rec, http.StatusForbidden, "invalid_code")
		if cookie != nil {
			t.Fatalf("失败配对不应下发 cookie")
		}
		events := recentEventsByKind(t, s, "mobile_pair_failed")
		if len(events) != 1 || events[0].Actor != "mobile" || events[0].Fields["reason"] != "invalid_code" {
			t.Fatalf("错误配对应写 1 条 actor=mobile、reason=invalid_code 的审计")
		}
	})

	t.Run("过期配对码", func(t *testing.T) {
		s, clock := newMobileTestServer(t)
		code := issueMobilePairingCode(t, s)
		clock.Advance(mobilePairingTTL + time.Second)
		rec, cookie := pairMobile(t, s, code)
		mobileSecurityWantErr(t, "过期配对码", rec, http.StatusForbidden, "invalid_code")
		if cookie != nil {
			t.Fatalf("过期配对不应下发 cookie")
		}
	})

	t.Run("已用配对码重放", func(t *testing.T) {
		s, _ := newMobileTestServer(t)
		code := issueMobilePairingCode(t, s)
		first, cookie := pairMobile(t, s, code)
		mobileSecurityWant(t, "首次配对", first, http.StatusOK)
		if cookie == nil {
			t.Fatalf("首次配对应下发 cookie")
		}
		replay, replayCookie := pairMobile(t, s, code)
		mobileSecurityWantErr(t, "重放已用配对码", replay, http.StatusForbidden, "invalid_code")
		if replayCookie != nil {
			t.Fatalf("重放不应下发第二个 cookie")
		}
	})

	t.Run("格式非法的配对码", func(t *testing.T) {
		s, _ := newMobileTestServer(t)
		cases := []struct{ name, code string }{
			{"空码", ""},
			{"非 hex 字符", strings.Repeat("zz", 32)},
			{"只有 63 位", mobileTestWrongCode[:63]},
			{"65 位", mobileTestWrongCode + "f"},
		}
		for _, c := range cases {
			rec, cookie := pairMobile(t, s, c.code)
			mobileSecurityWantErr(t, c.name, rec, http.StatusForbidden, "invalid_code")
			if cookie != nil {
				t.Fatalf("%s：不应下发 cookie", c.name)
			}
		}
	})

	t.Run("手输容错：大小写/空格/短横线", func(t *testing.T) {
		s, _ := newMobileTestServer(t)
		code := issueMobilePairingCode(t, s)
		// 大写 + 每 4 位分组（模拟手机手输习惯），服务端归一化后应能配对。
		upper := strings.ToUpper(code)
		var b strings.Builder
		for i := 0; i < len(upper); i += 4 {
			if i > 0 {
				b.WriteString("-")
			}
			b.WriteString(upper[i : i+4])
		}
		formatted := "  " + b.String() + "  "
		rec, cookie := mobileSecurityPairViaServe(t, s, formatted)
		mobileSecurityWant(t, "大小写/空格/短横线容错", rec, http.StatusOK)
		if cookie == nil {
			t.Fatalf("容错配对应下发 cookie")
		}
	})

	t.Run("Host 维度限流与窗口恢复", func(t *testing.T) {
		s, clock := newMobileTestServer(t)
		code := issueMobilePairingCode(t, s)
		for i := 0; i < mobilePairHostFailureMax; i++ {
			rec, _ := pairMobile(t, s, mobileTestWrongCode)
			mobileSecurityWantErr(t, fmt.Sprintf("第 %d 次错误配对", i+1), rec, http.StatusForbidden, "invalid_code")
		}
		rec, _ := pairMobile(t, s, mobileTestWrongCode)
		mobileSecurityWantErr(t, "超过 Host 失败阈值", rec, http.StatusTooManyRequests, "too_many_requests")
		if rec.Header().Get("Retry-After") == "" {
			t.Fatalf("429 应带 Retry-After")
		}
		// 限流期间正确码也 429：不给「429/403 区分码真假」的 oracle。
		rec, _ = pairMobile(t, s, code)
		mobileSecurityWantErr(t, "限流窗口内正确码", rec, http.StatusTooManyRequests, "too_many_requests")
		// 窗口过后恢复，且正确码没有被之前的 429 消耗。
		clock.Advance(mobilePairFailureWindow + time.Second)
		rec, cookie := pairMobile(t, s, code)
		mobileSecurityWant(t, "窗口过后正确码可配对", rec, http.StatusOK)
		if cookie == nil {
			t.Fatalf("窗口过后配对应下发 cookie")
		}
		// 限流拒绝本身写审计（量由限流约束）。
		rateLimited := 0
		for _, e := range recentEventsByKind(t, s, "mobile_pair_failed") {
			if e.Fields["reason"] == "rate_limited" {
				rateLimited++
			}
		}
		if rateLimited == 0 {
			t.Fatalf("限流拒绝应写 mobile_pair_failed(reason=rate_limited)")
		}
	})

	t.Run("全局维度限流（换 Host 也不能绕过）", func(t *testing.T) {
		s, clock := newMobileTestServer(t)
		// 每次用**不同的**格式合法错码：否则同一个码试 5 次会先撞「配对码哈希」维度，
		// 看不出全局桶。这里要证明的是：两个 Host 各自没超限、但全局累计 10 次后，
		// 换第三个 Host 也会被挡。
		attempt := 0
		failOn := func(host string) {
			for i := 0; i < mobilePairHostFailureMax; i++ {
				attempt++
				rec := doMobileReq(t, s, mobileReqOpts{
					method: http.MethodPost, path: MobilePairPath, host: host,
					body: map[string]any{"code": fmt.Sprintf("%064x", attempt)},
				})
				mobileSecurityWantErr(t, fmt.Sprintf("Host=%s 第 %d 次错误配对", host, i+1), rec, http.StatusForbidden, "invalid_code")
			}
		}
		// 两个不同的 Host 各自都没超过 Host 桶（5+5），但全局桶（10）已满。
		failOn(mobileTestHost)
		failOn("localhost:8787")
		attempt++
		rec := doMobileReq(t, s, mobileReqOpts{
			method: http.MethodPost, path: MobilePairPath, host: "127.0.0.1:8787",
			body: map[string]any{"code": fmt.Sprintf("%064x", attempt)},
		})
		mobileSecurityWantErr(t, "第三个 Host 撞全局桶", rec, http.StatusTooManyRequests, "too_many_requests")
		// 窗口过后恢复为普通失败（403），说明是限流而不是永久封禁。
		clock.Advance(mobilePairFailureWindow + time.Second)
		attempt++
		rec = doMobileReq(t, s, mobileReqOpts{
			method: http.MethodPost, path: MobilePairPath, host: "127.0.0.1:8787",
			body: map[string]any{"code": fmt.Sprintf("%064x", attempt)},
		})
		mobileSecurityWantErr(t, "窗口过后恢复为普通失败", rec, http.StatusForbidden, "invalid_code")
	})

	t.Run("未使用配对码上限", func(t *testing.T) {
		s, _ := newMobileTestServer(t)
		for i := 0; i < mobileMaxPendingCodes; i++ {
			rec := doMobileReq(t, s, mobileReqOpts{
				method: http.MethodPost, path: MobilePairingPath, headers: mobileDesktopHeaders(s),
			})
			mobileSecurityWant(t, fmt.Sprintf("第 %d 个配对码签发", i+1), rec, http.StatusOK)
		}
		rec := doMobileReq(t, s, mobileReqOpts{
			method: http.MethodPost, path: MobilePairingPath, headers: mobileDesktopHeaders(s),
		})
		mobileSecurityWantErr(t, "超过未使用配对码上限", rec, http.StatusTooManyRequests, "too_many_pairing_codes")
		if rec.Header().Get("Retry-After") == "" {
			t.Fatalf("未用码上限 429 应带 Retry-After")
		}
	})

	t.Run("手机经 Serve 不能自己签发/撤销配对码", func(t *testing.T) {
		s, _ := newMobileTestServer(t)
		serve := mobileSecurityServeHeaders(mobileTestOrigin)

		// 无论是否伪造桌面标记，只要没有正确 capability 就 403；且响应里没有 code。
		for _, hdrs := range []map[string]string{
			nil,
			{apibase.HeaderClient: apibase.ClientDesktop},
			{apibase.HeaderClient: apibase.ClientDesktop, apibase.HeaderDesktopCap: strings.Repeat("ab", 32)},
		} {
			rec := doMobileReq(t, s, mobileReqOpts{
				method: http.MethodPost, path: MobilePairingPath, host: mobileTestHost,
				headers: mobileSecurityMerge(serve, hdrs),
			})
			mobileSecurityWantErr(t, "经 Serve 签发配对码", rec, http.StatusForbidden, apibase.DesktopCapabilityRequiredError)
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("错误响应应为 JSON：%v", err)
			}
			if _, ok := body["code"]; ok {
				t.Fatalf("被拒绝的签发响应不应含 code 字段")
			}
		}
		// 撤销同样只能由桌面身份链调用。
		rec := doMobileReq(t, s, mobileReqOpts{
			method: http.MethodPost, path: MobileRevokePath, host: mobileTestHost, headers: serve,
		})
		mobileSecurityWantErr(t, "经 Serve 撤销会话", rec, http.StatusForbidden, apibase.DesktopCapabilityRequiredError)
	})
}

// TestMobileSecurityPairingAudit 覆盖四类配对审计事件与「审计不写凭证明文」。
func TestMobileSecurityPairingAudit(t *testing.T) {
	s, _ := newMobileTestServer(t)

	code := issueMobilePairingCode(t, s)
	// 先错一次（mobile_pair_failed），再成功（mobile_paired）。
	if rec, _ := pairMobile(t, s, mobileTestWrongCode); rec.Code != http.StatusForbidden {
		t.Fatalf("错误配对码应 403")
	}
	pairRec, cookie := pairMobile(t, s, code)
	mobileSecurityWant(t, "正确配对", pairRec, http.StatusOK)
	if cookie == nil {
		t.Fatalf("配对应下发 cookie")
	}
	// 撤销全部（mobile_revoked）。
	revoke := doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost, path: MobileRevokePath, headers: mobileDesktopHeaders(s),
	})
	mobileSecurityWant(t, "全部撤销", revoke, http.StatusOK)

	events, err := s.Store.RecentEvents(100)
	if err != nil {
		t.Fatalf("读审计事件失败：%v", err)
	}
	wantActors := map[string]string{
		"mobile_pairing_issued": "desktop",
		"mobile_pair_failed":    "mobile",
		"mobile_paired":         "mobile",
		"mobile_revoked":        "desktop",
	}
	seen := map[string]EventDetail{}
	for _, e := range events {
		if !strings.HasPrefix(e.Kind, "mobile_") {
			continue
		}
		if e.Actor != "desktop" && e.Actor != "mobile" {
			t.Fatalf("%s 的 actor 只能是 desktop/mobile，实际 %q", e.Kind, e.Actor)
		}
		var fields map[string]any
		if strings.TrimSpace(e.Detail) != "" {
			if err := json.Unmarshal([]byte(e.Detail), &fields); err != nil {
				t.Fatalf("%s 的 detail 不是 JSON", e.Kind)
			}
		}
		seen[e.Kind] = EventDetail{Kind: e.Kind, Actor: e.Actor, At: e.At, Fields: fields}
		// 任何 token/配对码明文都不允许进审计。
		mobileSecurityNoSecret(t, "审计事件 "+e.Kind, e.Detail, code, cookie.Value, mobileTestWrongCode)
	}
	for kind, actor := range wantActors {
		ev, ok := seen[kind]
		if !ok {
			t.Fatalf("缺少审计事件 %s", kind)
		}
		if ev.Actor != actor {
			t.Fatalf("%s 的 actor 应为 %q，实际 %q", kind, actor, ev.Actor)
		}
	}

	issued := seen["mobile_pairing_issued"].Fields
	if _, ok := issued["code"]; ok {
		t.Fatalf("mobile_pairing_issued detail 不应含 code")
	}
	if issued["ttlSeconds"] != float64(mobilePairingTTL/time.Second) {
		t.Fatalf("mobile_pairing_issued 应记录 ttlSeconds=%d", int(mobilePairingTTL/time.Second))
	}
	paired := seen["mobile_paired"].Fields
	if _, ok := paired["token"]; ok {
		t.Fatalf("mobile_paired detail 不应含 token")
	}
	if paired["sessionId"] == "" || paired["sessionId"] == nil {
		t.Fatalf("mobile_paired 应记录非秘密 sessionId")
	}
	if scopes := mobileSecurityStringSlice(paired["scopes"]); !mobileSecuritySameScopes(scopes, mobileSessionScopes()) {
		t.Fatalf("mobile_paired 记录的 scope 应只有 read/approve")
	}
	revoked := seen["mobile_revoked"].Fields
	if revoked["revoked"] != float64(1) || revoked["all"] != true {
		t.Fatalf("mobile_revoked 应记录 revoked=1/all=true")
	}
}

// ============================================================================
// 5) state 白名单 + approve 只批 pending
// ============================================================================

// mobileSecuritySensitiveState 构造一份「塞满敏感信息」的状态：任何字段出现在移动
// state 里都是泄露。sentinel 用唯一的 secret-* 前缀，便于对原始 JSON 做子串断言。
func mobileSecuritySensitiveState(now time.Time) *core.State {
	st := freeState()
	st.Settings.NotifyWechatURL = "https://secret-notify.example/hook"
	st.Settings.NotifyMutedSources = []string{"secret-muted-source"}
	st.Settings.LANAccess = true
	st.Settings.ServicePort = 8787
	st.Registry = []core.RegistryEntry{{Name: "secret-registry", Title: "secret-registry", Enabled: true}}
	st.Protected = []core.Protected{{ID: "p-secret", Name: "secret-protected", Match: "secret-match", Enabled: true}}
	st.Debts = []core.Debt{{
		ID: "d-secret", Holder: "secret-debt-holder",
		Resource: core.DebtResource{Kind: "vram"}, State: core.DebtOpen,
	}}
	st.SigninWindows = []core.Window{{
		ID: "w-secret", Title: "secret-signin", Days: []int{1}, Start: "08:00", End: "09:00", Enabled: true,
	}}
	st.Timetable = core.Timetable{
		DefaultPolicy: core.PolicyFree,
		TermStart:     "2026-09-01",
		Blocks: []core.Block{
			{ID: "r1", Label: "保留：游戏时间", Days: []int{1, 2, 3, 4, 5, 6, 7}, Start: "09:00", End: "24:00", Policy: core.PolicyBusy},
			{ID: "c1", Label: "课程：数学", Days: []int{1, 3, 5}, Start: "08:00", End: "09:30", Policy: core.PolicyFree, BufferBefore: 10, BufferAfter: 15},
		},
	}
	st.Tasks = []core.Task{
		{
			ID: "t-pending", Title: "待批准：出图", Kind: "gpu", Priority: "P0",
			Status: core.TaskPending, Resources: map[string]int{"gpu": 1}, DurationMin: 10,
			CreatedAt: core.TimeOf(now.Add(-5 * time.Minute)),
			Reason:    "secret-task-reason", LeaseID: "secret-lease-id",
		},
		{
			ID: "t-pending2", Title: "第二个待批准", Kind: "cpu", Priority: "P2",
			Status: core.TaskPending, Resources: map[string]int{"cpu": 1}, DurationMin: 5,
			CreatedAt: core.TimeOf(now.Add(-4 * time.Minute)),
		},
		{
			ID: "t-approved", Title: "已批准任务", Kind: "cpu", Priority: "P2",
			Status: core.TaskApproved, Resources: map[string]int{"cpu": 1},
			CreatedAt: core.TimeOf(now.Add(-time.Hour)),
		},
		{
			ID: "t-running", Title: "运行中任务", Kind: "gpu", Priority: "P1",
			Status: core.TaskRunning, LeaseID: "lease-1", Resources: map[string]int{"gpu": 1},
			CreatedAt: core.TimeOf(now.Add(-30 * time.Minute)),
		},
	}
	st.Leases = []core.Lease{{
		ID: "lease-1", TaskID: "t-running", Title: "运行中任务",
		Resources: map[string]int{"gpu": 1}, HolderPID: 987654321,
		StartedAt: core.TimeOf(now.Add(-10 * time.Minute)),
		ExpiresAt: core.TimeOf(now.Add(50 * time.Minute)),
	}}
	return st
}

// newMobileSecurityServer 建一个启用移动 lane、状态可预期的 Server。
func newMobileSecurityServer(t *testing.T, st *core.State) (*Server, *mobileTestClock) {
	t.Helper()
	s, clock := newMobileTestServer(t)
	if st != nil {
		if err := s.Store.Update(func(dst *core.State) error {
			*dst = *st
			return nil
		}); err != nil {
			t.Fatalf("写入测试状态失败：%v", err)
		}
	}
	return s, clock
}

// TestMobileSecurityStateWhitelist 用原始 JSON 断言移动 state/calendar 只含白名单字段，
// settings/notify/devices/秘密 URL/进程/租约内部字段一个都不出现。
func TestMobileSecurityStateWhitelist(t *testing.T) {
	s, clock := newMobileSecurityServer(t, nil)
	st := mobileSecuritySensitiveState(clock.now)
	if err := s.Store.Update(func(dst *core.State) error {
		*dst = *st
		return nil
	}); err != nil {
		t.Fatalf("写入测试状态失败：%v", err)
	}
	cookie := pairMobileSession(t, s)

	stateRec := mobileSecurityStateReq(t, s, cookie)
	mobileSecurityWant(t, "读移动 state", stateRec, http.StatusOK)
	body := decodeMobileBody(t, stateRec)

	// 顶层键必须恰好是白名单。
	mobileSecurityWantKeys(t, "state 顶层", body, []string{
		"now", "mode", "currentWeek", "termStart", "session",
		"pending", "pendingTotal", "leases", "leaseTotal", "calendar", "network",
	})
	// session 摘要只含非秘密字段。
	sessionObj, _ := body["session"].(map[string]any)
	if sessionObj == nil {
		t.Fatalf("state.session 缺失")
	}
	mobileSecurityWantKeys(t, "state.session", sessionObj, []string{"id", "expiresAt", "scopes"})

	// pending 只含 pending 任务，字段是白名单子集。
	pending, _ := body["pending"].([]any)
	if len(pending) != 2 {
		t.Fatalf("pending 应有 2 条，实际 %d", len(pending))
	}
	taskAllowed := []string{"id", "title", "kind", "priority", "manual", "durationMin", "resources", "onBehalfOf", "createdAt"}
	for _, it := range pending {
		taskObj, _ := it.(map[string]any)
		mobileSecurityWantKeysSubset(t, "state.pending[i]", taskObj, taskAllowed)
		if taskObj["id"] == "t-approved" || taskObj["id"] == "t-running" {
			t.Fatalf("pending 列表不应包含非 pending 任务")
		}
	}
	if body["pendingTotal"] != float64(2) {
		t.Fatalf("pendingTotal 应为 2")
	}

	// leases 字段是白名单子集（不含 holderPid/processReport 等内部字段）。
	leases, _ := body["leases"].([]any)
	if len(leases) != 1 {
		t.Fatalf("leases 应有 1 条")
	}
	leaseObj, _ := leases[0].(map[string]any)
	mobileSecurityWantKeysSubset(t, "state.leases[i]", leaseObj, []string{
		"id", "taskId", "title", "resources", "startedAt", "expiresAt",
		"expired", "overrun", "renews",
	})

	// calendar 投影键也恰好是白名单。
	calObj, _ := body["calendar"].(map[string]any)
	if calObj == nil {
		t.Fatalf("state.calendar 缺失")
	}
	mobileSecurityWantKeys(t, "state.calendar", calObj, []string{
		"now", "mode", "currentWeek", "termStart", "currentAway", "currentReserved",
		"calendar", "reserved", "calendarTruncated", "reservedTruncated",
	})

	// 原始 JSON 硬断言：敏感 sentinel 与内部字段名一个都不能出现。
	raw := stateRec.Body.String()
	forbidden := []string{
		// 字段名
		"settings", "notifyChannels", "devices", "notifyWechatURL", "lanToken", "lan-token",
		"registry", "protected", "debts", "signinWindows", "timetable", "policy",
		"holderPid", "reportToken", "processReport", "\"reason\"", "leaseId",
		// 敏感值 sentinel
		"secret-notify.example", "secret-muted-source", "secret-registry", "secret-protected",
		"secret-match", "secret-debt-holder", "secret-signin", "secret-task-reason",
		"secret-lease-id", "987654321",
	}
	for _, bad := range forbidden {
		if strings.Contains(raw, bad) {
			t.Fatalf("移动 state 泄露了非白名单内容 %q", bad)
		}
	}
	mobileSecurityNoSecret(t, "移动 state", raw, cookie.Value)

	// calendar 端点同样只读白名单。
	calRec := doMobileReq(t, s, mobileReqOpts{
		method: http.MethodGet, path: MobileCalendarPath, host: mobileTestHost,
		cookie: cookie, headers: mobileSecurityServeHeaders(mobileTestOrigin),
	})
	mobileSecurityWant(t, "读移动 calendar", calRec, http.StatusOK)
	calBody := decodeMobileBody(t, calRec)
	mobileSecurityWantKeys(t, "calendar 顶层", calBody, []string{
		"now", "mode", "currentWeek", "termStart", "currentAway", "currentReserved",
		"calendar", "reserved", "calendarTruncated", "reservedTruncated",
	})
	calRaw := calRec.Body.String()
	for _, bad := range []string{"pending", "leases", "settings", "notifyWechatURL", "devices", "secret-notify.example"} {
		if strings.Contains(calRaw, bad) {
			t.Fatalf("移动 calendar 不应包含 %q", bad)
		}
	}

	// 查询参数不扩大投影（带 include/full 也仍白名单）。
	queryRec := doMobileReq(t, s, mobileReqOpts{
		method: http.MethodGet, path: MobileStatePath + "?include=settings&full=1&admin=1",
		host: mobileTestHost, cookie: cookie, headers: mobileSecurityServeHeaders(mobileTestOrigin),
	})
	mobileSecurityWant(t, "带查询参数的 state", queryRec, http.StatusOK)
	if strings.Contains(queryRec.Body.String(), "settings") || strings.Contains(queryRec.Body.String(), "secret-notify.example") {
		t.Fatalf("查询参数不应扩大 state 投影")
	}
}

// TestMobileSecurityApproveOnlyPending 验证移动 approve 只对 pending 生效、非 pending
// 拒绝且无副作用，并写 mobile_approve 审计（actor=mobile、无凭证明文）。
func TestMobileSecurityApproveOnlyPending(t *testing.T) {
	s, clock := newMobileSecurityServer(t, nil)
	st := mobileSecuritySensitiveState(clock.now)
	if err := s.Store.Update(func(dst *core.State) error {
		*dst = *st
		return nil
	}); err != nil {
		t.Fatalf("写入测试状态失败：%v", err)
	}
	cookie := pairMobileSession(t, s)
	sess, ok := mobileSessionFor(t, s, cookie)
	if !ok {
		t.Fatalf("测试会话应有效")
	}
	serve := mobileSecurityServeHeaders(mobileTestOrigin)
	csrf := mobileApproveHeaders()

	// (a) 批准 pending：默认 TTL 60。
	rec := doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost, path: MobileApprovePath, host: mobileTestHost,
		cookie: cookie, headers: mobileSecurityMerge(serve, csrf),
		body: map[string]any{"taskId": "t-pending"},
	})
	mobileSecurityWant(t, "批准 pending", rec, http.StatusOK)
	approveBody := decodeMobileBody(t, rec)
	if approveBody["ok"] != true || approveBody["status"] != string(core.TaskApproved) {
		t.Fatalf("审批响应形状不对")
	}
	if approveBody["ttlMin"] != float64(mobileApproveDefaultTTLMin) {
		t.Fatalf("缺省 TTL 应为 %d", mobileApproveDefaultTTLMin)
	}
	mobileSecurityNoSecret(t, "审批响应", rec.Body.String(), cookie.Value)
	mobileSecurityNoCORS(t, "审批响应", rec)

	approved := findTaskByID(t, s, "t-pending")
	if approved == nil || approved.Status != core.TaskApproved || approved.ApprovalTTLMin != mobileApproveDefaultTTLMin {
		t.Fatalf("任务未被正确批准（状态/TTL）")
	}

	// mobile_approve 审计：actor=mobile，含 from→to/sessionId，无 token 明文。
	events := recentEventsByKind(t, s, KindMobileApprove)
	if len(events) != 1 {
		t.Fatalf("应写 1 条 mobile_approve")
	}
	ev := events[0]
	if ev.Actor != "mobile" {
		t.Fatalf("mobile_approve 的 actor 应为 mobile")
	}
	if ev.Fields["id"] != "t-pending" || ev.Fields["from"] != "pending" || ev.Fields["to"] != "approved" {
		t.Fatalf("mobile_approve detail 应含 id/from/to")
	}
	if ev.Fields["sessionId"] != sess.ID {
		t.Fatalf("mobile_approve detail 应记录会话 id")
	}
	if ev.Fields["ttlMin"] != float64(mobileApproveDefaultTTLMin) {
		t.Fatalf("mobile_approve detail ttlMin 不对")
	}
	mobileSecurityNoSecret(t, "mobile_approve 审计", mobileSecurityEventsDetailJSON(t, ev.Fields), cookie.Value)
	// 任务域事实同样 actor=mobile。
	taskEvents := recentEventsByKind(t, s, "task_approved")
	if len(taskEvents) != 1 || taskEvents[0].Actor != "mobile" {
		t.Fatalf("任务域应写 1 条 actor=mobile 的 task_approved")
	}

	// (b) 非 pending / 不存在一律拒绝，且没有第二条审计、没有状态副作用。
	rejects := []struct {
		name    string
		body    map[string]any
		want    int
		wantErr string
	}{
		{"已批准任务", map[string]any{"taskId": "t-approved"}, http.StatusConflict, "bad_state"},
		{"运行中任务", map[string]any{"taskId": "t-running"}, http.StatusConflict, "bad_state"},
		{"不存在的任务", map[string]any{"taskId": "no-such-task"}, http.StatusNotFound, "task_not_found"},
		{"已批准过的任务重复批准", map[string]any{"taskId": "t-pending"}, http.StatusConflict, "bad_state"},
		{"TTL 小于下限", map[string]any{"taskId": "t-pending2", "ttlMin": 4}, http.StatusBadRequest, "invalid_param"},
		{"TTL 大于上限", map[string]any{"taskId": "t-pending2", "ttlMin": 241}, http.StatusBadRequest, "invalid_param"},
		{"空 taskId", map[string]any{"taskId": ""}, http.StatusBadRequest, "invalid_param"},
		{"taskId 过长", map[string]any{"taskId": strings.Repeat("a", mobileMaxTaskIDLen+1)}, http.StatusBadRequest, "invalid_param"},
		{"未知字段", map[string]any{"taskId": "t-pending2", "approve": true}, http.StatusBadRequest, "invalid_param"},
	}
	for _, c := range rejects {
		rec := doMobileReq(t, s, mobileReqOpts{
			method: http.MethodPost, path: MobileApprovePath, host: mobileTestHost,
			cookie: cookie, headers: mobileSecurityMerge(serve, csrf), body: c.body,
		})
		mobileSecurityWantErr(t, c.name, rec, c.want, c.wantErr)
	}
	// 非法 JSON 体。
	badJSON := mobileSecurityRawReq(t, s, http.MethodPost, MobileApprovePath, mobileTestHost, cookie,
		mobileSecurityMerge(serve, csrf), "application/json", `{"taskId":`)
	mobileSecurityWantErr(t, "非法 JSON 体", badJSON, http.StatusBadRequest, "invalid_param")
	// trailing JSON 内容也拒绝。
	trailing := mobileSecurityRawReq(t, s, http.MethodPost, MobileApprovePath, mobileTestHost, cookie,
		mobileSecurityMerge(serve, csrf), "application/json", `{"taskId":"t-pending2"} {}`)
	mobileSecurityWantErr(t, "请求体含多余内容", trailing, http.StatusBadRequest, "invalid_param")

	// 失败请求没有任何副作用。
	if got := findTaskByID(t, s, "t-pending2"); got == nil || got.Status != core.TaskPending {
		t.Fatalf("失败审批不应改变 pending2 状态")
	}
	if got := findTaskByID(t, s, "t-running"); got == nil || got.Status != core.TaskRunning {
		t.Fatalf("失败审批不应改变 running 状态")
	}
	if got := recentEventsByKind(t, s, KindMobileApprove); len(got) != 1 {
		t.Fatalf("失败审批不应新增 mobile_approve（期望 1 条成功审计）")
	}

	// (c) 合法请求在多次失败后仍能成功（说明没有把会话/任务搞坏）。
	rec = doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost, path: MobileApprovePath, host: mobileTestHost,
		cookie: cookie, headers: mobileSecurityMerge(serve, csrf),
		body: map[string]any{"taskId": "t-pending2", "ttlMin": 5},
	})
	mobileSecurityWant(t, "多次失败后的合法审批", rec, http.StatusOK)
	if got := findTaskByID(t, s, "t-pending2"); got == nil || got.Status != core.TaskApproved || got.ApprovalTTLMin != 5 {
		t.Fatalf("合法审批应成功并记录 TTL=5")
	}
}

// ============================================================================
// 6) 移动凭证不能访问桌面端点 + 路径穿越
// ============================================================================

// TestMobileSecurityCannotReachDesktopEndpoints 验证移动会话只对 /api/mobile/* 有效：
// 经 Serve 打桌面端点一律 421；loopback 上移动 cookie 不改变桌面判定；路径穿越被拒。
func TestMobileSecurityCannotReachDesktopEndpoints(t *testing.T) {
	s, _ := newMobileFacadeServer(t)
	cookie := pairMobileSession(t, s)
	serve := mobileSecurityServeHeaders(mobileTestOrigin)
	csrf := mobileApproveHeaders()

	desktopEndpoints := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/api/settings", nil},
		{http.MethodPost, "/api/settings", map[string]any{}},
		{http.MethodGet, "/api/approval/grants", nil},
		{http.MethodPost, "/api/preempt/force-kill", map[string]any{"id": "t-pending"}},
		{http.MethodPost, "/api/approve", map[string]any{"id": "t-pending"}},
		{http.MethodGet, "/api/state", nil},
		{http.MethodGet, "/api/lan-info", nil},
		{http.MethodGet, "/api/notify/channels", nil},
	}

	// (a) 经 Serve（tailnet Host）：桌面侧 Host 白名单先挡掉，移动 cookie 完全不起作用。
	for _, ep := range desktopEndpoints {
		rec := doMobileReq(t, s, mobileReqOpts{
			method: ep.method, path: ep.path, host: mobileTestHost,
			cookie: cookie, headers: mobileSecurityMerge(serve, csrf), body: ep.body,
		})
		mobileSecurityWantErr(t, ep.method+" "+ep.path, rec, http.StatusMisdirectedRequest, "bad_host")
		// 拒绝响应只含错误码，不带任何业务数据/敏感 sentinel。
		mobileSecurityNoSecret(t, ep.method+" "+ep.path, rec.Body.String(),
			"secret-notify.example", "pending", "settings\":")
		mobileSecurityNoCORS(t, ep.method+" "+ep.path, rec)
	}
	// 被拒绝的审批/强杀没有副作用。
	if got := findTaskByID(t, s, "t-pending"); got == nil || got.Status != core.TaskPending {
		t.Fatalf("桌面端点被拒后任务不应被批准")
	}

	// (b) loopback Host（最坏情况：本机进程）：移动 cookie 不改变桌面判定 —— 带与不带
	//     cookie 的状态码/错误码必须完全一致（cookie 不是桌面授权）。
	for _, ep := range desktopEndpoints[:5] {
		withCookie := doMobileReq(t, s, mobileReqOpts{
			method: ep.method, path: ep.path, cookie: cookie, headers: csrf, body: ep.body,
		})
		withoutCookie := doMobileReq(t, s, mobileReqOpts{
			method: ep.method, path: ep.path, headers: csrf, body: ep.body,
		})
		if withCookie.Code != withoutCookie.Code || mobileSecurityErrorCode(withCookie) != mobileSecurityErrorCode(withoutCookie) {
			t.Fatalf("%s %s：移动 cookie 不应改变桌面端点判定", ep.method, ep.path)
		}
	}

	// (c) 路径穿越 1：/api/mobile/../settings 会被 ServeMux 规范化成 307 重定向，不是 200。
	traversal := doMobileReq(t, s, mobileReqOpts{
		method: http.MethodGet, path: "/api/mobile/../settings", host: mobileTestHost,
		cookie: cookie, headers: serve,
	})
	mobileSecurityWant(t, "穿越路径 /api/mobile/../settings", traversal, http.StatusTemporaryRedirect)
	loc := traversal.Header().Get("Location")
	if loc == "" || strings.HasPrefix(loc, "/api/mobile") {
		t.Fatalf("穿越路径应被规范化到移动 lane 之外的路径")
	}
	// 307 的 body 只是重定向页（含目标路径字样），不能含任何设置内容。
	mobileSecurityNoSecret(t, "穿越响应", traversal.Body.String(), "secret-notify.example", `"settings":`)
	// 跟随重定向：目标仍是桌面路径，经 Serve 必须 421（不能借重定向进桌面 handler）。
	followed := doMobileReq(t, s, mobileReqOpts{
		method: http.MethodGet, path: loc, host: mobileTestHost, cookie: cookie, headers: serve,
	})
	mobileSecurityWantErr(t, "跟随穿越重定向", followed, http.StatusMisdirectedRequest, "bad_host")
	mobileSecurityNoSecret(t, "跟随穿越重定向", followed.Body.String(), "secret-notify.example", "settings\":")

	// (d) 路径穿越 2：编码后的 %2e%2e → 404，不是 200，也不泄露设置。
	encoded := doMobileReq(t, s, mobileReqOpts{
		method: http.MethodGet, path: "/api/mobile/%2e%2e/settings", host: mobileTestHost,
		cookie: cookie, headers: serve,
	})
	mobileSecurityWant(t, "编码穿越 /api/mobile/%2e%2e/settings", encoded, http.StatusNotFound)
	if strings.Contains(encoded.Body.String(), "settings\":") {
		t.Fatalf("编码穿越不应泄露设置内容")
	}

	// (e) 路径穿越 3：POST /api/mobile/../api/approve 同样只得到规范化重定向，
	//     不会执行桌面审批；跟随目标仍被桌面 Host 闸门挡掉。
	postTraversal := doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost, path: "/api/mobile/../api/approve", host: mobileTestHost,
		cookie: cookie, headers: mobileSecurityMerge(serve, csrf),
		body: map[string]any{"id": "t-pending"},
	})
	mobileSecurityWant(t, "POST 穿越 /api/mobile/../api/approve", postTraversal, http.StatusTemporaryRedirect)
	postLoc := postTraversal.Header().Get("Location")
	if postLoc == "" || strings.HasPrefix(postLoc, "/api/mobile") {
		t.Fatalf("POST 穿越应被规范化到移动 lane 之外的路径")
	}
	followedPost := doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost, path: postLoc, host: mobileTestHost,
		cookie: cookie, headers: mobileSecurityMerge(serve, csrf),
		body: map[string]any{"id": "t-pending"},
	})
	mobileSecurityWantErr(t, "跟随 POST 穿越重定向", followedPost, http.StatusMisdirectedRequest, "bad_host")

	// (f) 路径穿越 4：无会话时移动 lane 先 401（未认证请求不能借 307 枚举桌面路径）。
	noSessionTraversal := doMobileReq(t, s, mobileReqOpts{
		method: http.MethodGet, path: "/api/mobile/../settings", host: mobileTestHost, headers: serve,
	})
	mobileSecurityWantErr(t, "无会话穿越请求", noSessionTraversal, http.StatusUnauthorized, "unauthorized")

	// (g) 未注册的移动路径：未认证 401（不可枚举），已认证 404（没有隐藏入口）。
	unknownNoAuth := doMobileReq(t, s, mobileReqOpts{
		method: http.MethodGet, path: "/api/mobile/__admin__", host: mobileTestHost, headers: serve,
	})
	mobileSecurityWantErr(t, "未认证访问未注册移动路径", unknownNoAuth, http.StatusUnauthorized, "unauthorized")
	unknownAuthed := doMobileReq(t, s, mobileReqOpts{
		method: http.MethodGet, path: "/api/mobile/__admin__", host: mobileTestHost,
		cookie: cookie, headers: serve,
	})
	mobileSecurityWant(t, "已认证访问未注册移动路径", unknownAuthed, http.StatusNotFound)

	// 全程没有副作用。
	if got := findTaskByID(t, s, "t-pending"); got == nil || got.Status != core.TaskPending {
		t.Fatalf("所有桌面端点/穿越尝试都不应改变任务状态")
	}
}

// ============================================================================
// 7) 桌面 /api/approve 语义未变；移动 approve 不能借用它
// ============================================================================

// TestMobileSecurityDesktopApproveUnchanged 验证桌面审批契约没被移动端改动带偏：
//   - /api/approve 仍要求桌面身份链（回环 + 桌面标记 + capability），readwrite 档也不放宽；
//   - 有效移动 cookie 不是桌面授权，不能让 /api/approve 生效；
//   - 仍只批 pending、重复批准 409、TTL 越界 400；
//   - 桌面审批只写 task_approved(actor=desktop)，不写 mobile_approve。
func TestMobileSecurityDesktopApproveUnchanged(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.Local)
	st := freeState()
	// readwrite 档：排除「readonly 挡写」的干扰，直接验证 capability 语义没变。
	st.Settings.AIAccessMode = "readwrite"
	st.Tasks = []core.Task{
		{
			ID: "t-pending", Title: "待批准", Kind: "gpu", Status: core.TaskPending,
			Resources: map[string]int{"gpu": 1}, DurationMin: 10, CreatedAt: core.TimeOf(now),
		},
		{
			ID: "t-pending2", Title: "另一个待批准", Kind: "cpu", Status: core.TaskPending,
			Resources: map[string]int{"cpu": 1}, DurationMin: 5, CreatedAt: core.TimeOf(now),
		},
		{
			ID: "t-approved", Title: "已批准", Kind: "cpu", Status: core.TaskApproved,
			Resources: map[string]int{"cpu": 1}, CreatedAt: core.TimeOf(now),
		},
	}
	s, _ := newMobileSecurityServer(t, st)
	cookie := pairMobileSession(t, s)
	desktopHeaders := mobileDesktopHeaders(s)

	// (a) 无桌面标记：403 desktop_capability_required（即使 readwrite 档）。
	rec := doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost, path: "/api/approve", body: map[string]any{"id": "t-pending"},
	})
	mobileSecurityWantErr(t, "无桌面标记调用 /api/approve", rec, http.StatusForbidden, apibase.DesktopCapabilityRequiredError)

	// (b) 只有桌面标记、没有 capability。
	rec = doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost, path: "/api/approve",
		headers: map[string]string{apibase.HeaderClient: apibase.ClientDesktop},
		body:    map[string]any{"id": "t-pending"},
	})
	mobileSecurityWantErr(t, "桌面标记缺 capability", rec, http.StatusForbidden, apibase.DesktopCapabilityRequiredError)

	// (c) 错误 capability。
	rec = doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost, path: "/api/approve",
		headers: map[string]string{
			apibase.HeaderClient:     apibase.ClientDesktop,
			apibase.HeaderDesktopCap: strings.Repeat("ab", 32),
		},
		body: map[string]any{"id": "t-pending"},
	})
	mobileSecurityWantErr(t, "错误 capability", rec, http.StatusForbidden, apibase.DesktopCapabilityRequiredError)

	// (d) 移动会话（有效 cookie + X-Arbiter-Mobile）不是桌面授权：仍然 403，任务不变。
	rec = doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost, path: "/api/approve", cookie: cookie,
		headers: map[string]string{HeaderMobileClient: MobileClientValue},
		body:    map[string]any{"id": "t-pending"},
	})
	mobileSecurityWantErr(t, "移动会话直接调桌面 /api/approve", rec, http.StatusForbidden, apibase.DesktopCapabilityRequiredError)
	if got := findTaskByID(t, s, "t-pending"); got == nil || got.Status != core.TaskPending {
		t.Fatalf("移动会话不应借 /api/approve 批准任务")
	}
	if got := recentEventsByKind(t, s, KindMobileApprove); len(got) != 0 {
		t.Fatalf("桌面端点拒绝不应写 mobile_approve")
	}

	// (e) 桌面身份链齐全：200 生效，actor=desktop，且不写 mobile_approve（两套审计不混）。
	rec = doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost, path: "/api/approve", headers: desktopHeaders,
		body: map[string]any{"id": "t-pending", "ttlMin": 5},
	})
	mobileSecurityWant(t, "桌面 capability 审批", rec, http.StatusOK)
	if got := findTaskByID(t, s, "t-pending"); got == nil || got.Status != core.TaskApproved || got.ApprovalTTLMin != 5 {
		t.Fatalf("桌面审批应生效并记录 TTL=5")
	}
	taskEvents := recentEventsByKind(t, s, "task_approved")
	if len(taskEvents) != 1 || taskEvents[0].Actor != "desktop" {
		t.Fatalf("桌面审批应写 1 条 actor=desktop 的 task_approved")
	}
	if got := recentEventsByKind(t, s, KindMobileApprove); len(got) != 0 {
		t.Fatalf("桌面审批不应写 mobile_approve")
	}

	// (f) 语义不变：只批 pending，重复批准/批准已批准任务都 409。
	rec = doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost, path: "/api/approve", headers: desktopHeaders,
		body: map[string]any{"id": "t-pending"},
	})
	mobileSecurityWantErr(t, "桌面重复批准", rec, http.StatusConflict, "bad_state")
	rec = doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost, path: "/api/approve", headers: desktopHeaders,
		body: map[string]any{"id": "t-approved"},
	})
	mobileSecurityWantErr(t, "桌面批准非 pending", rec, http.StatusConflict, "bad_state")

	// (g) TTL 越界语义不变：400，且不改变 pending2。
	rec = doMobileReq(t, s, mobileReqOpts{
		method: http.MethodPost, path: "/api/approve", headers: desktopHeaders,
		body: map[string]any{"id": "t-pending2", "ttlMin": 3},
	})
	mobileSecurityWantErr(t, "桌面 TTL 越界", rec, http.StatusBadRequest, "invalid_param")
	if got := findTaskByID(t, s, "t-pending2"); got == nil || got.Status != core.TaskPending {
		t.Fatalf("失败的桌面审批不应改变任务状态")
	}
}
