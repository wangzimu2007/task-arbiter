package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 影子模式：读放行、写只记录不执行。
func TestShadowHandlerBlocksWrites(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "shadow.log")

	called := 0
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called++
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"real":true}`))
	})
	h := ShadowHandler(inner, logPath)

	// 写请求：不应进业务 handler
	req := httptest.NewRequest(http.MethodPost, "/api/acquire", strings.NewReader(`{"id":"task-1"}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if called != 0 {
		t.Fatalf("写请求不该落到业务 handler，实际被调用 %d 次", called)
	}
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"shadow":true`) {
		t.Fatalf("影子响应不对：%d %s", rec.Code, rec.Body.String())
	}

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("没写影子日志：%v", err)
	}
	text := string(raw)
	for _, want := range []string{"/api/acquire", "task-1", "POST"} {
		if !strings.Contains(text, want) {
			t.Fatalf("影子日志缺 %q：%s", want, text)
		}
	}

	// 读请求：应放行
	req2 := httptest.NewRequest(http.MethodGet, "/api/state", nil)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if called != 1 || !strings.Contains(rec2.Body.String(), `"real":true`) {
		t.Fatalf("读请求应放行：called=%d body=%s", called, rec2.Body.String())
	}
}

// 影子日志落盘失败也不能让请求失败（演练优先于统计）。
func TestShadowHandlerSurvivesBadLogPath(t *testing.T) {
	h := ShadowHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}), "\x00bad\x00/path.log")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/tasks", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("日志写不了也应返回 200 影子响应，实际 %d", rec.Code)
	}
}

// ---------- T78：影子日志脱敏 ----------

// shadowRecord 是影子日志一行的最小结构（多余字段忽略）。
type shadowRecord struct {
	Method     string  `json:"method"`
	Path       string  `json:"path"`
	Query      string  `json:"query"`
	Body       *string `json:"body"`
	BodyBytes  int     `json:"bodyBytes"`
	BodySHA256 string  `json:"bodySHA256"`
}

// shadowPost 发一条写请求穿过 ShadowHandler（影子里不执行，只要 200 shadow 响应）。
func shadowPost(t *testing.T, h http.Handler, target, body string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"shadow":true`) {
		t.Fatalf("影子写请求应返回 200 shadow：%d %s", rec.Code, rec.Body.String())
	}
}

// readShadowRecords 按行解析影子日志。
func readShadowRecords(t *testing.T, logPath string) []shadowRecord {
	t.Helper()
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("没写影子日志：%v", err)
	}
	var out []shadowRecord
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var rec shadowRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("影子日志行不是 JSON：%v %q", err, line)
		}
		out = append(out, rec)
	}
	return out
}

// TestShadowLogRedactsSensitivePayloads：T78 —— 密码/渠道密钥/订阅令牌/非 JSON 原文
// 都不能进 logs/shadow-writes.log；普通字段仍记录（影子演练要靠它看请求形状）。
func TestShadowLogRedactsSensitivePayloads(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "shadow.log")
	h := ShadowHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}), logPath)

	const (
		password    = "T78-Guard-Passphrase-9f3a"
		appSecret   = "T78-HW-APP-SECRET-8b1c"
		deviceToken = "T78-HW-DEVICE-TOKEN-2d4e"
		icsToken    = "T78-ICS-SUBSCRIBE-TOKEN-7a6f"
		plainSecret = "T78-NONJSON-PASSWORD-5c0d"
	)

	// 1) 强杀开关密码（/api/preempt/guard/enable 的 body）
	shadowPost(t, h, "/api/preempt/guard/enable", `{"password":"`+password+`","ttlMin":5}`)
	// 2) 通知渠道密钥（config 整块敏感）
	shadowPost(t, h, "/api/notify/channels",
		`{"type":"huaweipush","name":"鸿蒙推送","config":{"appsecret":"`+appSecret+
			`","devicetoken":"`+deviceToken+`"}}`)
	// 3) 日历订阅令牌（写请求带 ?token=）
	shadowPost(t, h, "/api/ics?token="+icsToken+"&include=calendar", `{}`)
	// 4) 普通字段仍记录
	shadowPost(t, h, "/api/tasks", `{"title":"T78 普通任务","resources":["cpu"]}`)
	// 5) 非 JSON body：只记长度 + 摘要
	shadowPost(t, h, "/api/tasks", "password="+plainSecret+"&note=明文")

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("没写影子日志：%v", err)
	}
	text := string(raw)
	for _, secret := range []string{password, appSecret, deviceToken, icsToken, plainSecret} {
		if strings.Contains(text, secret) {
			t.Fatalf("影子日志泄漏敏感原值 %q：%s", secret, text)
		}
	}
	if strings.Count(text, "[REDACTED]") < 3 {
		t.Fatalf("应出现 [REDACTED] 占位符：%s", text)
	}

	recs := readShadowRecords(t, logPath)
	if len(recs) != 5 {
		t.Fatalf("应记 5 条影子记录，实际 %d：%+v", len(recs), recs)
	}
	// guard：密码被替换，普通字段 ttlMin 保留。
	if recs[0].Body == nil ||
		!strings.Contains(*recs[0].Body, `"password":"[REDACTED]"`) ||
		!strings.Contains(*recs[0].Body, `"ttlMin":5`) {
		t.Fatalf("guard body 脱敏不对：%v", recs[0].Body)
	}
	// 渠道：config 整块替换（内部 appsecret/devicetoken 不再出现）。
	if recs[1].Body == nil || !strings.Contains(*recs[1].Body, `"config":"[REDACTED]"`) {
		t.Fatalf("渠道 config 应整块脱敏：%v", recs[1].Body)
	}
	// query：令牌值替换，其它参数原样保留。
	if recs[2].Query != "token=[REDACTED]&include=calendar" {
		t.Fatalf("query 脱敏不对：%q", recs[2].Query)
	}
	// 普通字段保留。
	if recs[3].Body == nil || !strings.Contains(*recs[3].Body, "T78 普通任务") {
		t.Fatalf("普通字段应记录：%v", recs[3].Body)
	}
	// 非 JSON：没有 body 原文，只有长度 + SHA-256。
	if recs[4].Body != nil {
		t.Fatalf("非 JSON body 不该记录原文：%v", *recs[4].Body)
	}
	if len(recs[4].BodySHA256) != 64 || recs[4].BodyBytes == 0 {
		t.Fatalf("非 JSON body 应记长度+摘要：%+v", recs[4])
	}
}
