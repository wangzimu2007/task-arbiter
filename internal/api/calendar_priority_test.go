package api

import (
	"testing"
)

// TestCalendarPriorityJSONDefaultAbsent 默认 0 时 priority 键不出现在任何响应里。
//
// 这是"只增字段、不改已有契约"的核心判据：老配置没有任何 priority，
// /api/state 的 calendar 与 timetable.blocks 必须与加字段之前逐字节一致。
func TestCalendarPriorityJSONDefaultAbsent(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := post(t, s, "/api/calendar", map[string]any{
		"title": "没设优先级", "days": []int{1}, "start": "08:00", "end": "09:00",
	})
	if code != 200 {
		t.Fatalf("建课表失败：%d %v", code, body)
	}
	ev := body["event"].(map[string]any)
	if _, ok := ev["priority"]; ok {
		t.Fatalf("默认 0 不该出现在 event 里：%v", ev)
	}

	_, st := getDesktop(t, s, "/api/state")
	blocks := st["timetable"].(map[string]any)["blocks"].([]any)
	if len(blocks) != 1 {
		t.Fatalf("timetable.blocks 应有 1 条：%v", blocks)
	}
	if _, ok := blocks[0].(map[string]any)["priority"]; ok {
		t.Fatalf("默认 0 不该出现在 timetable.blocks 里：%v", blocks[0])
	}
	cal := st["calendar"].([]any)
	if _, ok := cal[0].(map[string]any)["priority"]; ok {
		t.Fatalf("默认 0 不该出现在 calendar 兼容数组里：%v", cal[0])
	}
}

// TestCalendarPriorityRoundTrip POST 写入 → /api/state 三处（calendar/reserved/timetable）都能读回。
func TestCalendarPriorityRoundTrip(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := post(t, s, "/api/calendar", map[string]any{
		"title": "上课", "days": []int{1}, "start": "09:30", "end": "10:30",
		"priority": 7,
	})
	if code != 200 {
		t.Fatalf("建课表失败：%d %v", code, body)
	}
	ev := body["event"].(map[string]any)
	if ev["priority"] != float64(7) {
		t.Fatalf("event.priority 应为 7：%v", ev)
	}

	_, st := getDesktop(t, s, "/api/state")
	blk := st["timetable"].(map[string]any)["blocks"].([]any)[0].(map[string]any)
	if blk["priority"] != float64(7) {
		t.Fatalf("timetable.blocks[0].priority 应为 7：%v", blk)
	}
	cal := st["calendar"].([]any)[0].(map[string]any)
	if cal["priority"] != float64(7) {
		t.Fatalf("calendar[0].priority 应为 7：%v", cal)
	}
}

// TestReservedPriorityRoundTrip 保留段的 priority 同样往返，并同步到 busy 时间块。
func TestReservedPriorityRoundTrip(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := post(t, s, "/api/reserved", map[string]any{
		"title": "晚上保留", "days": []int{1, 2, 3, 4, 5, 6, 7},
		"start": "09:00", "end": "24:00", "priority": 4,
	})
	if code != 200 {
		t.Fatalf("建保留段失败：%d %v", code, body)
	}
	ev := body["event"].(map[string]any)
	if ev["priority"] != float64(4) {
		t.Fatalf("保留段 event.priority 应为 4：%v", ev)
	}

	_, st := getDesktop(t, s, "/api/state")
	resv := st["reserved"].([]any)[0].(map[string]any)
	if resv["priority"] != float64(4) {
		t.Fatalf("state.reserved[0].priority 应为 4：%v", resv)
	}
	blk := st["timetable"].(map[string]any)["blocks"].([]any)[0].(map[string]any)
	if blk["priority"] != float64(4) || blk["policy"] != "busy" {
		t.Fatalf("busy 时间块应带 priority=4：%v", blk)
	}
}

// TestCalendarPriorityValidation 非法 priority 必须 400 invalid_param，边界值放行。
func TestCalendarPriorityValidation(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())

	for _, p := range []int{-101, 101, -1000, 1000} {
		code, body := post(t, s, "/api/calendar", map[string]any{
			"title": "坏优先级", "days": []int{1}, "start": "08:00", "end": "09:00",
			"priority": p,
		})
		if code != 400 || body["error"] != "invalid_param" {
			t.Errorf("课表 priority=%d 应 400 invalid_param：%d %v", p, code, body)
		}
		code, body = post(t, s, "/api/reserved", map[string]any{
			"title": "坏优先级", "days": []int{1}, "start": "08:00", "end": "09:00",
			"priority": p,
		})
		if code != 400 || body["error"] != "invalid_param" {
			t.Errorf("保留段 priority=%d 应 400 invalid_param：%d %v", p, code, body)
		}
	}

	// 边界值必须放行
	for _, p := range []int{-100, 100} {
		if code, body := post(t, s, "/api/calendar", map[string]any{
			"title": "边界", "days": []int{1}, "start": "08:00", "end": "09:00",
			"priority": p,
		}); code != 200 {
			t.Errorf("课表 priority=%d 应 200：%d %v", p, code, body)
		}
		if code, body := post(t, s, "/api/reserved", map[string]any{
			"title": "边界", "days": []int{1}, "start": "10:00", "end": "11:00",
			"priority": p,
		}); code != 200 {
			t.Errorf("保留段 priority=%d 应 200：%d %v", p, code, body)
		}
	}
}

