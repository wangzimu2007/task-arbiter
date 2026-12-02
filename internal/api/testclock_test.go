package api

import (
	"sync"
	"time"
)

// testClock 是并发安全的可拨测试时钟。
//
// 背景（CI -race 抓到）：T58 的通知是异步 goroutine（safego.Go）里读 s.Now()，
// 而测试通过 *time.Time 直接改写时钟 → 读写竞争。测试时钟必须加锁，生产时钟不受影响。
type testClock struct {
	mu sync.RWMutex
	t  time.Time
}

func newTestClock(t time.Time) *testClock { return &testClock{t: t} }

func (c *testClock) Now() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.t
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func (c *testClock) Add(d time.Duration) time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.t.Add(d)
}
