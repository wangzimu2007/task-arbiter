package apibase

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// decodeBody 把 403 响应体解析成 map，并校验是 JSON。
func decodeBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("403 响应不是 JSON：%q", rec.Body.String())
	}
	return body
}

// TestForbiddenReadOnlyHint：readonly 档 403 必须带 hint / suggested_preset / can_switch。
//
// 这条契约给 MCP / DSH 用：拿到 403 才知道「是档位拦的、切 local-write 能解决」，
// 而不是把错误原样丢给用户。error 字段与状态码保持 v1 语义不变。
func TestForbiddenReadOnlyHint(t *testing.T) {
	s := newAccessServer(t, core.Settings{AIAccessMode: AccessModeReadOnly})

	rec := doAccess(s, http.MethodPost, "/api/approve", "127.0.0.1:1234", nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("readonly 下写请求应 403：%d %s", rec.Code, rec.Body.String())
	}
	body := decodeBody(t, rec)
	if body["error"] != "read_only" {
		t.Fatalf("error 字段必须保持 read_only：%v", body["error"])
	}
	if body["hint"] != "当前为只读档，写操作被拦截" {
		t.Fatalf("hint 不符：%v", body["hint"])
	}
	if body["suggested_preset"] != "local-write" {
		t.Fatalf("suggested_preset 应为 local-write：%v", body["suggested_preset"])
	}
	if body["can_switch"] != true {
		t.Fatalf("can_switch 应为 true：%v", body["can_switch"])
	}
	// 只增不串：readonly 提示里不该出现令牌字段。
	if _, ok := body["needs_token"]; ok {
		t.Fatalf("read_only 响应不该带 needs_token：%v", body)
	}
	if len(body) != 4 {
		t.Fatalf("read_only 响应应恰好 4 个字段（error/hint/suggested_preset/can_switch）：%v", body)
	}
}

// TestForbiddenAccessOffHint：off 档 403 建议切回 local-readonly（先放开读）。
func TestForbiddenAccessOffHint(t *testing.T) {
	s := newAccessServer(t, core.Settings{AIAccessMode: AccessModeOff})

	rec := doAccess(s, http.MethodGet, "/api/tasks", "127.0.0.1:1234", nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("off 下 GET /api/tasks 应 403：%d %s", rec.Code, rec.Body.String())
	}
	body := decodeBody(t, rec)
	if body["error"] != "access_off" {
		t.Fatalf("error 字段必须保持 access_off：%v", body["error"])
	}
	if body["hint"] != "AI 访问已关闭" {
		t.Fatalf("hint 不符：%v", body["hint"])
	}
	if body["suggested_preset"] != "local-readonly" {
		t.Fatalf("suggested_preset 应为 local-readonly：%v", body["suggested_preset"])
	}
	if body["can_switch"] != true {
		t.Fatalf("can_switch 应为 true：%v", body["can_switch"])
	}
	if _, ok := body["needs_token"]; ok {
		t.Fatalf("access_off 响应不该带 needs_token：%v", body)
	}
	if len(body) != 4 {
		t.Fatalf("access_off 响应应恰好 4 个字段：%v", body)
	}
}

// TestForbiddenUnauthorizedHint：令牌闸门 403 必须带 needs_token，告诉调用方去读令牌。
func TestForbiddenUnauthorizedHint(t *testing.T) {
	s := newAccessServer(t, core.Settings{})

	// 1) 局域网请求没带令牌 → needs_token
	rec := doAccess(s, http.MethodGet, "/api/tasks", "192.168.1.50:5000", nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("局域网无令牌应 403：%d %s", rec.Code, rec.Body.String())
	}
	body := decodeBody(t, rec)
	if body["error"] != "unauthorized" {
		t.Fatalf("error 字段必须保持 unauthorized：%v", body["error"])
	}
	if body["hint"] != "需要令牌（严格模式或局域网）" {
		t.Fatalf("hint 不符：%v", body["hint"])
	}
	if body["needs_token"] != true {
		t.Fatalf("needs_token 应为 true：%v", body["needs_token"])
	}
	// 令牌缺失不是档位问题：不该建议切档。
	if _, ok := body["suggested_preset"]; ok {
		t.Fatalf("unauthorized 响应不该带 suggested_preset：%v", body)
	}
	if _, ok := body["can_switch"]; ok {
		t.Fatalf("unauthorized 响应不该带 can_switch：%v", body)
	}
	if len(body) != 3 {
		t.Fatalf("unauthorized 响应应恰好 3 个字段（error/hint/needs_token）：%v", body)
	}

	// 2) 错误令牌同样带结构化字段（不是只有"没带"才提示）
	rec = doAccess(s, http.MethodGet, "/api/tasks", "192.168.1.50:5000",
		map[string]string{HeaderLANToken: "deadbeef"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("错误令牌应 403：%d %s", rec.Code, rec.Body.String())
	}
	if b := decodeBody(t, rec); b["needs_token"] != true || b["error"] != "unauthorized" {
		t.Fatalf("错误令牌也应带 needs_token：%v", b)
	}
}
