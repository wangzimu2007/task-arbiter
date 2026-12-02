package apibase

import (
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// passedHandler 是测试用的末端 handler：只要请求被放行就 200 {"passed":true}。
//
// 中间件不关心路径/业务，所以这里不用真路由表；真实路由由 internal/api 的
// routes_test/settings 测试覆盖（那边验的是路由确实挂上了中间件）。
var passedHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	WriteJSON(w, http.StatusOK, map[string]any{"passed": true})
})

// newAccessServer 建一个带临时数据目录的 Server。
//
// DataDir 指到 t.TempDir()：令牌文件必须落在临时目录，别写进仓库或用户数据目录。
func newAccessServer(t *testing.T, settings core.Settings) *Server {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatalf("打开测试库失败：%v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Save(&core.State{
		SchemaVersion: store.SchemaVersion,
		Resources:     map[string]core.Resource{},
		Settings:      settings,
	}); err != nil {
		t.Fatalf("写入测试设置失败：%v", err)
	}
	return &Server{
		Store:   db,
		DataDir: dir,
		Now:     time.Now,
		// Host 校验里 localhost 要看服务端口：固定 8787 让用例可断言。
		ListenAddr: "127.0.0.1:8787",
		// T22 身份层：httptest 没有真实 TCP 连接，进程身份反查必然失败。测试统一跳过
		// 「进程身份」这一层（cap 仍然必须正确）；身份层本身有注入式专项测试。
		AllowUnverifiedDesktop: true,
	}
}

// doAccess 经 AccessMiddleware 发一次请求（Host 用 127.0.0.1:8787）。
func doAccess(s *Server, method, path, remoteAddr string, headers map[string]string) *httptest.ResponseRecorder {
	return doAccessHost(s, method, path, remoteAddr, "127.0.0.1:8787", headers)
}

// desktopHeadersFor 返回「本机桌面端标记 + 正确 capability」的请求头。
//
// T22 加固第二轮复审 A：中间件对**所有**带桌面端标记的请求都要求 capability，
// 所以「桌面端豁免访问模式」的用例必须同时给标记与 capability。
func desktopHeadersFor(s *Server) map[string]string {
	return map[string]string{
		HeaderClient:     ClientDesktop,
		HeaderDesktopCap: s.DesktopCapability(),
	}
}

// doAccessHost 同 doAccess，但可指定 Host 头（Host/Origin 校验用例用）。
func doAccessHost(s *Server, method, path, remoteAddr, host string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req.RemoteAddr = remoteAddr
	req.Host = host
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.AccessMiddleware(passedHandler).ServeHTTP(rec, req)
	return rec
}

// errorCode 读 {"error":"..."} 里的错误码。
func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应不是 JSON：%q", rec.Body.String())
	}
	code, _ := body["error"].(string)
	return code
}

// TestAccessLoopbackNeedsNoToken：默认设置下本机请求一律放行、不要令牌。
//
// 这是硬约束"默认配置不向本机要令牌"的核心：生产服务只绑 127.0.0.1，
// 本机调用（wrap-task/桌面壳/脚本）不能因为加了访问控制而开始要求令牌。
// 注意默认 AI 访问模式是 readonly：本机 GET 与调度脚本白名单的 POST 放行，
// 但 /api/approve 这类写请求会被 read_only 拦（那是访问模式，不是令牌）。
func TestAccessLoopbackNeedsNoToken(t *testing.T) {
	s := newAccessServer(t, core.Settings{}) // 默认：LANAccess=false、AIAccessMode=""
	for _, remote := range []string{"127.0.0.1:1234", "127.0.0.5:5000", "[::1]:8080", "::1"} {
		if rec := doAccess(s, http.MethodGet, "/api/tasks", remote, nil); rec.Code != http.StatusOK {
			t.Fatalf("本机 %s 读请求不该被拦：%d %s", remote, rec.Code, rec.Body.String())
		}
		if rec := doAccess(s, http.MethodPost, "/api/tasks", remote, nil); rec.Code != http.StatusOK {
			t.Fatalf("本机 %s 调度白名单写请求不该被拦：%d %s", remote, rec.Code, rec.Body.String())
		}
	}

	// 显式 readwrite：连 /api/approve 也不需要令牌
	s = newAccessServer(t, core.Settings{AIAccessMode: AccessModeReadWrite})
	for _, remote := range []string{"127.0.0.1:1234", "[::1]:8080"} {
		if rec := doAccess(s, http.MethodPost, "/api/approve", remote, nil); rec.Code != http.StatusOK {
			t.Fatalf("readwrite 下本机 %s 写请求不该被拦：%d %s", remote, rec.Code, rec.Body.String())
		}
	}
}

// TestAccessLANRequiresToken：非本机请求必须带正确令牌。
func TestAccessLANRequiresToken(t *testing.T) {
	s := newAccessServer(t, core.Settings{})

	// 1) 没有令牌 → 403 unauthorized
	rec := doAccess(s, http.MethodGet, "/api/tasks", "192.168.1.50:5000", nil)
	if rec.Code != http.StatusForbidden || errorCode(t, rec) != "unauthorized" {
		t.Fatalf("非本机无令牌应 403 unauthorized：%d %s", rec.Code, rec.Body.String())
	}

	// 2) 错误令牌 → 403
	rec = doAccess(s, http.MethodGet, "/api/tasks", "192.168.1.50:5000",
		map[string]string{HeaderLANToken: "deadbeef"})
	if rec.Code != http.StatusForbidden || errorCode(t, rec) != "unauthorized" {
		t.Fatalf("错误令牌应 403 unauthorized：%d %s", rec.Code, rec.Body.String())
	}

	// 3) 正确令牌 → 放行
	rec = doAccess(s, http.MethodGet, "/api/tasks", "192.168.1.50:5000",
		map[string]string{HeaderLANToken: s.LANToken()})
	if rec.Code != http.StatusOK {
		t.Fatalf("正确令牌应放行：%d %s", rec.Code, rec.Body.String())
	}
}

