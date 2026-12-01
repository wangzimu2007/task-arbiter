package api

// T33 审计事件写入断言：批准 / 删除 / 设置变更三类关键操作必须留下事件
// （kind + actor + detail「谁/什么/从→到」）。安全档位 / 备份 / 优先级的事件
// 已有各自测试覆盖（security_presets_test.go / backup_test.go / priority_test.go）。

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// recentEventsByKind 返回最近事件里指定 kind 的那些（新的在前），并检查 detail 是合法 JSON。
func recentEventsByKind(t *testing.T, s *Server, kind string) []EventDetail {
	t.Helper()
	events, err := s.Store.RecentEvents(50)
	if err != nil {
		t.Fatalf("RecentEvents 失败：%v", err)
	}
	out := []EventDetail{}
	for _, e := range events {
		if e.Kind != kind {
			continue
		}
		d := EventDetail{Kind: e.Kind, Actor: e.Actor, At: e.At}
		if strings.TrimSpace(e.Detail) != "" {
			if err := json.Unmarshal([]byte(e.Detail), &d.Fields); err != nil {
				t.Fatalf("%s 事件 detail 不是 JSON：%v %q", kind, err, e.Detail)
			}
		}
		out = append(out, d)
	}
	return out
}

// EventDetail 是测试里对一条审计事件的紧凑视图（detail 解成 map）。
type EventDetail struct {
	Kind   string
	Actor  string
	At     string
	Fields map[string]any
}

