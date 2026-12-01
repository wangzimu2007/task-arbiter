package apibase

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// newDurationTestServer 用临时 ARBITER_LOG_DIR 建一个只关心耗时日志的 Server。
// 不碰真实 logs/，也不碰生产库。
func newDurationTestServer(t *testing.T) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("ARBITER_LOG_DIR", dir)
	return &Server{}, filepath.Join(dir, "durations.csv")
}

func mustRecord(t *testing.T, s *Server, title string, started, ended time.Time, actualMin float64) {
	t.Helper()
	s.RecordDuration(title, "task-"+title, started, ended, actualMin, "ok")
}

// 三条不同日期的记录：ReadDurations 必须倒序返回，且 total 是有效记录总数。
func TestReadDurationsNewestFirst(t *testing.T) {
	s, path := newDurationTestServer(t)
	base := time.Date(2026, 11, 1, 9, 0, 0, 0, time.Local)
	mustRecord(t, s, "最早", base, base.Add(10*time.Minute), 10)
	mustRecord(t, s, "中间", base.Add(24*time.Hour), base.Add(24*time.Hour+20*time.Minute), 20)
	mustRecord(t, s, "最新", base.Add(48*time.Hour), base.Add(48*time.Hour+30*time.Minute), 30)

	items, total, err := s.ReadDurations(10)
	if err != nil {
		t.Fatalf("ReadDurations 不应报错：%v", err)
	}
	if total != 3 {
		t.Fatalf("total 应为 3，实际 %d", total)
	}
	if len(items) != 3 {
		t.Fatalf("应返回 3 条，实际 %d", len(items))
	}
	if items[0].Title != "最新" || items[1].Title != "中间" || items[2].Title != "最早" {
		t.Fatalf("应按时间倒序：%+v", items)
	}
	if items[0].ActualMin != 30 {
		t.Fatalf("最新一条实际分钟应为 30，实际 %v", items[0].ActualMin)
	}
	if items[0].TaskID != "task-最新" || items[0].Result != "ok" {
		t.Fatalf("字段解析不对：%+v", items[0])
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("日志文件应存在：%v", err)
	}
}

// 30 天留存：只删过期行，保留表头，返回删除条数。
func TestPruneDurationsRemovesOnlyExpired(t *testing.T) {
	s, path := newDurationTestServer(t)
	old := time.Date(2026, 1, 1, 9, 0, 0, 0, time.Local)
	recentA := time.Date(2026, 11, 20, 9, 0, 0, 0, time.Local)
	recentB := time.Date(2026, 11, 25, 9, 0, 0, 0, time.Local)
	mustRecord(t, s, "过期", old, old.Add(15*time.Minute), 15)
	mustRecord(t, s, "较新A", recentA, recentA.Add(20*time.Minute), 20)
	mustRecord(t, s, "较新B", recentB, recentB.Add(25*time.Minute), 25)

	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.Local)
	deleted, err := s.PruneDurations(30, now)
	if err != nil {
		t.Fatalf("PruneDurations 不应报错：%v", err)
	}
	if deleted != 1 {
		t.Fatalf("应删除 1 条过期记录，实际 %d", deleted)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读日志失败：%v", err)
	}
	text := string(raw)
	if strings.Contains(text, "过期") {
		t.Fatalf("过期行应被删掉：\n%s", text)
	}
	if !strings.Contains(text, "较新A") || !strings.Contains(text, "较新B") {
		t.Fatalf("未过期行应保留：\n%s", text)
	}
	if strings.Count(text, "at,title,taskId") != 1 {
		t.Fatalf("表头应保留且只有一行：\n%s", text)
	}
	if !strings.HasPrefix(text, durationLogHeader+"\n") {
		t.Fatalf("表头必须是固定列名：\n%s", text)
	}

	items, total, err := s.ReadDurations(10)
	if err != nil {
		t.Fatalf("裁剪后 ReadDurations 不应报错：%v", err)
	}
	if total != 2 || len(items) != 2 {
		t.Fatalf("裁剪后应剩 2 条，实际 total=%d len=%d", total, len(items))
	}
}

