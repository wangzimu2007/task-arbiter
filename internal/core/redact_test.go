package core

// T36 脱敏基元单测：Settings 可公开副本、末尾提示、审计 detail 清洗。
// （端到端行为在 internal/api/redact_test.go 与 internal/backup 的导出测试里。）

import (
	"encoding/json"
	"strings"
	"testing"
)

const testSecretURL = "https://sctapi.ftqq.com/CORE-T36-SECRET.send"

// TestSecretHint：空串无提示；≤4 字符只给省略号；更长给末尾 4 位。
func TestSecretHint(t *testing.T) {
	cases := map[string]string{
		"":                            "",
		"   ":                         "",
		"abc":                         "…",
		"abcd":                        "…",
		"https://x.example/abcd.send": "…send",
	}
	for in, want := range cases {
		if got := SecretHint(in); got != want {
			t.Fatalf("SecretHint(%q) = %q，want %q", in, got, want)
		}
	}
}

// TestRedactSettings：「可公开副本」不含密钥原值，只有 configured + hint；
// 序列化后同样不含原值（API 层直接把它放进 JSON 响应）。
func TestRedactSettings(t *testing.T) {
	red := RedactSettings(Settings{
		TermStart:       "2026-08-24",
		NotifyWechatURL: testSecretURL,
		NotifyToast:     true,
	})
	if red.NotifyWechatURL != "" {
		t.Fatalf("可公开副本必须清空 NotifyWechatURL：%q", red.NotifyWechatURL)
	}
	if !red.NotifyWechatConfigured {
		t.Fatal("应标记 notifyWechatConfigured=true")
	}
	if red.NotifyWechatHint != "sctapi.ftqq.com…CRET" {
		t.Fatalf("主机+key 提示不对：%q", red.NotifyWechatHint)
	}
	if red.TermStart != "2026-08-24" || !red.NotifyToast {
		t.Fatalf("非敏感字段应原样保留：%+v", red)
	}
	raw, err := json.Marshal(red)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), testSecretURL) || strings.Contains(string(raw), "CORE-T36-SECRET") {
		t.Fatalf("序列化后不得含密钥原值：%s", raw)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if _, has := m["notifyWechatURL"]; has {
		t.Fatalf("序列化结果不得有 notifyWechatURL：%v", m)
	}
	if m["notifyWechatConfigured"] != true || m["notifyWechatHint"] != "sctapi.ftqq.com…CRET" {
		t.Fatalf("应带 configured/hint：%v", m)
	}

	// 未配置时两个派生字段都省略（默认响应字节与加脱敏前一致）。
	empty, _ := json.Marshal(RedactSettings(Settings{TermStart: "2026-08-24"}))
	for _, k := range []string{"notifyWechatConfigured", "notifyWechatHint", "notifyWechatURL"} {
		if strings.Contains(string(empty), k) {
			t.Fatalf("未配置时不该出现 %q：%s", k, empty)
		}
	}
}

// TestIsSensitiveSettingField：敏感字段名大小写不敏感（历史 detail 可能是手工文本）。
func TestIsSensitiveSettingField(t *testing.T) {
	for _, name := range []string{"notifyWechatURL", "notifywechaturl", " NotifyWechatURL "} {
		if !IsSensitiveSettingField(name) {
			t.Fatalf("%q 应识别为敏感字段", name)
		}
	}
	for _, name := range []string{"", "notifyToast", "termStart"} {
		if IsSensitiveSettingField(name) {
			t.Fatalf("%q 不该识别为敏感字段", name)
		}
	}
}

// TestRedactAuditDetail：结构化清洗（敏感键、field=敏感字段时的 from/to）
// + 非 JSON 文本级兜底 + 非敏感字段不动。
func TestRedactAuditDetail(t *testing.T) {
	// 1) 直接键名命中
	in := `{"notifyWechatURL":"` + testSecretURL + `","source":"desktop"}`
	out := RedactAuditDetail(in)
	if strings.Contains(out, testSecretURL) {
		t.Fatalf("敏感键的值应被替换：%s", out)
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("应出现 [REDACTED]：%s", out)
	}

	// 2) 旧版 settingsDiff 形状：field=敏感字段 → from/to 都替换
	legacy := `{"changes":[{"field":"notifyWechatURL","from":"https://old/x.send","to":"https://new/y.send"}],"source":"desktop"}`
	out = RedactAuditDetail(legacy)
	if strings.Contains(out, "https://old/x.send") || strings.Contains(out, "https://new/y.send") {
		t.Fatalf("历史 from/to 应被清洗：%s", out)
	}
	if strings.Count(out, "[REDACTED]") != 2 {
		t.Fatalf("from/to 都应替换：%s", out)
	}

	// 3) 非敏感字段保持原样
	normal := `{"changes":[{"field":"notifyToast","from":false,"to":true}],"source":"desktop"}`
	if got := RedactAuditDetail(normal); got != normal {
		t.Fatalf("非敏感 detail 不该被改写：\n got=%s\nwant=%s", got, normal)
	}

	// 4) 非 JSON detail：按已知敏感原值做文本级兜底
	plain := "手动导出时看到 URL=" + testSecretURL + " （非 JSON）"
	if got := RedactAuditDetail(plain, testSecretURL); strings.Contains(got, testSecretURL) {
		t.Fatalf("非 JSON detail 也应做文本级替换：%s", got)
	}

	// 5) 空 detail 原样返回
	if got := RedactAuditDetail(""); got != "" {
		t.Fatalf("空 detail 应返回空：%q", got)
	}
}

// TestWechatURLHint：核对提示 = 主机 + key 末 4 位（不是 URL 末尾恒定的 ".send"）。
func TestWechatURLHint(t *testing.T) {
	cases := map[string]string{
		"": "", // 未配置：返回空串（omitempty 省略字段），不是 "…"
		"https://sctapi.ftqq.com/SCT123456ABCD.send": "sctapi.ftqq.com…ABCD",
		"https://push.example.com/hook":              "push.example.com…hook",
		"https://push.example.com/?key=SECRET-9876":  "push.example.com…9876",
		"not a url": "…",
	}
	for in, want := range cases {
		if got := WechatURLHint(in); got != want {
			t.Fatalf("WechatURLHint(%q) = %q，want %q", in, got, want)
		}
	}
}
