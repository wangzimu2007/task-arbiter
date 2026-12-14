package apibase

import (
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
	if !strings.Contains(body, "2 条失败任务") || !strings.Contains(body, "每日审计") || !strings.Contains(body, "Civitai 每日Buzz") {
		t.Fatalf("摘要内容不对：%q", body)
	}
}

func TestDailyDigestScheduledAt0830(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "arbiter.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s := &Server{Store: db, Now: func() time.Time { return time.Date(2026, 12, 14, 8, 29, 0, 0, time.Local) }}
	s.recordDailyDigestItem(NotifyEvent{Event: NotifyEventTaskReportedFailed, Title: "失败A"}, s.Now())
	s.MaybeSendDailyDigest(s.Now())
	if s.dailyDigestLastDate != "" {
		t.Fatal("08:29 不应发送/标记摘要")
	}
	if len(s.dailyDigestItems) != 1 {
		t.Fatal("摘要项应保留到 08:30")
	}

	s.Now = func() time.Time { return time.Date(2026, 12, 14, 8, 30, 0, 0, time.Local) }
	s.MaybeSendDailyDigest(s.Now())
	if s.dailyDigestLastDate != "2026-12-14" {
		t.Fatalf("08:30 应标记已发：%q", s.dailyDigestLastDate)
	}
	if len(s.dailyDigestItems) != 0 {
		t.Fatal("发送后摘要项应清空")
	}
	// 同一天再次 tick 不再重复发送。
	s.recordDailyDigestItem(NotifyEvent{Event: NotifyEventTaskReportedFailed, Title: "失败B"}, s.Now())
	s.MaybeSendDailyDigest(s.Now())
	if len(s.dailyDigestItems) != 1 {
		t.Fatal("同日不应再次发送；新项留到下次摘要")
	}
}
