//go:build windows

package main

// 服务模式数据源的单元测试：全部用 httptest，不连真的 8787。
// 覆盖点：state 解析、approve 的 body/路径、HandleJSON 的 GET/POST 与 body 透传、
// 非 2xx 不产生 error（业务码交给上层）、probeRemote 的三种判定。

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
)

// captured 记录服务端收到的一次请求，用来断言方法/路径/body/来源标记是否原样。
type captured struct {
	method       string
	path         string
	body         string
	clientHeader string
}

// newCaptureServer 起一个假 8787：固定返回 code + resp，并把请求记进 captured。
func newCaptureServer(t *testing.T, code int, resp string) (*httptest.Server, *captured) {
	t.Helper()
	c := &captured{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		c.method, c.path, c.body = r.Method, r.URL.Path, string(b)
		c.clientHeader = r.Header.Get(apibase.HeaderClient)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = w.Write([]byte(resp))
	}))
	t.Cleanup(srv.Close)
	return srv, c
}

// TestRemoteSendsDesktopClientHeader：所有请求都带 X-Arbiter-Client: desktop。
//
// 为什么必须有：服务的 readonly/off AI 访问模式会拦本机代理/脚本，桌面壳必须
// 能证明"我是用户自己的界面"，否则用户设成 off 之后连自己都点不动。
func TestRemoteSendsDesktopClientHeader(t *testing.T) {
	srv, c := newCaptureServer(t, 200, `{"ok":true}`)
	api := newRemoteAPI(srv.URL)

	if _, err := api.StateSnapshot(); err != nil {
		t.Fatalf("StateSnapshot 出错：%v", err)
	}
	if c.clientHeader != apibase.ClientDesktop {
		t.Fatalf("GET 应带桌面端标记，实际 %q", c.clientHeader)
	}

	api.ApproveTask("t1")
	if c.clientHeader != apibase.ClientDesktop {
		t.Fatalf("POST 应带桌面端标记，实际 %q", c.clientHeader)
	}
}

// TestAppGetLANInfo：GetLANInfo 走 GET /api/lan-info 并把响应原样转成 JSON 字符串。
// T36 起响应不再含令牌明文（只有 configured），令牌值走 RevealLANToken。
func TestAppGetLANInfo(t *testing.T) {
	srv, c := newCaptureServer(t, 200,
		`{"lanAccess":true,"lanPort":18787,"configured":true,"urls":["http://192.168.1.44:18787"]}`)
	app := &App{srv: newRemoteAPI(srv.URL)}

	out, err := app.GetLANInfo()
	if err != nil {
		t.Fatalf("GetLANInfo 出错：%v", err)
	}
	if c.method != http.MethodGet || c.path != "/api/lan-info" {
		t.Fatalf("请求不符：%s %s", c.method, c.path)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("返回值应是 JSON 字符串：%q err=%v", out, err)
	}
	if _, has := m["token"]; has {
		t.Fatalf("T36 起 GetLANInfo 不得返回令牌字段：%v", m)
	}
	if m["configured"] != true || m["lanAccess"] != true || m["lanPort"] != float64(18787) {
		t.Fatalf("字段未透传：%v", m)
	}
	urls, ok := m["urls"].([]any)
	if !ok || len(urls) != 1 || urls[0] != "http://192.168.1.44:18787" {
		t.Fatalf("urls 未透传：%v", m["urls"])
	}
}

// TestAppRevealLANToken：显式回读令牌走 POST /api/lan-token/reveal + {"confirm":true}。
func TestAppRevealLANToken(t *testing.T) {
	srv, c := newCaptureServer(t, 200, `{"ok":true,"token":"abc123"}`)
	app := &App{srv: newRemoteAPI(srv.URL)}

	out, err := app.RevealLANToken()
	if err != nil {
		t.Fatalf("RevealLANToken 出错：%v", err)
	}
	if c.method != http.MethodPost || c.path != "/api/lan-token/reveal" {
		t.Fatalf("请求不符：%s %s", c.method, c.path)
	}
	var sent map[string]any
	if err := json.Unmarshal([]byte(c.body), &sent); err != nil {
		t.Fatalf("请求体应是 JSON：%q err=%v", c.body, err)
	}
	if sent["confirm"] != true {
		t.Fatalf("reveal 必须带 confirm=true：%v", sent)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("返回值应是 JSON 字符串：%q err=%v", out, err)
	}
	if m["token"] != "abc123" {
		t.Fatalf("令牌未透传：%v", m)
	}
}