// TestReadOnlyMode：readonly 放行读 + 调度脚本白名单，其余写请求 403 read_only。
func TestReadOnlyMode(t *testing.T) {
	s := newAccessServer(t, core.Settings{AIAccessMode: AccessModeReadOnly})

	allow := []struct{ method, path string }{
		{http.MethodGet, "/api/tasks"},
		{http.MethodHead, "/api/tasks"},
		{http.MethodGet, "/api/state"},
		{http.MethodPost, "/api/tasks"},        // 调度脚本建任务
		{http.MethodPost, "/api/tasks/delete"}, // 调度脚本删任务
		{http.MethodGet, "/api/yield"},         // wrap-task 用 GET 让路
		{http.MethodPost, "/api/yield"},
		{http.MethodPost, "/api/acquire"}, // 租约不算数据写
		{http.MethodPost, "/api/release"},
		{http.MethodPost, "/api/renew"},
	}
	for _, c := range allow {
		if rec := doAccess(s, c.method, c.path, "127.0.0.1:1234", nil); rec.Code != http.StatusOK {
			t.Fatalf("readonly 下 %s %s 应放行：%d %s", c.method, c.path, rec.Code, rec.Body.String())
		}
	}

	deny := []struct{ method, path string }{
		{http.MethodPost, "/api/approve"},
		{http.MethodPost, "/api/settings"},
		{http.MethodPost, "/api/calendar"},
		{http.MethodPost, "/api/reserved"},
		{http.MethodPost, "/api/registry"},
		{http.MethodPost, "/api/lan-token/rotate"},
		{http.MethodDelete, "/api/tasks/delete"},
		// T22：进程树上报只能看到服务端自己枚举的进程树（rootPid 是服务端枚举的
		// 起点），允许 readonly 的本机代理调用等于让它把任意进程树挂到租约上，
		// 强杀随后可能据此误杀无关进程 —— 必须显式切 readwrite 或用桌面端。
		{http.MethodPost, "/api/processes"},
		// T22：强制终止是 P-1 的人工破坏性操作，只允许桌面端，调度脚本不能自己杀进程。
		{http.MethodPost, "/api/preempt/force-kill"},
	}
	for _, c := range deny {
		rec := doAccess(s, c.method, c.path, "127.0.0.1:1234", nil)
		if rec.Code != http.StatusForbidden || errorCode(t, rec) != "read_only" {
			t.Fatalf("readonly 下 %s %s 应 403 read_only：%d %s", c.method, c.path, rec.Code, rec.Body.String())
		}
	}

	// 桌面端豁免：同一批写请求带桌面头就放行（不能把用户自己的界面锁死）。
	rec := doAccess(s, http.MethodPost, "/api/approve", "127.0.0.1:1234",
		desktopHeadersFor(s))
	if rec.Code != http.StatusOK {
		t.Fatalf("桌面端写请求应豁免 readonly：%d %s", rec.Code, rec.Body.String())
	}
}

// TestReadWriteModeAllowsAll：显式 readwrite 下所有写接口都放行。
func TestReadWriteModeAllowsAll(t *testing.T) {
	s := newAccessServer(t, core.Settings{AIAccessMode: AccessModeReadWrite})
	for _, path := range []string{"/api/approve", "/api/settings", "/api/calendar", "/api/registry", "/api/lan-token/rotate"} {
		if rec := doAccess(s, http.MethodPost, path, "127.0.0.1:1234", nil); rec.Code != http.StatusOK {
			t.Fatalf("readwrite 下 POST %s 应放行：%d %s", path, rec.Code, rec.Body.String())
		}
	}
}

// TestOffMode：off 只留 /api/health，桌面端豁免。
func TestOffMode(t *testing.T) {
	s := newAccessServer(t, core.Settings{AIAccessMode: AccessModeOff})

	// 非桌面请求：连读都被拒
	rec := doAccess(s, http.MethodGet, "/api/tasks", "127.0.0.1:1234", nil)
	if rec.Code != http.StatusForbidden || errorCode(t, rec) != "access_off" {
		t.Fatalf("off 下 GET /api/tasks 应 403 access_off：%d %s", rec.Code, rec.Body.String())
	}
	if rec := doAccess(s, http.MethodPost, "/api/approve", "127.0.0.1:1234", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("off 下写请求应 403：%d", rec.Code)
	}

	// 探活必须留着：桌面端发现端口、脚本判断服务是否活着都靠它。
	for _, m := range []string{http.MethodGet, http.MethodHead} {
		if rec := doAccess(s, m, "/api/health", "127.0.0.1:1234", nil); rec.Code != http.StatusOK {
			t.Fatalf("off 下 %s /api/health 应放行：%d %s", m, rec.Code, rec.Body.String())
		}
	}

	// 桌面端豁免
	rec = doAccess(s, http.MethodGet, "/api/tasks", "127.0.0.1:1234",
		desktopHeadersFor(s))
	if rec.Code != http.StatusOK {
		t.Fatalf("桌面端 GET 应豁免 off：%d %s", rec.Code, rec.Body.String())
	}
	rec = doAccess(s, http.MethodPost, "/api/approve", "127.0.0.1:1234",
		desktopHeadersFor(s))
	if rec.Code != http.StatusOK {
		t.Fatalf("桌面端 POST 应豁免 off：%d %s", rec.Code, rec.Body.String())
	}
}

// TestLANInfo：/api/lan-info 仅本机可读；T36 起响应**不含令牌明文**，只给 configured。
func TestLANInfo(t *testing.T) {
	s := newAccessServer(t, core.Settings{})

	// 本机 GET → 200：没有 token 字段、configured=false（惰性生成：只读查询不落盘）
	localReq := httptest.NewRequest(http.MethodGet, "/api/lan-info", nil)
	localReq.RemoteAddr = "127.0.0.1:1234"
	localReq.Host = "127.0.0.1:8787"
	rec := httptest.NewRecorder()
	s.ServeLANInfo(rec, localReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("本机 /api/lan-info 应 200：%d %s", rec.Code, rec.Body.String())
	}
	var raw map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("响应解析失败：%v", err)
	}
	if _, has := raw["token"]; has {
		t.Fatalf("T36 起 /api/lan-info 不得返回令牌明文：%v", raw)
	}
	if raw["configured"] != false {
		t.Fatalf("未生成令牌时 configured 应为 false：%v", raw)
	}
	if raw["lanAccess"] != false || raw["lanPort"] != float64(0) {
		t.Fatalf("默认设置应 lanAccess=false / lanPort=0：%v", raw)
	}
	if urls, ok := raw["urls"].([]any); !ok || len(urls) != 0 {
		t.Fatalf("默认设置 urls 应是空数组：%v", raw["urls"])
	}
	if _, err := os.Stat(s.LANTokenPath()); !os.IsNotExist(err) {
		t.Fatalf("只读 /api/lan-info 不应触发生成令牌文件：%v", err)
	}

	// 令牌生成后：configured=true，但仍然不回传值
	tok := s.LANToken()
	rec = httptest.NewRecorder()
	s.ServeLANInfo(rec, localReq)
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("响应解析失败：%v", err)
	}
	if raw["configured"] != true {
		t.Fatalf("令牌已生成时 configured 应为 true：%v", raw)
	}
	if _, has := raw["token"]; has {
		t.Fatalf("已生成令牌也不得回传明文：%v", raw)
	}

	// 非本机 → 403（即使带对了令牌：本机专属信息不在局域网里广播）
	remoteReq := httptest.NewRequest(http.MethodGet, "/api/lan-info", nil)
	remoteReq.RemoteAddr = "192.168.1.50:5000"
	remoteReq.Host = "127.0.0.1:8787"
	remoteReq.Header.Set(HeaderLANToken, tok)
	rec = httptest.NewRecorder()
	s.ServeLANInfo(rec, remoteReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("非本机 /api/lan-info 应 403：%d %s", rec.Code, rec.Body.String())
	}

	// 非 GET → 405
	postReq := httptest.NewRequest(http.MethodPost, "/api/lan-info", nil)
	postReq.RemoteAddr = "127.0.0.1:1234"
	postReq.Host = "127.0.0.1:8787"
	rec = httptest.NewRecorder()
	s.ServeLANInfo(rec, postReq)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/lan-info 应 405：%d", rec.Code)
	}
}

