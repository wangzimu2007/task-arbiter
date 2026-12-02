package main

import (
	"bytes"
	"context"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// logSink 把标准库 log 输出收进 buffer，用于断言「日志有记录」。
type logSink struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *logSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *logSink) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

func captureArbiterLog(t *testing.T) *logSink {
	t.Helper()
	sink := &logSink{}
	old := log.Writer()
	log.SetOutput(sink)
	t.Cleanup(func() { log.SetOutput(old) })
	return sink
}

// TestRunExpiryLoopSurvivesPanicInTick 是 T76 的核心验收：
// 注入一个会 panic 的 tick（模拟一次写失败），验证
//  1. 进程存活 —— panic 没把测试进程带走；
//  2. 日志有记录 —— 含协程标识、panic 值、堆栈摘要；
//  3. 下一 tick 正常 —— panic 之后 tick 继续被调度执行。
func TestRunExpiryLoopSurvivesPanicInTick(t *testing.T) {
	logs := captureArbiterLog(t)

	var ticks, panics int32
	tick := func() {
		n := atomic.AddInt32(&ticks, 1)
		if n == 1 {
			atomic.AddInt32(&panics, 1)
			panic("注入的写失败")
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		runExpiryLoop(ctx, 2*time.Millisecond, tick)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for atomic.LoadInt32(&ticks) < 3 {
		if time.Now().After(deadline) {
			t.Fatalf("panic 后循环没有继续跑下一轮：ticks=%d", atomic.LoadInt32(&ticks))
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done

	if got := atomic.LoadInt32(&panics); got != 1 {
		t.Fatalf("应只注入一次 panic：%d", got)
	}
	out := logs.String()
	for _, want := range []string{"panic 已兜底（expiry-tick）", "注入的写失败", "堆栈摘要"} {
		if !strings.Contains(out, want) {
			t.Fatalf("日志缺少 %q：%q", want, out)
		}
	}
}

// TestExpiryTickRunsAgainstRealStore：expiryTick 抽成函数后仍能对真实库跑完一轮，
// 且连续两轮都不返回错误/panic（「下一 tick 正常」在真实存储路径上的证据）。
func TestExpiryTickRunsAgainstRealStore(t *testing.T) {
	captureArbiterLog(t)
	db, err := store.Open(filepath.Join(t.TempDir(), "arbiter.db"))
	if err != nil {
		t.Fatalf("打开临时库失败：%v", err)
	}
	defer db.Close()

	// probes=nil：ticker 在没有 adapters 的场景下也必须能跑（既有语义）。
	expiryTick(db, nil, nil)
	expiryTick(db, nil, nil)

	if _, err := db.Load(); err != nil {
		t.Fatalf("tick 之后库应可正常读取：%v", err)
	}
}
