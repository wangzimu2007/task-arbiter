package notify

import (
	"path/filepath"
	"testing"
	"time"
)

func TestWechatEventAllowed(t *testing.T) {
	cases := []struct {
		msg  Message
		want bool
	}{
		{Message{Severity: SeverityCritical, Event: "whatever"}, true},
		{Message{Severity: SeverityWarn, Event: "task_pending"}, true},
		{Message{Severity: SeverityWarn, Event: "task_failed"}, true},
		{Message{Severity: SeverityInfo, Event: "daily_digest"}, true},
		{Message{Severity: SeverityInfo, Event: "task_completed"}, false},
	}
	for _, tc := range cases {
		got := wechatEventAllowed(tc.msg)
		if got != tc.want {
			t.Fatalf("wechatEventAllowed(%+v) = %v, want %v", tc.msg, got, tc.want)
		}
	}
}

func TestServerChanQuotaPersistsAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notify-channels.json")
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.Local)
	clock := func() time.Time { return now }
	m := NewManager(path, nil, clock, nil)
	for i := 0; i < ServerChanDailyLimit; i++ {
		if !m.serverChanQuotaAvailable(now) {
			t.Fatalf("第 %d 条时预算应仍可用", i+1)
		}
		m.consumeServerChanQuota(now)
	}
	if m.serverChanQuotaAvailable(now) {
		t.Fatal("第 6 条应被日配额拒绝")
	}

	// 新实例模拟服务重启：必须从文件恢复，不能清零。
	m2 := NewManager(path, nil, clock, nil)
	if m2.serverChanQuotaAvailable(now) {
		t.Fatal("重启后配额不应清零")
	}

	// 次日恢复。
	now = now.AddDate(0, 0, 1)
	if !m2.serverChanQuotaAvailable(now) {
		t.Fatal("次日配额应恢复")
	}
}