// TestLANTokenReveal：POST /api/lan-token/reveal 本机 + confirm=true 才返回令牌；
// 其它来源/方法/未确认一律拒绝（这是「刻意回读」，不是默认行为）。
func TestLANTokenReveal(t *testing.T) {
	s := newAccessServer(t, core.Settings{})
	want := s.LANToken() // 先拿到预期的令牌值（同时也确保已生成）

	// 本机 + confirm=true → 200 + 合法令牌
	req := httptest.NewRequest(http.MethodPost, "/api/lan-token/reveal",
		strings.NewReader(`{"confirm":true}`))
	req.RemoteAddr = "127.0.0.1:1234"
	req.Host = "127.0.0.1:8787"
	rec := httptest.NewRecorder()
	s.ServeLANTokenReveal(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("本机 reveal 应 200：%d %s", rec.Code, rec.Body.String())
	}
	var body struct {
		OK    bool   `json:"ok"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("reveal 响应不是 JSON：%q", rec.Body.String())
	}
	if !body.OK || !isLANToken(body.Token) || body.Token != want {
		t.Fatalf("reveal 应返回当前令牌：%+v want=%q", body, want)
	}

	// 未带 confirm（或 confirm=false）→ 400；不回读令牌
	for _, b := range []string{``, `{}`, `{"confirm":false}`} {
		req := httptest.NewRequest(http.MethodPost, "/api/lan-token/reveal", strings.NewReader(b))
		req.RemoteAddr = "127.0.0.1:1234"
		req.Host = "127.0.0.1:8787"
		rec := httptest.NewRecorder()
		s.ServeLANTokenReveal(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("confirm 缺失时应 400（body=%q）：%d %s", b, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), want) {
			t.Fatalf("拒绝响应不得带出令牌：%s", rec.Body.String())
		}
	}

	// 非本机 → 403（即使 body 带 confirm）
	remoteReq := httptest.NewRequest(http.MethodPost, "/api/lan-token/reveal",
		strings.NewReader(`{"confirm":true}`))
	remoteReq.RemoteAddr = "192.168.1.50:5000"
	remoteReq.Host = "127.0.0.1:8787"
	rec = httptest.NewRecorder()
	s.ServeLANTokenReveal(rec, remoteReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("非本机 reveal 应 403：%d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), want) {
		t.Fatalf("403 响应不得带出令牌：%s", rec.Body.String())
	}

	// 非 POST → 405（避免被图片标签/预取触发）
	getReq := httptest.NewRequest(http.MethodGet, "/api/lan-token/reveal", nil)
	getReq.RemoteAddr = "127.0.0.1:1234"
	getReq.Host = "127.0.0.1:8787"
	rec = httptest.NewRecorder()
	s.ServeLANTokenReveal(rec, getReq)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET reveal 应 405：%d", rec.Code)
	}
}

// TestLANInfoWithLANEnabled：开了局域网时 urls 拼私网地址，端口跟随设置/请求端口。
func TestLANInfoWithLANEnabled(t *testing.T) {
	s := newAccessServer(t, core.Settings{LANAccess: true, LANPort: 18787})
	req := httptest.NewRequest(http.MethodGet, "/api/lan-info", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Host = "127.0.0.1:8787"
	rec := httptest.NewRecorder()
	s.ServeLANInfo(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("应 200：%d %s", rec.Code, rec.Body.String())
	}
	var body struct {
		LANAccess bool     `json:"lanAccess"`
		LANPort   int      `json:"lanPort"`
		Token     string   `json:"token"`
		URLs      []string `json:"urls"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应解析失败：%v", err)
	}
	if !body.LANAccess || body.LANPort != 18787 {
		t.Fatalf("应回显 lanAccess=true / lanPort=18787：%+v", body)
	}
	// 本机可能没有私网 IPv4（CI/断网），有就校验形状，没有就只要求是空数组而不是 null。
	if len(body.URLs) > 1 {
		t.Fatalf("只取一个私网地址即可，实际：%v", body.URLs)
	}
	if len(body.URLs) == 1 {
		if got, want := body.URLs[0], "http://"; len(got) <= len(want) || got[:len(want)] != want {
			t.Fatalf("url 形状不对：%q", got)
		}
		if body.URLs[0][len(body.URLs[0])-6:] != ":18787" {
			t.Fatalf("url 端口应跟随 lanPort：%q", body.URLs[0])
		}
	}
}

// TestLANTokenPersisted：令牌落盘 0600、长度正确，且同一进程内复用同一份。
func TestLANTokenPersisted(t *testing.T) {
	s := newAccessServer(t, core.Settings{})

	tok1 := s.LANToken()
	tok2 := s.LANToken()
	if tok1 != tok2 {
		t.Fatalf("同一进程内令牌应复用：%q != %q", tok1, tok2)
	}
	if n, err := hex.DecodeString(tok1); err != nil || len(n) != 32 {
		t.Fatalf("令牌应是 32 字节 hex：%q err=%v", tok1, err)
	}
	path := filepath.Join(s.DataDir, lanTokenFileName)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("令牌文件应已落盘 %s：%v", path, err)
	}
	if got := strings.TrimSpace(string(raw)); got != tok1 {
		t.Fatalf("文件内容应等于令牌：%q != %q", got, tok1)
	}

	// 换一个 Server 实例（模拟重启）：应读到同一份令牌，而不是重新生成。
	s2 := &Server{Store: s.Store, DataDir: s.DataDir}
	if tok3 := s2.LANToken(); tok3 != tok1 {
		t.Fatalf("重启后应沿用已落盘令牌：%q != %q", tok3, tok1)
	}
}

// ---------- Host / Origin 校验（防浏览器、DNS rebinding） ----------

