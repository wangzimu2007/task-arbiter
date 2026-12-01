package api

import "testing"

// 桌面课表的自定义配色：v2 新增的可选字段，只影响显示，不参与调度。
// 三条边界一次钉住：合法色归一、空色清掉、非法色 400。
func TestCalendarColorRoundTrip(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())

	code, body := post(t, s, "/api/calendar", map[string]any{
		"title": "带颜色", "days": []int{2}, "start": "09:00", "end": "10:00",
		"color": "#AABBCC",
	})
	if code != 200 {
		t.Fatalf("建课表失败：%d %v", code, body)
	}
	ev, _ := body["event"].(map[string]any)
	if ev["color"] != "#aabbcc" {
		t.Fatalf("响应应回小写 #aabbcc，实际 %v", ev["color"])
	}
	block := getCalendarBlock(t, s, "带颜色")
	if block == nil {
		t.Fatal("state 里没找到课表块")
	}
	if block["color"] != "#aabbcc" {
		t.Fatalf("state 里应带 color=#aabbcc，实际 %v", block["color"])
	}

	// 同 id 更新：颜色清空 → state 里不该再有 color 键
	id, _ := ev["id"].(string)
	if code, body := post(t, s, "/api/calendar", map[string]any{
		"id": id, "title": "带颜色", "days": []int{2}, "start": "09:30", "end": "10:30", "color": "",
	}); code != 200 {
		t.Fatalf("同 id 更新失败：%d %v", code, body)
	}
	if block := getCalendarBlock(t, s, "带颜色"); block != nil {
		if _, has := block["color"]; has {
			t.Fatalf("颜色清空后 state 里不该再有 color，实际 %v", block["color"])
		}
		if block["start"] != "09:30" {
			t.Fatalf("同 id 更新应改到 09:30，实际 %v", block["start"])
		}
	}
}

func TestCalendarColorInvalid(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	for _, bad := range []string{"red", "#12345", "#1234567", "#GGGGGG", "rgb(1,2,3)", "#fff;background:url(x)"} {
		code, body := post(t, s, "/api/calendar", map[string]any{
			"title": "坏颜色", "days": []int{2}, "start": "09:00", "end": "10:00", "color": bad,
		})
		if code != 400 {
			t.Fatalf("color=%q 应 400，实际 %d %v", bad, code, body)
		}
	}
	// 非法色不该留下任何块
	if block := getCalendarBlock(t, s, "坏颜色"); block != nil {
		t.Fatal("非法色不应该建出课表块")
	}
}

// 配色必须能跨「存盘 → 重新加载」活下来（Block 是整体 JSON 存进 data 列的，容易漏字段）。
func TestCalendarColorPersistsAcrossReload(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	if code, body := post(t, s, "/api/calendar", map[string]any{
		"title": "持久色", "days": []int{4}, "start": "15:00", "end": "16:00", "color": "#3366ff",
	}); code != 200 {
		t.Fatalf("建课表失败：%d %v", code, body)
	}
	st, err := s.Store.Load()
	if err != nil {
		t.Fatalf("重新加载失败：%v", err)
	}
	var got string
	for _, b := range st.Timetable.Blocks {
		if b.Label == "持久色" {
			got = b.Color
		}
	}
	if got != "#3366ff" {
		t.Fatalf("重新加载后 color 应仍是 #3366ff，实际 %q", got)
	}
}
