package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// postAsDesktop 以桌面端身份发 POST：
//
// readonly/off 模式下改设置必须走桌面端（AI 访问模式不拦桌面壳），否则用户把模式
// 改成 off 之后就再也改不回来了 —— 这是产品上必须保证的逃生口。
func postAsDesktop(t *testing.T, s *Server, path string, body any) (int, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := localReq(httptest.NewRequest(http.MethodPost, path, &buf))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(apibase.HeaderClient, apibase.ClientDesktop)
	// T22 加固：settings 写是敏感操作，桌面端标记之外还要带本进程 capability。
	req.Header.Set(apibase.HeaderDesktopCap, s.DesktopCapability())
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	out := map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// getAsDesktop 以桌面端身份 GET（off 模式下只有桌面端能读业务数据）。
func getAsDesktop(t *testing.T, s *Server, path string) (int, map[string]any) {
	t.Helper()
	req := localReq(httptest.NewRequest(http.MethodGet, path, nil))
	req.Header.Set(apibase.HeaderClient, apibase.ClientDesktop)
	// T22 复审 A：凡带桌面标记的请求都要正确 capability。
	req.Header.Set(apibase.HeaderDesktopCap, s.DesktopCapability())
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	out := map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// settingsMap 从 /api/state 响应里取 settings。
func settingsMap(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	st, ok := body["settings"].(map[string]any)
	if !ok {
		t.Fatalf("响应里没有 settings 对象：%v", body)
	}
	return st
}

// TestSettingsDefaultsKeepWireUnchanged：默认设置下 /api/state 的 settings 不多出字段。
//
// 这是硬约束"/api/* 现有响应字段不变"：新字段都带 omitempty，
// LANAccess=false / AIAccessMode="" / LANPort=0 / ServicePort=0 / LocalAuthRequired=false
// 时序列化结果与加功能前一致。
func TestSettingsDefaultsKeepWireUnchanged(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	code, body := getDesktop(t, s, "/api/state")
	if code != http.StatusOK {
		t.Fatalf("/api/state 应 200：%d", code)
	}
	settings := settingsMap(t, body)
	for _, k := range []string{"aiAccessMode", "lanAccess", "lanPort", "servicePort", "localAuthRequired"} {
		if _, exists := settings[k]; exists {
			t.Fatalf("默认设置不该出现字段 %q：%v", k, settings)
		}
	}
}

// TestSettingsLocalAuthRequiredRoundTrip：严格模式字段能存能读，且不需要重启。
func TestSettingsLocalAuthRequiredRoundTrip(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})

	// 打开严格模式：restartRequired 必须是 false（访问控制是每请求读设置，立即生效）
	code, resp := post(t, s, "/api/settings", map[string]any{"localAuthRequired": true})
	if code != http.StatusOK {
		t.Fatalf("保存 localAuthRequired 应 200：%d %v", code, resp)
	}
	if resp["restartRequired"] != false {
		t.Fatalf("严格模式改完立即生效，不该要求重启：%v", resp)
	}
	if saved := settingsMap(t, resp); saved["localAuthRequired"] != true {
		t.Fatalf("localAuthRequired 没保存：%v", saved)
	}

	// 严格模式生效后本机也要令牌：桌面端标记 + 令牌一起带上（settings 写还要 capability）
	auth := map[string]string{
		apibase.HeaderClient:     apibase.ClientDesktop,
		apibase.HeaderLANToken:   s.LANToken(),
		apibase.HeaderDesktopCap: s.DesktopCapability(),
	}

	// 严格模式下不带令牌会被 403（本机也不行）
	if code, body := getDesktop(t, s, "/api/state"); code != http.StatusForbidden || body["error"] != "unauthorized" {
		t.Fatalf("严格模式下本机无令牌应 403 unauthorized：%d %v", code, body)
	}

	// 落库检查：/api/state 能读回 true
	_, body := getWithHeaders(t, s, "/api/state", auth)
	if saved := settingsMap(t, body); saved["localAuthRequired"] != true {
		t.Fatalf("/api/state 应读出 localAuthRequired=true：%v", saved)
	}

	// 关掉：字段带 omitempty，false 时序列化省略
	code, resp = postAs(t, s, "/api/settings", map[string]any{"localAuthRequired": false}, auth)
	if code != http.StatusOK || resp["restartRequired"] != false {
		t.Fatalf("关闭严格模式应 200 且不要求重启：%d %v", code, resp)
	}
	_, body = getDesktop(t, s, "/api/state")
	if _, exists := settingsMap(t, body)["localAuthRequired"]; exists {
		t.Fatalf("false 应省略 localAuthRequired：%v", settingsMap(t, body))
	}
}

