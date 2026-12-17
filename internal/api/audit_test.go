package api

// T33 审计日志查询端点（GET /api/audit）的 HTTP 层测试。
//
// 覆盖：空库 / 默认参数 / 分页 / kind 精确与前缀 / actor / since / total 正确 /
// 边界参数 400 / 只支持 GET / 只读档（默认档）下 GET 仍放行。
// store 层的 SQL 语义（排序、坏 JSON 兜底等）由 internal/store/audit_test.go 覆盖。

import (
	"net/url"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// seedAuditEvents 写 6 条事件（kind/actor/时间各不相同），id 顺序 = 写入顺序。
func seedAuditEvents(t *testing.T, s *Server) {
	t.Helper()
	rows := []struct{ kind, actor, detail, at string }{
		{"backup_created", "desktop", `{"name":"a.db"}`, "2026-12-01T09:00:00"},
		{"backup_created", "api", `{"name":"b.db"}`, "2026-12-01T10:00:00"},
		{"security_preset_applied", "api", `{"preset":"offline"}`, "2026-12-01T11:00:00"},
		{"task_priority_pinned", "desktop", `{"id":"t1","pinned":"P0"}`, "2026-12-02T09:00:00"},
		{"task_approved", "desktop", `{"id":"t1","title":"任务"}`, "2026-12-02T10:00:00"},
		{"settings_updated", "api", `{"changes":[]}`, "2026-12-02T11:00:00"},
	}
	for _, r := range rows {
		if err := s.Store.InsertEvent(r.kind, r.actor, r.detail, r.at); err != nil {
			t.Fatalf("写事件失败：%v", err)
		}
	}
}

// auditURL 拼出带 query 的路径（url.Values 负责转义 "+08:00" 里的加号）。
func auditURL(rawQuery string) string {
	if rawQuery == "" {
		return "/api/audit"
	}
	return "/api/audit?" + rawQuery
}

// 空库：200 + 空数组 + total=0 + 默认 limit/offset 回显。
func TestAuditEmptyDB(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	code, body := getDesktop(t, s, "/api/audit")
	if code != 200 {
		t.Fatalf("空库 GET /api/audit 应 200，实际 %d %v", code, body)
	}
	items, ok := body["items"].([]any)
	if !ok || len(items) != 0 {
		t.Fatalf("items 应是空数组，实际 %T %v", body["items"], body["items"])
	}
	if body["total"] != float64(0) || body["limit"] != float64(50) || body["offset"] != float64(0) {
		t.Fatalf("默认 total/limit/offset 不对：%v", body)
	}
}

// 默认查询：新的在前、字段齐全、total 正确。
func TestAuditDefaultQuery(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	seedAuditEvents(t, s)

	code, body := getDesktop(t, s, "/api/audit")
	if code != 200 {
		t.Fatalf("GET /api/audit 应 200，实际 %d %v", code, body)
	}
	items, _ := body["items"].([]any)
	if len(items) != 6 || body["total"] != float64(6) {
		t.Fatalf("应回 6 条 total=6：len=%d total=%v", len(items), body["total"])
	}
	first, _ := items[0].(map[string]any)
	if first["kind"] != "settings_updated" {
		t.Fatalf("应按 id 倒序（最新 settings_updated 在前）：%v", first)
	}
	if first["at"] != "2026-12-02T11:00:00" || first["actor"] != "api" {
		t.Fatalf("at/actor 字段不对：%v", first)
	}
	if first["id"] != float64(6) {
		t.Fatalf("id 应可序列化（6）：%v", first["id"])
	}
	if first["detail"] != `{"changes":[]}` {
		t.Fatalf("detail 应原样带回：%v", first["detail"])
	}
}

// 分页：limit/offset 生效、回显、total 不受影响；越界页空但 total 不变。
func TestAuditPagination(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	seedAuditEvents(t, s)

	code, body := getDesktop(t, s, auditURL("limit=2&offset=2"))
	if code != 200 {
		t.Fatalf("分页查询应 200，实际 %d %v", code, body)
	}
	items, _ := body["items"].([]any)
	if len(items) != 2 || body["total"] != float64(6) {
		t.Fatalf("第 2 页应 2 条、total=6：len=%d total=%v", len(items), body["total"])
	}
	if body["limit"] != float64(2) || body["offset"] != float64(2) {
		t.Fatalf("limit/offset 应回显：%v", body)
	}
	p0, _ := items[0].(map[string]any)
	p1, _ := items[1].(map[string]any)
	if p0["kind"] != "task_priority_pinned" || p1["kind"] != "security_preset_applied" {
		t.Fatalf("第 2 页内容顺序不对：%v / %v", p0["kind"], p1["kind"])
	}

	// 越界页：空数组 + total 仍 6
	_, body = getDesktop(t, s, auditURL("limit=2&offset=99"))
	items, _ = body["items"].([]any)
	if len(items) != 0 || body["total"] != float64(6) {
		t.Fatalf("越界页应空、total=6：len=%d total=%v", len(items), body["total"])
	}
}

// 过滤：kind 精确 / kind 前缀 / actor / since / 组合，且 total 是过滤后的条数。
func TestAuditFilters(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	seedAuditEvents(t, s)

	cases := []struct {
		name   string
		query  string
		want   int
		firstK string
	}{
		{"kind 精确 backup_created", "kind=backup_created", 2, "backup_created"},
		{"kind 前缀 backup*", "kind=backup%2A", 2, "backup_created"},
		{"actor=api", "actor=api", 3, "settings_updated"},
		{"actor=desktop", "actor=desktop", 3, "task_approved"},
		{"组合 backup* + api", "kind=backup%2A&actor=api", 1, "backup_created"},
		{"未知 kind", "kind=no_such_kind", 0, ""},
	}
	for _, c := range cases {
		code, body := getDesktop(t, s, auditURL(c.query))
		if code != 200 {
			t.Fatalf("%s 应 200，实际 %d %v", c.name, code, body)
		}
		items, _ := body["items"].([]any)
		if len(items) != c.want || body["total"] != float64(c.want) {
			t.Fatalf("%s 应 %d 条 total=%d：len=%d total=%v", c.name, c.want, c.want, len(items), body["total"])
		}
		if c.want > 0 {
			first, _ := items[0].(map[string]any)
			if first["kind"] != c.firstK {
				t.Fatalf("%s 首条 kind 应为 %s：%v", c.name, c.firstK, first["kind"])
			}
		}
	}

	// since：从 12-02 本地 0 点起 → 3 条；用本地时区的 RFC3339 构造，避免依赖机器时区。
	since := time.Date(2026, 12, 2, 0, 0, 0, 0, time.Local).Format(time.RFC3339)
	code, body := getDesktop(t, s, auditURL(url.Values{"since": []string{since}}.Encode()))
	if code != 200 {
		t.Fatalf("since 查询应 200，实际 %d %v", code, body)
	}
	if body["total"] != float64(3) {
		t.Fatalf("since=12-02 应 3 条，实际 %v", body["total"])
	}
}

// 参数非法一律 400 invalid_param（不静默按默认值处理）。
func TestAuditRejectsBadParams(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	seedAuditEvents(t, s)

	bad := []string{
		"limit=0", "limit=501", "limit=abc", "limit=-1",
		"offset=-1", "offset=abc",
		"since=2026-12-02", "since=not-a-time",
	}
	for _, q := range bad {
		code, body := getDesktop(t, s, auditURL(q))
		if code != 400 {
			t.Fatalf("%s 应 400，实际 %d %v", q, code, body)
		}
		if body["error"] != "invalid_param" {
			t.Fatalf("%s 错误码应为 invalid_param，实际 %v", q, body["error"])
		}
	}
	// 非法请求之后正常查询不受影响
	if code, body := getDesktop(t, s, "/api/audit?limit=1"); code != 200 || body["total"] != float64(6) {
		t.Fatalf("非法请求后的正常查询不对：%d %v", code, body)
	}

	// POST 不支持
	if code, body := post(t, s, "/api/audit", map[string]any{}); code != 405 {
		t.Fatalf("POST /api/audit 应 405，实际 %d %v", code, body)
	}
}

// 只读档（默认设置 aiAccessMode 为空 = readonly）下，本机 GET 照常放行。
func TestAuditReadableInReadOnlyMode(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})
	seedAuditEvents(t, s)

	// get() 发的是本机、无桌面端标记的 GET：默认 readonly 档下写请求会被 403，
	// 读请求必须仍然放行（T33 的要求：只读档下 GET 允许）。
	code, body := getDesktop(t, s, "/api/audit")
	if code != 200 {
		t.Fatalf("只读档下 GET /api/audit 应 200，实际 %d %v", code, body)
	}
	if body["total"] != float64(6) {
		t.Fatalf("只读档下 total 应 6：%v", body["total"])
	}
}
