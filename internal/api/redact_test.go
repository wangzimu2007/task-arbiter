package api

// T36 敏感字段脱敏：/api/state 与设置接口不再回传 notifyWechatURL；
// settings_updated 审计不写原值；/api/audit 对历史事件做防御性脱敏。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// 测试用密钥：形状与真实 Server酱 URL 一致（只用于断言「响应里绝不出现这个串」）。
const testWechatURL = "https://sctapi.ftqq.com/SCT-T36-SECRET.send"

// rawGet 发本机 GET 并返回原始响应字节（脱敏断言必须看字符串，不能只看解码后的 map）。
func rawLocalGet(t *testing.T, s *Server, path string) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, localReq(httptest.NewRequest(http.MethodGet, path, nil)))
	return rec.Code, rec.Body.String()
}

// TestStateRedactsWechatURL：/api/state 的 settings 不含密钥原值，
// 只暴露 notifyWechatConfigured + notifyWechatHint。
func TestStateRedactsWechatURL(t *testing.T) {
	s := newTestServer(t, &core.State{
		SchemaVersion: 1,
		Settings:      core.Settings{TermStart: "2026-08-24", NotifyWechatURL: testWechatURL},
		Timetable:     core.Timetable{TermStart: "2026-08-24", DefaultPolicy: core.PolicyFree},
		Resources:     map[string]core.Resource{},
	}, core.ProbeResult{})

	code, raw := rawLocalGet(t, s, "/api/state")
	if code != http.StatusOK {
		t.Fatalf("/api/state 应 200：%d", code)
	}
	if strings.Contains(raw, testWechatURL) || strings.Contains(raw, "SCT-T36-SECRET") {
		t.Fatalf("/api/state 不得包含微信推送 URL 原值：%s", raw)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatalf("响应不是 JSON：%v", err)
	}
	settings, _ := body["settings"].(map[string]any)
	if _, has := settings["notifyWechatURL"]; has {
		t.Fatalf("settings 不得出现 notifyWechatURL 字段：%v", settings)
	}
	if settings["notifyWechatConfigured"] != true {
		t.Fatalf("应回 notifyWechatConfigured=true：%v", settings)
	}
	if settings["notifyWechatHint"] != "sctapi.ftqq.com…CRET" {
		t.Fatalf("应回「主机+key 末 4 位」提示 sctapi.ftqq.com…CRET：%v", settings["notifyWechatHint"])
	}
}

// TestStateRedactsWxPusherChannelConfig 钉住新渠道的凭据边界：
// /api/state 的渠道摘要只回 configured/hint，不能出现 apptoken/uids 原值。
func TestStateRedactsWxPusherChannelConfig(t *testing.T) {
	const (
		appToken = "AT-T36-WXPUSHER-APPTOKEN-9876" //nolint:gosec // 测试假凭据
		uids     = "UID-T36-WXPUSHER-UID-1234"
	)
	s := newTestServer(t, nil, core.ProbeResult{})
	code, out := doAPI(t, s, http.MethodPost, "/api/notify/channels", map[string]any{
		"type": "wxpusher", "name": "WxPusher 脱敏测试", "enabled": true,
		"minSeverity": "warn",
		"config":      map[string]string{"apptoken": appToken, "uids": uids},
	}, true)
	if code != http.StatusOK {
		t.Fatalf("建 WxPusher 渠道应 200：%d %v", code, out)
	}
	code, raw := rawLocalGet(t, s, "/api/state")
	if code != http.StatusOK {
		t.Fatalf("/api/state 应 200：%d", code)
	}
	if strings.Contains(raw, appToken) || strings.Contains(raw, uids) {
		t.Fatalf("/api/state 泄漏 WxPusher 凭据：%s", raw)
	}
	var body struct {
		NotifyChannels []map[string]any `json:"notifyChannels"`
	}
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatalf("解析 /api/state 失败：%v", err)
	}
	found := false
	for _, ch := range body.NotifyChannels {
		if ch["type"] != "wxpusher" {
			continue
		}
		found = true
		if ch["configured"] != true {
			t.Fatalf("WxPusher 摘要应 configured=true：%v", ch)
		}
		if _, has := ch["config"]; has {
			t.Fatalf("渠道摘要不得包含 config：%v", ch)
		}
	}
	if !found {
		t.Fatalf("未找到 WxPusher 渠道摘要：%s", raw)
	}
}