// TestDefaultModeIsReadOnly：空 aiAccessMode 现在是 readonly ——
// 读请求与调度脚本白名单放行，其余写操作 403 read_only。
func TestDefaultModeIsReadOnly(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})

	// 读：放行
	if code, _ := getDesktop(t, s, "/api/state"); code != http.StatusOK {
		t.Fatalf("默认只读下 GET /api/state 应放行：%d", code)
	}
	// 调度脚本白名单：放行（建任务；resources 必填，空 map 会被 400，那是业务校验不是权限）
	if code, body := postAgent(t, s, "/api/tasks", map[string]any{
		"title": "t", "durationMin": 5, "resources": map[string]int{"cpu": 1},
	}); code != http.StatusOK {
		t.Fatalf("默认只读下 POST /api/tasks 应放行：%d %v", code, body)
	}
	// 非白名单写：拦
	for _, path := range []string{"/api/approve", "/api/settings", "/api/calendar", "/api/registry"} {
		code, body := postAgent(t, s, path, map[string]any{})
		if code != http.StatusForbidden || body["error"] != "read_only" {
			t.Fatalf("默认只读下 POST %s 应 403 read_only：%d %v", path, code, body)
		}
	}
	// 显式 readwrite：全部放行
	if code, resp := post(t, s, "/api/settings", map[string]any{"aiAccessMode": "readwrite"}); code != http.StatusOK {
		t.Fatalf("切 readwrite 失败：%d %v", code, resp)
	}
	if code, body := postAgent(t, s, "/api/approve", map[string]any{"id": "nope"}); code != http.StatusForbidden || body["error"] != "desktop_capability_required" {
		t.Fatalf("S1：readwrite 下非桌面 approve 仍应 403 desktop_capability_required：%d %v", code, body)
	}
}

// TestSettingsAccessFieldsRoundTrip：三个新字段能存能读，restartRequired 只在绑定变化时为 true。
func TestSettingsAccessFieldsRoundTrip(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})

	// 1) 三个字段一起保存 → 200，绑定变了要提示重启
	code, resp := post(t, s, "/api/settings", map[string]any{
		"aiAccessMode": "readonly",
		"lanAccess":    true,
		"lanPort":      18787,
	})
	if code != http.StatusOK {
		t.Fatalf("保存设置应 200：%d %v", code, resp)
	}
	if resp["restartRequired"] != true {
		t.Fatalf("绑定字段变化应 restartRequired=true：%v", resp)
	}
	saved := settingsMap(t, resp)
	if saved["aiAccessMode"] != "readonly" || saved["lanAccess"] != true || saved["lanPort"] != float64(18787) {
		t.Fatalf("设置没有按请求保存：%v", saved)
	}

	// 2) 再存一遍同样的值 → 绑定没变，不提示重启
	//    注意此刻已是 readonly：再改设置必须走桌面端（AI 访问模式不拦桌面壳）。
	code, resp = postAsDesktop(t, s, "/api/settings", map[string]any{
		"aiAccessMode": "readonly",
		"lanAccess":    true,
		"lanPort":      18787,
	})
	if code != http.StatusOK || resp["restartRequired"] != false {
		t.Fatalf("绑定值没变应 restartRequired=false：%d %v", code, resp)
	}

	// 3) 只改 AI 访问模式 → 立即生效，不需要重启
	code, resp = postAsDesktop(t, s, "/api/settings", map[string]any{"aiAccessMode": "readwrite"})
	if code != http.StatusOK || resp["restartRequired"] != false {
		t.Fatalf("只改 AI 访问模式不该要求重启：%d %v", code, resp)
	}

	// 4) 回到默认：空串 = readonly，lanAccess=false / lanPort=0
	code, resp = postAsDesktop(t, s, "/api/settings", map[string]any{
		"aiAccessMode": "",
		"lanAccess":    false,
		"lanPort":      0,
	})
	if code != http.StatusOK || resp["restartRequired"] != true {
		t.Fatalf("关掉局域网应 200 且要求重启：%d %v", code, resp)
	}

	// 5) 落库检查：重新读 /api/state 应看到最终值
	_, body := getDesktop(t, s, "/api/state")
	settings := settingsMap(t, body)
	if _, exists := settings["aiAccessMode"]; exists {
		t.Fatalf("空串应省略 aiAccessMode：%v", settings)
	}
	if _, exists := settings["lanAccess"]; exists {
		t.Fatalf("false 应省略 lanAccess：%v", settings)
	}
	if _, exists := settings["lanPort"]; exists {
		t.Fatalf("0 应省略 lanPort：%v", settings)
	}
}

