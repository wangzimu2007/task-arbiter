package notify

// 分发器测试（T42）：过滤/免打扰/去重/限流/重试分类/发送记录。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// dispatchHarness 是分发测试的固定装置：TLS 假 webhook + 可拨动的时钟 + 管理器。
type dispatchHarness struct {
	t       *testing.T
	mgr     *Manager
	server  *httptest.Server
	now     time.Time
	hits    atomic.Int64
	handler func(w http.ResponseWriter, r *http.Request)
}

func newDispatchHarness(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) *dispatchHarness {
	t.Helper()
	h := &dispatchHarness{t: t, now: time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)}
	if handler == nil {
		handler = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }
	}
	h.handler = handler
	h.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.hits.Add(1)
		h.handler(w, r)
	}))
	t.Cleanup(h.server.Close)
	client := h.server.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client.Timeout = 2 * time.Second
	h.mgr = NewManager(filepath.Join(t.TempDir(), ChannelsFileName), client, func() time.Time { return h.now }, nil)
	h.mgr.retryBase = time.Millisecond
	h.mgr.sleep = func(time.Duration) {} // 测试不等退避
	return h
}

// addWebhook 建一个 webhook 渠道（mutate 可覆盖 enabled/minSeverity/quiet）。
func (h *dispatchHarness) addWebhook(id string, mutate func(*Channel)) Channel {
	h.t.Helper()
	ch := Channel{
		ID: id, Type: "webhook", Name: id, Enabled: true, MinSeverity: SeverityInfo,
		Config: map[string]string{"url": h.server.URL + "/hook"},
	}
	if mutate != nil {
		mutate(&ch)
	}
	created, err := h.mgr.CreateChannel(ch)
	if err != nil {
		h.t.Fatalf("建渠道 %s 失败：%v", id, err)
	}
	return created
}

func (h *dispatchHarness) message() Message {
	return Message{Severity: SeverityWarn, Title: "任务完成", Body: "渲染 已结束", Event: "task_done"}
}

func (h *dispatchHarness) policy() Policy { return Policy{Enabled: true} }

func TestDispatchFilters(t *testing.T) {
	h := newDispatchHarness(t, nil)
	h.addWebhook("ch-off", func(c *Channel) { c.Enabled = false })
	h.addWebhook("ch-critical", func(c *Channel) { c.MinSeverity = SeverityCritical })
	h.addWebhook("ch-quiet", func(c *Channel) { c.QuietHours = QuietHours{From: "09:00", To: "11:00"} })
	h.addWebhook("ch-ok", nil)

	report := h.mgr.Dispatch(t.Context(), h.message(), h.policy())
	if report.Sent != 1 || h.hits.Load() != 1 {
		t.Fatalf("只应发给 ch-ok：sent=%d hits=%d", report.Sent, h.hits.Load())
	}
	status := map[string]string{}
	for _, d := range report.Deliveries {
		status[d.ChannelID] = d.Status
	}
	if status["ch-off"] != DeliverySkippedDisabled ||
		status["ch-critical"] != DeliverySkippedSeverity ||
		status["ch-quiet"] != DeliverySkippedQuiet ||
		status["ch-ok"] != DeliverySent {
		t.Fatalf("渠道筛选结果不对：%v", status)
	}
}

func TestDispatchGlobalSwitches(t *testing.T) {
	h := newDispatchHarness(t, nil)
	h.addWebhook("ch-a", nil)

	if report := h.mgr.Dispatch(t.Context(), h.message(), Policy{Enabled: false}); report.Reason != SkipNotifyDisabled {
		t.Fatalf("通知总开关关闭时应整体跳过：%v", report)
	}
	if report := h.mgr.Dispatch(t.Context(), h.message(), Policy{Enabled: true, QuietFrom: "00:00", QuietTo: "23:59"}); report.Reason != SkipQuietHours {
		t.Fatalf("全局免打扰应整体跳过：%v", report)
	}
	if h.hits.Load() != 0 {
		t.Fatalf("整体跳过时不应发请求：%d", h.hits.Load())
	}
	// 通知总开关关闭时也不应消耗去重额度：开启后同一消息仍能发出去。
	if report := h.mgr.Dispatch(t.Context(), h.message(), h.policy()); report.Sent != 1 {
		t.Fatalf("总开关恢复后应能发送：%v", report)
	}
}

func TestDispatchDedupeWindow(t *testing.T) {
	h := newDispatchHarness(t, nil)
	h.addWebhook("ch-a", nil)
	msg := h.message()

	if report := h.mgr.Dispatch(t.Context(), msg, h.policy()); report.Sent != 1 {
		t.Fatalf("首次应发送：%v", report)
	}
	if report := h.mgr.Dispatch(t.Context(), msg, h.policy()); report.Reason != SkipDuplicate {
		t.Fatalf("窗口内重复消息应去重：%v", report)
	}
	if h.hits.Load() != 1 {
		t.Fatalf("去重不应发第二次请求：%d", h.hits.Load())
	}
	h.now = h.now.Add(DefaultDedupeWindow + time.Minute)
	if report := h.mgr.Dispatch(t.Context(), msg, h.policy()); report.Sent != 1 {
		t.Fatalf("窗口过后应重新发送：%v", report)
	}
	// 显式 dedupeKey 优先于内容哈希。
	withKey := msg
	withKey.DedupeKey = "explicit"
	if report := h.mgr.Dispatch(t.Context(), withKey, h.policy()); report.Sent != 1 {
		t.Fatalf("显式 dedupeKey 首次应发送：%v", report)
	}
	if report := h.mgr.Dispatch(t.Context(), withKey, h.policy()); report.Reason != SkipDuplicate {
		t.Fatalf("显式 dedupeKey 重复应去重：%v", report)
	}
}

