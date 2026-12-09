package notifyrelay

import (
	"errors"
	"sync"
	"time"
)

const (
	// DefaultDedupeWindow 是同令牌同 event 的去重窗口。
	DefaultDedupeWindow = 5 * time.Minute
)

// ErrRateLimited 表示超过单令牌限流。
var ErrRateLimited = errors.New("rate_limited")

// Relay 把令牌存储、单令牌限流与 event 去重组合成一个发送闸门。
//
// 只在内存里记时间窗与去重表：进程重启后限流/去重归零，这是可接受的
// （令牌本身与吊销状态是持久化的；限流是防止误循环，不是计费）。
type Relay struct {
	store *Store
	now   func() time.Time

	defaultPerMinute int
	defaultPerDay    int
	dedupeWindow     time.Duration

	mu     sync.Mutex
	minute map[string][]time.Time // tokenID -> 最近一分钟成功请求时间
	day    map[string]dayCount    // tokenID -> 当日计数
	seen   map[string]time.Time   // tokenID+"\x00"+event -> 首次时间
}

type dayCount struct {
	date  string
	count int
}

// New 创建 Relay；store 由调用方提供（便于测试注入临时路径）。
func New(store *Store, now func() time.Time, perMinute, perDay int, dedupeWindow time.Duration) *Relay {
	if now == nil {
		now = time.Now
	}
	if perMinute <= 0 {
		perMinute = DefaultPerMinute
	}
	if perDay <= 0 {
		perDay = DefaultPerDay
	}
	if dedupeWindow <= 0 {
		dedupeWindow = DefaultDedupeWindow
	}
	return &Relay{
		store:            store,
		now:              now,
		defaultPerMinute: perMinute,
		defaultPerDay:    perDay,
		dedupeWindow:     dedupeWindow,
		minute:           make(map[string][]time.Time),
		day:              make(map[string]dayCount),
		seen:             make(map[string]time.Time),
	}
}

// Store 返回底层令牌存储（CLI/测试用）。
func (r *Relay) Store() *Store { return r.store }

// Authenticate 校验令牌并返回令牌副本。
func (r *Relay) Authenticate(plain string) (Token, bool) {
	if r == nil || r.store == nil {
		return Token{}, false
	}
	return r.store.Authenticate(plain)
}

// Allow 判断该令牌此刻是否允许再发一条；超限返回 ErrRateLimited。
// 只有真正允许时才计入限流（被拒绝的请求不额外烧额度）。
func (r *Relay) Allow(token Token) error {
	perMinute := token.PerMinute
	if perMinute <= 0 {
		perMinute = r.defaultPerMinute
	}
	perDay := token.PerDay
	if perDay <= 0 {
		perDay = r.defaultPerDay
	}
	now := r.now()
	day := now.Format("2006-01-02")

	r.mu.Lock()
	defer r.mu.Unlock()

	// 分钟窗：只保留最近 60 秒。
	win := r.minute[token.ID]
	cut := now.Add(-time.Minute)
	kept := win[:0]
	for _, t := range win {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= perMinute {
		r.minute[token.ID] = kept
		return ErrRateLimited
	}
	d := r.day[token.ID]
	if d.date != day {
		d = dayCount{date: day}
	}
	if d.count >= perDay {
		r.day[token.ID] = d
		return ErrRateLimited
	}
	r.minute[token.ID] = append(kept, now)
	d.count++
	r.day[token.ID] = d
	return nil
}

// ShouldSkip 只判断同令牌同 event 是否在去重窗口内，不记账。
// 必须等真正发送成功后调用 MarkSent，否则失败重试会被吞掉。
func (r *Relay) ShouldSkip(tokenID, event string) bool {
	event = trimEvent(event)
	if event == "" {
		return false
	}
	now := r.now()
	key := tokenID + "\x00" + event
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneSeenLocked(now)
	if at, ok := r.seen[key]; ok && now.Sub(at) <= r.dedupeWindow {
		return true
	}
	return false
}

// MarkSent 记录一次成功发送；失败路径绝不能调用。
func (r *Relay) MarkSent(tokenID, event string) {
	event = trimEvent(event)
	if event == "" {
		return
	}
	now := r.now()
	key := tokenID + "\x00" + event
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneSeenLocked(now)
	r.seen[key] = now
}

func (r *Relay) pruneSeenLocked(now time.Time) {
	for k, at := range r.seen {
		if now.Sub(at) > r.dedupeWindow {
			delete(r.seen, k)
		}
	}
}

func trimEvent(event string) string {
	// 避免依赖 strings 包的额外导入噪音：这里只做首尾空白裁剪。
	start, end := 0, len(event)
	for start < end && (event[start] == ' ' || event[start] == '\t' || event[start] == '\n' || event[start] == '\r') {
		start++
	}
	for end > start && (event[end-1] == ' ' || event[end-1] == '\t' || event[end-1] == '\n' || event[end-1] == '\r') {
		end--
	}
	return event[start:end]
}
