package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// TestNotifySettingsDefaultsKeepWireUnchanged：通知设置默认值（通知开、toast 关、无 URL/免打扰）
// 下 /api/state 的 settings 不多出任何字段 —— 守住「既有响应字节不变」的硬约束。
func TestNotifySettingsDefaultsKeepWireUnchanged(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	code, body := getDesktop(t, s, "/api/state")
	if code != http.StatusOK {
		t.Fatalf("/api/state 应 200：%d", code)
	}
	for _, k := range []string{"notifyEnabled", "notifyToast", "notifyWechatURL", "quietFrom", "quietTo", "quietMuteAll"} {
		if _, exists := settingsMap(t, body)[k]; exists {
			t.Fatalf("默认设置不该出现字段 %q：%v", k, settingsMap(t, body))
		}
	}
}

// TestNotifySettingsRoundTrip：六个字段能存能读、立即生效（restartRequired=false），
// 且显式关掉总开关时会落库成 false（*bool 的三态语义）。
func TestNotifySettingsRoundTrip(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	code, resp := postAsDesktop(t, s, "/api/settings", map[string]any{
		"notifyEnabled":   false,
		"notifyToast":     true,
		"notifyWechatURL": "https://sctapi.ftqq.com/SCT123.send",
		"quietFrom":       "23:00",
		"quietTo":         "07:00",
		"quietMuteAll":    true,
	})
	if code != http.StatusOK {
		t.Fatalf("保存通知设置应 200：%d %v", code, resp)
	}
	if resp["restartRequired"] != false {
		t.Fatalf("通知设置立即生效，不该要求重启：%v", resp)
	}
	_, body := getDesktop(t, s, "/api/state")
	saved := settingsMap(t, body)
	for k, want := range map[string]any{
		"notifyEnabled":    false,
		"notifyToast":      true,
		"quietFrom":        "23:00",
		"quietTo":          "07:00",
		"quietMuteAll":     true,
		"notifyWechatHint": "sctapi.ftqq.com…T123", // T36：读回只给「主机+key 末 4 位」，不含原值
	} {
		if saved[k] != want {
			t.Fatalf("%s 没存对：got %v want %v（%v）", k, saved[k], want, saved)
		}
	}
	if saved["notifyWechatConfigured"] != true {
		t.Fatalf("配置了微信 URL 应回 notifyWechatConfigured=true：%v", saved)
	}
	// T36：原始 URL 不再出现在任何 API 响应里
	if _, exists := saved["notifyWechatURL"]; exists {
		t.Fatalf("T36 起 /api/state 不得返回 notifyWechatURL：%v", saved)
	}
	// 再改回默认：notifyEnabled=true 显式存下；toast/免打扰清空后带 omitempty 省略。
	// T36：清密钥必须带 notifyWechatClear:true（空串单独出现 = 保持原值）。
	code, resp = postAsDesktop(t, s, "/api/settings", map[string]any{
		"notifyEnabled":     true,
		"notifyToast":       false,
		"notifyWechatClear": true,
		"quietFrom":         "",
		"quietTo":           "",
		"quietMuteAll":      false,
	})
	if code != http.StatusOK {
		t.Fatalf("清空通知设置应 200：%d %v", code, resp)
	}
	_, body = getDesktop(t, s, "/api/state")
	saved = settingsMap(t, body)
	if saved["notifyEnabled"] != true {
		t.Fatalf("显式开启通知应存成 true：%v", saved)
	}
	for _, k := range []string{"notifyToast", "notifyWechatURL", "quietFrom", "quietTo", "quietMuteAll"} {
		if _, exists := saved[k]; exists {
			t.Fatalf("清空后不该出现字段 %q：%v", k, saved)
		}
	}
}

// TestNotifySettingsPartialUpdateKeepsOthers：只传一个字段时其它通知字段保持原值
// （指针字段的「没传 = 保持」语义；前端底部保存每次都带整份，但 API 用户可能只改一项）。
func TestNotifySettingsPartialUpdateKeepsOthers(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	if code, resp := postAsDesktop(t, s, "/api/settings", map[string]any{
		"quietFrom": "23:00", "quietTo": "07:00",
	}); code != http.StatusOK {
		t.Fatalf("保存免打扰应 200：%d %v", code, resp)
	}
	if code, resp := postAsDesktop(t, s, "/api/settings", map[string]any{"notifyToast": true}); code != http.StatusOK {
		t.Fatalf("只改 toast 应 200：%d %v", code, resp)
	}
	_, body := getDesktop(t, s, "/api/state")
	saved := settingsMap(t, body)
	if saved["notifyToast"] != true || saved["quietFrom"] != "23:00" || saved["quietTo"] != "07:00" {
		t.Fatalf("部分更新不该清掉其它通知字段：%v", saved)
	}
}

// TestNotifySettingsValidation：微信 URL 只收 https / ≤500；免打扰必须是 HH:MM 且两端配对。
func TestNotifySettingsValidation(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	bad := []map[string]any{
		{"notifyWechatURL": "http://sctapi.ftqq.com/x.send"},                   // 只收 https
		{"notifyWechatURL": "sctapi.ftqq.com/x.send"},                          // 无协议
		{"notifyWechatURL": "https://"},                                        // 无主机名
		{"notifyWechatURL": "https://example.com/" + strings.Repeat("a", 501)}, // 超长
		{"quietFrom": "9:00", "quietTo": "07:00"},                              // 缺前导零
		{"quietFrom": "25:00", "quietTo": "07:00"},                             // 时越界
		{"quietFrom": "23:60", "quietTo": "07:00"},                             // 分越界
		{"quietFrom": "23:00"},                                                 // 只填一端
		{"quietTo": "07:00"},                                                   // 只填一端
	}
	for _, body := range bad {
		if code, resp := postAsDesktop(t, s, "/api/settings", body); code != http.StatusBadRequest {
			t.Fatalf("%v 应 400，实际 %d %v", body, code, resp)
		}
	}
	// 合法值：跨零点免打扰 + 强静音开关
	if code, resp := postAsDesktop(t, s, "/api/settings", map[string]any{
		"quietFrom": "23:00", "quietTo": "07:00", "quietMuteAll": true,
	}); code != http.StatusOK {
		t.Fatalf("合法免打扰应 200：%d %v", code, resp)
	}
}

// TestNotifySettingsAuditEvent：改通知设置会写 settings_updated（settingsDiff 反射自动覆盖新字段），
// 前端通知中心据此可以生成「设置已修改」条目（该类事件只进列表、不弹 toast）。
func TestNotifySettingsAuditEvent(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	if code, resp := postAsDesktop(t, s, "/api/settings", map[string]any{"notifyToast": true}); code != http.StatusOK {
		t.Fatalf("保存设置应 200：%d %v", code, resp)
	}
	code, body := getAsDesktop(t, s, "/api/audit?kind=settings_updated&limit=10")
	if code != http.StatusOK {
		t.Fatalf("查审计应 200：%d", code)
	}
	items, _ := body["items"].([]any)
	if len(items) == 0 {
		t.Fatalf("应有 settings_updated 事件：%v", body)
	}
	detail, _ := items[0].(map[string]any)["detail"].(string)
	if !strings.Contains(detail, `"notifyToast"`) || !strings.Contains(detail, `"from":false`) || !strings.Contains(detail, `"to":true`) {
		t.Fatalf("settings_updated 详情应包含 notifyToast 的从→到：%s", detail)
	}
}
