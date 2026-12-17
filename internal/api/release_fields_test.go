package api

import (
	"path/filepath"
	"testing"
	"time"
)

// TestReleaseResultFieldsAndHistory：CARD-2 三字段经 release 落到 history，且支持 taskId 键。
func TestReleaseResultFieldsAndHistory(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	s.DurationLog = filepath.Join(t.TempDir(), "durations.csv")
	base := time.Date(2026, 12, 3, 18, 0, 0, 0, time.Local)
	now := base
	s.Now = func() time.Time { return now }

	code, body := post(t, s, "/api/tasks", map[string]any{
		"title": "结果字段", "resources": map[string]int{"cpu": 1}, "durationMin": 10, "manual": true,
	})
	if code != 200 {
		t.Fatalf("建任务失败：%d %v", code, body)
	}
	id := body["task"].(map[string]any)["id"].(string)
	code, body = post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 20})
	if code != 200 {
		t.Fatalf("申请失败：%d %v", code, body)
	}
	now = base.Add(2 * time.Minute)
	code, body = post(t, s, "/api/release", map[string]any{
		"taskId": id, "result": "ok", "exitCode": 4, "durationSec": 12.5,
		"runStatusPath": `E:\tmp\r.json`,
	})
	if code != 200 {
		t.Fatalf("新字段 release 应 200：%d %v", code, body)
	}
	code, hist := getDesktop(t, s, "/api/history?limit=1")
	if code != 200 {
		t.Fatalf("history 应 200：%d %v", code, hist)
	}
	items := hist["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("history 应有 1 条：%v", hist)
	}
	it := items[0].(map[string]any)
	if it["exitCode"] != float64(4) || it["durationSec"] != 12.5 {
		t.Fatalf("history 三字段不回读：%v", it)
	}
	if it["runStatusPath"] != `E:\tmp\r.json` {
		t.Fatalf("runStatusPath 不对：%v", it["runStatusPath"])
	}
}

// TestReleaseResultFieldsValidation：exitCode 越界 / durationSec 负数 → 400。
func TestReleaseResultFieldsValidation(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	cases := []map[string]any{
		{"taskId": "x", "result": "ok", "exitCode": 300},
		{"taskId": "x", "result": "ok", "exitCode": -1},
		{"taskId": "x", "result": "ok", "durationSec": -1},
	}
	for _, c := range cases {
		if code, body := post(t, s, "/api/release", c); code != 400 {
			t.Fatalf("非法字段应 400，实际 %d %v", code, body)
		}
	}
}
