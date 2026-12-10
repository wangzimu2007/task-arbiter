package api

import (
	"testing"
	"time"
)

func TestRelayAggregateFirstThenSummary(t *testing.T) {
	now := time.Date(2026, 12, 10, 1, 0, 0, 0, time.Local)
	var timerFn func()
	summaries := make(chan relayAggregateSummary, 1)
	a := newRelayAggregator(
		func() time.Time { return now },
		30*time.Minute,
		func(_ time.Duration, fn func()) *time.Timer {
			timerFn = fn
			return nil
		},
		func(s relayAggregateSummary) { summaries <- s },
	)

	key := relayAggregateKey("tok-1", "task-wuwa", "失败｜Wuwa")
	if first, count := a.Note(key, "失败｜Wuwa", "critical"); !first || count != 1 {
		t.Fatalf("首条应发送且计数为 1：first=%v count=%d", first, count)
	}
	a.Confirm(key)
	if timerFn == nil {
		t.Fatal("Confirm 后应注册窗口定时器")
	}

	now = now.Add(5 * time.Minute)
	if first, count := a.Note(key, "失败｜Wuwa", "critical"); first || count != 2 {
		t.Fatalf("窗口内第二条应折叠且计数为 2：first=%v count=%d", first, count)
	}

	now = now.Add(26 * time.Minute)
	timerFn() // 模拟 30 分钟窗口到期

	select {
	case sum := <-summaries:
		if sum.Count != 2 || sum.Key != key {
			t.Fatalf("摘要内容不对：%+v", sum)
		}
	case <-time.After(time.Second):
		t.Fatal("窗口到期应补发一次聚合摘要")
	}
}

func TestRelayAggregateForgetAllowsRetry(t *testing.T) {
	now := time.Date(2026, 12, 10, 1, 0, 0, 0, time.Local)
	a := newRelayAggregator(func() time.Time { return now }, time.Minute, nil, nil)
	key := relayAggregateKey("tok-1", "task-1", "失败")

	if first, _ := a.Note(key, "失败", "critical"); !first {
		t.Fatal("首条应发送")
	}
	// 首条没发出去：Forget 后重试必须还能发。
	a.Forget(key)
	if first, count := a.Note(key, "失败", "critical"); !first || count != 1 {
		t.Fatalf("Forget 后重试应重新成为首条：first=%v count=%d", first, count)
	}
}

func TestRelayAggregateTaskIDWinsAndEligibility(t *testing.T) {
	if got, want := relayAggregateKey("tok", "task-1", "失败｜标题"), "tok\x00task-1"; got != want {
		t.Fatalf("有 taskId 时应优先用 taskId：got %q want %q", got, want)
	}
	if got, want := relayAggregateKey("tok", "", "失败｜标题"), "tok\x00失败｜标题"; got != want {
		t.Fatalf("无 taskId 时应以标题兜底：got %q want %q", got, want)
	}
	if !relayAggregateEligible("critical", "🚨 失败｜Wuwa") {
		t.Fatal("critical 失败通知应可聚合")
	}
	if relayAggregateEligible("info", "失败｜Wuwa") {
		t.Fatal("info 不应聚合")
	}
	if relayAggregateEligible("warn", "✅ 完成｜Wuwa") {
		t.Fatal("非失败标题不应聚合")
	}
}