// TestPostSettingsResponseRedacted：POST /api/settings 的返回同样走脱敏副本。
func TestPostSettingsResponseRedacted(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	code, resp := postAsDesktop(t, s, "/api/settings", map[string]any{
		"notifyWechatURL": testWechatURL,
	})
	if code != http.StatusOK {
		t.Fatalf("保存设置应 200：%d %v", code, resp)
	}
	raw, _ := json.Marshal(resp)
	if strings.Contains(string(raw), testWechatURL) {
		t.Fatalf("POST /api/settings 返回不得含密钥原值：%s", raw)
	}
	settings, _ := resp["settings"].(map[string]any)
	if _, has := settings["notifyWechatURL"]; has {
		t.Fatalf("POST 返回的 settings 不得出现 notifyWechatURL：%v", settings)
	}
	if settings["notifyWechatConfigured"] != true || settings["notifyWechatHint"] != "sctapi.ftqq.com…CRET" {
		t.Fatalf("POST 返回应带 configured/hint：%v", settings)
	}
}

// TestSettingsSecretUpdateSemantics：不传=不改、空串=清除（脱敏不影响写入语义）。
func TestSettingsSecretUpdateSemantics(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	if code, resp := postAsDesktop(t, s, "/api/settings", map[string]any{
		"notifyWechatURL": testWechatURL,
	}); code != http.StatusOK {
		t.Fatalf("设置 URL 应 200：%d %v", code, resp)
	}

	// 只改别的字段：URL 保持（读回仍是 configured）
	if code, resp := postAsDesktop(t, s, "/api/settings", map[string]any{
		"notifyToast": true,
	}); code != http.StatusOK {
		t.Fatalf("部分更新应 200：%d %v", code, resp)
	}
	_, body := getDesktop(t, s, "/api/state")
	if settings := settingsMap(t, body); settings["notifyWechatConfigured"] != true {
		t.Fatalf("不传 notifyWechatURL 不该清掉已配置值：%v", settings)
	}

	// T36 混版本保护：只传空串（无 clear 标志，旧前端整份回传的形状）= 保持原值
	if code, resp := postAsDesktop(t, s, "/api/settings", map[string]any{
		"notifyWechatURL": "",
	}); code != http.StatusOK {
		t.Fatalf("空串请求应 200：%d %v", code, resp)
	}
	_, body = getDesktop(t, s, "/api/state")
	if settings := settingsMap(t, body); settings["notifyWechatConfigured"] != true {
		t.Fatalf("空串无 clear 标志不得清除已配置 URL：%v", settings)
	}
	if st, err := s.Store.Settings(); err != nil || st.NotifyWechatURL != testWechatURL {
		t.Fatalf("DB 里的 URL 应保持：%q err=%v", st.NotifyWechatURL, err)
	}

	// 显式 clear 标志 = 清除：configured/hint 一起消失
	if code, resp := postAsDesktop(t, s, "/api/settings", map[string]any{
		"notifyWechatClear": true,
	}); code != http.StatusOK {
		t.Fatalf("清除标志应 200：%d %v", code, resp)
	}
	_, body = getDesktop(t, s, "/api/state")
	settings := settingsMap(t, body)
	for _, k := range []string{"notifyWechatURL", "notifyWechatConfigured", "notifyWechatHint"} {
		if _, has := settings[k]; has {
			t.Fatalf("清空后不该出现 %q：%v", k, settings)
		}
	}

	// 落库语义仍是「不传=不改」：清空后只改 toast，URL 应保持空
	if code, _ := postAsDesktop(t, s, "/api/settings", map[string]any{"notifyToast": false}); code != http.StatusOK {
		t.Fatalf("再改 toast 应 200：%d", code)
	}
	if st, err := s.Store.Settings(); err != nil || st.NotifyWechatURL != "" {
		t.Fatalf("DB 里的 URL 应为空：%q err=%v", st.NotifyWechatURL, err)
	}
}

