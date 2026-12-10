package api

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/notify"
)

// defaultRelayAggregateWindow 是同一任务的失败通知聚合窗口。
// 5 次补跑间隔 4–8 分钟，30 分钟足够覆盖一轮重试，又不会把不同天的问题混在一起。
const defaultRelayAggregateWindow = 30 * time.Minute

// relayAggregateSummary 是窗口结束时补发的摘要（只补发 count>1 的聚合）。
type relayAggregateSummary struct {
	Key      string
	Title    string
	Severity string
	Count    int
	First    time.Time
	Last     time.Time
}

type relayAggregateEntry struct {
	key      string
	title    string
	severity string
	first    time.Time
	last     time.Time
	count    int
	timer    *time.Timer
}

// relayAggregator 在 relay 层按「令牌 + taskId/标题」聚合失败通知。
//
// 语义：
//   - Note 首次登记返回 (true, 0)，调用方必须先真正发送成功，再 Confirm；
//   - 发送失败/策略跳过要 Forget，避免把失败重试吞掉；
//   - Confirm 后启动窗口定时器，窗口到期时若 count>1 补发一条摘要；
//   - 进程重启即丢失（内存态），这是可接受的：聚合是体验优化，不是审计账本。
type relayAggregator struct {
	mu     sync.Mutex
	now    func() time.Time
	window time.Duration
	after  func(time.Duration, func()) *time.Timer
	send   func(relayAggregateSummary)
	items  map[string]*relayAggregateEntry
}

func newRelayAggregator(now func() time.Time, window time.Duration, after func(time.Duration, func()) *time.Timer, send func(relayAggregateSummary)) *relayAggregator {
	if now == nil {
		now = time.Now
	}
	if window <= 0 {
		window = defaultRelayAggregateWindow
	}
	if after == nil {
		after = func(d time.Duration, fn func()) *time.Timer { return time.AfterFunc(d, fn) }
	}
	return &relayAggregator{
		now:    now,
		window: window,
		after:  after,
		send:   send,
		items:  make(map[string]*relayAggregateEntry),
	}
}

// Note 登记一次失败通知。first=true 表示这是窗口内第一条，调用方应发送。
// 返回的 count 是当前窗口内累计次数（首次为 1）。
func (a *relayAggregator) Note(key, title, severity string) (first bool, count int) {
	key = strings.TrimSpace(key)
	if key == "" {
		return false, 0
	}
	now := a.now()
	a.mu.Lock()
	defer a.mu.Unlock()
	if e, ok := a.items[key]; ok {
		e.count++
		e.last = now
		return false, e.count
	}
	a.items[key] = &relayAggregateEntry{
		key: key, title: title, severity: severity,
		first: now, last: now, count: 1,
	}
	return true, 1
}

// Confirm 在首条真正发送成功后启动摘要定时器。
func (a *relayAggregator) Confirm(key string) {
	key = strings.TrimSpace(key)
	if key == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	e, ok := a.items[key]
	if !ok || e.timer != nil {
		return
	}
	e.timer = a.after(a.window, func() { a.flush(key) })
}

// Forget 丢弃未确认/已失败的聚合项，确保下一次重试还能正常发。
func (a *relayAggregator) Forget(key string) {
	key = strings.TrimSpace(key)
	if key == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if e, ok := a.items[key]; ok {
		if e.timer != nil {
			e.timer.Stop()
		}
		delete(a.items, key)
	}
}

func (a *relayAggregator) flush(key string) {
	a.mu.Lock()
	e, ok := a.items[key]
	if !ok {
		a.mu.Unlock()
		return
	}
	delete(a.items, key)
	a.mu.Unlock()
	if e.count <= 1 || a.send == nil {
		return
	}
	a.send(relayAggregateSummary{
		Key: e.key, Title: e.title, Severity: e.severity,
		Count: e.count, First: e.first, Last: e.last,
	})
}

// relayAggregateKey 优先用显式 taskId；没有时用标题兜底（现有 notify.py 不发 taskId）。
func relayAggregateKey(tokenID, taskID, title string) string {
	suffix := strings.TrimSpace(taskID)
	if suffix == "" {
		suffix = strings.TrimSpace(title)
	}
	if suffix == "" {
		return ""
	}
	return tokenID + "\x00" + suffix
}

func relayAggregateEligible(severity, title string) bool {
	sev := strings.ToLower(strings.TrimSpace(severity))
	if sev != "critical" && sev != "warn" {
		return false
	}
	for _, word := range []string{"失败", "错误", "异常", "超时", "告警", "未完成"} {
		if strings.Contains(title, word) {
			return true
		}
	}
	return false
}

// relayAggregator 返回（必要时创建）聚合器；零值 Server 也安全。
func (s *Server) relayAggregator() *relayAggregator {
	s.relayMu.Lock()
	defer s.relayMu.Unlock()
	if s.relayAgg == nil {
		s.relayAgg = newRelayAggregator(s.CurTime, defaultRelayAggregateWindow, nil, s.sendRelayAggregateSummary)
	}
	return s.relayAgg
}

// sendRelayAggregateSummary 由 aggregator 定时器回调，直接走渠道分发；
// 它不经过 relay 去重/聚合，避免摘要再次被折叠。
func (s *Server) sendRelayAggregateSummary(sum relayAggregateSummary) {
	settings, err := s.Store.Settings()
	if err != nil {
		log.Printf("通知 relay 聚合：读取设置失败：%v", err)
		return
	}
	enabled := settings.NotifyEnabled == nil || *settings.NotifyEnabled
	ctx, cancel := context.WithTimeout(context.Background(), notify.DefaultDispatchTimeout)
	defer cancel()
	body := fmt.Sprintf("同一任务在聚合窗口内连续失败 %d 次；首条已推送，后续已折叠。\n首次：%s\n最近：%s",
		sum.Count, sum.First.Format("2006-01-02 15:04:05"), sum.Last.Format("2006-01-02 15:04:05"))
	report := s.DispatchNotify(ctx, notify.Message{
		Severity:  sum.Severity,
		Title:     "通知聚合｜" + sum.Title,
		Body:      body,
		Event:     "relay_aggregate",
		Source:    "relay",
		DedupeKey: "relay-aggregate:" + sum.Key + ":" + strconv.FormatInt(time.Now().UnixNano(), 10),
	}, notify.Policy{
		Enabled:      enabled,
		QuietFrom:    settings.QuietFrom,
		QuietTo:      settings.QuietTo,
		QuietMuteAll: settings.QuietMuteAll,
	})
	log.Printf("通知 relay 聚合：title=%q count=%d sent=%d skipped=%d failed=%d",
		sum.Title, sum.Count, report.Sent, report.Skipped, report.Failed)
}