// TestHostValidation：伪 Host → 421 bad_host；回环字面量放行；localhost 要看服务端口。
func TestHostValidation(t *testing.T) {
	s := newAccessServer(t, core.Settings{})

	// 恶意域名 / 通配地址 / 公网 IP 一律 421（DNS rebinding 的典型形态）。
	bad := []string{
		"evil.com", "evil.com:8787", "example.com", "attacker.test:8787",
		"0.0.0.0:8787", "8.8.8.8:8787", ":8787", "",
	}
	for _, host := range bad {
		rec := doAccessHost(s, http.MethodGet, "/api/tasks", "127.0.0.1:1234", host, nil)
		if rec.Code != http.StatusMisdirectedRequest || errorCode(t, rec) != "bad_host" {
			t.Fatalf("Host=%q 应 421 bad_host：%d %s", host, rec.Code, rec.Body.String())
		}
	}

	// 回环字面量放行（含端口/无端口写法）。
	for _, host := range []string{"127.0.0.1", "127.0.0.1:8787", "[::1]", "[::1]:8787"} {
		if rec := doAccessHost(s, http.MethodGet, "/api/tasks", "127.0.0.1:1234", host, nil); rec.Code != http.StatusOK {
			t.Fatalf("Host=%q 应放行：%d %s", host, rec.Code, rec.Body.String())
		}
	}

	// localhost：仅当端口等于服务端口（8787）时放行。
	if rec := doAccessHost(s, http.MethodGet, "/api/tasks", "127.0.0.1:1234", "localhost:8787", nil); rec.Code != http.StatusOK {
		t.Fatalf("localhost:8787 应放行：%d %s", rec.Code, rec.Body.String())
	}
	if rec := doAccessHost(s, http.MethodGet, "/api/tasks", "127.0.0.1:1234", "localhost:9999", nil); rec.Code != http.StatusMisdirectedRequest {
		t.Fatalf("localhost:9999（不是服务端口）应 421：%d %s", rec.Code, rec.Body.String())
	}
}

// TestHostValidationLANAccess：lanAccess=true 时本机私网 IPv4 放行，其它仍拒绝。
func TestHostValidationLANAccess(t *testing.T) {
	old := localPrivateIPv4Addrs
	localPrivateIPv4Addrs = func() map[string]bool { return map[string]bool{"192.168.1.44": true} }
	t.Cleanup(func() { localPrivateIPv4Addrs = old })

	s := newAccessServer(t, core.Settings{LANAccess: true})
	// 局域网客户端按本机私网 IP 访问：放行（令牌由后面一层管，这里只测 Host）
	if rec := doAccessHost(s, http.MethodGet, "/api/health", "192.168.1.23:5555", "192.168.1.44:8787", nil); rec.Code != http.StatusOK {
		t.Fatalf("lanAccess 下私网 IP Host 应放行：%d %s", rec.Code, rec.Body.String())
	}

	for _, host := range []string{"8.8.8.8:8787", "192.168.1.99:8787", "evil.com:8787"} {
		rec := doAccessHost(s, http.MethodGet, "/api/health", "192.168.1.23:5555", host, nil)
		if rec.Code != http.StatusMisdirectedRequest || errorCode(t, rec) != "bad_host" {
			t.Fatalf("lanAccess 下 Host=%q 仍应 421：%d %s", host, rec.Code, rec.Body.String())
		}
	}

	// lanAccess=false：同一私网 IP 也要拒（服务只绑回环，IP 访问不该成立）
	s2 := newAccessServer(t, core.Settings{})
	if rec := doAccessHost(s2, http.MethodGet, "/api/tasks", "127.0.0.1:1234", "192.168.1.44:8787", nil); rec.Code != http.StatusMisdirectedRequest {
		t.Fatalf("lanAccess=false 时私网 IP Host 应 421：%d %s", rec.Code, rec.Body.String())
	}
}

// TestOriginValidation：带 Origin 就必须与 http://<Host> 完全同源，否则 403 bad_origin。
func TestOriginValidation(t *testing.T) {
	// readwrite 避免 read_only 干扰：这里测的是 Origin 层。
	s := newAccessServer(t, core.Settings{AIAccessMode: AccessModeReadWrite})

	// 同源放行（浏览器里服务自己的页面调自己的 API）
	rec := doAccess(s, http.MethodPost, "/api/approve", "127.0.0.1:1234",
		map[string]string{"Origin": "http://127.0.0.1:8787"})
	if rec.Code != http.StatusOK {
		t.Fatalf("同源 Origin 应放行：%d %s", rec.Code, rec.Body.String())
	}

	// 异源 / 协议不符 / null → 403 bad_origin
	bad := []string{
		"http://evil.com",
		"http://127.0.0.1:9999",
		"https://127.0.0.1:8787",
		"null",
		"file:///c:/evil.html",
	}
	for _, origin := range bad {
		rec := doAccess(s, http.MethodPost, "/api/approve", "127.0.0.1:1234",
			map[string]string{"Origin": origin})
		if rec.Code != http.StatusForbidden || errorCode(t, rec) != "bad_origin" {
			t.Fatalf("Origin=%q 应 403 bad_origin：%d %s", origin, rec.Code, rec.Body.String())
		}
	}

	// 不带 Origin 的请求照旧放行（curl/脚本/桌面端）
	if rec := doAccess(s, http.MethodGet, "/api/tasks", "127.0.0.1:1234", nil); rec.Code != http.StatusOK {
		t.Fatalf("无 Origin 应放行：%d %s", rec.Code, rec.Body.String())
	}

	// /api/health 也走 Host/Origin 校验（一致性），但不要求令牌
	rec = doAccessHost(s, http.MethodGet, "/api/health", "127.0.0.1:1234", "evil.com", nil)
	if rec.Code != http.StatusMisdirectedRequest || errorCode(t, rec) != "bad_host" {
		t.Fatalf("health 的坏 Host 应 421：%d %s", rec.Code, rec.Body.String())
	}
	rec = doAccess(s, http.MethodGet, "/api/health", "127.0.0.1:1234",
		map[string]string{"Origin": "http://evil.com"})
	if rec.Code != http.StatusForbidden || errorCode(t, rec) != "bad_origin" {
		t.Fatalf("health 的异源 Origin 应 403：%d %s", rec.Code, rec.Body.String())
	}
}

// ---------- 严格模式（本机也要令牌） ----------

// TestStrictModeRequiresTokenForLoopback：开严格模式后本机请求也要令牌，health 仍豁免。
func TestStrictModeRequiresTokenForLoopback(t *testing.T) {
	s := newAccessServer(t, core.Settings{LocalAuthRequired: true})
	token := s.LANToken()

	// 本机无令牌 → 403 unauthorized
	rec := doAccess(s, http.MethodGet, "/api/tasks", "127.0.0.1:1234", nil)
	if rec.Code != http.StatusForbidden || errorCode(t, rec) != "unauthorized" {
		t.Fatalf("严格模式本机无令牌应 403 unauthorized：%d %s", rec.Code, rec.Body.String())
	}

	// 本机错误令牌 → 403
	rec = doAccess(s, http.MethodGet, "/api/tasks", "127.0.0.1:1234",
		map[string]string{HeaderLANToken: "deadbeef"})
	if rec.Code != http.StatusForbidden || errorCode(t, rec) != "unauthorized" {
		t.Fatalf("严格模式错误令牌应 403：%d %s", rec.Code, rec.Body.String())
	}

	// 本机正确令牌 → 放行（readonly 下读请求本就连通）
	rec = doAccess(s, http.MethodGet, "/api/tasks", "127.0.0.1:1234",
		map[string]string{HeaderLANToken: token})
	if rec.Code != http.StatusOK {
		t.Fatalf("严格模式本机带令牌应放行：%d %s", rec.Code, rec.Body.String())
	}

	// /api/health 仍豁免令牌（桌面端发现端口/脚本判活要用）
	for _, m := range []string{http.MethodGet, http.MethodHead} {
		if rec := doAccess(s, m, "/api/health", "127.0.0.1:1234", nil); rec.Code != http.StatusOK {
			t.Fatalf("严格模式下 %s /api/health 应放行：%d %s", m, rec.Code, rec.Body.String())
		}
	}

	// 关掉严格模式：本机无令牌恢复放行
	s2 := newAccessServer(t, core.Settings{LocalAuthRequired: false})
	if rec := doAccess(s2, http.MethodGet, "/api/tasks", "127.0.0.1:1234", nil); rec.Code != http.StatusOK {
		t.Fatalf("关闭严格模式后本机无令牌应放行：%d %s", rec.Code, rec.Body.String())
	}

	// 非本机在严格模式下照旧要令牌（本来就要求）
	rec = doAccess(s, http.MethodGet, "/api/tasks", "192.168.1.50:5000",
		map[string]string{HeaderLANToken: token})
	if rec.Code != http.StatusOK {
		t.Fatalf("严格模式非本机带令牌应放行：%d %s", rec.Code, rec.Body.String())
	}
}

