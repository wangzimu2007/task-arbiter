package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/api/security"
	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// T19 安全档位预设：预设表完整性 / GET 匹配 / POST 应用 / 二次确认 /
// 非法 name / 非本机 / 只读模式下仍可调用（中间件例外）/ 审计事件 / restartRequired。
//
// 说明：GET 与 POST 都经 s.Handler()，所以这里同时覆盖了 AccessMiddleware 的
// 「预设写接口不受 aiAccessMode 限制」这条例外；业务语义本身在 internal/api/security。

// presetSettings 从响应里取 settings 对象（POST 响应与 /api/state 共用同一个结构）。
func presetSettings(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	st, ok := body["settings"].(map[string]any)
	if !ok {
		t.Fatalf("响应里没有 settings 对象：%v", body)
	}
	return st
}

// boolField 读 map 里的布尔字段：缺省（omitempty 省略的 false）按 false 处理。
func boolField(m map[string]any, key string) bool {
	b, _ := m[key].(bool)
	return b
}

// normMode 与服务端归一规则一致：空串/未知 = readonly。
func normMode(mode string) string {
	switch strings.TrimSpace(mode) {
	case "readwrite":
		return "readwrite"
	case "off":
		return "off"
	}
	return "readonly"
}

// seedSettings 直接写一份设置进测试库（绕过 POST /api/settings，避免默认只读的干扰）。
func seedSettings(t *testing.T, s *Server, settings core.Settings) {
	t.Helper()
	if err := s.Store.Update(func(st *core.State) error {
		st.Settings = settings
		return nil
	}); err != nil {
		t.Fatalf("写测试设置失败：%v", err)
	}
}

// TestSecurityPresetsTableComplete：预设表完整（5 个可应用档位 + 固定顺序/文案/风险/
// 二次确认分级），custom 不是可应用档位，Lookup 对未知名字 / custom 返回 false。
func TestSecurityPresetsTableComplete(t *testing.T) {
	all := security.All()
	wantOrder := []string{
		security.PresetLocalReadOnly, security.PresetLocalWrite, security.PresetOffline,
		security.PresetLANReadOnly, security.PresetLANWrite,
	}
	if len(all) != len(wantOrder) {
		t.Fatalf("预设数量应为 %d，got %d：%v", len(wantOrder), len(all), all)
	}
	for i, p := range all {
		if p.Name != wantOrder[i] {
			t.Fatalf("第 %d 个预设应为 %s，got %s", i, wantOrder[i], p.Name)
		}
		if strings.TrimSpace(p.Label) == "" || strings.TrimSpace(p.Description) == "" || strings.TrimSpace(p.Risk) == "" {
			t.Fatalf("预设 %s 的名称/说明/风险文案不能为空：%+v", p.Name, p)
		}
		if p.Danger != security.DangerLow && p.Danger != security.DangerMedium && p.Danger != security.DangerHigh {
			t.Fatalf("预设 %s 的风险等级非法：%q", p.Name, p.Danger)
		}
	}

	// 目标三元组两两不同：否则 Match 无法唯一映射到档位。
	seen := map[string]string{}
	for _, p := range all {
		key := p.AIAccessMode + "|" + boolKey(p.LocalAuthRequired) + "|" + boolKey(p.LANAccess)
		if other, dup := seen[key]; dup {
			t.Fatalf("预设 %s 与 %s 的三元组相同（%s），Match 会二义", p.Name, other, key)
		}
		seen[key] = p.Name
	}

	// 二次确认分级：只有 A 类 offline 与 D/D+ 类 lan-* 需要 confirm。
	wantConfirm := map[string]bool{
		security.PresetLocalReadOnly: false,
		security.PresetLocalWrite:    false,
		security.PresetOffline:       true,
		security.PresetLANReadOnly:   true,
		security.PresetLANWrite:      true,
	}
	for _, p := range all {
		if p.RequiresConfirm != wantConfirm[p.Name] {
			t.Fatalf("预设 %s RequiresConfirm 应为 %v", p.Name, wantConfirm[p.Name])
		}
		if p.RequiresConfirm && p.Danger != security.DangerHigh {
			t.Fatalf("需要二次确认的档位必须是高风险：%s", p.Name)
		}
	}

	// custom 只是显示态：Lookup 必须拒绝。
	if _, ok := security.Lookup(security.PresetCustom); ok {
		t.Fatalf("custom 不该是可应用档位")
	}
	if _, ok := security.Lookup("bogus"); ok {
		t.Fatalf("未知 slug 不该命中")
	}
	if _, ok := security.Lookup(security.PresetOffline); !ok {
		t.Fatalf("已知 slug 应能命中")
	}
}

