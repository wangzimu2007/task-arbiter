package api

import "testing"

// getCalendarBlock 从 /api/state 里取指定标题的课表块。
func getCalendarBlock(t *testing.T, s *Server, title string) map[string]any {
	t.Helper()
	_, state := getDesktop(t, s, "/api/state")
	raw, _ := state["calendar"].([]any)
	for _, b := range raw {
		m := b.(map[string]any)
		if m["title"] == title {
			return m
		}
	}
	return nil
}

// v1 建课表不传 buffer 时用 settings.defaultBufferBefore/After（默认 10/30），
// 传 0 才是真的不要缓冲。差这一点课表生效区间会短 40 分钟（A/B 在保留时段暴露过）。
func TestCalendarAppliesDefaultBuffers(t *testing.T) {
	st := freeState()
	st.Settings.DefaultBufferBefore = 10
	st.Settings.DefaultBufferAfter = 30
	s := newTestServer(t, st, goodProbe())

	code, body := post(t, s, "/api/calendar", map[string]any{
		"title": "带默认缓冲", "days": []int{2}, "start": "11:00", "end": "12:00",
	})
	if code != 200 {
		t.Fatalf("建课表失败：%d %v", code, body)
	}

	block := getCalendarBlock(t, s, "带默认缓冲")
	if block == nil {
		t.Fatal("没找到刚建的课表块")
	}
	if block["bufferBefore"] != float64(10) || block["bufferAfter"] != float64(30) {
		t.Fatalf("应套用默认缓冲 10/30，实际 before=%v after=%v",
			block["bufferBefore"], block["bufferAfter"])
	}
}

// 显式传 0 必须保留 0，不能被默认值覆盖。
func TestCalendarExplicitZeroBuffer(t *testing.T) {
	st := freeState()
	st.Settings.DefaultBufferBefore = 10
	st.Settings.DefaultBufferAfter = 30
	s := newTestServer(t, st, goodProbe())

	code, body := post(t, s, "/api/calendar", map[string]any{
		"title": "无缓冲课", "days": []int{2}, "start": "13:00", "end": "14:00",
		"bufferBefore": 0, "bufferAfter": 0,
	})
	if code != 200 {
		t.Fatalf("建课表失败：%d %v", code, body)
	}

	block := getCalendarBlock(t, s, "无缓冲课")
	if block == nil {
		t.Fatal("没找到课表块")
	}
	if block["bufferBefore"] != float64(0) || block["bufferAfter"] != float64(0) {
		t.Fatalf("显式 0 应保留，实际 before=%v after=%v",
			block["bufferBefore"], block["bufferAfter"])
	}
}

// 设置里没有默认值时，退回 v1 的出厂默认 10/30（而不是 0）。
func TestCalendarFallbackBuffersWhenSettingsEmpty(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	if code, body := post(t, s, "/api/calendar", map[string]any{
		"title": "空设置", "days": []int{3}, "start": "09:00", "end": "10:00",
	}); code != 200 {
		t.Fatalf("建课表失败：%d %v", code, body)
	}
	block := getCalendarBlock(t, s, "空设置")
	if block == nil {
		t.Fatal("没找到课表块")
	}
	if block["bufferBefore"] != float64(10) || block["bufferAfter"] != float64(30) {
		t.Fatalf("设置空时应退回 10/30，实际 before=%v after=%v",
			block["bufferBefore"], block["bufferAfter"])
	}
}
