//go:build windows

package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// 桌面拖拽/编辑最终都落到 App.SaveCalendar 的「同 id 覆盖」上。
// 这条测的就是那条核心通路：改时间/换天/改色必须原地更新，而不是新增一条。
// （reviewer 指出 cmd/desktop 绑定层此前没有这个覆盖，只有 internal/api 有。）
func decodeCalendar(t *testing.T, app *App, title string) []map[string]any {
	t.Helper()
	raw, err := app.GetState()
	if err != nil {
		t.Fatalf("GetState 出错：%v", err)
	}
	var st map[string]any
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		t.Fatalf("state 解析失败：%v", err)
	}
	cal, _ := st["calendar"].([]any)
	out := []map[string]any{}
	for _, e := range cal {
		m := e.(map[string]any)
		if m["title"] == title {
			out = append(out, m)
		}
	}
	return out
}

func TestAppSaveCalendarSameIDUpdatesInPlace(t *testing.T) {
	app, _ := newTestApp(t)

	res, err := app.SaveCalendar(`{"title":"拖拽课","days":[1],"start":"08:00","end":"10:25","color":"#1971c2"}`)
	if err != nil || !strings.Contains(res, `"ok":true`) {
		t.Fatalf("新建失败：err=%v res=%s", err, res)
	}
	var created map[string]any
	if err := json.Unmarshal([]byte(res), &created); err != nil {
		t.Fatalf("响应解析失败：%v", err)
	}
	id := created["event"].(map[string]any)["id"].(string)

	// 模拟拖拽：同 id、时间改了、天换了、颜色保留
	res, err = app.SaveCalendar(`{"id":"` + id + `","title":"拖拽课","days":[3],"start":"09:40","end":"12:05","color":"#1971c2"}`)
	if err != nil || !strings.Contains(res, `"ok":true`) {
		t.Fatalf("覆盖失败：err=%v res=%s", err, res)
	}

	got := decodeCalendar(t, app, "拖拽课")
	if len(got) != 1 {
		t.Fatalf("同 id 覆盖后应只有 1 条，实际 %d 条（拖一下多出一条就是数据被写坏）", len(got))
	}
	b := got[0]
	if b["start"] != "09:40" || b["end"] != "12:05" {
		t.Fatalf("时间应更新为 09:40-12:05，实际 %v-%v", b["start"], b["end"])
	}
	if days, _ := b["days"].([]any); len(days) != 1 || days[0] != float64(3) {
		t.Fatalf("天应换成 [3]，实际 %v", b["days"])
	}
	if b["color"] != "#1971c2" {
		t.Fatalf("颜色应保留 #1971c2，实际 %v", b["color"])
	}
}

// 非法颜色必须被后端挡住，且不能建出块（前端也拦，但别只靠前端）。
func TestAppSaveCalendarRejectsBadColor(t *testing.T) {
	app, _ := newTestApp(t)
	res, err := app.SaveCalendar(`{"title":"坏色","days":[2],"start":"09:00","end":"10:00","color":"#12"}`)
	if err != nil {
		t.Fatalf("非法色应返回业务错误体而不是 error：%v", err)
	}
	if !strings.Contains(res, "invalid_param") {
		t.Fatalf("应返回 invalid_param，实际 %s", res)
	}
	if got := decodeCalendar(t, app, "坏色"); len(got) != 0 {
		t.Fatalf("非法色不该建出块，实际 %d 条", len(got))
	}
}