func boolKey(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// TestSecurityPresetsGetMatching：GET 返回预设表 + 当前匹配档位（默认 = 本机只读，
// 另外两组三元组分别命中其它档位，不匹配任何档位时返回 custom）。
func TestSecurityPresetsGetMatching(t *testing.T) {
	cases := []struct {
		name     string
		settings core.Settings
		want     string
		wantLbl  string
	}{
		{"默认设置（空串 = readonly）", core.Settings{}, security.PresetLocalReadOnly, "本机只读（推荐）"},
		{"本机可写", core.Settings{AIAccessMode: "readwrite"}, security.PresetLocalWrite, "本机可写"},
		{"离线最严", core.Settings{AIAccessMode: "off", LocalAuthRequired: true}, security.PresetOffline, "离线最严"},
		{"局域网只读", core.Settings{AIAccessMode: "readonly", LocalAuthRequired: true, LANAccess: true}, security.PresetLANReadOnly, "局域网只读共享"},
		{"局域网可写", core.Settings{AIAccessMode: "readwrite", LocalAuthRequired: true, LANAccess: true}, security.PresetLANWrite, "局域网可写共享"},
		{"不匹配 → 自定义", core.Settings{AIAccessMode: "readonly", LANAccess: true}, security.PresetCustom, "自定义"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newTestServer(t, freeState(), goodProbe())
			seedSettings(t, s, c.settings)
			// 严格模式下 GET 也要令牌（现有访问控制语义，预设没有豁免读接口）。
			headers := map[string]string{}
			if c.settings.LocalAuthRequired {
				headers[apibase.HeaderLANToken] = s.LANToken()
			}
			code, body := getWithHeaders(t, s, "/api/security/presets", headers)
			if code != http.StatusOK {
				t.Fatalf("GET 预设应 200：%d %v", code, body)
			}
			if body["current"] != c.want {
				t.Fatalf("current 应为 %s，got %v", c.want, body["current"])
			}
			if body["currentLabel"] != c.wantLbl {
				t.Fatalf("currentLabel 应为 %s，got %v", c.wantLbl, body["currentLabel"])
			}
			presets, ok := body["presets"].([]any)
			if !ok || len(presets) != 5 {
				t.Fatalf("应返回 5 个可应用档位：%v", body["presets"])
			}
			cur, ok := body["settings"].(map[string]any)
			if !ok {
				t.Fatalf("应返回当前设置快照：%v", body["settings"])
			}
			if cur["aiAccessMode"] != normMode(c.settings.AIAccessMode) {
				t.Fatalf("settings.aiAccessMode 应归一后返回（空串=readonly）：%v", cur["aiAccessMode"])
			}
			if boolField(cur, "lanAccess") != c.settings.LANAccess || boolField(cur, "localAuthRequired") != c.settings.LocalAuthRequired {
				t.Fatalf("设置快照不对：%v", cur)
			}
			if _, ok := body["custom"].(map[string]any); !ok {
				t.Fatalf("应返回 custom 显示态：%v", body["custom"])
			}
		})
	}
}

