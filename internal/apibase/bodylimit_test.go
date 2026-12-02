package apibase

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// decodeTest 用零值 Server 调 Decode（Decode 只依赖方法/请求体，不碰 Server 字段），
// 返回 (是否通过, 状态码, 响应体)。
func decodeTest(t *testing.T, method, body string) (bool, int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, "/api/test", strings.NewReader(body))
	var dst map[string]any
	ok := (&Server{}).Decode(rec, req, &dst)
	var resp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if ok && rec.Code == 0 {
		// 成功路径 Decode 不写响应：Recorder 默认 200 才是「未写」的正确读法。
		rec.Code = http.StatusOK
	}
	return ok, rec.Code, resp
}

// T79：超过 1MB 的请求体必须 400。
//
// 关键构造：前 1MB 本身就是合法 JSON（{"a":1} + 一大段空白），整体超过 1MB。
// 旧实现用 LimitReader 截断后 Unmarshal 会成功 → 静默 200，请求体被悄悄改写；
// 新实现必须先判长度、直接 400。
func TestDecodeRejectsOversizedBody(t *testing.T) {
	body := `{"a":1}` + strings.Repeat(" ", MaxBodyBytes)
	if len(body) <= MaxBodyBytes {
		t.Fatalf("测试构造错误：body 长度 %d 未超过上限 %d", len(body), MaxBodyBytes)
	}
	ok, code, resp := decodeTest(t, http.MethodPost, body)
	if ok {
		t.Fatal("超过 1MB 的请求体不该被接受（旧实现会静默截断成合法 JSON）")
	}
	if code != http.StatusBadRequest {
		t.Fatalf("超限请求体应 400，实际 %d", code)
	}
	if resp["error"] != "invalid_param" {
		t.Fatalf("错误码应为 invalid_param，实际 %v", resp)
	}
}

// 正好 1MB 的合法请求体不受影响（上限包含边界值）。
func TestDecodeAcceptsExactlyMaxBody(t *testing.T) {
	pad := MaxBodyBytes - len(`{"s":""}`)
	body := `{"s":"` + strings.Repeat("a", pad) + `"}`
	if len(body) != MaxBodyBytes {
		t.Fatalf("测试构造错误：body 长度 %d，期望 %d", len(body), MaxBodyBytes)
	}
	ok, code, resp := decodeTest(t, http.MethodPost, body)
	if !ok {
		t.Fatalf("正好 1MB 的合法请求体应通过，实际 code=%d resp=%v", code, resp)
	}
}

// 正常小请求与空 body 照常通过（体积闸不误伤常规调用）。
func TestDecodeAllowsNormalRequests(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/test", strings.NewReader(`{"id":"task-1"}`))
	var dst map[string]any
	if ok := (&Server{}).Decode(rec, req, &dst); !ok {
		t.Fatalf("正常请求体应通过，实际 %d %s", rec.Code, rec.Body.String())
	}
	if dst["id"] != "task-1" {
		t.Fatalf("请求体应被解析：%v", dst)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/test", nil)
	dst = nil
	if ok := (&Server{}).Decode(rec, req, &dst); !ok {
		t.Fatalf("空 body 应通过（当零值处理），实际 %d %s", rec.Code, rec.Body.String())
	}
}

// GET 等非 POST 方法不读 body：仍然 405，不受体积闸影响。
func TestDecodeNonPostMethod(t *testing.T) {
	ok, code, resp := decodeTest(t, http.MethodGet, strings.Repeat("a", MaxBodyBytes+1))
	if ok {
		t.Fatal("GET 不该被 Decode 接受")
	}
	if code != http.StatusMethodNotAllowed {
		t.Fatalf("GET 应 405，实际 %d", code)
	}
	if resp["error"] != "method_not_allowed" {
		t.Fatalf("错误码应为 method_not_allowed，实际 %v", resp)
	}
}
