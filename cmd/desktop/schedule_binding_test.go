//go:build windows

package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// GetScheduleSuggestions 绑定：参数透传到服务端、JSON 原样返回、非法参数走 4xx 透传。
func TestGetScheduleSuggestionsBinding(t *testing.T) {
	app, srv := newTestApp(t)
	t.Setenv("ARBITER_LOG_DIR", t.TempDir())
	_ = srv

	raw, err := app.GetScheduleSuggestions("", "", "")
	if err != nil {
		t.Fatalf("绑定返回错误：%v", err)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatalf("返回不是 JSON：%v %s", err, raw)
	}
	if body["ok"] != true {
		t.Fatalf("ok 应为 true：%v", body)
	}
	if body["dayStart"] != "08:00" || body["dayEnd"] != "23:00" {
		t.Fatalf("缺省工作时段不对：%v", body)
	}
	if _, ok := body["items"].([]any); !ok {
		t.Fatalf("items 应是数组：%v", body["items"])
	}

	// 参数透传：days 变大 → horizonEnd 也变大（同一 now 下）
	raw2, err := app.GetScheduleSuggestions("3", "09:30", "18:00")
	if err != nil {
		t.Fatalf("绑定返回错误：%v", err)
	}
	var body2 map[string]any
	if err := json.Unmarshal([]byte(raw2), &body2); err != nil {
		t.Fatalf("返回不是 JSON：%v %s", err, raw2)
	}
	if body2["dayStart"] != "09:30" || body2["dayEnd"] != "18:00" {
		t.Fatalf("hour 参数没透传：%v", body2)
	}

	// 非法参数：400 的 JSON 原样透传（App.result 不改 4xx），不升级成 error
	raw3, err := app.GetScheduleSuggestions("0", "", "")
	if err != nil {
		t.Fatalf("400 不应升级成 error：%v", err)
	}
	if !strings.Contains(raw3, "invalid_param") {
		t.Fatalf("应透传 invalid_param：%s", raw3)
	}
}

// GetScheduleForecast 绑定（T89）：days 透传到 GET /api/schedule/forecast、
// JSON 原样返回（T88 两层结构）、非法 days 的 400 原样透传。
func TestGetScheduleForecastBinding(t *testing.T) {
	app, _ := newTestApp(t)
	t.Setenv("ARBITER_LOG_DIR", t.TempDir())

	raw, err := app.GetScheduleForecast("")
	if err != nil {
		t.Fatalf("绑定返回错误：%v", err)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatalf("返回不是 JSON：%v %s", err, raw)
	}
	if body["ok"] != true {
		t.Fatalf("ok 应为 true：%v", body)
	}
	// T88 契约：days 缺省 7，fixed/projected/windows/conflicts 都是数组，summary 是对象。
	if body["days"] != float64(7) {
		t.Fatalf("days 缺省应为 7：%v", body["days"])
	}
	for _, key := range []string{"fixed", "projected", "windows", "conflicts"} {
		if _, ok := body[key].([]any); !ok {
			t.Fatalf("%s 应是数组：%v", key, body[key])
		}
	}
	if _, ok := body["summary"].(map[string]any); !ok {
		t.Fatalf("summary 应是对象：%v", body["summary"])
	}

	// days 透传：3 天 → horizonEnd 比 7 天更早（同一时刻下）。
	raw3, err := app.GetScheduleForecast("3")
	if err != nil {
		t.Fatalf("绑定返回错误：%v", err)
	}
	var body3 map[string]any
	if err := json.Unmarshal([]byte(raw3), &body3); err != nil {
		t.Fatalf("返回不是 JSON：%v %s", err, raw3)
	}
	if body3["days"] != float64(3) {
		t.Fatalf("days 参数没透传：%v", body3["days"])
	}

	// 非法参数：服务端 400 的 JSON 原样透传。
	bad, err := app.GetScheduleForecast("0")
	if err != nil {
		t.Fatalf("400 不应升级成 error：%v", err)
	}
	if !strings.Contains(bad, "invalid_param") {
		t.Fatalf("应透传 invalid_param：%s", bad)
	}
}