// 批准 pending 任务要写 task_approved（桌面端 actor=desktop，detail 有 id/title/from→to）；
// 失败（非 pending / 不存在）不写事件。
func TestApproveWritesAuditEvent(t *testing.T) {
	// readwrite 档：既能测桌面端，也能让本机 API（无桌面端标记）批准成功。
	st := prioState()
	st.Settings.AIAccessMode = "readwrite"
	s := newTestServer(t, st, core.ProbeResult{})

	code, body := post(t, s, "/api/approve", map[string]any{"id": "t-long"})
	if code != http.StatusOK {
		t.Fatalf("批准应 200，实际 %d %v", code, body)
	}
	events := recentEventsByKind(t, s, "task_approved")
	if len(events) != 1 {
		t.Fatalf("应写 1 条 task_approved，实际 %d：%+v", len(events), events)
	}
	e := events[0]
	if e.Actor != "desktop" {
		t.Fatalf("桌面端请求 actor 应为 desktop：%q", e.Actor)
	}
	if e.Fields["id"] != "t-long" || e.Fields["title"] != "长任务" {
		t.Fatalf("detail 应含 id/title：%v", e.Fields)
	}
	if e.Fields["from"] != "pending" || e.Fields["to"] != "approved" {
		t.Fatalf("detail 应写清 from→to：%v", e.Fields)
	}

	// 重复批准（409）不写第二条
	if code, _ := post(t, s, "/api/approve", map[string]any{"id": "t-long"}); code != http.StatusConflict {
		t.Fatalf("重复批准应 409，实际 %d", code)
	}
	// 不存在（404）也不写
	if code, _ := post(t, s, "/api/approve", map[string]any{"id": "nope"}); code != http.StatusNotFound {
		t.Fatalf("不存在应 404，实际 %d", code)
	}
	if got := recentEventsByKind(t, s, "task_approved"); len(got) != 1 {
		t.Fatalf("失败请求不应写事件：%+v", got)
	}

	// readwrite 档下本机 API（无桌面端标记）批准 → actor=api。
	// 先把 t-long 改回 pending（上一步已批准过），再换 API 身份批准。
	if err := s.Store.Update(func(state *core.State) error {
		for i := range state.Tasks {
			if state.Tasks[i].ID == "t-long" {
				state.Tasks[i].Status = core.TaskPending
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("重置任务状态失败：%v", err)
	}
	code, body = postAgent(t, s, "/api/approve", map[string]any{"id": "t-long"})
	if code != http.StatusOK {
		t.Fatalf("readwrite 档 API 批准应 200，实际 %d %v", code, body)
	}
	events = recentEventsByKind(t, s, "task_approved")
	if len(events) != 2 || events[0].Actor != "api" {
		t.Fatalf("API 请求 actor 应为 api（新的在前）：%+v", events)
	}
}

// 删除任务要写 task_deleted（HTTP 端点：只读档白名单内，actor 按请求来源区分；
// detail 有 id/title/from→to=deleted）。删除失败不写事件。
func TestTaskDeleteWritesAuditEvent(t *testing.T) {
	s := newTestServer(t, prioState(), core.ProbeResult{})

	// /api/tasks/delete 在只读档白名单里：本机 API（无桌面端标记）可以直接删。
	code, body := postAgent(t, s, "/api/tasks/delete", map[string]any{"id": "t-signin"})
	if code != http.StatusOK {
		t.Fatalf("删除应 200，实际 %d %v", code, body)
	}
	events := recentEventsByKind(t, s, "task_deleted")
	if len(events) != 1 {
		t.Fatalf("应写 1 条 task_deleted，实际 %d：%+v", len(events), events)
	}
	e := events[0]
	if e.Actor != "api" {
		t.Fatalf("本机 API 删除 actor 应为 api：%q", e.Actor)
	}
	if e.Fields["id"] != "t-signin" || e.Fields["title"] != "每日签到" {
		t.Fatalf("detail 应含 id/title：%v", e.Fields)
	}
	if e.Fields["from"] != "approved" || e.Fields["to"] != "deleted" {
		t.Fatalf("detail 应写清 from→to：%v", e.Fields)
	}

	// 桌面端删除 → actor=desktop
	if code, _ := post(t, s, "/api/tasks/delete", map[string]any{"id": "t-pinned"}); code != http.StatusOK {
		t.Fatalf("桌面端删除应 200，实际 %d", code)
	}
	events = recentEventsByKind(t, s, "task_deleted")
	if len(events) != 2 || events[0].Actor != "desktop" || events[0].Fields["id"] != "t-pinned" {
		t.Fatalf("桌面端删除应记 actor=desktop：%+v", events)
	}

	// 不存在 → 404，不写第三条
	if code, _ := post(t, s, "/api/tasks/delete", map[string]any{"id": "nope"}); code != http.StatusNotFound {
		t.Fatalf("删除不存在任务应 404，实际 %d", code)
	}
	if got := recentEventsByKind(t, s, "task_deleted"); len(got) != 2 {
		t.Fatalf("失败删除不应写事件：%+v", got)
	}
}

// 桌面壳 typed DeleteTask（Wails 绑定走这条）也要写同一种 task_deleted 事件（actor=desktop）。
func TestDesktopTypedDeleteWritesAuditEvent(t *testing.T) {
	s := newTestServer(t, prioState(), core.ProbeResult{})
	if _, code := s.DeleteTask("t-pinned"); code != http.StatusOK {
		t.Fatalf("typed DeleteTask 应 200，实际 %d", code)
	}
	events := recentEventsByKind(t, s, "task_deleted")
	if len(events) != 1 || events[0].Actor != "desktop" || events[0].Fields["id"] != "t-pinned" {
		t.Fatalf("typed DeleteTask 应写 actor=desktop 的 task_deleted：%+v", events)
	}
}

// 桌面端应用安全档位：已有事件 security_preset_applied 的 actor 也要按请求来源记
// desktop（T33 修正：以前一律写 "api"，审计日志看不出是用户点的）。
func TestSecurityPresetWritesDesktopActor(t *testing.T) {
	s := newTestServer(t, prioState(), core.ProbeResult{})
	code, body := post(t, s, "/api/security/preset", map[string]any{"name": "local-readonly"})
	if code != http.StatusOK {
		t.Fatalf("应用安全档位应 200，实际 %d %v", code, body)
	}
	events := recentEventsByKind(t, s, "security_preset_applied")
	if len(events) != 1 {
		t.Fatalf("应写 1 条 security_preset_applied，实际 %d：%+v", len(events), events)
	}
	if events[0].Actor != "desktop" {
		t.Fatalf("桌面端应用档位 actor 应为 desktop：%q", events[0].Actor)
	}
	if events[0].Fields["preset"] != "local-readonly" || events[0].Fields["source"] != "desktop" {
		t.Fatalf("detail 应含 preset 与 source=desktop：%v", events[0].Fields)
	}
}

// 改设置要写 settings_updated：detail.changes 里每个字段带 from/to，detail.source 记来源；
// 提交相同值（没有真正变化）不写事件。
func TestSettingsWritesAuditEvent(t *testing.T) {
	s := newTestServer(t, nil, core.ProbeResult{})

	code, body := post(t, s, "/api/settings", map[string]any{
		"historyRetentionDays": 30,
		"defaultBufferBefore":  15,
	})
	if code != http.StatusOK {
		t.Fatalf("改设置应 200，实际 %d %v", code, body)
	}
	events := recentEventsByKind(t, s, "settings_updated")
	if len(events) != 1 {
		t.Fatalf("应写 1 条 settings_updated，实际 %d：%+v", len(events), events)
	}
	e := events[0]
	if e.Actor != "desktop" {
		t.Fatalf("桌面端改设置 actor 应为 desktop：%q", e.Actor)
	}
	if e.Fields["source"] != "desktop" {
		t.Fatalf("detail.source 应为 desktop：%v", e.Fields)
	}
	rawChanges, ok := e.Fields["changes"].([]any)
	if !ok || len(rawChanges) != 2 {
		t.Fatalf("应记录 2 个变化字段：%v", e.Fields["changes"])
	}
	byField := map[string]map[string]any{}
	for _, c := range rawChanges {
		m, _ := c.(map[string]any)
		if f, _ := m["field"].(string); f != "" {
			byField[f] = m
		}
	}
	if c := byField["historyRetentionDays"]; c == nil || c["from"] != float64(0) || c["to"] != float64(30) {
		t.Fatalf("historyRetentionDays 应 0→30：%v", byField["historyRetentionDays"])
	}
	if c := byField["defaultBufferBefore"]; c == nil || c["from"] != float64(0) || c["to"] != float64(15) {
		t.Fatalf("defaultBufferBefore 应 0→15：%v", byField["defaultBufferBefore"])
	}

	// 提交相同值：set 不变化 → 不写第二条
	if code, _ := post(t, s, "/api/settings", map[string]any{"historyRetentionDays": 30}); code != http.StatusOK {
		t.Fatalf("重复提交应 200，实际 %d", code)
	}
	if got := recentEventsByKind(t, s, "settings_updated"); len(got) != 1 {
		t.Fatalf("没有真实变化时不应写事件：%+v", got)
	}
}
