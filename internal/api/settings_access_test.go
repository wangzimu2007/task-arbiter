package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
// 这是硬约束"/api/* 现有响应字段不变"：四个新字段都带 omitempty，
// LANAccess=false / AIAccessMode="" / LANPort=0 / ServicePort=0 时序列化结果与加功能前一致。
func TestSettingsDefaultsKeepWireUnchanged(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	code, body := get(t, s, "/api/state")
	if code != http.StatusOK {
		t.Fatalf("/api/state 应 200：%d", code)
	}
	settings := settingsMap(t, body)
	for _, k := range []string{"aiAccessMode", "lanAccess", "lanPort", "servicePort"} {
		if _, exists := settings[k]; exists {
			t.Fatalf("默认设置不该出现字段 %q：%v", k, settings)
		}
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

	// 4) 回到默认：空串 = readwrite，lanAccess=false / lanPort=0
	code, resp = postAsDesktop(t, s, "/api/settings", map[string]any{
		"aiAccessMode": "",
		"lanAccess":    false,
		"lanPort":      0,
	})
	if code != http.StatusOK || resp["restartRequired"] != true {
		t.Fatalf("关掉局域网应 200 且要求重启：%d %v", code, resp)
	}

	// 5) 落库检查：重新读 /api/state 应看到最终值
	_, body := get(t, s, "/api/state")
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
	_, body := get(t, s, "/api/state")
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
	if code, _ := get(t, s, "/api/state"); code != http.StatusOK {
		t.Fatalf("readonly 下 GET /api/state 应放行：%d", code)
	}
	// 非桌面：写被拒 read_only
	code, resp := post(t, s, "/api/approve", map[string]any{"id": "task-x"})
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
	if code, _ := get(t, s, "/api/health"); code != http.StatusOK {
		t.Fatalf("off 下 /api/health 必须放行：%d", code)
	}
}

// TestLANInfoRouteRegistered：/api/lan-info 真的挂在路由表上（不是只有 handler）。
func TestLANInfoRouteRegistered(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	code, body := get(t, s, "/api/lan-info")
	if code != http.StatusOK {
		t.Fatalf("GET /api/lan-info 应 200：%d %v", code, body)
	}
	token, _ := body["token"].(string)
	if len(token) != 64 {
		t.Fatalf("token 应是 64 个 hex 字符：%q", token)
	}
	if urls, ok := body["urls"].([]any); !ok || len(urls) != 0 {
		t.Fatalf("默认设置 urls 应是空数组：%v", body["urls"])
	}

	// 非本机（带合法令牌也不行）：本机专属信息
	req := httptest.NewRequest(http.MethodGet, "/api/lan-info", nil)
	req.RemoteAddr = "192.168.1.50:5000"
	req.Header.Set(apibase.HeaderLANToken, token)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("非本机 GET /api/lan-info 应 403：%d %s", rec.Code, rec.Body.String())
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
	_, body := get(t, s, "/api/state")
	if saved := settingsMap(t, body); saved["servicePort"] != float64(9000) {
		t.Fatalf("/api/state 应读出 servicePort=9000：%v", saved)
	}

	// 4) 改回 0（自动）→ 又变化，提示重启；0 带 omitempty，序列化时省略
	code, resp = post(t, s, "/api/settings", map[string]any{"servicePort": 0})
	if code != http.StatusOK || resp["restartRequired"] != true {
		t.Fatalf("改回自动应 restartRequired=true：%d %v", code, resp)
	}
	_, body = get(t, s, "/api/state")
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
	_, body := get(t, s, "/api/state")
	if _, exists := settingsMap(t, body)["servicePort"]; exists {
		t.Fatalf("非法 servicePort 不该写库：%v", settingsMap(t, body))
	}
}