// TestSecurityPresetsApply：POST 逐个应用档位（高风险档位带 confirm），三个开关
// 落到 /api/state，lanPort 保持不变，响应带 name/settings/restartRequired。
func TestSecurityPresetsApply(t *testing.T) {
	cases := []struct {
		preset  string
		confirm bool
		ai      string
		strict  bool
		lan     bool
	}{
		{security.PresetLocalReadOnly, false, "readonly", false, false},
		{security.PresetLocalWrite, false, "readwrite", false, false},
		{security.PresetOffline, true, "off", true, false},
		{security.PresetLANReadOnly, true, "readonly", true, true},
		{security.PresetLANWrite, true, "readwrite", true, true},
	}
	for _, c := range cases {
		t.Run(c.preset, func(t *testing.T) {
			s := newTestServer(t, freeState(), goodProbe())
			// 带一个非默认端口：预设不该隐式改它
			seedSettings(t, s, core.Settings{LANPort: 18787})

			code, body := postAgent(t, s, apibase.SecurityPresetPath, map[string]any{"name": c.preset, "confirm": c.confirm})
			if code != http.StatusOK || body["ok"] != true {
				t.Fatalf("应用档位应 200 ok：%d %v", code, body)
			}
			if body["name"] != c.preset {
				t.Fatalf("响应 name 应为 %s：%v", c.preset, body["name"])
			}
			saved := presetSettings(t, body)
			if saved["aiAccessMode"] != c.ai || boolField(saved, "localAuthRequired") != c.strict || boolField(saved, "lanAccess") != c.lan {
				t.Fatalf("档位没按表应用：%v", saved)
			}
			if saved["lanPort"] != float64(18787) {
				t.Fatalf("lanPort 不该被预设改动：%v", saved["lanPort"])
			}
			// 落库核对：直接读库（高风险档位会打开严格模式/关掉读写，走 /api/state
			// 反而会被访问控制拦住，那是另一层语义，这里要验的是「设置真的存了」）。
			stored, err := s.Store.Settings()
			if err != nil {
				t.Fatalf("读库失败：%v", err)
			}
			if normMode(stored.AIAccessMode) != c.ai || stored.LocalAuthRequired != c.strict || stored.LANAccess != c.lan {
				t.Fatalf("库里没存上档位：%+v", stored)
			}
			if stored.LANPort != 18787 {
				t.Fatalf("库里的 lanPort 被改了：%d", stored.LANPort)
			}
		})
	}
}

// TestSecurityPresetConfirmRequired：高风险档位缺 confirm → 400 confirm_required，
// 且设置不发生任何变化；带 confirm 才生效。
func TestSecurityPresetConfirmRequired(t *testing.T) {
	for _, name := range []string{security.PresetOffline, security.PresetLANReadOnly, security.PresetLANWrite} {
		t.Run(name, func(t *testing.T) {
			s := newTestServer(t, freeState(), goodProbe())
			code, body := postAgent(t, s, apibase.SecurityPresetPath, map[string]any{"name": name})
			if code != http.StatusBadRequest || body["error"] != "confirm_required" {
				t.Fatalf("缺 confirm 应 400 confirm_required：%d %v", code, body)
			}
			// 设置必须还是默认（没有任何半应用）
			_, stateBody := get(t, s, "/api/state")
			if got := settingsMap(t, stateBody); got["aiAccessMode"] != nil {
				t.Fatalf("被拒的档位不该写库：%v", got)
			}
			// 显式 confirm=false 同样 400
			code, body = postAgent(t, s, apibase.SecurityPresetPath, map[string]any{"name": name, "confirm": false})
			if code != http.StatusBadRequest || body["error"] != "confirm_required" {
				t.Fatalf("confirm=false 应 400 confirm_required：%d %v", code, body)
			}
			// 带 confirm=true → 生效
			code, body = postAgent(t, s, apibase.SecurityPresetPath, map[string]any{"name": name, "confirm": true})
			if code != http.StatusOK {
				t.Fatalf("带 confirm 应 200：%d %v", code, body)
			}
		})
	}
}

