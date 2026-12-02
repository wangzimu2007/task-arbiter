package devices

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeClock 是可控时钟，用来测缓存 TTL。
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

func TestProberCache(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, 12, 2, 12, 0, 0, 0, time.Local)}
	var calls int32
	gather := func(ctx context.Context) Snapshot {
		n := atomic.AddInt32(&calls, 1)
		return Snapshot{OK: true, Platform: "windows", DisksAvailable: true,
			Disks: []Disk{{Letter: fmt.Sprintf("D%d", n), Available: true}}}
	}
	p := newProber(8*time.Second, gather, clock.now)

	s1 := p.Snapshot()
	if s1.OK != true || len(s1.Disks) != 1 || s1.Disks[0].Letter != "D1" {
		t.Fatalf("首次快照内容不对：%+v", s1)
	}
	if atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("首次应采集一次，实际 %d", calls)
	}
	// TTL 内命中缓存
	clock.advance(5 * time.Second)
	p.Snapshot()
	if atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("TTL 内不应重采，实际 %d", calls)
	}
	// 过期后：先返回旧快照，后台刷新
	clock.advance(4 * time.Second)
	s3 := p.Snapshot()
	if s3.Disks[0].Letter != "D1" {
		t.Fatalf("过期时应立即返回旧快照，得到 %+v", s3.Disks)
	}
	waitCalls(t, &calls, 2)
	// 等后台刷新写回后再取
	deadline := time.Now().Add(2 * time.Second)
	var latest Snapshot
	for time.Now().Before(deadline) {
		latest = p.Snapshot()
		if len(latest.Disks) > 0 && latest.Disks[0].Letter == "D2" {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("后台刷新后应返回新快照，得到 %+v", latest.Disks)
}

// waitCalls 轮询等待采集次数达到 want（后台刷新是异步的）。
func waitCalls(t *testing.T, calls *int32, want int32) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if atomic.LoadInt32(calls) >= want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("等待采集次数达到 %d 超时，实际 %d", want, atomic.LoadInt32(calls))
}

// TestProberStaleWhileRevalidate：缓存过期时请求路径不被采集阻塞（旧值立即返回）。
func TestProberStaleWhileRevalidate(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, 12, 2, 12, 0, 0, 0, time.Local)}
	release := make(chan struct{})
	var calls int32
	gather := func(ctx context.Context) Snapshot {
		n := atomic.AddInt32(&calls, 1)
		if n >= 2 {
			<-release // 模拟 nvidia-smi 这类慢探测
		}
		return Snapshot{OK: true, DisksAvailable: true,
			Disks: []Disk{{Letter: fmt.Sprintf("D%d", n), Available: true}}}
	}
	p := newProber(8*time.Second, gather, clock.now)
	p.Snapshot() // 首次同步采集
	clock.advance(9 * time.Second)

	start := time.Now()
	s := p.Snapshot()
	elapsed := time.Since(start)
	if elapsed > 200*time.Millisecond {
		t.Fatalf("缓存过期时请求应立刻返回旧快照，实际阻塞 %v", elapsed)
	}
	if s.Disks[0].Letter != "D1" {
		t.Fatalf("应返回旧快照，得到 %+v", s.Disks)
	}
	close(release)
	waitCalls(t, &calls, 2)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if p.Snapshot().Disks[0].Letter == "D2" {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("后台刷新完成后应拿到新快照")
}

func TestProberPanicRecovered(t *testing.T) {
	p := newProber(time.Second, func(ctx context.Context) Snapshot {
		panic("boom")
	}, time.Now)
	s := p.Snapshot()
	if s.OK {
		t.Fatalf("采集 panic 时应降级为不可用")
	}
	if !strings.Contains(s.GPUsError, "内部错误") {
		t.Fatalf("应给出不可用原因，得到 %q", s.GPUsError)
	}
}

func TestCollectFailureIsolation(t *testing.T) {
	slowTimeout := 20 * time.Millisecond
	sections := []section{
		{name: "disks", timeout: time.Second, run: func(ctx context.Context, s *Snapshot) error {
			s.Disks = []Disk{{Letter: "C:", Available: true}}
			s.DisksAvailable = true
			return nil
		}},
		{name: "network", timeout: time.Second, run: func(ctx context.Context, s *Snapshot) error {
			return errors.New("网络探测失败")
		}},
		{name: "session", timeout: time.Second, run: func(ctx context.Context, s *Snapshot) error {
			panic("session 探测炸了")
		}},
		{name: "power", timeout: slowTimeout, run: func(ctx context.Context, s *Snapshot) error {
			<-ctx.Done()
			return ctx.Err()
		}},
	}
	s := collect(context.Background(), sections)
	if !s.DisksAvailable || len(s.Disks) != 1 {
		t.Fatalf("其它分类失败不应影响磁盘结果：%+v", s)
	}
	if s.Network.Available || s.Session.Available || s.Power.Available {
		t.Fatalf("失败分类应保持 available=false")
	}
	joined := strings.Join(s.Errors, " | ")
	for _, want := range []string{"network", "session", "power"} {
		if !strings.Contains(joined, want) {
			t.Errorf("Errors 应包含 %s 的失败原因，实际：%s", want, joined)
		}
	}
	if !s.OK {
		t.Fatalf("至少一类成功时 OK 应为 true")
	}
	if s.DurationMS < 0 || s.At == "" {
		t.Fatalf("采集元信息缺失：%+v", s)
	}
	if len(s.Warnings) == 0 {
		// 磁盘正常、其它不可用：BuildWarnings 会给 gpu_unavailable 之类的提示
		t.Fatalf("应至少生成一条「不可用」提示")
	}
}

func TestProberConcurrentSnapshotSerialized(t *testing.T) {
	var calls int32
	started := make(chan struct{})
	release := make(chan struct{})
	gather := func(ctx context.Context) Snapshot {
		if atomic.AddInt32(&calls, 1) == 1 {
			close(started)
		}
		<-release
		return Snapshot{OK: true, DisksAvailable: true, Disks: []Disk{{Letter: "C:", Available: true}}}
	}
	p := newProber(time.Hour, gather, time.Now)
	done := make(chan struct{})
	go func() {
		p.Snapshot()
		close(done)
	}()
	<-started
	// 第二次调用应等第一次采集结束，而不是再采一次。
	go func() { p.Snapshot() }()
	time.Sleep(10 * time.Millisecond)
	close(release)
	<-done
	time.Sleep(20 * time.Millisecond)
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("并发调用只应采集一次，实际 %d", got)
	}
}

func TestNewProberNonNil(t *testing.T) {
	if NewProber() == nil {
		t.Fatalf("NewProber 不应返回 nil")
	}
}