// TestRemoteStateSnapshot GET /api/state 的响应应被解析成 map 并带回字段。
func TestRemoteStateSnapshot(t *testing.T) {
	srv, c := newCaptureServer(t, 200,
		`{"ok":true,"mode":"reserved","tasks":[{"id":"t1","title":"编译"}],"pending":2}`)
	api := newRemoteAPI(srv.URL)

	st, err := api.StateSnapshot()
	if err != nil {
		t.Fatalf("StateSnapshot 出错：%v", err)
	}
	if c.method != http.MethodGet || c.path != "/api/state" {
		t.Fatalf("请求不符：%s %s", c.method, c.path)
	}
	if c.body != "" {
		t.Fatalf("GET 不该带 body：%q", c.body)
	}
	if st["ok"] != true {
		t.Fatalf("ok 应为 true：%v", st["ok"])
	}
	if st["mode"] != "reserved" {
		t.Fatalf("mode 应为 reserved：%v", st["mode"])
	}
	tasks, ok := st["tasks"].([]any)
	if !ok || len(tasks) != 1 {
		t.Fatalf("tasks 应为 1 条：%v", st["tasks"])
	}
	if id := tasks[0].(map[string]any)["id"]; id != "t1" {
		t.Fatalf("任务 id 不符：%v", id)
	}
	if st["pending"] != float64(2) {
		t.Fatalf("pending 应为 2：%v（%T）", st["pending"], st["pending"])
	}
}

// TestRemoteTaskActions 三个动作方法：POST + 正确路径 + body 正好 {"id":"<id>"}。
func TestRemoteTaskActions(t *testing.T) {
	cases := []struct {
		name string
		path string
		call func(*remoteAPI, string) (map[string]any, int)
	}{
		{"approve", "/api/approve", (*remoteAPI).ApproveTask},
		{"delete", "/api/tasks/delete", (*remoteAPI).DeleteTask},
		{"release", "/api/release", (*remoteAPI).ReleaseTask},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, c := newCaptureServer(t, 200, `{"ok":true}`)
			api := newRemoteAPI(srv.URL)
			body, code := tc.call(api, "t1")
			if code != 200 {
				t.Fatalf("code 应为 200：%d", code)
			}
			if body["ok"] != true {
				t.Fatalf("应透传 ok：%v", body)
			}
			if c.method != http.MethodPost || c.path != tc.path {
				t.Fatalf("请求不符：%s %s（期望 POST %s）", c.method, c.path, tc.path)
			}
			var got map[string]any
			if err := json.Unmarshal([]byte(c.body), &got); err != nil {
				t.Fatalf("body 不是合法 JSON：%q", c.body)
			}
			if len(got) != 1 || got["id"] != "t1" {
				t.Fatalf("body 应正好是 {\"id\":\"t1\"}，实际 %q", c.body)
			}
		})
	}
}

// TestRemoteHandleJSONGetPost 通用代理：GET 走 GET、POST 走 POST，body 原样透传。
func TestRemoteHandleJSONGetPost(t *testing.T) {
	srv, c := newCaptureServer(t, 200, `{"ok":true,"calendar":[]}`)
	api := newRemoteAPI(srv.URL)

	// GET
	if _, code := api.HandleJSON("GET", "/api/state", nil); code != 200 {
		t.Fatalf("GET code 应为 200：%d", code)
	}
	if c.method != http.MethodGet || c.path != "/api/state" {
		t.Fatalf("GET 请求不符：%s %s", c.method, c.path)
	}

	// POST：body 必须一字不差地转出去
	in := []byte(`{"id":"c1","title":"课","days":[2],"start":"09:00"}`)
	out, code := api.HandleJSON("POST", "/api/calendar", in)
	if code != 200 {
		t.Fatalf("POST code 应为 200：%d", code)
	}
	if out["ok"] != true {
		t.Fatalf("POST 应透传 ok：%v", out)
	}
	if c.method != http.MethodPost || c.path != "/api/calendar" {
		t.Fatalf("POST 请求不符：%s %s", c.method, c.path)
	}
	if c.body != string(in) {
		t.Fatalf("POST body 未原样透传：\n得到 %s\n期望 %s", c.body, in)
	}
}

// TestRemoteNon2xxNoError 非 2xx 不是 error：业务错误把 code 交回上层（与本地实现一致）。
func TestRemoteNon2xxNoError(t *testing.T) {
	srv, _ := newCaptureServer(t, 400, `{"error":"bad"}`)
	api := newRemoteAPI(srv.URL)

	// HandleJSON：拿到 400 + 业务体，不抛 error（签名本身没有 error）
	out, code := api.HandleJSON("POST", "/api/calendar", []byte(`{}`))
	if code != 400 {
		t.Fatalf("code 应为 400：%d", code)
	}
	if out["error"] != "bad" {
		t.Fatalf("应透传业务体：%v", out)
	}

	// StateSnapshot：400 也不该变成 error（errcode 只对 5xx 报错）
	st, err := api.StateSnapshot()
	if err != nil {
		t.Fatalf("非 2xx 不该返回 error，实际 %v", err)
	}
	if st["error"] != "bad" {
		t.Fatalf("应拿到业务体：%v", st)
	}
}