// TestSecurityPresetInvalidName：custom / 未知 / 空名字 → 400 invalid_param。
func TestSecurityPresetInvalidName(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	for _, name := range []string{security.PresetCustom, "bogus", ""} {
		code, body := postAgent(t, s, apibase.SecurityPresetPath, map[string]any{"name": name})
		if code != http.StatusBadRequest || body["error"] != "invalid_param" {
			t.Fatalf("非法 name %q 应 400 invalid_param：%d %v", name, code, body)
		}
	}
}

// TestSecurityPresetLoopbackOnly：非本机请求不能切档位。
//
// 两层都要拦：中间件先按令牌拦（非本机必带令牌），带对令牌后 handler 再按回环拦。
func TestSecurityPresetLoopbackOnly(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())

	// 1) 不打令牌：Host 先按回环白名单放行（伪装），令牌闸门 403 unauthorized
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, apibase.SecurityPresetPath, strings.NewReader(`{"name":"local-write"}`))
	req.RemoteAddr = "192.0.2.9:5555"
	req.Host = "127.0.0.1:8787"
	req.Header.Set("Content-Type", "application/json")
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "unauthorized") {
		t.Fatalf("非本机无令牌应 403 unauthorized：%d %s", rec.Code, rec.Body.String())
	}

	// 2) 带上正确令牌 + Host 伪装成回环：handler 仍按 RemoteAddr 拒绝。
	//    （局域网客户端可以伪造 Host 头，所以 handler 必须自己再判一次回环，不能只靠 Host 白名单。）
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, apibase.SecurityPresetPath, strings.NewReader(`{"name":"local-write"}`))
	req.RemoteAddr = "192.0.2.9:5555"
	req.Host = "127.0.0.1:8787"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(apibase.HeaderLANToken, s.LANToken())
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "unauthorized") {
		t.Fatalf("非本机（令牌正确但 Host 伪装）应 403 unauthorized：%d %s", rec.Code, rec.Body.String())
	}
}

// TestSecurityPresetEscapeHatchInReadOnly/Off：readonly 与 off 模式下本机代理
// （不带桌面端标记）仍能切档位 —— 否则只读档/代理全禁下就永远切不回来了。
func TestSecurityPresetEscapeHatch(t *testing.T) {
	// readonly（默认空串）：其它写操作被拦，切档位放行
	s := newTestServer(t, freeState(), goodProbe())
	if code, body := postAgent(t, s, "/api/settings", map[string]any{"defaultBufferBefore": 1}); code != http.StatusForbidden || body["error"] != "read_only" {
		t.Fatalf("默认只读下改设置应 403 read_only：%d %v", code, body)
	}
	if code, body := postAgent(t, s, apibase.SecurityPresetPath, map[string]any{"name": "local-write"}); code != http.StatusOK {
		t.Fatalf("默认只读下切档位应放行：%d %v", code, body)
	}

	// off：先切到 offline，此时代理读写全禁且本机也要令牌，但切档位仍必须放行
	if code, body := postAgent(t, s, apibase.SecurityPresetPath, map[string]any{"name": "offline", "confirm": true}); code != http.StatusOK {
		t.Fatalf("切 offline 失败：%d %v", code, body)
	}
	// offline 顺带打开了严格模式：不带令牌的普通写会先被令牌闸门拦（这是访问控制
	// 现有的正确语义），带上令牌后才轮到 AI 访问模式判定为 access_off。
	if code, body := postAgent(t, s, "/api/tasks", map[string]any{"title": "t", "durationMin": 5, "resources": map[string]int{"cpu": 1}}); code != http.StatusForbidden || body["error"] != "unauthorized" {
		t.Fatalf("off + 严格模式下无令牌普通写应 403 unauthorized：%d %v", code, body)
	}
	auth := map[string]string{apibase.HeaderLANToken: s.LANToken()}
	if code, body := postAs(t, s, "/api/tasks", map[string]any{"title": "t", "durationMin": 5, "resources": map[string]int{"cpu": 1}}, auth); code != http.StatusForbidden || body["error"] != "access_off" {
		t.Fatalf("off 模式下普通写应 403 access_off：%d %v", code, body)
	}
	// 逃生口：off + 严格模式下，带令牌仍可切回只读档（且不需要桌面端标记）
	if code, body := postAs(t, s, apibase.SecurityPresetPath, map[string]any{"name": "local-readonly"}, auth); code != http.StatusOK {
		t.Fatalf("off 模式下切回只读应放行（逃生口）：%d %v", code, body)
	}
}

