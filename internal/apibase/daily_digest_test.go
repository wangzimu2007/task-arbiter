package apibase

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/store"
)

func TestDailyDigestText(t *testing.T) {
	items := []digestItem{
		{Title: "每日审计", Event: NotifyEventTaskReportedFailed},
		{Title: "Civitai 每日Buzz", Event: NotifyEventTaskReportedFailed},
		{Title: "每日审计", Event: NotifyEventTaskReportedFailed},
	}
	title, body := dailyDigestText("2026-12-14", items)
	if title != "每日摘要：2026-12-14" {
		t.Fatalf("标题不对：%q", title)
	}
	if !strings.Contains(body, "2 个任务失败") || !strings.Contains(body, "每日审计") || !strings.Contains(body, "Civitai 每日Buzz") {
		t.Fatalf("摘要内容不对：%q", body)
	}
}

func TestDailyDigestFileLifecycle(t *testing.T) {
	dir := t.TempDir()
	s := &Server{DataDir: dir}
	now := time.Date(2026, 12, 14, 3, 40, 0, 0, time.Local)
	s.recordDailyDigestItem(NotifyEvent{Event: NotifyEventTaskReportedFailed, Title: "每日审计"}, now)
	s.recordDailyDigestItem(NotifyEvent{Event: NotifyEventTaskReportedFailed, Title: "Civitai 每日Buzz"}, now.Add(time.Minute))

	logPath, statePath := s.dailyDigestPaths()
	raw, err := os.ReadFile(logPath) //nolint:gosec // t.TempDir 夹具路径
	if err != nil || !strings.Contains(string(raw), "每日审计") {
		t.Fatalf("摘要日志应落盘：err=%v raw=%q", err, raw)
	}
	if err := writeDigestState(statePath, now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	items, err := readDigestItems(logPath, readDigestLastAt(statePath), now.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Fatalf("已发送时间之后的旧项不应再读：%+v", items)
	}
	if err := trimDigestLog(logPath, now.Add(2*time.Minute)); err != nil {
		t.Fatalf("裁剪失败：%v", err)
	}
	if got, _ := os.ReadFile(logPath); len(got) != 0 { //nolint:gosec // t.TempDir 夹具路径
		t.Fatalf("裁剪后应为空：%q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "logs", "daily-digest.state.json")); err != nil {
		t.Fatalf("状态文件应存在：%v", err)
	}
}
func TestDailyDigestScheduledAt0830(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "arbiter.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s := &Server{Store: db, DataDir: dir, NotifyEventsSync: true}
	s.recordDailyDigestItem(NotifyEvent{Event: NotifyEventTaskReportedFailed, Title: "昨日失败"}, time.Date(2026, 12, 14, 3, 40, 0, 0, time.Local))

	t0830 := time.Date(2026, 12, 14, 8, 30, 0, 0, time.Local)
	s.MaybeSendDailyDigest(t0830)
	logPath, statePath := s.dailyDigestPaths()
	// 没有可用渠道时摘要不能被消费，必须留到下次重试。
	if _, err := os.Stat(statePath); err == nil {
		t.Fatal("无渠道发送失败时不应写已消费状态")
	}
	if got, _ := os.ReadFile(logPath); len(got) == 0 { //nolint:gosec // t.TempDir 夹具路径
		t.Fatal("无渠道发送失败时应保留摘要日志")
	}
}
