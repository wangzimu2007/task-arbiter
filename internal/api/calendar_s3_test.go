package api

import "testing"

// S3：automation 是调度策略写权限，非桌面/非用户手势一律拒绝；桌面 UI 仍可写。
func TestS3AutomationWriteRequiresDesktop(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	for _, path := range []string{"/api/calendar", "/api/reserved"} {
		body := map[string]any{
			"title": "S3 自动化", "days": []int{1}, "start": "09:00", "end": "10:00",
			"automation": "open",
		}
		code, out := postAgent(t, s, path, body)
		if code != 403 {
			t.Fatalf("%s 非桌面 automation 写应 403：%d %v", path, code, out)
		}
		code, out = post(t, s, path, body)
		if code != 200 {
			t.Fatalf("%s 桌面 automation 写应 200：%d %v", path, code, out)
		}
	}
}
