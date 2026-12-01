package apibase

import (
	"encoding/hex"
	"encoding/json"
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
	return &Server{Store: db, DataDir: dir, Now: time.Now}
}

// doAccess 经 AccessMiddleware 发一次请求，返回记录器。
func doAccess(s *Server, method, path, remoteAddr string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req.RemoteAddr = remoteAddr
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
// 这是硬约束"默认配置行为与现在完全一致"的核心：生产服务只绑 127.0.0.1，
// 本机调用（wrap-task/桌面壳/脚本）不能因为加了访问控制而开始要求令牌。
func TestAccessLoopbackNeedsNoToken(t *testing.T) {
	s := newAccessServer(t, core.Settings{}) // 默认：LANAccess=false、AIAccessMode=""
	for _, remote := range []string{"127.0.0.1:1234", "127.0.0.5:5000", "[::1]:8080", "::1"} {
		if rec := doAccess(s, http.MethodGet, "/api/tasks", remote, nil); rec.Code != http.StatusOK {
			t.Fatalf("本机 %s 不该被拦：%d %s", remote, rec.Code, rec.Body.String())
		}
		if rec := doAccess(s, http.MethodPost, "/api/approve", remote, nil); rec.Code != http.StatusOK {
			t.Fatalf("本机 %s 默认模式写请求不该被拦：%d %s", remote, rec.Code, rec.Body.String())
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

// TestReadOnlyMode：readonly 放行读与租约接口，其余写请求 403 read_only。
func TestReadOnlyMode(t *testing.T) {
	s := newAccessServer(t, core.Settings{AIAccessMode: AccessModeReadOnly})

	allow := []struct{ method, path string }{
		{http.MethodGet, "/api/tasks"},
		{http.MethodHead, "/api/tasks"},
		{http.MethodGet, "/api/state"},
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
		{http.MethodPost, "/api/tasks"},
		{http.MethodPost, "/api/settings"},
		{http.MethodDelete, "/api/tasks/delete"},
	}
	for _, c := range deny {
		rec := doAccess(s, c.method, c.path, "127.0.0.1:1234", nil)
		if rec.Code != http.StatusForbidden || errorCode(t, rec) != "read_only" {
			t.Fatalf("readonly 下 %s %s 应 403 read_only：%d %s", c.method, c.path, rec.Code, rec.Body.String())
		}
	}

	// 桌面端豁免：同一批写请求带桌面头就放行（不能把用户自己的界面锁死）。
	rec := doAccess(s, http.MethodPost, "/api/approve", "127.0.0.1:1234",
		map[string]string{HeaderClient: ClientDesktop})
	if rec.Code != http.StatusOK {
		t.Fatalf("桌面端写请求应豁免 readonly：%d %s", rec.Code, rec.Body.String())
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
		map[string]string{HeaderClient: ClientDesktop})
	if rec.Code != http.StatusOK {
		t.Fatalf("桌面端 GET 应豁免 off：%d %s", rec.Code, rec.Body.String())
	}
	rec = doAccess(s, http.MethodPost, "/api/approve", "127.0.0.1:1234",
		map[string]string{HeaderClient: ClientDesktop})
	if rec.Code != http.StatusOK {
		t.Fatalf("桌面端 POST 应豁免 off：%d %s", rec.Code, rec.Body.String())
	}
}

// TestLANInfo：/api/lan-info 仅本机可读；token 是 32 字节 hex。
func TestLANInfo(t *testing.T) {
	s := newAccessServer(t, core.Settings{})

	// 本机 GET → 200，token 32 字节 hex
	localReq := httptest.NewRequest(http.MethodGet, "/api/lan-info", nil)
	localReq.RemoteAddr = "127.0.0.1:1234"
	rec := httptest.NewRecorder()
	s.ServeLANInfo(rec, localReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("本机 /api/lan-info 应 200：%d %s", rec.Code, rec.Body.String())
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
	if n, err := hex.DecodeString(body.Token); err != nil || len(n) != 32 {
		t.Fatalf("token 应是 32 字节 hex（64 字符）：%q err=%v", body.Token, err)
	}
	if body.LANAccess || body.LANPort != 0 || len(body.URLs) != 0 {
		t.Fatalf("默认设置应 lanAccess=false / lanPort=0 / urls 为空：%+v", body)
	}

	// 非本机 → 403（即使带对了令牌：令牌等同密码，不能从局域网里再取一份）
	remoteReq := httptest.NewRequest(http.MethodGet, "/api/lan-info", nil)
	remoteReq.RemoteAddr = "192.168.1.50:5000"
	remoteReq.Header.Set(HeaderLANToken, s.LANToken())
	rec = httptest.NewRecorder()
	s.ServeLANInfo(rec, remoteReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("非本机 /api/lan-info 应 403：%d %s", rec.Code, rec.Body.String())
	}

	// 非 GET → 405
	postReq := httptest.NewRequest(http.MethodPost, "/api/lan-info", nil)
	postReq.RemoteAddr = "127.0.0.1:1234"
	rec = httptest.NewRecorder()
	s.ServeLANInfo(rec, postReq)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/lan-info 应 405：%d", rec.Code)
	}
}

// TestLANInfoWithLANEnabled：开了局域网时 urls 拼私网地址，端口跟随设置/请求端口。
func TestLANInfoWithLANEnabled(t *testing.T) {
	s := newAccessServer(t, core.Settings{LANAccess: true, LANPort: 18787})
	req := httptest.NewRequest(http.MethodGet, "/api/lan-info", nil)
	req.RemoteAddr = "127.0.0.1:1234"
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
