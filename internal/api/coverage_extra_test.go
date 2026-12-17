package api

import (
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// 课表更新：同 id 应原地替换，且仍然排在保留段之前（顺序只为界面/兼容，不参与裁决）。
func TestCalendarUpdateKeepsOrder(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())

	if code, body := post(t, s, "/api/reserved", map[string]any{
		"title": "晚上保留", "days": []int{1, 2, 3, 4, 5, 6, 7},
		"start": "19:00", "end": "24:00",
	}); code != 200 {
		t.Fatalf("建保留段失败：%d %v", code, body)
	}

	code, body := post(t, s, "/api/calendar", map[string]any{
		"title": "课", "days": []int{1}, "start": "08:00", "end": "09:00",
	})
	if code != 200 {
		t.Fatalf("建课表失败：%d %v", code, body)
	}
	id := body["event"].(map[string]any)["id"].(string)

	// 同 id 更新：改标题与时间
	if code, body = post(t, s, "/api/calendar", map[string]any{
		"id": id, "title": "课(改)", "days": []int{2}, "start": "10:00", "end": "11:00",
	}); code != 200 {
		t.Fatalf("更新失败：%d %v", code, body)
	}

	st, err := s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	blocks := st.Timetable.Blocks
	if len(blocks) != 2 {
		t.Fatalf("应仍是 2 个块，实际 %d", len(blocks))
	}
	if blocks[0].ID != id || blocks[0].Label != "课(改)" {
		t.Fatalf("课表块应原地更新：%+v", blocks[0])
	}
	if blocks[1].Policy != core.PolicyBusy {
		t.Fatalf("保留段应在课表之后：%+v", blocks[1])
	}
}

// 停用保留段：不应进入时间块，mode 回到 available。
func TestReservedDisabledRemovesBlock(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := post(t, s, "/api/reserved", map[string]any{
		"title": "白天", "days": []int{1, 2, 3, 4, 5, 6, 7},
		"start": "00:00", "end": "24:00", "enabled": true,
	})
	if code != 200 {
		t.Fatalf("建保留段失败：%d %v", code, body)
	}
	_, state := getDesktop(t, s, "/api/state")
	if state["mode"] != "reserved" {
		t.Fatalf("应先进入 reserved，实际 %v", state["mode"])
	}

	id := body["event"].(map[string]any)["id"].(string)
	// 同一 id 改成停用
	if code, body = post(t, s, "/api/reserved", map[string]any{
		"id": id, "title": "白天(停)", "days": []int{1, 2, 3, 4, 5, 6, 7},
		"start": "00:00", "end": "24:00", "enabled": false,
	}); code != 200 {
		t.Fatalf("停用失败：%d %v", code, body)
	}
	_, state = getDesktop(t, s, "/api/state")
	if state["mode"] != "available" {
		t.Fatalf("停用后应变 available，实际 %v", state["mode"])
	}
	if n := len(state["reserved"].([]any)); n != 1 {
		t.Fatalf("停用项仍要保留在 reserved 数组里供页面显示，实际 %d 条", n)
	}
}

// 设置项的边界校验。
func TestSettingsBufferValidation(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	cases := []map[string]any{
		{"defaultBufferBefore": -1},
		{"defaultBufferBefore": 241},
		{"defaultBufferAfter": -5},
		{"defaultBufferAfter": 999},
	}
	for _, c := range cases {
		if code, body := post(t, s, "/api/settings", c); code != 400 {
			t.Errorf("应 400：%v → %d %v", c, code, body)
		}
	}
	if code, body := post(t, s, "/api/settings", map[string]any{"defaultBufferBefore": 10}); code != 200 {
		t.Fatalf("合法值应 200：%d %v", code, body)
	}
}

// 手工标记一个不在窗口表里的 windowId：允许（v1 兼容），并写进当天记录。
func TestSigninDoneUnknownWindow(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := post(t, s, "/api/signin/done", map[string]any{"windowId": "manual-x"})
	if code != 200 {
		t.Fatalf("应允许手工 id：%d %v", code, body)
	}
	entry := body["entry"].(map[string]any)
	if entry["windowId"] != "manual-x" {
		t.Fatalf("窗口 id 应原样保留：%v", entry["windowId"])
	}
	_, state := getDesktop(t, s, "/api/state")
	if n := len(state["signinDone"].([]any)); n != 1 {
		t.Fatalf("当天记录应有 1 条，实际 %d", n)
	}
}

// 重复提交同一窗口：应覆盖而不是累加。
func TestSigninDoneIdempotentPerWindow(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	for i := 0; i < 2; i++ {
		if code, body := post(t, s, "/api/signin/done", map[string]any{"windowId": "w1"}); code != 200 {
			t.Fatalf("第 %d 次标记失败：%d %v", i+1, code, body)
		}
	}
	_, state := getDesktop(t, s, "/api/state")
	if n := len(state["signinDone"].([]any)); n != 1 {
		t.Fatalf("同窗口当天只应有一条记录，实际 %d", n)
	}
}
