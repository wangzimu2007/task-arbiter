package api

// T51 审计哈希链校验端点（GET /api/audit/verify）的 HTTP 层测试。
//
// 覆盖：空库/有链的 ok=true 形状、篡改后 ok=false + badIndex、只读档放行、
// 只支持 GET、响应不泄漏 detail（不成为读取审计内容的旁路）。
// 链算法与篡改检测的存储层用例在 internal/store/audit_chain_test.go。

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"

	_ "modernc.org/sqlite"
)

// tamperAuditDB 绕过 store 的方法直接改库（模拟有 DB 写权限的篡改者）。
func tamperAuditDB(t *testing.T, dbPath, query string, args ...any) {
	t.Helper()
	raw, err := sql.Open("sqlite", dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("打开库写连接失败：%v", err)
	}
	defer raw.Close()
	if _, err := raw.Exec(query, args...); err != nil {
		t.Fatalf("篡改库失败：%v", err)
	}
}

func TestAuditVerifyEmptyDB(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	code, body := getDesktop(t, s, "/api/audit/verify")
	if code != 200 {
		t.Fatalf("空库 GET /api/audit/verify 应 200，实际 %d %v", code, body)
	}
	if body["ok"] != true || body["total"] != float64(0) {
		t.Fatalf("空库应 ok=true total=0：%v", body)
	}
}

func TestAuditVerifyOK(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	seedAuditEvents(t, s)

	code, body := getDesktop(t, s, "/api/audit/verify")
	if code != 200 {
		t.Fatalf("GET /api/audit/verify 应 200，实际 %d %v", code, body)
	}
	if body["ok"] != true || body["total"] != float64(6) {
		t.Fatalf("6 条事件应 ok=true total=6：%v", body)
	}
	// 校验结论只回答「链是否完整」，不返回 detail/哈希原值。
	for _, k := range []string{"detail", "items", "prevHash", "eventHash"} {
		if _, found := body[k]; found {
			t.Fatalf("verify 响应不应包含 %q：%v", k, body)
		}
	}
}

func TestAuditVerifyDetectsTamper(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	seedAuditEvents(t, s)
	// 改第 3 条（id=3，链序下标 2）的 detail。
	tamperAuditDB(t, s.Store.Path(), `UPDATE events SET data=? WHERE id=3`,
		`{"actor":"api","detail":"{\"preset\":\"forged\"}"}`)

	code, body := getDesktop(t, s, "/api/audit/verify")
	if code != 200 {
		t.Fatalf("链被破坏时端点仍应 200（ok=false 是校验结论），实际 %d %v", code, body)
	}
	if body["ok"] != false {
		t.Fatalf("篡改后应 ok=false：%v", body)
	}
	if body["badIndex"] != float64(2) {
		t.Fatalf("badIndex 应为 2（按 id 升序、0 起），实际 %v", body["badIndex"])
	}
	if reason, _ := body["reason"].(string); reason == "" {
		t.Fatalf("ok=false 时必须给中文 reason：%v", body)
	}
}

// T51 复审回归（P1）：一次性闸门落地后，清空事件哈希必须被判损坏，端点返回
// ok=false + empty_hash_after_backfill（而不是「尚未补链」或干脆放过）。
func TestAuditVerifyReportsClearedHashesAsCorrupt(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	seedAuditEvents(t, s)
	// 模拟「改内容后把该条起的哈希清空」：一手册篡改，重启也不会重新盖章。
	tamperAuditDB(t, s.Store.Path(), `UPDATE events SET event_hash='' WHERE id>=3`)

	code, body := getDesktop(t, s, "/api/audit/verify")
	if code != 200 || body["ok"] != false {
		t.Fatalf("清空哈希后应 200 + ok=false，实际 %d %v", code, body)
	}
	if body["badIndex"] != float64(2) {
		t.Fatalf("badIndex 应为 2，实际 %v", body["badIndex"])
	}
	reason, _ := body["reason"].(string)
	if !strings.Contains(reason, "empty_hash_after_backfill") {
		t.Fatalf("reason 应包含 empty_hash_after_backfill，实际 %q", reason)
	}
}

func TestAuditVerifyMethodNotAllowed(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	code, body := post(t, s, "/api/audit/verify", map[string]any{})
	if code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/audit/verify 应 405，实际 %d %v", code, body)
	}
	if body["error"] != "method_not_allowed" {
		t.Fatalf("错误码应为 method_not_allowed：%v", body["error"])
	}
}

// 只读档（默认设置 aiAccessMode 为空 = readonly）下，本机 GET 照常放行
// —— 与 GET /api/audit 的访问控制一致。
func TestAuditVerifyReadableInReadOnlyMode(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	seedAuditEvents(t, s)

	code, body := getDesktop(t, s, "/api/audit/verify")
	if code != 200 || body["ok"] != true || body["total"] != float64(6) {
		t.Fatalf("只读档下 GET /api/audit/verify 应 200 且 ok=true：%d %v", code, body)
	}
}

// HEAD 也接受（与 /api/audit 一致：只读端点支持 GET/HEAD）。
func TestAuditVerifyAcceptsHEAD(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	rec := httptest.NewRecorder()
	req := localReq(httptest.NewRequest(http.MethodHead, "/api/audit/verify", nil))
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("HEAD /api/audit/verify 应 200，实际 %d", rec.Code)
	}
}