// TestCalendarPriorityKeptOnUpdate 同 id 更新没传 priority 时沿用原值；
// 显式传 0 才清回默认规则（指针的"没传 ≠ 0"语义）。
func TestCalendarPriorityKeptOnUpdate(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := post(t, s, "/api/calendar", map[string]any{
		"title": "课", "days": []int{1}, "start": "08:00", "end": "09:00", "priority": 5,
	})
	if code != 200 {
		t.Fatalf("建课表失败：%d %v", code, body)
	}
	id := body["event"].(map[string]any)["id"].(string)

	// 只改时间、不传 priority → 原 priority 保住
	code, body = post(t, s, "/api/calendar", map[string]any{
		"id": id, "title": "课(改)", "days": []int{1}, "start": "08:30", "end": "09:30",
	})
	if code != 200 {
		t.Fatalf("更新失败：%d %v", code, body)
	}
	_, st := getDesktop(t, s, "/api/state")
	if blk := st["timetable"].(map[string]any)["blocks"].([]any)[0].(map[string]any); blk["priority"] != float64(5) {
		t.Fatalf("更新没传 priority 应保留 5：%v", blk)
	}

	// 显式传 0 → 清回默认（0 不再出现）
	code, body = post(t, s, "/api/calendar", map[string]any{
		"id": id, "title": "课(清零)", "days": []int{1}, "start": "08:30", "end": "09:30",
		"priority": 0,
	})
	if code != 200 {
		t.Fatalf("清零失败：%d %v", code, body)
	}
	_, st = getDesktop(t, s, "/api/state")
	if blk := st["timetable"].(map[string]any)["blocks"].([]any)[0].(map[string]any); blk["priority"] != nil {
		t.Fatalf("显式 0 应清回默认（键不出现）：%v", blk)
	}
}

// TestReservedPriorityKeptOnUpdate 保留段停用后重新启用（同 id、不传 priority）仍接上原优先级。
func TestReservedPriorityKeptOnUpdate(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := post(t, s, "/api/reserved", map[string]any{
		"title": "白天", "days": []int{1, 2, 3, 4, 5, 6, 7},
		"start": "09:00", "end": "24:00", "priority": 6,
	})
	if code != 200 {
		t.Fatalf("建保留段失败：%d %v", code, body)
	}
	id := body["event"].(map[string]any)["id"].(string)

	// 停用（不传 priority）
	if code, body = post(t, s, "/api/reserved", map[string]any{
		"id": id, "title": "白天", "days": []int{1}, "start": "09:00", "end": "24:00",
		"enabled": false,
	}); code != 200 {
		t.Fatalf("停用失败：%d %v", code, body)
	}
	// 再启用（不传 priority）
	if code, body = post(t, s, "/api/reserved", map[string]any{
		"id": id, "title": "白天", "days": []int{1}, "start": "09:00", "end": "24:00",
		"enabled": true,
	}); code != 200 {
		t.Fatalf("重新启用失败：%d %v", code, body)
	}
	_, st := getDesktop(t, s, "/api/state")
	resv := st["reserved"].([]any)[0].(map[string]any)
	if resv["priority"] != float64(6) {
		t.Fatalf("重新启用应接上原 priority=6：%v", resv)
	}
}

// TestPriorityOverridesNarrowRule 端到端验证 priority 压过"窄块胜"：
// 服务器时间固定周一 10:00 —— 保留段 09:00-24:00（宽）、课表 09:30-10:30（窄）。
func TestPriorityOverridesNarrowRule(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())

	// 先建保留段：10:00 命中 → reserved
	code, body := post(t, s, "/api/reserved", map[string]any{
		"title": "保留", "days": []int{1}, "start": "09:00", "end": "24:00",
	})
	if code != 200 {
		t.Fatalf("建保留段失败：%d %v", code, body)
	}
	resvID := body["event"].(map[string]any)["id"].(string)
	if _, st := getDesktop(t, s, "/api/state"); st["mode"] != "reserved" {
		t.Fatalf("只有保留段时应 reserved：%v", st["mode"])
	}

	// 课表块更窄 → 等 priority 时 free 胜
	code, body = post(t, s, "/api/calendar", map[string]any{
		"title": "上课", "days": []int{1}, "start": "09:30", "end": "10:30",
	})
	if code != 200 {
		t.Fatalf("建课表失败：%d %v", code, body)
	}
	calID := body["event"].(map[string]any)["id"].(string)
	if _, st := getDesktop(t, s, "/api/state"); st["mode"] != "available" {
		t.Fatalf("更窄的课表块应胜出（available）：%v", st["mode"])
	}

	// 保留段 priority 更高 → busy 重新胜出
	if code, body = post(t, s, "/api/reserved", map[string]any{
		"id": resvID, "title": "保留", "days": []int{1}, "start": "09:00", "end": "24:00",
		"priority": 10,
	}); code != 200 {
		t.Fatalf("改保留段 priority 失败：%d %v", code, body)
	}
	if _, st := getDesktop(t, s, "/api/state"); st["mode"] != "reserved" {
		t.Fatalf("保留段 priority=10 应杀回 reserved：%v", st["mode"])
	}

	// 课表 priority 再压过 → available
	if code, body = post(t, s, "/api/calendar", map[string]any{
		"id": calID, "title": "上课", "days": []int{1}, "start": "09:30", "end": "10:30",
		"priority": 20,
	}); code != 200 {
		t.Fatalf("改课表 priority 失败：%d %v", code, body)
	}
	if _, st := getDesktop(t, s, "/api/state"); st["mode"] != "available" {
		t.Fatalf("课表 priority=20 应回到 available：%v", st["mode"])
	}
}