func TestDispatchGlobalRateLimit(t *testing.T) {
	h := newDispatchHarness(t, nil)
	h.mgr.maxPerMinute = 2
	h.addWebhook("ch-1", nil)
	h.addWebhook("ch-2", nil)
	h.addWebhook("ch-3", nil)

	report := h.mgr.Dispatch(t.Context(), h.message(), h.policy())
	if report.Sent != 2 || report.Skipped < 1 || h.hits.Load() != 2 {
		t.Fatalf("限流结果不对：sent=%d skipped=%d hits=%d", report.Sent, report.Skipped, h.hits.Load())
	}
	limited := false
	for _, d := range report.Deliveries {
		if d.Status == DeliveryRateLimited {
			limited = true
		}
	}
	if !limited {
		t.Fatalf("应有 rate_limited 记录：%v", report.Deliveries)
	}
}

func TestDispatchRetryClassification(t *testing.T) {
	t.Run("5xx 重试后成功", func(t *testing.T) {
		var calls atomic.Int64
		h := newDispatchHarness(t, nil)
		h.handler = func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) <= 2 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusOK)
		}
		h.addWebhook("ch-a", nil)
		report := h.mgr.Dispatch(t.Context(), h.message(), h.policy())
		if report.Sent != 1 || len(report.Deliveries) != 1 || report.Deliveries[0].Attempts != 3 {
			t.Fatalf("5xx 应重试到成功：%+v", report)
		}
	})
	t.Run("4xx 不重试", func(t *testing.T) {
		var calls atomic.Int64
		h := newDispatchHarness(t, nil)
		h.handler = func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusBadRequest)
		}
		h.addWebhook("ch-a", nil)
		report := h.mgr.Dispatch(t.Context(), h.message(), h.policy())
		if report.Failed != 1 || calls.Load() != 1 {
			t.Fatalf("400 不应重试：failed=%d calls=%d", report.Failed, calls.Load())
		}
	})
	t.Run("5xx 重试耗尽记 dead-letter", func(t *testing.T) {
		h := newDispatchHarness(t, nil)
		h.handler = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) }
		h.addWebhook("ch-a", nil)
		report := h.mgr.Dispatch(t.Context(), h.message(), h.policy())
		if report.Failed != 1 || len(report.Deliveries) != 1 {
			t.Fatalf("应失败 1 条：%+v", report)
		}
		d := report.Deliveries[0]
		if d.Attempts != 3 || !d.DeadLetter {
			t.Fatalf("重试耗尽应 Attempts=3 且 DeadLetter=true：%+v", d)
		}
	})
	t.Run("400 永久失败也记 dead-letter 且不重试", func(t *testing.T) {
		h := newDispatchHarness(t, nil)
		h.handler = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadRequest) }
		h.addWebhook("ch-a", nil)
		report := h.mgr.Dispatch(t.Context(), h.message(), h.policy())
		d := report.Deliveries[0]
		if d.Attempts != 1 || !d.DeadLetter {
			t.Fatalf("400 应只尝试 1 次且 DeadLetter=true：%+v", d)
		}
	})
	t.Run("401 记凭据失败且不禁用渠道", func(t *testing.T) {
		h := newDispatchHarness(t, nil)
		h.handler = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusUnauthorized) }
		h.addWebhook("ch-a", nil)
		report := h.mgr.Dispatch(t.Context(), h.message(), h.policy())
		if len(report.Deliveries) != 1 || report.Deliveries[0].Status != DeliveryAuthFailed {
			t.Fatalf("401 应记 auth_failed：%+v", report.Deliveries)
		}
		channels, err := h.mgr.Channels()
		if err != nil || len(channels) != 1 || !channels[0].Enabled {
			t.Fatalf("凭据失败不应自动禁用渠道：%v %v", err, channels)
		}
	})
	t.Run("超时重试", func(t *testing.T) {
		h := newDispatchHarness(t, nil)
		h.handler = func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(100 * time.Millisecond)
		}
		h.addWebhook("ch-a", nil)
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		report := h.mgr.Dispatch(ctx, h.message(), h.policy())
		if report.Failed != 1 {
			t.Fatalf("超时应失败：%+v", report)
		}
	})
}

