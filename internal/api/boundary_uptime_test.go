package api

// T74：长时间运行的时间计算 —— 服务 uptime 在墙钟回拨后不能变成负数。

import (
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// 墙钟回拨到启动时刻之前：uptime 必须钳成 0（不能对外报负数秒）。
func TestHealthUptimeClampsAfterBackwardJump(t *testing.T) {
	started := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)
	s := newTestServer(t, &core.State{}, core.ProbeResult{})
	s.StartedAt = started

	// 正常：10:00 启动，12:00 查询 → 7200s。
	s.Now = func() time.Time { return started.Add(2 * time.Hour) }
	code, body := getDesktop(t, s, "/api/health")
	if code != 200 {
		t.Fatalf("health 应 200：%d", code)
	}
	if got, _ := body["uptimeSec"].(float64); got != 7200 {
		t.Fatalf("正常 uptimeSec 应 7200，got %v", body["uptimeSec"])
	}

	// 墙钟回拨到启动之前 1h：真实进程还在跑，但墙钟差为负 → 对外钳成 0。
	s.Now = func() time.Time { return started.Add(-time.Hour) }
	code, body = getDesktop(t, s, "/api/health")
	if code != 200 {
		t.Fatalf("回拨后 health 仍应 200：%d", code)
	}
	if got, _ := body["uptimeSec"].(float64); got != 0 {
		t.Fatalf("回拨后 uptimeSec 必须钳成 0（不能负数），got %v", body["uptimeSec"])
	}
	// 同一进程另一个时间源（metrics）也应钳住（代码复查：internal/api/metrics.go 同款判断）。
	s.Now = func() time.Time { return started.Add(-time.Minute) }
	if code, body := getDesktop(t, s, "/api/metrics"); code != 200 {
		t.Fatalf("metrics 应 200：%d", code)
	} else if got, _ := body["uptimeSec"].(float64); got != 0 {
		t.Fatalf("metrics uptimeSec 应钳成 0，got %v", body["uptimeSec"])
	}
}