// retentionDays<=0 = 一直留存：一条都不删，文件保持原样。
func TestPruneDurationsForeverKeepsEverything(t *testing.T) {
	s, path := newDurationTestServer(t)
	base := time.Date(2020, 1, 1, 9, 0, 0, 0, time.Local)
	mustRecord(t, s, "很旧", base, base.Add(5*time.Minute), 5)
	mustRecord(t, s, "也旧", base.Add(time.Hour), base.Add(65*time.Minute), 5)

	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读日志失败：%v", err)
	}
	for _, days := range []int{0, -1} {
		deleted, err := s.PruneDurations(days, time.Now())
		if err != nil {
			t.Fatalf("留存 %d 不应报错：%v", days, err)
		}
		if deleted != 0 {
			t.Fatalf("留存 %d 不应删除任何记录，实际删了 %d", days, deleted)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读日志失败：%v", err)
	}
	if string(before) != string(after) {
		t.Fatalf("一直留存不应改动文件：\nbefore=%s\nafter=%s", before, after)
	}
}

// 文件不存在时两个函数都不报错：还没跑过任务 / 从没记录过耗时属正常。
func TestDurationsMissingFileIsNotAnError(t *testing.T) {
	s, path := newDurationTestServer(t)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("前置条件：文件不应存在，%v", err)
	}

	items, total, err := s.ReadDurations(10)
	if err != nil {
		t.Fatalf("文件不存在时 ReadDurations 不应报错：%v", err)
	}
	if total != 0 || len(items) != 0 {
		t.Fatalf("文件不存在时应为空，实际 total=%d len=%d", total, len(items))
	}

	deleted, err := s.PruneDurations(30, time.Now())
	if err != nil {
		t.Fatalf("文件不存在时 PruneDurations 不应报错：%v", err)
	}
	if deleted != 0 {
		t.Fatalf("文件不存在时不应删除任何记录，实际 %d", deleted)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("文件不存在时不应创建文件，%v", err)
	}
}

// CSV 里混坏行：跳过坏行、不 panic，好行照常返回。
func TestReadDurationsSkipsBadRows(t *testing.T) {
	s, path := newDurationTestServer(t)
	content := durationLogHeader + "\n" +
		`2026-11-20 10:00:00,"好行一",t1,2026-11-20 09:00:00,2026-11-20 10:00:00,60.00,ok` + "\n" +
		`这不是一行合法 CSV` + "\n" +
		`2026-11-21 10:00:00,"坏数值",t2,2026-11-21 09:00:00,2026-11-21 10:00:00,abc,ok` + "\n" +
		`2026-13-99 10:00:00,"坏日期",t3,2026-13-99 09:00:00,2026-13-99 10:00:00,5.00,ok` + "\n" +
		`2026-11-22 10:00:00,"好行二",t4,2026-11-22 09:00:00,2026-11-22 10:00:00,15.50,ok` + "\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("写测试 CSV 失败：%v", err)
	}

	items, total, err := s.ReadDurations(10)
	if err != nil {
		t.Fatalf("坏行不应让 ReadDurations 报错：%v", err)
	}
	if total != 2 || len(items) != 2 {
		t.Fatalf("坏行应被跳过，只剩 2 条好行，实际 total=%d len=%d", total, len(items))
	}
	if items[0].Title != "好行二" {
		t.Fatalf("应按时间倒序，最近的是好行二：%+v", items)
	}
	if items[1].Title != "好行一" || items[1].ActualMin != 60 {
		t.Fatalf("好行一解析不对：%+v", items[1])
	}
}

// limit 夹取：<=0 默认 200，>1000 夹到 1000（这里只验证不 panic 且不超过记录数）。
func TestReadDurationsLimitNormalized(t *testing.T) {
	s, _ := newDurationTestServer(t)
	base := time.Date(2026, 11, 1, 9, 0, 0, 0, time.Local)
	for i := 0; i < 3; i++ {
		ts := base.Add(time.Duration(i) * time.Hour)
		mustRecord(t, s, "任务", ts, ts.Add(5*time.Minute), 5)
	}
	for _, limit := range []int{0, -5, 2, 5000} {
		items, total, err := s.ReadDurations(limit)
		if err != nil {
			t.Fatalf("limit=%d 不应报错：%v", limit, err)
		}
		if total != 3 {
			t.Fatalf("limit=%d 时 total 应为 3，实际 %d", limit, total)
		}
		if limit == 2 && len(items) != 2 {
			t.Fatalf("limit=2 时应只返回 2 条，实际 %d", len(items))
		}
		if limit != 2 && len(items) != 3 {
			t.Fatalf("limit=%d 时应返回全部 3 条，实际 %d", limit, len(items))
		}
	}
}