func TestDispatchDeliveryRecordBoundedAndRedacted(t *testing.T) {
	h := newDispatchHarness(t, nil)
	h.mgr.maxDeliveries = 3
	h.handler = func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"SECRET-TOKEN-IN-BODY"}`))
	}
	h.addWebhook("ch-a", nil)
	for i := 0; i < 5; i++ {
		msg := h.message()
		msg.DedupeKey = "k" + string(rune('a'+i))
		h.mgr.Dispatch(t.Context(), msg, h.policy())
	}
	deliveries := h.mgr.Deliveries(100)
	if len(deliveries) != 3 {
		t.Fatalf("发送记录应有界为 3 条，实际 %d", len(deliveries))
	}
	for _, d := range deliveries {
		if strings.Contains(d.LastError, "SECRET") || strings.Contains(d.LastError, h.server.URL) {
			t.Fatalf("发送记录泄漏密钥/URL：%q", d.LastError)
		}
		if d.ChannelID != "ch-a" || d.Type != "webhook" || d.Status != DeliveryFailed {
			t.Fatalf("发送记录形状不对：%+v", d)
		}
	}
}

func TestTestChannelBypassesFilters(t *testing.T) {
	h := newDispatchHarness(t, nil)
	h.addWebhook("ch-off", func(c *Channel) { c.Enabled = false })
	delivery, err := h.mgr.TestChannel(t.Context(), "ch-off")
	if err != nil {
		t.Fatalf("测试发送应忽略 enabled=false：%v", err)
	}
	if delivery.Status != DeliverySent || h.hits.Load() != 1 {
		t.Fatalf("测试发送结果不对：%+v hits=%d", delivery, h.hits.Load())
	}
	if _, err := h.mgr.TestChannel(t.Context(), "ch-missing"); err == nil {
		t.Fatal("不存在的渠道应报错")
	}
}
func TestDispatchPolicyMinSeverity(t *testing.T) {
	h := newDispatchHarness(t, nil)
	h.addWebhook("ch-info", nil)

	report := h.mgr.Dispatch(t.Context(), h.message(), Policy{Enabled: true, MinSeverity: SeverityCritical})
	if report.Sent != 0 || h.hits.Load() != 0 {
		t.Fatalf("策略级 critical 下限应拦掉 warn：sent=%d hits=%d", report.Sent, h.hits.Load())
	}
	if len(report.Deliveries) != 1 || report.Deliveries[0].Status != DeliverySkippedSeverity {
		t.Fatalf("应记录 skipped_severity：%+v", report.Deliveries)
	}
}

func TestDispatchCriticalBypassesQuiet(t *testing.T) {
	h := newDispatchHarness(t, nil)
	h.addWebhook("ch-a", nil)
	quiet := Policy{Enabled: true, QuietFrom: "09:00", QuietTo: "11:00", CriticalBypassQuiet: true}

	warn := h.message()
	if report := h.mgr.Dispatch(t.Context(), warn, quiet); report.Reason != SkipQuietHours {
		t.Fatalf("warn 在免打扰应整体跳过：%v", report)
	}
	crit := h.message()
	crit.Severity = SeverityCritical
	if report := h.mgr.Dispatch(t.Context(), crit, quiet); report.Sent != 1 {
		t.Fatalf("critical 应穿透全局免打扰：%v", report)
	}

	// 渠道级免打扰也应被 critical 穿透。
	h2 := newDispatchHarness(t, nil)
	h2.addWebhook("ch-q", func(c *Channel) { c.QuietHours = QuietHours{From: "09:00", To: "11:00"} })
	crit2 := h2.message()
	crit2.Severity = SeverityCritical
	if report := h2.mgr.Dispatch(t.Context(), crit2, Policy{Enabled: true, CriticalBypassQuiet: true}); report.Sent != 1 {
		t.Fatalf("critical 应穿透渠道免打扰：%v", report)
	}
}

func TestDispatchPolicyDedupeWindow(t *testing.T) {
	h := newDispatchHarness(t, nil)
	h.addWebhook("ch-a", nil)
	msg := h.message()
	msg.DedupeKey = "same-failure"
	pol := Policy{Enabled: true, DedupeWindow: 24 * time.Hour}

	if report := h.mgr.Dispatch(t.Context(), msg, pol); report.Sent != 1 {
		t.Fatalf("首次应发送：%v", report)
	}
	h.now = h.now.Add(DefaultDedupeWindow + time.Minute)
	if report := h.mgr.Dispatch(t.Context(), msg, pol); report.Reason != SkipDuplicate {
		t.Fatalf("策略 24h 窗口内应去重：%v", report)
	}
	h.now = h.now.Add(24 * time.Hour)
	if report := h.mgr.Dispatch(t.Context(), msg, pol); report.Sent != 1 {
		t.Fatalf("24h 后应重新发送：%v", report)
	}
}
func TestDispatchIgnoreChannelMinSeverity(t *testing.T) {
	h := newDispatchHarness(t, nil)
	h.addWebhook("ch-critical", func(c *Channel) { c.MinSeverity = SeverityCritical })
	report := h.mgr.Dispatch(t.Context(), h.message(), Policy{Enabled: true, IgnoreChannelMinSeverity: true})
	if report.Sent != 1 {
		t.Fatalf("摘要应忽略渠道 minSeverity：%+v", report)
	}
}