// TestSettingsAccessFieldsValidation：非法取值 400 invalid_param，且不写库。
func TestSettingsAccessFieldsValidation(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})

	cases := []struct {
		name string
		body map[string]any
	}{
		{"未知 aiAccessMode", map[string]any{"aiAccessMode": "admin"}},
		{"大小写不合法", map[string]any{"aiAccessMode": "ReadOnly"}},
		{"lanPort 超上限", map[string]any{"lanPort": 70000}},
		{"lanPort 负数", map[string]any{"lanPort": -1}},
	}
	for _, c := range cases {
		code, resp := post(t, s, "/api/settings", c.body)
		if code != http.StatusBadRequest {
			t.Fatalf("%s：应 400，实际 %d %v", c.name, code, resp)
		}
		if resp["error"] != "invalid_param" {
			t.Fatalf("%s：错误码应为 invalid_param：%v", c.name, resp)
		}
	}

	// 校验失败不能留下半个值
	_, body := getDesktop(t, s, "/api/state")
	settings := settingsMap(t, body)
	for _, k := range []string{"aiAccessMode", "lanAccess", "lanPort"} {
		if _, exists := settings[k]; exists {
			t.Fatalf("非法请求不该写库，却出现 %q：%v", k, settings)
		}
	}
}

// TestSettingsAccessModeTakesEffectImmediately：AI 访问模式改完立刻生效（中间件每次读设置）。
func TestSettingsAccessModeTakesEffectImmediately(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})

	// 改成 readonly
	if code, resp := post(t, s, "/api/settings", map[string]any{"aiAccessMode": "readonly"}); code != http.StatusOK {
		t.Fatalf("保存 readonly 失败：%d %v", code, resp)
	}
	// 非桌面：读放行
	if code, _ := getDesktop(t, s, "/api/state"); code != http.StatusOK {
		t.Fatalf("readonly 下 GET /api/state 应放行：%d", code)
	}
	// 非桌面：写被拒 read_only（默认 AIAccessMode="" 现在按 readonly 处理）
	code, resp := postAgent(t, s, "/api/approve", map[string]any{"id": "task-x"})
	if code != http.StatusForbidden || resp["error"] != "read_only" {
		t.Fatalf("readonly 下 POST /api/approve 应 403 read_only：%d %v", code, resp)
	}
	// 桌面端仍能写（读也正常）
	if code, _ := postAsDesktop(t, s, "/api/settings", map[string]any{"aiAccessMode": "off"}); code != http.StatusOK {
		t.Fatalf("桌面端应能在 readonly 下改设置：%d", code)
	}
	// 桌面端仍能读业务数据（off 模式）
	if code, _ := getAsDesktop(t, s, "/api/state"); code != http.StatusOK {
		t.Fatalf("桌面端在 off 下应能读 /api/state：%d", code)
	}

	// off 模式：非桌面读也被拒，health 例外
	code, resp = get(t, s, "/api/state")
	if code != http.StatusForbidden || resp["error"] != "access_off" {
		t.Fatalf("off 下非桌面 GET /api/state 应 403 access_off：%d %v", code, resp)
	}
	if code, _ := getDesktop(t, s, "/api/health"); code != http.StatusOK {
		t.Fatalf("off 下 /api/health 必须放行：%d", code)
	}
}

