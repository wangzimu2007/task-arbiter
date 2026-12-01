package api

import (
	"os"
	"path/filepath"
	"testing"
)

func writeDurations(t *testing.T, content string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "durations.csv"), []byte(content), 0o644); err != nil {
		t.Fatalf("写测试 CSV 失败：%v", err)
	}
	t.Setenv("ARBITER_LOG_DIR", dir)
}

func getDurationStats(t *testing.T, s *Server, query string) map[string]any {
	t.Helper()
	code, body := get(t, s, "/api/duration-stats"+query)
	if code != 200 {
		t.Fatalf("duration-stats 应 200，实际 %d %v", code, body)
	}
	return body
}

// 三条样本：median/max/suggested 要算对（suggested = ceil(max*1.2)）。
func TestDurationStatsAggregates(t *testing.T) {
	writeDurations(t, `at,title,taskId,startedAt,endedAt,actualMin,result
2026-12-01 04:10:01,"Daily-All",t1,2026-12-01 04:10:01,2026-12-01 05:19:34,69.50,ok
2026-12-01 05:20:00,"Daily-All",t2,2026-12-01 05:20:00,2026-12-01 05:40:00,20.00,ok
2026-12-01 06:00:00,"Daily-All",t3,2026-12-01 06:00:00,2026-12-01 06:10:00,10.00,ok
`)
	s := newTestServer(t, freeState(), goodProbe())
	body := getDurationStats(t, s, "")

	items, _ := body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("应聚合成 1 条，实际 %d：%v", len(items), items)
	}
	it := items[0].(map[string]any)
	if it["name"] != "Daily-All" {
		t.Fatalf("name 不对：%v", it["name"])
	}
	if it["samples"] != float64(3) {
		t.Fatalf("samples 应为 3，实际 %v", it["samples"])
	}
	if it["medianMin"] != 20.0 {
		t.Fatalf("median 应为 20，实际 %v", it["medianMin"])
	}
	if it["maxMin"] != 69.5 {
		t.Fatalf("max 应为 69.5，实际 %v", it["maxMin"])
	}
	// ceil(69.5 * 1.2) = ceil(83.4) = 84
	if it["suggestedMin"] != float64(84) {
		t.Fatalf("suggested 应为 84，实际 %v", it["suggestedMin"])
	}
}

// 只有一个样本也要给建议；且至少 1 分钟。
func TestDurationStatsSingleSample(t *testing.T) {
	writeDurations(t, `at,title,taskId,startedAt,endedAt,actualMin,result
2026-12-01 07:20:02,"Signin-Morning",t1,2026-12-01 07:20:02,2026-12-01 07:20:12,0.17,ok
`)
	s := newTestServer(t, freeState(), goodProbe())
	body := getDurationStats(t, s, "")
	items := body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("应有 1 条：%v", items)
	}
	it := items[0].(map[string]any)
	if it["samples"] != float64(1) {
		t.Fatalf("samples 应为 1：%v", it["samples"])
	}
	if it["suggestedMin"] != float64(1) {
		t.Fatalf("0.17 分钟应建议 1 分钟，实际 %v", it["suggestedMin"])
	}
}

// CSV 不存在：200 + 空列表，不能 500。
func TestDurationStatsMissingFile(t *testing.T) {
	t.Setenv("ARBITER_LOG_DIR", t.TempDir()) // 空目录
	s := newTestServer(t, freeState(), goodProbe())
	body := getDurationStats(t, s, "")
	if items, ok := body["items"].([]any); !ok || len(items) != 0 {
		t.Fatalf("应返回空 items，实际 %v", body["items"])
	}
}

// 坏行跳过，好行照常统计，skipped 要计数。
func TestDurationStatsSkipsBadRows(t *testing.T) {
	writeDurations(t, `at,title,taskId,startedAt,endedAt,actualMin,result
2026-12-01 08:00:00,"M7A-Relic",t1,x,y,0.08,ok
坏行少列
2026-12-01 08:00:01,"M7A-Relic",t2,x,y,not-a-number,ok
2026-12-01 08:00:02,"M7A-Relic",t3,x,y,2.00,ok
`)
	s := newTestServer(t, freeState(), goodProbe())
	body := getDurationStats(t, s, "")
	if body["skipped"] == float64(0) {
		t.Fatalf("应统计到坏行，实际 skipped=%v", body["skipped"])
	}
	items := body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("好行应聚合成 1 条：%v", items)
	}
	it := items[0].(map[string]any)
	// 好行两条（0.08 与 2.00），坏行两条（少列、非数字）被跳过
	if got := it["samples"]; got != float64(2) {
		t.Fatalf("应计入 2 条好样本，实际 %v", got)
	}
	if got := it["maxMin"]; got != 2.0 {
		t.Fatalf("max 应为 2，实际 %v", got)
	}
}

// ?name= 过滤
func TestDurationStatsFilter(t *testing.T) {
	writeDurations(t, `at,title,taskId,startedAt,endedAt,actualMin,result
2026-12-01 08:00:00,"A",t1,x,y,1.00,ok
2026-12-01 08:01:00,"B",t2,x,y,2.00,ok
`)
	s := newTestServer(t, freeState(), goodProbe())
	body := getDurationStats(t, s, "?name=a")
	items := body["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["name"] != "A" {
		t.Fatalf("过滤应只留 A：%v", items)
	}
}