// TestSettingsAuditRedactsSecret：settings_updated 对敏感字段只记 {field,secret,changed}，
// 不写 from/to；events 与 /api/audit 响应里都不出现原值。
func TestSettingsAuditRedactsSecret(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	if code, resp := postAsDesktop(t, s, "/api/settings", map[string]any{
		"notifyWechatURL": testWechatURL,
	}); code != http.StatusOK {
		t.Fatalf("设置 URL 应 200：%d %v", code, resp)
	}

	events, total, err := s.Store.Events(50, 0, "settings_updated", "", "")
	if err != nil {
		t.Fatalf("读审计事件失败：%v", err)
	}
	if total == 0 || len(events) == 0 {
		t.Fatalf("应写入 settings_updated 事件：total=%d", total)
	}
	detail := events[0].Detail
	if strings.Contains(detail, testWechatURL) || strings.Contains(detail, fromToPlaceholderProbe) {
		t.Fatalf("审计 detail 不得含密钥原值：%s", detail)
	}
	var parsed struct {
		Changes []map[string]any `json:"changes"`
	}
	if err := json.Unmarshal([]byte(detail), &parsed); err != nil {
		t.Fatalf("审计 detail 不是 JSON：%s err=%v", detail, err)
	}
	var found bool
	for _, ch := range parsed.Changes {
		if ch["field"] != "notifyWechatURL" {
			continue
		}
		found = true
		if _, has := ch["from"]; has {
			t.Fatalf("敏感字段审计不该写 from：%v", ch)
		}
		if _, has := ch["to"]; has {
			t.Fatalf("敏感字段审计不该写 to：%v", ch)
		}
		if ch["secret"] != true || ch["changed"] != true {
			t.Fatalf("敏感字段审计应为 {secret:true,changed:true}：%v", ch)
		}
	}
	if !found {
		t.Fatalf("审计 changes 里应包含 notifyWechatURL：%s", detail)
	}

	// /api/audit 响应也不带原值
	code, raw := rawLocalGet(t, s, "/api/audit?kind=settings_updated")
	if code != http.StatusOK {
		t.Fatalf("/api/audit 应 200：%d", code)
	}
	if strings.Contains(raw, testWechatURL) || strings.Contains(raw, fromToPlaceholderProbe) {
		t.Fatalf("/api/audit 不得带出密钥原值：%s", raw)
	}
}

// fromToPlaceholderProbe 是「旧事件里 from/to 会出现的特征串」，用来断言它没被带出去。
const fromToPlaceholderProbe = "legacy-secret-probe"

// TestAuditRedactsLegacyEvent：历史事件里若已存着敏感字段的 from/to，读侧按字段名清洗。
func TestAuditRedactsLegacyEvent(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	legacy := `{"changes":[{"field":"notifyWechatURL","from":"https://old.example/` +
		fromToPlaceholderProbe + `.send","to":"https://new.example/` + fromToPlaceholderProbe + `.send"}],"source":"desktop"}`
	if err := s.Store.InsertEvent("settings_updated", "desktop", legacy, "2026-12-01T20:00:00"); err != nil {
		t.Fatalf("写历史事件失败：%v", err)
	}

	code, raw := rawLocalGet(t, s, "/api/audit?kind=settings_updated")
	if code != http.StatusOK {
		t.Fatalf("/api/audit 应 200：%d", code)
	}
	if strings.Contains(raw, fromToPlaceholderProbe) {
		t.Fatalf("历史事件里的敏感 from/to 应被清洗：%s", raw)
	}
	if !strings.Contains(raw, "[REDACTED]") {
		t.Fatalf("应出现 [REDACTED] 占位符：%s", raw)
	}
	// 非敏感字段的 from/to 不受影响
	normal := `{"changes":[{"field":"notifyToast","from":false,"to":true}],"source":"desktop"}`
	if err := s.Store.InsertEvent("settings_updated", "desktop", normal, "2026-12-01T20:01:00"); err != nil {
		t.Fatalf("写普通事件失败：%v", err)
	}
	_, raw = rawLocalGet(t, s, "/api/audit?kind=settings_updated")
	if !strings.Contains(raw, `from\":false`) || !strings.Contains(raw, `to\":true`) {
		t.Fatalf("普通字段的 from/to 应保留：%s", raw)
	}
}