// TestSettingsAccessWideningRequiresDesktop（T52）：POST /api/settings 里
// 「放宽访问边界」的字段（开 LAN / 关严格模式 / 提升 AI 写权限）必须过桌面身份；
// 收紧与「整份回传但值没变」照旧放行。
//
// 为什么用 readwrite 起点：readonly 档下 /api/settings 根本不是白名单接口，
// 非桌面请求在中间件就被 403 read_only 了；能真正摸到 handler 的是 readwrite 档，
// 而那正是「AI 已被允许写，再顺手开 LAN」的实际逃逸路径。
func TestSettingsAccessWideningRequiresDesktop(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	seedSettings(t, s, core.Settings{AIAccessMode: "readwrite"})

	// 1) 非桌面：开 LAN = 放宽 → 403 desktop_capability_required，且不写库
	code, body := postAgent(t, s, "/api/settings", map[string]any{"lanAccess": true})
	if code != http.StatusForbidden || body["error"] != apibase.DesktopCapabilityRequiredError {
		t.Fatalf("非桌面开 LAN 应 403 desktop_capability_required：%d %v", code, body)
	}
	stored, err := s.Store.Settings()
	if err != nil {
		t.Fatalf("读库失败：%v", err)
	}
	if stored.LANAccess {
		t.Fatalf("被拒的请求不该写库：%+v", stored)
	}

	// 2) 非桌面：AI 访问模式的「放宽」在 readonly 档走不到 handler —— /api/settings
	//    不在调度白名单，中间件层就 403 read_only 了（防御在更外层）。这里只断言
	//    收紧方向与「值没变」不会被 handler 拦（见 4/5）。
	seedSettings(t, s, core.Settings{AIAccessMode: "readwrite"})
	if code, body := postAgent(t, s, "/api/settings", map[string]any{"aiAccessMode": "readwrite"}); code != http.StatusOK {
		t.Fatalf("回传相同 aiAccessMode 不该被拦：%d %v", code, body)
	}

	// 3) 非桌面：关严格模式（令牌闸门消失）→ 要桌面身份
	//    （严格模式开着，本机请求也要带令牌，否则先被令牌闸门 403 unauthorized。）
	seedSettings(t, s, core.Settings{AIAccessMode: "readwrite", LocalAuthRequired: true})
	code, body = postAs(t, s, "/api/settings", map[string]any{"localAuthRequired": false},
		map[string]string{apibase.HeaderLANToken: s.LANToken()})
	if code != http.StatusForbidden || body["error"] != apibase.DesktopCapabilityRequiredError {
		t.Fatalf("非桌面关严格模式应 403：%d %v", code, body)
	}

	// 4) 非桌面：收紧方向不拦（readwrite → readonly）
	seedSettings(t, s, core.Settings{AIAccessMode: "readwrite"})
	if code, body := postAgent(t, s, "/api/settings", map[string]any{"aiAccessMode": "readonly"}); code != http.StatusOK {
		t.Fatalf("非桌面收紧 AI 访问模式应放行：%d %v", code, body)
	}

	// 5) 非桌面：整份回传但 lanAccess 值没变 → 不算放宽，放行
	seedSettings(t, s, core.Settings{AIAccessMode: "readwrite", LANAccess: true})
	if code, body := postAgent(t, s, "/api/settings", map[string]any{"lanAccess": true}); code != http.StatusOK {
		t.Fatalf("回传相同 lanAccess 不该被拦：%d %v", code, body)
	}

	// 6) 桌面端：可以开 LAN
	seedSettings(t, s, core.Settings{AIAccessMode: "readwrite"})
	code, body = postAsDesktop(t, s, "/api/settings", map[string]any{"lanAccess": true})
	if code != http.StatusOK {
		t.Fatalf("桌面端开 LAN 应 200：%d %v", code, body)
	}
	stored, err = s.Store.Settings()
	if err != nil {
		t.Fatalf("读库失败：%v", err)
	}
	if !stored.LANAccess {
		t.Fatalf("桌面端请求应写库：%+v", stored)
	}
}