// ---------- 令牌轮换 ----------

// TestRotateLANToken：轮换后旧令牌立即失效、新令牌可用、文件与 ProgramData 副本同步。
func TestRotateLANToken(t *testing.T) {
	// 独立 PROGRAMDATA：共享副本会收紧目录 ACL，隔离到本用例自己的临时根。
	useProgramData(t)
	s := newAccessServer(t, core.Settings{AIAccessMode: AccessModeReadWrite})
	oldToken := s.LANToken()

	// 非本机不能轮换（等于把"重置密码"交出去）
	remoteReq := httptest.NewRequest(http.MethodPost, "/api/lan-token/rotate", nil)
	remoteReq.RemoteAddr = "192.168.1.50:5000"
	remoteReq.Host = "127.0.0.1:8787"
	rec := httptest.NewRecorder()
	s.ServeLANTokenRotate(rec, remoteReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("非本机轮换应 403：%d %s", rec.Code, rec.Body.String())
	}
	if s.LANToken() != oldToken {
		t.Fatal("非本机请求不该改变令牌")
	}

	// 注入的"特权身份"只是逻辑上的：普通用户测试进程写不进已被收紧的共享目录
	// （生产上 LocalSystem/管理员有 F），先把测试目录 ACL 放宽来模拟。
	// T52：桌面身份闸会懒生成 capability 并把它写进 ProgramData\arbiter、顺手收紧
	// 该目录 ACL —— 必须先在放宽**之前**把 capability 落盘（缓存后不会再写），
	// 否则请求内会重新收紧目录、导致随后同步令牌副本失败。
	desktopHeaders := desktopHeadersFor(s)
	relaxTestDirACL(t, filepath.Dir(ProgramDataLANTokenPath()))

	// 本机 POST → 200 + 新令牌（T36 起响应**不回传令牌值**，只给 ok/rotatedAt）
	// T52：轮换要求完整桌面身份（桌面标记 + capability；进程身份层由
	// AllowUnverifiedDesktop 在单测里跳过 —— 真实 TCP 反查在 httptest 里没有）。
	req := httptest.NewRequest(http.MethodPost, "/api/lan-token/rotate", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Host = "127.0.0.1:8787"
	for k, v := range desktopHeaders {
		req.Header.Set(k, v)
	}
	rec = httptest.NewRecorder()
	s.ServeLANTokenRotate(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("本机轮换应 200：%d %s", rec.Code, rec.Body.String())
	}
	var body struct {
		OK        bool   `json:"ok"`
		RotatedAt string `json:"rotatedAt"`
		Token     string `json:"token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("轮换响应不是 JSON：%q", rec.Body.String())
	}
	if !body.OK {
		t.Fatalf("轮换响应应有 ok=true：%+v", body)
	}
	if body.Token != "" || strings.Contains(rec.Body.String(), `"token"`) {
		t.Fatalf("T36 起轮换响应不得回传令牌明文：%s", rec.Body.String())
	}
	if _, err := time.ParseInLocation("2006-01-02T15:04:05", body.RotatedAt, time.Local); err != nil {
		t.Fatalf("rotatedAt 应是 2006-01-02T15:04:05：%q err=%v", body.RotatedAt, err)
	}
	newToken := s.LANToken()
	if !isLANToken(newToken) {
		t.Fatalf("轮换后内存令牌应合法：%q", newToken)
	}
	if newToken == oldToken {
		t.Fatal("轮换后令牌不该与旧值相同")
	}

	// 落盘内容同步（数据目录那份 + ProgramData 副本）
	raw, err := os.ReadFile(s.LANTokenPath())
	if err != nil {
		t.Fatalf("读令牌文件失败：%v", err)
	}
	if got := strings.TrimSpace(string(raw)); got != newToken {
		t.Fatalf("数据目录令牌文件应更新：%q != %q", got, newToken)
	}
	if shared := ProgramDataLANTokenPath(); shared != "" {
		raw, err := os.ReadFile(shared)
		if err != nil {
			t.Fatalf("ProgramData 令牌副本应存在 %s：%v", shared, err)
		}
		if got := strings.TrimSpace(string(raw)); got != newToken {
			t.Fatalf("ProgramData 副本应同步新令牌：%q != %q", got, newToken)
		}
	}

	// 旧令牌在 LAN 请求上 403，新令牌 200
	rec = doAccess(s, http.MethodGet, "/api/tasks", "192.168.1.50:5000",
		map[string]string{HeaderLANToken: oldToken})
	if rec.Code != http.StatusForbidden || errorCode(t, rec) != "unauthorized" {
		t.Fatalf("旧令牌应立即失效（403）：%d %s", rec.Code, rec.Body.String())
	}
	rec = doAccess(s, http.MethodGet, "/api/tasks", "192.168.1.50:5000",
		map[string]string{HeaderLANToken: newToken})
	if rec.Code != http.StatusOK {
		t.Fatalf("新令牌应放行：%d %s", rec.Code, rec.Body.String())
	}

	// /api/lan-info 仍不回传令牌；要值必须走 reveal
	infoReq := httptest.NewRequest(http.MethodGet, "/api/lan-info", nil)
	infoReq.RemoteAddr = "127.0.0.1:1234"
	infoReq.Host = "127.0.0.1:8787"
	rec = httptest.NewRecorder()
	s.ServeLANInfo(rec, infoReq)
	if strings.Contains(rec.Body.String(), newToken) {
		t.Fatalf("/api/lan-info 不得带出令牌明文：%s", rec.Body.String())
	}
	revealReq := httptest.NewRequest(http.MethodPost, "/api/lan-token/reveal",
		strings.NewReader(`{"confirm":true}`))
	revealReq.RemoteAddr = "127.0.0.1:1234"
	revealReq.Host = "127.0.0.1:8787"
	rec = httptest.NewRecorder()
	s.ServeLANTokenReveal(rec, revealReq)
	var revealed struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &revealed); err != nil {
		t.Fatalf("reveal 响应不是 JSON：%q", rec.Body.String())
	}
	if revealed.Token != newToken {
		t.Fatalf("reveal 应返回新令牌：%q != %q", revealed.Token, newToken)
	}
}

// TestRotateLANTokenMethodNotAllowed：GET 不能轮换（405），避免被图片标签/预取触发。
func TestRotateLANTokenMethodNotAllowed(t *testing.T) {
	s := newAccessServer(t, core.Settings{})
	req := httptest.NewRequest(http.MethodGet, "/api/lan-token/rotate", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Host = "127.0.0.1:8787"
	rec := httptest.NewRecorder()
	s.ServeLANTokenRotate(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET 轮换应 405：%d", rec.Code)
	}
}

// ---------- T52：令牌轮换的桌面身份闸 / TTL ----------

// rotateReq 构造一个本机轮换请求，headers 非 nil 时附加请求头。
func rotateReq(t *testing.T, s *Server, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/lan-token/rotate", rdr)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Host = "127.0.0.1:8787"
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.ServeLANTokenRotate(rec, req)
	return rec
}

// TestRotateLANTokenRequiresDesktopIdentity：本机普通进程（无桌面标记 / 无 capability）
// 不能轮换令牌 —— T52 把「仅本机」收紧到「桌面身份链」，否则只读档下被投毒的脚本
// 仍能把所有局域网设备踢下线。
func TestRotateLANTokenRequiresDesktopIdentity(t *testing.T) {
	s := newAccessServer(t, core.Settings{})
	old := s.LANToken()

	// 1) 无任何标记 → 403 desktop_capability_required，且令牌不变
	rec := rotateReq(t, s, "", nil)
	if rec.Code != http.StatusForbidden || errorCode(t, rec) != desktopCapabilityRequiredError {
		t.Fatalf("无桌面身份轮换应 403 desktop_capability_required：%d %s", rec.Code, rec.Body.String())
	}
	if s.LANToken() != old {
		t.Fatal("被拒的轮换不该改变令牌")
	}

	// 2) 伪造桌面标记但没 capability → 403
	rec = rotateReq(t, s, "", map[string]string{HeaderClient: ClientDesktop})
	if rec.Code != http.StatusForbidden || errorCode(t, rec) != desktopCapabilityRequiredError {
		t.Fatalf("伪造桌面标记轮换应 403：%d %s", rec.Code, rec.Body.String())
	}

	// 3) 正确桌面身份 → 200
	rec = rotateReq(t, s, "", desktopHeadersFor(s))
	if rec.Code != http.StatusOK {
		t.Fatalf("桌面端轮换应 200：%d %s", rec.Code, rec.Body.String())
	}
	if s.LANToken() == old {
		t.Fatal("桌面端轮换后令牌应改变")
	}

	// 4) 审计事件：只记时间/TTL，不记令牌值
	events, err := s.Store.RecentEvents(10)
	if err != nil {
		t.Fatalf("读审计事件失败：%v", err)
	}
	var found bool
	for _, ev := range events {
		if ev.Kind == "lan_token_rotated" {
			found = true
			if strings.Contains(ev.Detail, s.LANToken()) {
				t.Fatalf("审计事件不得包含令牌值：%s", ev.Detail)
			}
		}
	}
	if !found {
		t.Fatalf("应写一条 lan_token_rotated 审计事件：%+v", events)
	}
}

// TestRotateLANTokenTTLExpiry：TTL 令牌到期后自动失效（LAN 请求 403），且 /api/lan-info
// 桌面端能看到 rotatedAt/expiresAt/expired。
func TestRotateLANTokenTTLExpiry(t *testing.T) {
	s := newAccessServer(t, core.Settings{AIAccessMode: AccessModeReadWrite})
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.Local)
	s.Now = func() time.Time { return now }

	rec := rotateReq(t, s, `{"ttl":"1h"}`, desktopHeadersFor(s))
	if rec.Code != http.StatusOK {
		t.Fatalf("带 TTL 轮换应 200：%d %s", rec.Code, rec.Body.String())
	}
	var body struct {
		OK        bool   `json:"ok"`
		RotatedAt string `json:"rotatedAt"`
		ExpiresAt string `json:"expiresAt"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应不是 JSON：%q", rec.Body.String())
	}
	if body.RotatedAt != "2026-12-02T12:00:00" || body.ExpiresAt != "2026-12-02T13:00:00" {
		t.Fatalf("rotatedAt/expiresAt 不对：%+v", body)
	}
	if strings.Contains(rec.Body.String(), s.LANToken()) {
		t.Fatalf("轮换响应不得回传令牌：%s", rec.Body.String())
	}

	newToken := s.LANToken()
	// 未到期：LAN 请求带令牌放行
	if rec := doAccess(s, http.MethodGet, "/api/tasks", "192.168.1.50:5000",
		map[string]string{HeaderLANToken: newToken}); rec.Code != http.StatusOK {
		t.Fatalf("未到期令牌应放行：%d %s", rec.Code, rec.Body.String())
	}
	// 过 1 秒越过 expiresAt：同一令牌立即失效
	now = now.Add(time.Hour + time.Second)
	rec = doAccess(s, http.MethodGet, "/api/tasks", "192.168.1.50:5000",
		map[string]string{HeaderLANToken: newToken})
	if rec.Code != http.StatusForbidden || errorCode(t, rec) != "unauthorized" {
		t.Fatalf("过期令牌应 403 unauthorized：%d %s", rec.Code, rec.Body.String())
	}

	// /api/lan-info（桌面端）应显示过期；非桌面端保持旧形状（不含 lanTokenStatus）
	infoReq := httptest.NewRequest(http.MethodGet, "/api/lan-info", nil)
	infoReq.RemoteAddr = "127.0.0.1:1234"
	infoReq.Host = "127.0.0.1:8787"
	for k, v := range desktopHeadersFor(s) {
		infoReq.Header.Set(k, v)
	}
	rec2 := httptest.NewRecorder()
	s.ServeLANInfo(rec2, infoReq)
	var info struct {
		LANTokenStatus *struct {
			Configured bool   `json:"configured"`
			RotatedAt  string `json:"rotatedAt"`
			ExpiresAt  string `json:"expiresAt"`
			Expired    bool   `json:"expired"`
		} `json:"lanTokenStatus"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &info); err != nil {
		t.Fatalf("/api/lan-info 解析失败：%v", err)
	}
	if info.LANTokenStatus == nil || !info.LANTokenStatus.Configured || !info.LANTokenStatus.Expired {
		t.Fatalf("桌面端应看到令牌已过期：%+v", info.LANTokenStatus)
	}
	if info.LANTokenStatus.ExpiresAt != "2026-12-02T13:00:00" {
		t.Fatalf("expiresAt 应回显：%+v", info.LANTokenStatus)
	}

	// 不过期的老令牌（ttl=0）永不过期：再轮换一次，时间推远也不失效
	rec = rotateReq(t, s, `{"ttlSeconds":0}`, desktopHeadersFor(s))
	if rec.Code != http.StatusOK {
		t.Fatalf("ttlSeconds=0 轮换应 200：%d %s", rec.Code, rec.Body.String())
	}
	forever := s.LANToken()
	now = now.Add(100 * 365 * 24 * time.Hour)
	if rec := doAccess(s, http.MethodGet, "/api/tasks", "192.168.1.50:5000",
		map[string]string{HeaderLANToken: forever}); rec.Code != http.StatusOK {
		t.Fatalf("永不过期令牌不应失效：%d %s", rec.Code, rec.Body.String())
	}
}

// TestRotateLANTokenTTLValidation：非法 TTL 一律 400 invalid_param，令牌不变。
func TestRotateLANTokenTTLValidation(t *testing.T) {
	s := newAccessServer(t, core.Settings{})
	// 边界：上限正好 10 年（315360000 秒）必须合法；这是一个真实可用的最大值。
	if rec := rotateReq(t, s, `{"ttlSeconds":315360000}`, desktopHeadersFor(s)); rec.Code != http.StatusOK {
		t.Fatalf("ttlSeconds=315360000（上限）应 200：%d %s", rec.Code, rec.Body.String())
	}
	old := s.LANToken()
	for _, body := range []string{
		`{"ttl":"-1h"}`,
		`{"ttl":"abc"}`,
		`{"ttlSeconds":-5}`,
		`{"ttl":"1000000h"}`,
		// T52 复审 NIT：超上限 1 秒与 MaxInt64 必须 400（此前溢出会变 500）。
		`{"ttlSeconds":315360001}`,
		`{"ttlSeconds":9223372036854775807}`,
		`{"ttl":`,
	} {
		rec := rotateReq(t, s, body, desktopHeadersFor(s))
		if rec.Code != http.StatusBadRequest || errorCode(t, rec) != "invalid_param" {
			t.Fatalf("非法 TTL %q 应 400 invalid_param：%d %s", body, rec.Code, rec.Body.String())
		}
	}
	if s.LANToken() != old {
		t.Fatal("被拒的 TTL 请求不该改变令牌")
	}
}

// TestRotateBypassesTokenGateForDesktop：严格模式 + 令牌过期时，桌面端的轮换请求
// 必须还能到达 handler（否则令牌过期 = 永久锁死，唯一的恢复入口被令牌闸门挡住）。
// 非桌面请求不享受例外，照旧 403。
func TestRotateBypassesTokenGateForDesktop(t *testing.T) {
	s := newAccessServer(t, core.Settings{AIAccessMode: AccessModeReadWrite, LocalAuthRequired: true})
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.Local)
	s.Now = func() time.Time { return now }

	// 先给一个很快就过期的令牌（桌面身份轮换；此刻令牌本身仍有效，严格模式本机也要令牌，
	// 但 rotate 的桌面豁免让这次调用不用带令牌 —— 这本身就是恢复路径的一部分）。
	if rec := rotateReq(t, s, `{"ttl":"1s"}`, desktopHeadersFor(s)); rec.Code != http.StatusOK {
		t.Fatalf("桌面端轮换应 200：%d %s", rec.Code, rec.Body.String())
	}
	now = now.Add(2 * time.Second) // 令牌过期

	// 非桌面本机：严格模式下无令牌 → 403（例外只给桌面端）
	if rec := doAccess(s, http.MethodPost, LANTokenRotatePath, "127.0.0.1:1234", nil); rec.Code != http.StatusForbidden || errorCode(t, rec) != "unauthorized" {
		t.Fatalf("非桌面无令牌轮换应 403 unauthorized：%d %s", rec.Code, rec.Body.String())
	}
	// 桌面标记 + 正确 capability：令牌闸门豁免 → 中间件放行（passedHandler 200）
	if rec := doAccess(s, http.MethodPost, LANTokenRotatePath, "127.0.0.1:1234", desktopHeadersFor(s)); rec.Code != http.StatusOK {
		t.Fatalf("令牌过期后桌面端轮换应穿过令牌闸门：%d %s", rec.Code, rec.Body.String())
	}
	// 伪造桌面标记（无 cap）：豁免不生效，但会在桌面 cap 闸门被 403（不是 unauthorized）
	rec := doAccess(s, http.MethodPost, LANTokenRotatePath, "127.0.0.1:1234",
		map[string]string{HeaderClient: ClientDesktop})
	if rec.Code != http.StatusForbidden || errorCode(t, rec) != desktopCapabilityRequiredError {
		t.Fatalf("无 cap 的伪造桌面轮换应 403 desktop_capability_required：%d %s", rec.Code, rec.Body.String())
	}
	// 非本机桌面标记：照旧先要令牌（例外仅本机）
	if rec := doAccess(s, http.MethodPost, LANTokenRotatePath, "192.168.1.50:5000", desktopHeadersFor(s)); rec.Code != http.StatusForbidden || errorCode(t, rec) != "unauthorized" {
		t.Fatalf("非本机桌面标记轮换应 403 unauthorized：%d %s", rec.Code, rec.Body.String())
	}
}

// TestLANInfoDesktopOnlyExtras：TLS 指纹与令牌状态只给已认证桌面端；
// 未认证本机请求保持 T36 的旧响应形状（不多出字段）。
func TestLANInfoDesktopOnlyExtras(t *testing.T) {
	s := newAccessServer(t, core.Settings{LANAccess: true, LANPort: 18787})
	s.TLSEnabled = true
	s.TLSCertFingerprint = strings.Repeat("ab", 32)
	s.LANToken()

	// 非桌面：不含 tls / lanTokenStatus
	req := httptest.NewRequest(http.MethodGet, "/api/lan-info", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Host = "127.0.0.1:8787"
	rec := httptest.NewRecorder()
	s.ServeLANInfo(rec, req)
	var plain map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &plain); err != nil {
		t.Fatalf("响应解析失败：%v", err)
	}
	if _, has := plain["tls"]; has {
		t.Fatalf("非桌面端不该看到 tls：%v", plain)
	}
	if _, has := plain["lanTokenStatus"]; has {
		t.Fatalf("非桌面端不该看到 lanTokenStatus：%v", plain)
	}

	// 桌面端（cap 正确）：两块钱都出现，URL 走 https
	req2 := httptest.NewRequest(http.MethodGet, "/api/lan-info", nil)
	req2.RemoteAddr = "127.0.0.1:1234"
	req2.Host = "127.0.0.1:8787"
	for k, v := range desktopHeadersFor(s) {
		req2.Header.Set(k, v)
	}
	rec = httptest.NewRecorder()
	s.ServeLANInfo(rec, req2)
	var desktop struct {
		TLS *struct {
			Enabled           bool   `json:"enabled"`
			FingerprintSHA256 string `json:"fingerprintSha256"`
		} `json:"tls"`
		LANTokenStatus *struct {
			Configured bool `json:"configured"`
		} `json:"lanTokenStatus"`
		URLs []string `json:"urls"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &desktop); err != nil {
		t.Fatalf("响应解析失败：%v", err)
	}
	if desktop.TLS == nil || !desktop.TLS.Enabled || desktop.TLS.FingerprintSHA256 != strings.Repeat("ab", 32) {
		t.Fatalf("桌面端应看到 TLS 指纹：%+v", desktop.TLS)
	}
	if desktop.LANTokenStatus == nil || !desktop.LANTokenStatus.Configured {
		t.Fatalf("桌面端应看到令牌状态：%+v", desktop.LANTokenStatus)
	}
	if len(desktop.URLs) == 1 && !strings.HasPrefix(desktop.URLs[0], "https://") {
		t.Fatalf("开 TLS 后局域网 URL 应为 https：%v", desktop.URLs)
	}
	if len(desktop.URLs) > 1 {
		t.Fatalf("只取一个私网地址即可，实际：%v", desktop.URLs)
	}
}

// TestOriginAllowsHttpsWhenTLS：TLS 开启后局域网页面的 https 同源请求要放行；
// 未开 TLS 时 https Origin 仍按旧规则拒绝（不悄悄放宽）。
func TestOriginAllowsHttpsWhenTLS(t *testing.T) {
	s := newAccessServer(t, core.Settings{})

	newReq := func(origin, host string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/api/state", nil)
		req.Host = host
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		return req
	}

	// 未开 TLS：https Origin 一律拒绝（服务只跑 http 时不该出现 https 同源）
	if s.originAllowed(newReq("https://192.168.1.10:8787", "192.168.1.10:8787")) {
		t.Fatal("未开 TLS 时 https Origin 应被拒绝")
	}
	// http 同源照旧放行
	if !s.originAllowed(newReq("http://192.168.1.10:8787", "192.168.1.10:8787")) {
		t.Fatal("http 同源 Origin 应放行")
	}
	// null Origin（file:// / sandbox iframe）永远拒绝
	if s.originAllowed(newReq("null", "192.168.1.10:8787")) {
		t.Fatal("null Origin 应被拒绝")
	}

	// 开 TLS：同源 https 放行，跨源 https 仍拒绝
	s.TLSEnabled = true
	if !s.originAllowed(newReq("https://192.168.1.10:8787", "192.168.1.10:8787")) {
		t.Fatal("开 TLS 后同源 https Origin 应放行")
	}
	if s.originAllowed(newReq("https://evil.example", "192.168.1.10:8787")) {
		t.Fatal("跨源 https Origin 应被拒绝")
	}
	// 无 Origin（脚本/桌面端）照旧放行
	if !s.originAllowed(newReq("", "192.168.1.10:8787")) {
		t.Fatal("不带 Origin 应放行")
	}
}

// TestProgramDataTokenCopy：令牌副本落到 %PROGRAMDATA%\arbiter\lan-token.txt，
// 内容与数据目录那份一致（这是服务以 LocalSystem 跑时交互用户唯一能读到的位置）。
func TestProgramDataTokenCopy(t *testing.T) {
	useProgramData(t)
	s := newAccessServer(t, core.Settings{})
	tok := s.LANToken()

	shared := ProgramDataLANTokenPath()
	if shared == "" {
		t.Skip("PROGRAMDATA 未设置，跳过共享副本用例")
	}
	raw, err := os.ReadFile(shared)
	if err != nil {
		t.Fatalf("共享令牌副本应存在 %s：%v", shared, err)
	}
	if got := strings.TrimSpace(string(raw)); got != tok {
		t.Fatalf("共享副本内容应等于令牌：%q != %q", got, tok)
	}
	if got := LoadSharedLANToken(); got != tok {
		t.Fatalf("LoadSharedLANToken 应读回同一份令牌：%q != %q", got, tok)
	}
}

// TestDesktopClaimRequiresCapabilityEverywhere（T22 加固第二轮复审 A）：
// 凡是带 X-Arbiter-Client: desktop 标记的请求，不论读/写/路径，一律要求正确 capability。
//
// 旧实现只对 7 条敏感 POST 路径校验，review 实测伪造桌面头即可写
// /api/rules、/api/protected、/api/restore、/api/calendar、/api/signin*、
// /api/security/preset、/api/lan-token/rotate（均 200）。
func TestDesktopClaimRequiresCapabilityEverywhere(t *testing.T) {
	s := newAccessServer(t, core.Settings{})
	cases := []struct{ method, path string }{
		// review 实测可绕过的写接口
		{http.MethodPost, "/api/rules"},
		{http.MethodPost, "/api/rules/run"},
		{http.MethodPost, "/api/rules/delete"},
		{http.MethodPost, "/api/protected"},
		{http.MethodPost, "/api/protected/defaults"},
		{http.MethodPost, "/api/restore"},
		{http.MethodPost, "/api/calendar"},
		{http.MethodPost, "/api/signin"},
		{http.MethodPost, "/api/signin/done"},
		{http.MethodPost, "/api/security/preset"},
		{http.MethodPost, "/api/lan-token/rotate"},
		// 读请求同样要求（桌面端会在所有请求上带标记）
		{http.MethodGet, "/api/rules"},
		{http.MethodGet, "/api/state"},
	}
	for _, c := range cases {
		rec := doAccess(s, c.method, c.path, "127.0.0.1:1234", map[string]string{HeaderClient: ClientDesktop})
		if rec.Code != http.StatusForbidden || errorCode(t, rec) != desktopCapabilityRequiredError {
			t.Fatalf("伪造桌面头（无 capability）%s %s 应 403 desktop_capability_required：%d %s",
				c.method, c.path, rec.Code, rec.Body.String())
		}
		// capability 不对 → 同样 403（不用猜前缀）
		rec = doAccess(s, c.method, c.path, "127.0.0.1:1234", map[string]string{
			HeaderClient: ClientDesktop, HeaderDesktopCap: "not-the-capability",
		})
		if rec.Code != http.StatusForbidden || errorCode(t, rec) != desktopCapabilityRequiredError {
			t.Fatalf("错误 capability %s %s 应 403：%d %s", c.method, c.path, rec.Code, rec.Body.String())
		}
		// 正确 capability → 中间件放行（末端 handler 200）
		if rec := doAccess(s, c.method, c.path, "127.0.0.1:1234", desktopHeadersFor(s)); rec.Code != http.StatusOK {
			t.Fatalf("正确 capability 的桌面请求 %s %s 应放行：%d %s", c.method, c.path, rec.Code, rec.Body.String())
		}
	}
	// 无桌面标记的普通请求不受这条规则影响：读照常放行。
	if rec := doAccess(s, http.MethodGet, "/api/state", "127.0.0.1:1234", nil); rec.Code != http.StatusOK {
		t.Fatalf("无标记普通 GET 不应受桌面 capability 规则影响：%d %s", rec.Code, rec.Body.String())
	}
}