// TestRemoteNetworkError 连不上才返回 error；动作方法用 503 把网络错误交回上层。
func TestRemoteNetworkError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	dead := srv.URL
	srv.Close() // 关掉后一定连接失败

	if _, err := newRemoteAPI(dead).StateSnapshot(); err == nil {
		t.Fatal("连不上时 StateSnapshot 应返回 error")
	}
	if body, code := newRemoteAPI(dead).ApproveTask("t1"); code != http.StatusServiceUnavailable {
		t.Fatalf("网络错误应回 503，实际 %d（%v）", code, body)
	}
}

// TestProbeRemote /api/health ok==true 才算可达；ok=false、非 200、非 JSON、连不上都算不可达。
func TestProbeRemote(t *testing.T) {
	cases := []struct {
		name  string
		code  int
		resp  string
		alive bool
	}{
		{"healthy", 200, `{"ok":true,"pid":22188}`, true},
		{"not-ok", 200, `{"ok":false}`, false},
		{"bad-status", 500, `{"ok":true}`, false},
		{"not-json", 200, `<html>`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, c := newCaptureServer(t, tc.code, tc.resp)
			if got := probeRemote(srv.URL); got != tc.alive {
				t.Fatalf("probeRemote=%v，期望 %v", got, tc.alive)
			}
			if c.path != "/api/health" {
				t.Fatalf("应探 /api/health，实际 %s", c.path)
			}
		})
	}

	// 连接失败 → false（服务没起时的回退判据）
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	dead := srv.URL
	srv.Close()
	if probeRemote(dead) {
		t.Fatal("连不上时 probeRemote 应返回 false")
	}
}

// TestTrayTooltip 服务模式加数据源后缀，本地模式保持原文案。
func TestTrayTooltip(t *testing.T) {
	if got := trayTooltip("任务仲裁 · 可用", ""); got != "任务仲裁 · 可用" {
		t.Fatalf("本地模式不该加后缀：%q", got)
	}
	if got := trayTooltip("任务仲裁 · 可用", "本机服务"); got != "任务仲裁 · 可用 · 本机服务" {
		t.Fatalf("服务模式应加后缀：%q", got)
	}
}

// TestRemoteBaseEnvOverride 服务地址要能用环境变量指走：冒烟/演练时 8787 被生产服务占着，
// 没法验证「探活失败 → 回退本地库」这条路径。默认值必须保持 8787（正常使用不受影响）。
func TestRemoteBaseEnvOverride(t *testing.T) {
	t.Setenv("ARBITER_REMOTE_BASE", "http://127.0.0.1:18999")
	if got := remoteBase(); got != "http://127.0.0.1:18999" {
		t.Fatalf("设置了 ARBITER_REMOTE_BASE 时应覆盖默认地址，实际 %q", got)
	}
	t.Setenv("ARBITER_REMOTE_BASE", "")
	if got := remoteBase(); got != defaultRemoteBase {
		t.Fatalf("未设置时应回到默认 8787，实际 %q", got)
	}
}

// TestRemoteTimetableTemplate 服务模式下取模板：GET 正确路径，并把二进制包成
// {"filename":...,"contentBase64":...}（与本地实现同形状）。
func TestRemoteTimetableTemplate(t *testing.T) {
	var gotPath, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.Query().Get("format")
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="timetable-template.csv"`)
		_, _ = w.Write([]byte("名称,星期\n"))
	}))
	t.Cleanup(srv.Close)

	out, code := newRemoteAPI(srv.URL).TimetableTemplate("csv")
	if code != 200 {
		t.Fatalf("code 应为 200：%d（%s）", code, out)
	}
	if gotPath != "/api/timetable/template" || gotQuery != "csv" {
		t.Fatalf("请求不符：%s?format=%s", gotPath, gotQuery)
	}
	var body struct {
		Filename      string `json:"filename"`
		ContentBase64 string `json:"contentBase64"`
	}
	if err := json.Unmarshal([]byte(out), &body); err != nil {
		t.Fatalf("返回不是 JSON：%s", out)
	}
	if body.Filename != "timetable-template.csv" || body.ContentBase64 == "" {
		t.Fatalf("模板包装不对：%s", out)
	}
}

// 非 2xx 时把错误 JSON 原样交回（与本地路径一致）。
func TestRemoteTimetableTemplateBadRequest(t *testing.T) {
	srv, _ := newCaptureServer(t, 400, `{"error":"invalid_param","detail":"不支持的模板格式"}`)
	out, code := newRemoteAPI(srv.URL).TimetableTemplate("pdf")
	if code != 400 {
		t.Fatalf("code 应为 400：%d", code)
	}
	if !strings.Contains(out, "invalid_param") {
		t.Fatalf("应透传业务错误体：%s", out)
	}
}