// TestLANInfoRouteRegistered：/api/lan-info 真的挂在路由表上（不是只有 handler）。
// T36 起响应不含令牌明文：只回 lanAccess/lanPort/urls/configured。
func TestLANInfoRouteRegistered(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	code, body := getDesktop(t, s, "/api/lan-info")
	if code != http.StatusOK {
		t.Fatalf("GET /api/lan-info 应 200：%d %v", code, body)
	}
	if _, has := body["token"]; has {
		t.Fatalf("T36 起 /api/lan-info 不得返回 token：%v", body)
	}
	if body["configured"] != false {
		t.Fatalf("未生成令牌时 configured 应为 false：%v", body)
	}
	if urls, ok := body["urls"].([]any); !ok || len(urls) != 0 {
		t.Fatalf("默认设置 urls 应是空数组：%v", body["urls"])
	}

	// 非本机（带合法令牌也不行）：本机专属信息
	tok := s.LANToken()
	req := httptest.NewRequest(http.MethodGet, "/api/lan-info", nil)
	req.RemoteAddr = "192.168.1.50:5000"
	req.Host = "127.0.0.1:8787" // Host 白名单过了才轮到 handler 判"非本机"
	req.Header.Set(apibase.HeaderLANToken, tok)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("非本机 GET /api/lan-info 应 403：%d %s", rec.Code, rec.Body.String())
	}

	// reveal 路由也真的挂在路由表上。注意它是写方法（POST），默认只读档下
	// **非桌面端**会被 AI 访问模式拦成 403 —— 这是有意的：显式回读令牌只给
	// 用户自己的桌面界面或显式切到 readwrite 的调用方（不让只读 AI 顺手取密码）。
	nonDesktop := httptest.NewRecorder()
	s.Handler().ServeHTTP(nonDesktop, localReq(httptest.NewRequest(http.MethodPost,
		"/api/lan-token/reveal", strings.NewReader(`{"confirm":true}`))))
	if nonDesktop.Code != http.StatusForbidden {
		t.Fatalf("只读档下非桌面 reveal 应 403：%d %s", nonDesktop.Code, nonDesktop.Body.String())
	}

	code, revealed := postAsDesktop(t, s, "/api/lan-token/reveal", map[string]any{"confirm": true})
	if code != http.StatusOK {
		t.Fatalf("桌面端 POST /api/lan-token/reveal 应 200：%d %v", code, revealed)
	}
	if revealed["token"] != tok {
		t.Fatalf("reveal 应返回当前令牌：%v want=%q", revealed, tok)
	}
}

// TestSettingsServicePortRoundTrip：可调服务端口能存能读，restartRequired 只在值变化时为 true。
func TestSettingsServicePortRoundTrip(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})

	// 1) servicePort=9000 → 200，绑定类变化要提示重启，响应里能读回
	code, resp := post(t, s, "/api/settings", map[string]any{"servicePort": 9000})
	if code != http.StatusOK {
		t.Fatalf("保存 servicePort 应 200：%d %v", code, resp)
	}
	if resp["restartRequired"] != true {
		t.Fatalf("servicePort 变化应 restartRequired=true：%v", resp)
	}
	if saved := settingsMap(t, resp); saved["servicePort"] != float64(9000) {
		t.Fatalf("servicePort 没保存：%v", saved)
	}

	// 2) 再存同一个值 → 没变化，不提示重启
	code, resp = post(t, s, "/api/settings", map[string]any{"servicePort": 9000})
	if code != http.StatusOK || resp["restartRequired"] != false {
		t.Fatalf("servicePort 没变应 restartRequired=false：%d %v", code, resp)
	}

	// 3) 落库检查：重新读 /api/state 能看到 9000
	_, body := getDesktop(t, s, "/api/state")
	if saved := settingsMap(t, body); saved["servicePort"] != float64(9000) {
		t.Fatalf("/api/state 应读出 servicePort=9000：%v", saved)
	}

	// 4) 改回 0（自动）→ 又变化，提示重启；0 带 omitempty，序列化时省略
	code, resp = post(t, s, "/api/settings", map[string]any{"servicePort": 0})
	if code != http.StatusOK || resp["restartRequired"] != true {
		t.Fatalf("改回自动应 restartRequired=true：%d %v", code, resp)
	}
	_, body = getDesktop(t, s, "/api/state")
	if _, exists := settingsMap(t, body)["servicePort"]; exists {
		t.Fatalf("0 应省略 servicePort：%v", settingsMap(t, body))
	}
}

// TestSettingsServicePortValidation：越界端口必须 400 invalid_param，且不写库。
func TestSettingsServicePortValidation(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	cases := []struct {
		name string
		port int
	}{
		{"超上限 65536", 65536},
		{"负数 -1", -1},
	}
	for _, c := range cases {
		code, resp := post(t, s, "/api/settings", map[string]any{"servicePort": c.port})
		if code != http.StatusBadRequest {
			t.Fatalf("%s：应 400，实际 %d %v", c.name, code, resp)
		}
		if resp["error"] != "invalid_param" {
			t.Fatalf("%s：错误码应为 invalid_param：%v", c.name, resp)
		}
	}
	_, body := getDesktop(t, s, "/api/state")
	if _, exists := settingsMap(t, body)["servicePort"]; exists {
		t.Fatalf("非法 servicePort 不该写库：%v", settingsMap(t, body))
	}
}
