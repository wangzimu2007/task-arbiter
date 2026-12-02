package apibase

import (
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/notify"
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
