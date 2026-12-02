package api

// T52：LAN 读写分离矩阵。
//
// 背景（审计残留）：档位只分了 lan-readonly / lan-write 两档，但需要**逐端点**
// 证明只读档下所有「主机敏感 / 破坏性 / 凭据」端点都被 403，而不是只靠档位文案。
// 本文件把矩阵固化成测试：同一组请求分别在 lan-readonly 与 lan-write 下发一遍。
//
// 约定：请求模拟「同一局域网里的设备」——RemoteAddr 非回环、Host 伪装成回环
// （局域网客户端可以伪造 Host），带正确的 X-Arbiter-Token。中间件第 1 步令牌放行后，
// 才是 AI 访问模式 / handler 级回环判定生效的地方。

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// lanReq 发一个「来自局域网」的请求；headers 里一般带正确令牌。
func lanReq(t *testing.T, s *Server, method, path, body string, headers map[string]string) (int, map[string]any) {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = bytes.NewReader([]byte(body))
	}
	req := httptest.NewRequest(method, path, rdr)
	req.RemoteAddr = "192.168.1.50:5000" // 非回环：局域网客户端
	req.Host = "127.0.0.1:8787"          // 伪造 Host，验证 handler 自己再判回环
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	out := map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// lanModeSettings 返回两档的完整三元组（与 security 包档位表一致）。
func lanModeSettings(write bool) core.Settings {
	mode := "readonly"
	if write {
		mode = "readwrite"
	}
	return core.Settings{AIAccessMode: mode, LocalAuthRequired: true, LANAccess: true}
}

// TestLANReadOnlyMatrix：lan-readonly 档下，局域网设备**只能读**；
// 所有主机敏感 / 破坏性 / 凭据端点一律 403（且响应不含敏感内容）。
func TestLANReadOnlyMatrix(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	seedSettings(t, s, lanModeSettings(false))
	token := s.LANToken()
	auth := map[string]string{apibase.HeaderLANToken: token}

	// 1) 读业务数据：放行（只读档的本意）
	if code, body := lanReq(t, s, http.MethodGet, "/api/state", "", auth); code != http.StatusOK {
		t.Fatalf("lan-readonly 下 GET /api/state 应 200：%d %v", code, body)
	}

	// 2) 敏感端点矩阵：全部 403
	blocked := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"LAN 接入信息（本机专属）", http.MethodGet, "/api/lan-info", ""},
		{"安全档位切换", http.MethodPost, apibase.SecurityPresetPath, `{"name":"lan-write","confirm":true}`},
		{"设置写", http.MethodPost, "/api/settings", `{"lanPort":18787}`},
		{"强制终止", http.MethodPost, "/api/preempt/force-kill", `{"taskId":"x","confirm":true}`},
		{"备份", http.MethodPost, "/api/backup", ``},
		{"恢复", http.MethodPost, "/api/restore", `{"name":"x"}`},
		{"导出", http.MethodPost, "/api/export", ``},
		{"令牌轮换", http.MethodPost, "/api/lan-token/rotate", ``},
		{"令牌回读", http.MethodPost, "/api/lan-token/reveal", `{"confirm":true}`},
		{"进程树上报", http.MethodPost, "/api/processes", `{"rootPid":1}`},
		{"审批", http.MethodPost, "/api/approve", `{"id":"x"}`},
		{"课表写", http.MethodPost, "/api/calendar", `{}`},
		{"登记表写", http.MethodPost, "/api/registry", `{}`},
		{"历史留存设置", http.MethodPost, "/api/settings", `{"historyRetentionDays":30}`},
	}
	for _, c := range blocked {
		code, body := lanReq(t, s, c.method, c.path, c.body, auth)
		if code != http.StatusForbidden {
			t.Fatalf("%s：lan-readonly 下应 403，实际 %d %v", c.name, code, body)
		}
		// 泄露检查：令牌与数据库内容不得出现在响应里
		raw := mustJSON(t, body)
		if bytes.Contains(raw, []byte(token)) {
			t.Fatalf("%s：响应不得包含局域网令牌：%s", c.name, raw)
		}
	}

	// 3) 调度白名单（wrap-task 那几条）：lan-readonly 下仍放行——它们不算数据写。
	code, body := lanReq(t, s, http.MethodPost, "/api/tasks",
		`{"title":"t","durationMin":5,"resources":{"cpu":1}}`, auth)
	if code == http.StatusForbidden {
		t.Fatalf("lan-readonly 下调度白名单 POST /api/tasks 不该被拦：%d %v", code, body)
	}
}

// TestLANWriteMatrix：lan-write 档下局域网设备可以写业务数据，但
// 「只允许本机桌面端」的端点（主机凭据 / 进程终止 / 进程占用 / 安全档位 / 令牌）
// 仍然一律 403 —— 读写分离不等于把主机控制权交给局域网。
func TestLANWriteMatrix(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	seedSettings(t, s, lanModeSettings(true))
	auth := map[string]string{apibase.HeaderLANToken: s.LANToken()}

	// 业务写：放行（lan-write 的本意；空 body 的业务校验错不算权限问题）
	for _, c := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/tasks", `{"title":"t","durationMin":5,"resources":{"cpu":1}}`},
		{http.MethodPost, "/api/calendar", `{}`},
	} {
		if code, body := lanReq(t, s, c.method, c.path, c.body, auth); code == http.StatusForbidden {
			t.Fatalf("lan-write 下 %s %s 不该被权限拦：%d %v", c.method, c.path, code, body)
		}
	}

	// 主机 / 凭据 / 破坏性端点：即使 lan-write 也必须 403
	blocked := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"LAN 接入信息", http.MethodGet, "/api/lan-info", ""},
		{"安全档位切换", http.MethodPost, apibase.SecurityPresetPath, `{"name":"lan-write","confirm":true}`},
		{"关严格模式（放宽）", http.MethodPost, "/api/settings", `{"localAuthRequired":false}`},
		{"强制终止", http.MethodPost, "/api/preempt/force-kill", `{"taskId":"x","confirm":true}`},
		{"令牌轮换", http.MethodPost, "/api/lan-token/rotate", ``},
		{"令牌回读", http.MethodPost, "/api/lan-token/reveal", `{"confirm":true}`},
	}
	for _, c := range blocked {
		code, body := lanReq(t, s, c.method, c.path, c.body, auth)
		if code != http.StatusForbidden {
			t.Fatalf("%s：lan-write 下也应 403，实际 %d %v", c.name, code, body)
		}
	}
}

// mustJSON 把响应体重新编码成字节（泄露检查用）。
func mustJSON(t *testing.T, v map[string]any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("序列化响应失败：%v", err)
	}
	return raw
}