// TestSecurityPresetStrictModeNeedsToken：严格模式下本机切档位也要令牌
// （middleware 第 1 步的现有逻辑，不能被预设例外绕过）。
func TestSecurityPresetStrictModeNeedsToken(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	seedSettings(t, s, core.Settings{LocalAuthRequired: true})

	code, body := postAgent(t, s, apibase.SecurityPresetPath, map[string]any{"name": "local-write"})
	if code != http.StatusForbidden || body["error"] != "unauthorized" {
		t.Fatalf("严格模式下无令牌应 403 unauthorized：%d %v", code, body)
	}

	// 带令牌 → 放行（切档本身允许把严格模式关掉）
	code, body = postAs(t, s, apibase.SecurityPresetPath, map[string]any{"name": "local-write"},
		map[string]string{apibase.HeaderLANToken: s.LANToken()})
	if code != http.StatusOK {
		t.Fatalf("严格模式带令牌应放行：%d %v", code, body)
	}
}

// TestSecurityPresetRestartRequired：只有 lanAccess 变化才要求重启服务。
func TestSecurityPresetRestartRequired(t *testing.T) {
	cases := []struct {
		name     string
		from     core.Settings
		preset   string
		confirm  bool
		wantRest bool
	}{
		{"本机只读 → 局域网只读（lanAccess false→true）", core.Settings{AIAccessMode: "readonly"}, security.PresetLANReadOnly, true, true},
		{"局域网只读 → 局域网可写（lanAccess 不变）", core.Settings{AIAccessMode: "readonly", LocalAuthRequired: true, LANAccess: true}, security.PresetLANWrite, true, false},
		{"离线最严 → 本机只读（lanAccess 不变）", core.Settings{AIAccessMode: "off", LocalAuthRequired: true}, security.PresetLocalReadOnly, false, false},
		{"局域网可写 → 离线最严（lanAccess true→false）", core.Settings{AIAccessMode: "readwrite", LocalAuthRequired: true, LANAccess: true}, security.PresetOffline, true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newTestServer(t, freeState(), goodProbe())
			seedSettings(t, s, c.from)
			// 起始状态可能已开着严格模式：带令牌（默认模式带上也无害）。
			code, body := postAs(t, s, apibase.SecurityPresetPath,
				map[string]any{"name": c.preset, "confirm": c.confirm},
				map[string]string{apibase.HeaderLANToken: s.LANToken()})
			if code != http.StatusOK {
				t.Fatalf("应用档位失败：%d %v", code, body)
			}
			if body["restartRequired"] != c.wantRest {
				t.Fatalf("restartRequired 应为 %v：%v", c.wantRest, body["restartRequired"])
			}
		})
	}
}

