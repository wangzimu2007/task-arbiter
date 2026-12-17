package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// writeHistoryCSV 把耗时 CSV 写进临时目录，并让 durationLogPath 指向它。
func writeHistoryCSV(t *testing.T, content string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "durations.csv"), []byte(content), 0o644); err != nil {
		t.Fatalf("写测试 CSV 失败：%v", err)
	}
	t.Setenv("ARBITER_LOG_DIR", dir)
}

// GET /api/history 返回 200，items 是数组，retentionDays 来自当前设置。
func TestHistoryEndpoint(t *testing.T) {
	writeHistoryCSV(t, `at,title,taskId,startedAt,endedAt,actualMin,result
2026-11-25 10:00:00,"甲任务",t1,2026-11-25 09:00:00,2026-11-25 10:00:00,60.00,ok
2026-11-26 11:00:00,"乙任务",t2,2026-11-26 10:30:00,2026-11-26 11:00:00,30.00,ok
`)
	s := newTestServer(t, nil, core.ProbeResult{})

	code, body := getDesktop(t, s, "/api/history?limit=5")
	if code != 200 {
		t.Fatalf("GET /api/history 应 200，实际 %d %v", code, body)
	}
	items, ok := body["items"].([]any)
	if !ok {
		t.Fatalf("items 应是数组，实际 %T：%v", body["items"], body["items"])
	}
	if len(items) != 2 {
		t.Fatalf("应返回 2 条记录，实际 %d", len(items))
	}
	first, _ := items[0].(map[string]any)
	if first["title"] != "乙任务" {
		t.Fatalf("应按时间倒序，第一条应是乙任务：%v", first)
	}
	if body["total"] != float64(2) {
		t.Fatalf("total 应为 2，实际 %v", body["total"])
	}
	if body["retentionDays"] != float64(0) {
		t.Fatalf("默认留存应为 0（一直留存），实际 %v", body["retentionDays"])
	}
}

// 历史留存是「任意天数」而不是固定档位：0..3650 全合法，越界 400 且不落库。
// 30/90/180/365 只是前端下拉的便利档位，后端不再只认它们（7、45 这类随机天数也要能存）。
func TestSettingsHistoryRetention(t *testing.T) {
	writeHistoryCSV(t, "at,title,taskId,startedAt,endedAt,actualMin,result\n")
	s := newTestServer(t, nil, core.ProbeResult{})

	// 任意天数：必须接受并原样读回（旧的固定白名单会把 7/45 拒成 400）
	for _, days := range []int{7, 45, 3650} {
		code, body := post(t, s, "/api/settings", map[string]any{"historyRetentionDays": days})
		if code != 200 {
			t.Fatalf("%d 天应 200，实际 %d %v", days, code, body)
		}
		settings, _ := body["settings"].(map[string]any)
		if settings["historyRetentionDays"] != float64(days) {
			t.Fatalf("响应设置里应回显 %d，实际 %v", days, settings["historyRetentionDays"])
		}
		if _, got := getDesktop(t, s, "/api/history?limit=5"); got["retentionDays"] != float64(days) {
			t.Fatalf("GET /api/history 应读回 %d 天，实际 %v", days, got["retentionDays"])
		}
	}

	// 越界：3651 与 -1 都要 400 invalid_param，提示写清 0..3650，且不落库
	// （上一次成功值是 3650，非法请求后必须仍是 3650）。
	for _, days := range []int{3651, -1} {
		code, body := post(t, s, "/api/settings", map[string]any{"historyRetentionDays": days})
		if code != 400 {
			t.Fatalf("%d 天应 400，实际 %d %v", days, code, body)
		}
		if body["error"] != "invalid_param" {
			t.Fatalf("错误码应为 invalid_param，实际 %v", body["error"])
		}
		detail, _ := body["detail"].(string)
		if !strings.Contains(detail, "0..3650") {
			t.Fatalf("%d 天的提示应说明 0..3650，实际 %q", days, detail)
		}
		if _, got := getDesktop(t, s, "/api/history?limit=5"); got["retentionDays"] != float64(3650) {
			t.Fatalf("非法值不应写进设置，retentionDays=%v", got["retentionDays"])
		}
	}

	// 0 = 一直留存，也必须照常接受
	if code, body := post(t, s, "/api/settings", map[string]any{"historyRetentionDays": 0}); code != 200 {
		t.Fatalf("0 天（一直留存）应 200，实际 %d %v", code, body)
	}
}

// 历史端点只支持 GET；limit 非法给 400，不能把坏参数当默认值。
func TestHistoryRejectsBadRequests(t *testing.T) {
	writeHistoryCSV(t, "at,title,taskId,startedAt,endedAt,actualMin,result\n")
	s := newTestServer(t, nil, core.ProbeResult{})

	if code, body := post(t, s, "/api/history", map[string]any{}); code != 405 {
		t.Fatalf("POST /api/history 应 405，实际 %d %v", code, body)
	}
	if code, body := getDesktop(t, s, "/api/history?limit=abc"); code != 400 {
		t.Fatalf("limit=abc 应 400，实际 %d %v", code, body)
	}
}
