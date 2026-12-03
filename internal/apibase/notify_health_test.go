package apibase

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/notify"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// TestNotifyChannelHealth 汇总最近投递：连续失败、最近状态/延迟、发送/失败计数。
func TestNotifyChannelHealth(t *testing.T) {
	ds := []struct {
		channelID, status string
		latency           int64
	}{
		{"ch-a", "failed", 12},
		{"ch-a", "failed", 11},
		{"ch-a", "sent", 10},
		{"ch-b", "sent", 9},
		{"ch-b", "failed", 8},
	}
	deliveries := make([]notify.Delivery, 0, len(ds))
	for _, d := range ds {
		deliveries = append(deliveries, notify.Delivery{ChannelID: d.channelID, Type: "webhook", Status: d.status, LatencyMS: d.latency, At: "2026-12-03T10:00:00"})
	}
	health := notifyChannelHealth(deliveries)
	if len(health) != 2 {
		t.Fatalf("应有 2 个渠道健康项：%+v", health)
	}
	a := health[0]
	if a["channelId"] != "ch-a" || a["consecutiveFailures"] != 2 || a["lastStatus"] != "failed" || a["sent"] != 1 || a["failed"] != 2 {
		t.Fatalf("ch-a 健康统计不对：%+v", a)
	}
	b := health[1]
	if b["channelId"] != "ch-b" || b["consecutiveFailures"] != 0 || b["lastStatus"] != "sent" || b["sent"] != 1 || b["failed"] != 1 {
		t.Fatalf("ch-b 健康统计不对：%+v", b)
	}
}

// TestRecordChannelHealthAlerts：A 的告警只写应用内 rule_notify 事件，不触发外发。
func TestRecordChannelHealthAlerts(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "arbiter.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := &Server{Store: db, Now: func() time.Time { return time.Date(2026, 12, 3, 12, 0, 0, 0, time.Local) }}
	s.recordChannelHealthAlerts([]notify.HealthAlert{{
		Kind: notify.HealthAlertFailing, ChannelID: "ch-a", Type: "webhook", Streak: 3,
		LastError: "HTTP 500", At: "2026-12-03T12:00:00+08:00",
	}})
	events, total, err := db.Events(10, 0, "rule_notify", "", "")
	if err != nil || total != 1 {
		t.Fatalf("应写 1 条 rule_notify：total=%d err=%v", total, err)
	}
	if !strings.Contains(events[0].Detail, "notify_channel_failing") || !strings.Contains(events[0].Detail, "ch-a") {
		t.Fatalf("事件内容不对：%s", events[0].Detail)
	}
}