// TestSecurityPresetAuditEvent：每次成功应用写一条 security_preset_applied，
// detail 里含 preset / 旧值→新值 / 来源 api / 是否 confirm。
func TestSecurityPresetAuditEvent(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())

	code, body := postAgent(t, s, apibase.SecurityPresetPath, map[string]any{"name": "lan-readonly", "confirm": true})
	if code != http.StatusOK {
		t.Fatalf("应用档位失败：%d %v", code, body)
	}
	events, err := s.Store.RecentEvents(10)
	if err != nil {
		t.Fatalf("读审计事件失败：%v", err)
	}
	if len(events) != 1 {
		t.Fatalf("应写 1 条审计事件，got %d：%+v", len(events), events)
	}
	ev := events[0]
	if ev.Kind != "security_preset_applied" {
		t.Fatalf("kind 应为 security_preset_applied：%q", ev.Kind)
	}
	if ev.Actor != "api" {
		t.Fatalf("actor 应为 api：%q", ev.Actor)
	}
	if ev.At != "2026-11-30T10:00:00" {
		t.Fatalf("at 应使用注入时间：%q", ev.At)
	}
	var detail map[string]any
	if err := json.Unmarshal([]byte(ev.Detail), &detail); err != nil {
		t.Fatalf("detail 应是 JSON：%v（%q）", err, ev.Detail)
	}
	if detail["preset"] != "lan-readonly" || detail["source"] != "api" || detail["confirm"] != true {
		t.Fatalf("审计 detail 缺关键字段：%v", detail)
	}
	from, ok := detail["from"].(map[string]any)
	if !ok || from["aiAccessMode"] != "readonly" || from["localAuthRequired"] != false || from["lanAccess"] != false {
		t.Fatalf("审计 from（旧值）不对：%v", detail["from"])
	}
	to, ok := detail["to"].(map[string]any)
	if !ok || to["aiAccessMode"] != "readonly" || to["localAuthRequired"] != true || to["lanAccess"] != true {
		t.Fatalf("审计 to（新值）不对：%v", detail["to"])
	}

	// 再应用一次（此时严格模式已开：带令牌）：事件只追加，不覆盖
	if code, body := postAs(t, s, apibase.SecurityPresetPath, map[string]any{"name": "local-write"},
		map[string]string{apibase.HeaderLANToken: s.LANToken()}); code != http.StatusOK {
		t.Fatalf("第二次应用失败：%d %v", code, body)
	}
	events, err = s.Store.RecentEvents(10)
	if err != nil {
		t.Fatalf("再读审计事件失败：%v", err)
	}
	if len(events) != 2 {
		t.Fatalf("事件应只增不覆盖：%d", len(events))
	}
}

// TestSecurityPresetEnablingStrictModeCreatesToken：档位把严格模式从关切到开时，
// 必须像 POST /api/settings 一样先把令牌生成出来 —— 否则本机请求此后都要令牌，
// 而令牌还没生成会把用户（和脚本）锁在门外，桌面端也拿不到 ProgramData 副本。
func TestSecurityPresetEnablingStrictModeCreatesToken(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	tokenFile := filepath.Join(filepath.Dir(s.Store.Path()), "lan-token.txt")
	if _, err := os.Stat(tokenFile); err == nil {
		t.Fatalf("测试前置：初始不该已有令牌文件")
	}
	code, body := postAgent(t, s, apibase.SecurityPresetPath, map[string]any{"name": "offline", "confirm": true})
	if code != http.StatusOK {
		t.Fatalf("应用 offline 失败：%d %v", code, body)
	}
	raw, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatalf("开启严格模式时令牌应先落盘：%v", err)
	}
	if got := strings.TrimSpace(string(raw)); len(got) != 64 {
		t.Fatalf("令牌应是 64 个 hex：%q", got)
	}
	// 已有令牌时重复应用不该报错（幂等：只是复用）；此时严格模式已开，要带令牌。
	if code, body := postAs(t, s, apibase.SecurityPresetPath, map[string]any{"name": "local-write"},
		map[string]string{apibase.HeaderLANToken: s.LANToken()}); code != http.StatusOK {
		t.Fatalf("切回 local-write 失败：%d %v", code, body)
	}
}

// TestSecurityPresetsMethodNotAllowed：GET 端点不收 POST，写端点不收 GET。
func TestSecurityPresetsMethodNotAllowed(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	// 默认只读下 POST 读端点会先被访问模式拦成 read_only，那是另一层语义；
	// 这里用桌面端标记直达 handler，验证的是方法校验本身。
	if code, _ := post(t, s, "/api/security/presets", map[string]any{}); code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/security/presets 应 405：%d", code)
	}
	if code, _ := get(t, s, apibase.SecurityPresetPath); code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/security/preset 应 405：%d", code)
	}
}
