package notify

// 渠道模型 / 脱敏视图的纯规则测试（T42）。

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// parseTestClock 把 "HH:MM" 解析成当天时间（测试免打扰用）。
func parseTestClock(t *testing.T, s string) time.Time {
	t.Helper()
	tt, err := time.ParseInLocation("15:04", s, time.Local)
	if err != nil {
		t.Fatalf("解析时间 %q 失败：%v", s, err)
	}
	return tt
}

func TestSeverityHelpers(t *testing.T) {
	if !ValidSeverity("") || !ValidSeverity("info") || !ValidSeverity("WARN") {
		t.Fatal("合法严重级别被拒")
	}
	if ValidSeverity("fatal") {
		t.Fatal("非法严重级别应被拒")
	}
	if NormalizeSeverity("bogus") != SeverityInfo {
		t.Fatal("未知级别应兜底为 info")
	}
	if SeverityRank(SeverityCritical) <= SeverityRank(SeverityWarn) {
		t.Fatal("critical 应排 warn 之后")
	}
}

func TestChannelIDValidation(t *testing.T) {
	valid := []string{"ch-1", "serverchan-legacy", "a", "ch_1.2"}
	for _, id := range valid {
		if err := ValidateChannelID(id); err != nil {
			t.Fatalf("合法 id %q 被拒：%v", id, err)
		}
	}
	invalid := []string{"", "Ch-1", "-x", "ch 1", "ch/1", strings.Repeat("a", MaxChannelIDLen+1)}
	for _, id := range invalid {
		if err := ValidateChannelID(id); err == nil {
			t.Fatalf("非法 id %q 应被拒", id)
		}
	}
	if id := NewChannelID(); !strings.HasPrefix(id, "ch-") || ValidateChannelID(id) != nil {
		t.Fatalf("自动生成的 id 不合法：%q", id)
	}
}

func TestChannelValidate(t *testing.T) {
	base := Channel{
		ID:          "ch-test",
		Type:        "webhook",
		Name:        "测试",
		Enabled:     true,
		MinSeverity: "info",
		Config:      map[string]string{"url": "https://example.com/hook"},
	}
	if _, err := base.Validate(); err != nil {
		t.Fatalf("合法渠道被拒：%v", err)
	}
	cases := []struct {
		name string
		mut  func(*Channel)
	}{
		{"空名称", func(c *Channel) { c.Name = " " }},
		{"坏类型", func(c *Channel) { c.Type = "carrier-pigeon" }},
		{"坏级别", func(c *Channel) { c.MinSeverity = "fatal" }},
		{"只填一半免打扰", func(c *Channel) { c.QuietHours.From = "23:00" }},
		{"未知配置键", func(c *Channel) { c.Config = map[string]string{"url": "https://example.com/hook", "urlx": "x"} }},
		{"http 公网", func(c *Channel) { c.Config = map[string]string{"url": "http://example.com/hook"} }},
	}
	for _, tc := range cases {
		ch := base
		ch.Config = map[string]string{"url": "https://example.com/hook"}
		tc.mut(&ch)
		if _, err := ch.Validate(); err == nil {
			t.Fatalf("%s：应校验失败", tc.name)
		}
	}
	// 类型别名：wecom / type=webhook+preset 都合法。
	wecom := base
	wecom.Type = "wecom"
	if _, err := wecom.Validate(); err != nil {
		t.Fatalf("wecom 别名应合法：%v", err)
	}
	withPreset := base
	withPreset.Config = map[string]string{"url": "https://example.com/hook", "preset": "slack"}
	if _, err := withPreset.Validate(); err != nil {
		t.Fatalf("webhook+preset 应合法：%v", err)
	}
	mismatch := base
	mismatch.Type = "wecom"
	mismatch.Config = map[string]string{"url": "https://example.com/hook", "preset": "slack"}
	if _, err := mismatch.Validate(); err == nil {
		t.Fatal("type 与 preset 不一致应被拒")
	}
}

// TestChannelSummaryRedaction 钉住安全边界：摘要里绝不能出现完整密钥/URL。
func TestChannelSummaryRedaction(t *testing.T) {
	const token = "SCT-super-secret-token-9876"
	ch := Channel{
		ID: "ch-wechat", Type: "serverchan", Name: "微信", Enabled: true,
		MinSeverity: "warn",
		Config:      map[string]string{"url": "https://sctapi.ftqq.com/" + token + ".send"},
	}
	summary := ch.Summary()
	if !summary.Configured {
		t.Fatal("合法配置应标记 configured=true")
	}
	if summary.Hint != "sctapi.ftqq.com…9876" {
		t.Fatalf("提示应为「主机名 + key 末 4 位」，实际 %q", summary.Hint)
	}
	raw, err := json.Marshal(summary)
	if err != nil {
		t.Fatalf("序列化摘要失败：%v", err)
	}
	text := string(raw)
	if strings.Contains(text, token) {
		t.Fatalf("摘要泄漏了完整 token：%s", text)
	}
	if strings.Contains(text, "secret") || strings.Contains(text, "sctapi.ftqq.com/") {
		t.Fatalf("摘要泄漏了 URL 路径：%s", text)
	}
	// 未知 token 类渠道：只给末 4 位。
	push := Channel{ID: "ch-p", Type: "pushplus", Name: "P", Enabled: true, Config: map[string]string{"token": "abcdef123456"}}
	ph := push.Summary()
	if strings.Contains(ph.Hint, "abcdef") || !strings.HasSuffix(ph.Hint, "3456") {
		t.Fatalf("pushplus 提示不应泄漏前段：%q", ph.Hint)
	}
	if strings.Contains(ph.Hint, "abcdef123456") {
		t.Fatalf("pushplus 提示泄漏完整 token：%q", ph.Hint)
	}
}

func TestQuietHoursActive(t *testing.T) {
	q := QuietHours{From: "23:00", To: "07:00"}
	if !q.Active(parseTestClock(t, "23:30")) || !q.Active(parseTestClock(t, "06:59")) {
		t.Fatal("跨零点免打扰应生效")
	}
	if q.Active(parseTestClock(t, "12:00")) {
		t.Fatal("免打扰时段外不应生效")
	}
	if _, err := (QuietHours{From: "9:00", To: "10:00"}).Validate(); err == nil {
		t.Fatal("非 HH:MM 应校验失败")
	}
}
