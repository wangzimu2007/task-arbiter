package core

// T78：请求载荷 / 查询串脱敏基元。
//
// 端到端行为（影子日志里搜不到原值）在 internal/api/shadow_test.go。

import (
	"strings"
	"testing"
)

// TestIsSensitivePayloadKey：密码/令牌/密钥类字段名（含命名变体）必须命中；
// 普通业务字段不能误杀（cardKey 这类后缀 key 不算密钥）。
func TestIsSensitivePayloadKey(t *testing.T) {
	sensitive := []string{
		"password", "oldPassword", "newPassword", "passwd", "pwd",
		"token", "deviceToken", "access_token", "refreshToken",
		"secret", "clientSecret", "appSecret", "appsecret",
		"sendkey", "sendKey", "devicetoken",
		"notifyWechatURL", "notify_wechat_url",
		"config", "authorization", "cookie",
		"key", "apiKey", "api_key",
	}
	for _, name := range sensitive {
		if !IsSensitivePayloadKey(name) {
			t.Fatalf("%q 应判为敏感字段", name)
		}
	}
	normal := []string{"title", "resources", "durationMin", "kind", "cardKey", "termStart", "days", "include"}
	for _, name := range normal {
		if IsSensitivePayloadKey(name) {
			t.Fatalf("%q 不该判为敏感字段", name)
		}
	}
	if IsSensitivePayloadKey("") || IsSensitivePayloadKey("   ") {
		t.Fatal("空字段名不该判为敏感")
	}
}

// TestRedactJSONPayload：递归替换敏感键（含嵌套对象/数组）；非 JSON 返回 ok=false。
func TestRedactJSONPayload(t *testing.T) {
	in := `{"title":"普通任务","password":"p@ss","resources":["cpu"],` +
		`"nested":{"appsecret":"APP-SECRET","sendkey":"SEND-KEY"},"list":[{"token":"TOK"}],"ttlMin":5}`
	out, ok := RedactJSONPayload([]byte(in))
	if !ok {
		t.Fatalf("合法 JSON 应解析成功：%s", in)
	}
	for _, leak := range []string{"p@ss", "APP-SECRET", "SEND-KEY", "TOK"} {
		if strings.Contains(out, leak) {
			t.Fatalf("敏感原值 %q 未脱敏：%s", leak, out)
		}
	}
	for _, want := range []string{"普通任务", `"ttlMin":5`, `"cpu"`, "[REDACTED]"} {
		if !strings.Contains(out, want) {
			t.Fatalf("脱敏后应保留 %q：%s", want, out)
		}
	}

	// 非 JSON / 裸标量：一律 ok=false（调用方只记长度+摘要，不记原文）。
	for _, raw := range []string{"", "   ", "password=plain", "just-text", `"just-a-string"`, "42"} {
		if _, ok := RedactJSONPayload([]byte(raw)); ok {
			t.Fatalf("%q 不应被当成结构化 JSON 载荷", raw)
		}
	}
}

// TestRedactQueryString：敏感参数值替换成字面量 [REDACTED]，其它参数与顺序原样保留。
func TestRedactQueryString(t *testing.T) {
	cases := map[string]string{
		"":                                   "",
		"from=2026-01-01&to=2026-01-02":      "from=2026-01-01&to=2026-01-02",
		"token=ICS-SECRET&include=calendar":  "token=[REDACTED]&include=calendar",
		"days=7&key=K&secret=S&sendkey=SEND": "days=7&key=[REDACTED]&secret=[REDACTED]&sendkey=[REDACTED]",
		"%74oken=ICS-SECRET&days=3":          "%74oken=[REDACTED]&days=3",
	}
	for in, want := range cases {
		if got := RedactQueryString(in); got != want {
			t.Fatalf("RedactQueryString(%q) = %q，want %q", in, got, want)
		}
	}
}
