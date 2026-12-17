package api

import (
	"os"
	"path/filepath"
	"testing"
	"time"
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
	code, body := getDesktop(t, s, "/api/duration-stats"+query)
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

// ParseFloat 接受 NaN/Inf；它们进聚合会让 JSON 编码失败（200 + 空响应体）。
func TestDurationStatsSkipsNaNAndInf(t *testing.T) {
	writeDurations(t, `at,title,taskId,startedAt,endedAt,actualMin,result
2026-12-01 09:00:00,"Alpha",t1,x,y,5.00,ok
2026-12-01 09:00:01,"Beta",t2,x,y,NaN,ok
2026-12-01 09:00:02,"Gamma",t3,x,y,+Inf,ok
2026-12-01 09:00:03,"Delta",t4,x,y,-3.0,ok
`)
	s := newTestServer(t, freeState(), goodProbe())
	body := getDurationStats(t, s, "")

	items := body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("只有 Alpha 是合法样本，实际 %d 条：%v", len(items), items)
	}
	if got := body["skipped"]; got != float64(3) {
		t.Fatalf("NaN/Inf/负值 各算一条跳过，应为 3，实际 %v", got)
	}
}

// 空标题属于坏行，要计入 skipped；表头不算。
func TestDurationStatsEmptyTitleCountsSkipped(t *testing.T) {
	writeDurations(t, `at,title,taskId,startedAt,endedAt,actualMin,result
2026-12-01 10:00:00,"",t1,x,y,1.00,ok
2026-12-01 10:00:01,"",t2,x,y,2.00,ok
2026-12-01 10:00:02,"Ok",t3,x,y,3.00,ok
`)
	s := newTestServer(t, freeState(), goodProbe())
	body := getDurationStats(t, s, "")
	if got := body["skipped"]; got != float64(2) {
		t.Fatalf("两条空标题应计入 skipped，实际 %v", got)
	}
	if got := body["rows"]; got != float64(1) {
		t.Fatalf("rows 应为 1，实际 %v", got)
	}
}

// 非 GET 要 405（同包其它读接口也是这个语义）。
func TestDurationStatsRejectsNonGet(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	if code, _ := post(t, s, "/api/duration-stats", map[string]any{}); code != 405 {
		t.Fatalf("POST 应 405，实际 %d", code)
	}
}

// 过滤不到时应返回空数组而不是全部。
func TestDurationStatsFilterNoMatch(t *testing.T) {
	writeDurations(t, `at,title,taskId,startedAt,endedAt,actualMin,result
2026-12-01 11:00:00,"Only",t1,x,y,1.00,ok
`)
	s := newTestServer(t, freeState(), goodProbe())
	body := getDurationStats(t, s, "?name=不存在")
	if items := body["items"].([]any); len(items) != 0 {
		t.Fatalf("无匹配应返回空数组，实际 %v", items)
	}
}

// 显式配置的 Server.DurationLog 优先于环境变量（读写两侧一致）。
func TestDurationStatsHonorsServerDurationLog(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "custom.csv")
	if err := os.WriteFile(path, []byte("at,title,taskId,startedAt,endedAt,actualMin,result\n2026-12-01 12:00:00,\"FromServer\",t1,x,y,4.00,ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARBITER_LOG_DIR", t.TempDir()) // 环境变量指向空目录，不该被采用

	s := newTestServer(t, freeState(), goodProbe())
	s.DurationLog = path

	body := getDurationStats(t, s, "")
	items := body["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["name"] != "FromServer" {
		t.Fatalf("应读 Server.DurationLog 指定的文件，实际 %v", items)
	}
	if body["source"] != path {
		t.Fatalf("source 应回显实际路径，实际 %v", body["source"])
	}
}

// 持久读错误（CSV 路径是个目录）：必须快速返回并计 skipped，不能死循环。
func TestDurationStatsPersistentReadErrorDoesNotHang(t *testing.T) {
	dir := t.TempDir()
	asDir := filepath.Join(dir, "durations.csv")
	if err := os.Mkdir(asDir, 0o755); err != nil {
		t.Fatalf("建目录失败：%v", err)
	}
	s := newTestServer(t, freeState(), goodProbe())
	s.DurationLog = asDir

	done := make(chan map[string]any, 1)
	go func() {
		code, body := getDesktop(t, s, "/api/duration-stats")
		if code != 200 {
			t.Errorf("目录型 CSV 应 200（读错误按跳过处理），实际 %d", code)
		}
		done <- body
	}()

	select {
	case body := <-done:
		if got := body["skipped"]; got == float64(0) {
			t.Fatalf("应至少计 1 条 skipped，实际 %v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("目录型 CSV 让 handler 卡住（持久读错误没有 break）")
	}
}

// open 失败且不是"文件不存在"时，不能假装成功，要 500 io_error。
func TestDurationStatsReturns500OnIOError(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	// NUL 字符在 Windows/Linux 上都非法，os.Open 返回 EINVAL（不是 fs.ErrNotExist）
	s.DurationLog = "\x00坏路径/durations.csv"

	code, body := getDesktop(t, s, "/api/duration-stats")
	if code != 500 {
		t.Fatalf("IO 错误应 500，实际 %d %v", code, body)
	}
	if body["error"] != "io_error" {
		t.Fatalf("error 字段应为 io_error，实际 %v", body["error"])
	}
}
