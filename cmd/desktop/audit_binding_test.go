//go:build windows

package main

// T33 桌面绑定测试：GetAuditLog 只做转发（GET /api/audit）。验证
// 1) 本地库模式下真能查到审计事件、分页参数生效、total 正确；
// 2) 过滤参数（kind 前缀 / actor / since）真的传到服务端并生效；
// 3) 返回形状满足前端约定（JSON 字符串；只有 5xx 才走 error）；
// 4) 参数非法时服务端 400 原样透传（不是 5xx，不抛 error）。

import (
	"encoding/json"
	"testing"
	"time"
)

// auditResult 是 GET /api/audit 返回体的测试视图。
type auditResult struct {
	Items  []map[string]any `json:"items"`
	Total  int              `json:"total"`
	Limit  int              `json:"limit"`
	Offset int              `json:"offset"`
	Error  string           `json:"error"`
}

// decodeAudit 解析绑定返回的 JSON 字符串。
func decodeAudit(t *testing.T, raw string) auditResult {
	t.Helper()
	var res auditResult
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		t.Fatalf("GetAuditLog 返回不是 JSON：%v %s", err, raw)
	}
	return res
}

// auditFixture 往桌面端本地库里写 4 条事件（2 backup* / 1 task_approved / 1 settings_updated）。
func auditFixture(t *testing.T, app *App) {
	t.Helper()
	rows := []struct{ kind, actor, detail, at string }{
		{"backup_created", "desktop", `{"name":"a.db"}`, "2026-12-01T09:00:00"},
		{"backup_restored", "desktop", `{"name":"a.db"}`, "2026-12-01T10:00:00"},
		{"task_approved", "api", `{"id":"t1"}`, "2026-12-02T09:00:00"},
		{"settings_updated", "desktop", `{"changes":[]}`, "2026-12-02T10:00:00"},
	}
	for _, r := range rows {
		if err := app.db.InsertEvent(r.kind, r.actor, r.detail, r.at); err != nil {
			t.Fatalf("写事件失败：%v", err)
		}
	}
}

func TestGetAuditLogBinding(t *testing.T) {
	app, _ := newTestApp(t)
	auditFixture(t, app)

	// 默认参数：新的在前、总数 4、limit=50 / offset=0（服务端默认值）。
	raw, err := app.GetAuditLog(0, 0, "", "", "")
	if err != nil {
		t.Fatalf("GetAuditLog 失败：%v", err)
	}
	res := decodeAudit(t, raw)
	if res.Total != 4 || len(res.Items) != 4 || res.Limit != 50 || res.Offset != 0 {
		t.Fatalf("默认查询不对：%s", raw)
	}
	if res.Items[0]["kind"] != "settings_updated" {
		t.Fatalf("应按 id 倒序（最新 settings_updated 在前）：%v", res.Items[0])
	}

	// 分页参数：limit=1&offset=1 → 第 2 条；total 不受影响。
	raw, err = app.GetAuditLog(1, 1, "", "", "")
	if err != nil {
		t.Fatalf("分页查询失败：%v", err)
	}
	res = decodeAudit(t, raw)
	if res.Total != 4 || len(res.Items) != 1 || res.Limit != 1 || res.Offset != 1 {
		t.Fatalf("分页参数没生效：%s", raw)
	}
	if res.Items[0]["kind"] != "task_approved" {
		t.Fatalf("offset=1 应取第 2 条：%v", res.Items[0])
	}

	// kind 前缀过滤：backup* → 2 条
	raw, err = app.GetAuditLog(0, 0, "backup*", "", "")
	if err != nil {
		t.Fatalf("kind 过滤失败：%v", err)
	}
	if res = decodeAudit(t, raw); res.Total != 2 || len(res.Items) != 2 {
		t.Fatalf("kind=backup* 应 2 条：%s", raw)
	}

	// actor 过滤：api → 1 条
	raw, err = app.GetAuditLog(0, 0, "", "api", "")
	if err != nil {
		t.Fatalf("actor 过滤失败：%v", err)
	}
	if res = decodeAudit(t, raw); res.Total != 1 || res.Items[0]["kind"] != "task_approved" {
		t.Fatalf("actor=api 应 1 条：%s", raw)
	}

	// since 过滤：12-02 本地 0 点起 → 2 条
	since := time.Date(2026, 12, 2, 0, 0, 0, 0, time.Local).Format(time.RFC3339)
	raw, err = app.GetAuditLog(0, 0, "", "", since)
	if err != nil {
		t.Fatalf("since 过滤失败：%v", err)
	}
	if res = decodeAudit(t, raw); res.Total != 2 {
		t.Fatalf("since=12-02 应 2 条：%s", raw)
	}
}

// 非法参数 → 服务端 400 invalid_param 原样透传（code<500 时 result 不抛 error）。
func TestGetAuditLogBindingBadParam(t *testing.T) {
	app, _ := newTestApp(t)
	raw, err := app.GetAuditLog(0, 0, "", "", "not-a-time")
	if err != nil {
		t.Fatalf("400 不应抛 error（只有 5xx 才抛）：%v", err)
	}
	res := decodeAudit(t, raw)
	if res.Error != "invalid_param" {
		t.Fatalf("非法 since 应返回 invalid_param：%s", raw)
	}
}
