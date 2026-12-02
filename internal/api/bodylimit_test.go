package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// 发一条超过 1MB 的 POST（以桌面端身份，绕开默认 readonly 访问档；这里验证的是
// 体积闸，不是访问控制）。
func postOversized(t *testing.T, s *Server, path string) (int, map[string]any) {
	t.Helper()
	// JSON 编码后的字符串体 = 1MB 内容 + 引号，稳定超过上限。
	body, err := json.Marshal(strings.Repeat("a", 1<<20))
	if err != nil {
		t.Fatalf("构造请求体失败：%v", err)
	}
	rec := httptest.NewRecorder()
	req := localReq(httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(body))))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(apibase.HeaderClient, apibase.ClientDesktop)
	req.Header.Set(apibase.HeaderDesktopCap, s.DesktopCapability())
	s.Handler().ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// T79 端到端：超过 1MB 的 POST 请求体 → 400 invalid_param；
// 正常小请求照常进入业务逻辑（证明体积闸没有误伤常规调用）。
func TestPostOversizedBodyReturns400(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})

	code, out := postOversized(t, s, "/api/approve")
	if code != http.StatusBadRequest {
		t.Fatalf("超过 1MB 的请求体应 400，实际 %d：%v", code, out)
	}
	if out["error"] != "invalid_param" {
		t.Fatalf("错误码应为 invalid_param，实际 %v", out)
	}

	// 正常请求：结构合法但任务不存在 → 404 task_not_found（没被 400 拦掉）。
	code2, out2 := post(t, s, "/api/approve", map[string]any{"id": "task-missing"})
	if code2 != http.StatusNotFound {
		t.Fatalf("正常请求应进入业务逻辑（404 task_not_found），实际 %d：%v", code2, out2)
	}
}
