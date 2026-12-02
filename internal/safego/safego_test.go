package safego

import (
	"bytes"
	"log"
	"strings"
	"sync"
	"testing"
	"time"
)

// captureLog 把标准库 log 输出临时重定向到 buffer，返回读取函数。
//
// 为什么用标准库 log 而不是注入 logger：safego 的目标就是「任何调用方都不需要
// 改构造参数」也能兜底，所以它的日志必须走进程默认 logger；测试用同一入口验证。
func captureLog(t *testing.T) func() string {
	t.Helper()
	var mu sync.Mutex
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return buf.Write(p)
	}))
	t.Cleanup(func() { log.SetOutput(old) })
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return buf.String()
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// TestDoRecoversPanicAndKeepsGoing：单轮 tick panic 被吸收，返回 true；
// 同一循环里下一次 Do 照常执行（这就是「下一 tick 正常」）。
func TestDoRecoversPanicAndKeepsGoing(t *testing.T) {
	logs := captureLog(t)

	if panicked := Do("tick", func() { panic("注入的写失败") }); !panicked {
		t.Fatalf("Do 应报告 panic")
	}
	out := logs()
	if !strings.Contains(out, "panic 已兜底（tick）") {
		t.Fatalf("日志缺少兜底标记：%q", out)
	}
	if !strings.Contains(out, "注入的写失败") {
		t.Fatalf("日志缺少 panic 值：%q", out)
	}
	if !strings.Contains(out, "堆栈摘要") {
		t.Fatalf("日志缺少堆栈摘要：%q", out)
	}

	ran := false
	if panicked := Do("tick", func() { ran = true }); panicked {
		t.Fatalf("正常执行不应报告 panic")
	}
	if !ran {
		t.Fatalf("panic 之后的下一轮应正常执行")
	}
}

// TestGoRecoversPanic：后台协程 panic 不带走进程（测试进程本身不崩即证明）。
func TestGoRecoversPanic(t *testing.T) {
	logs := captureLog(t)

	done := make(chan struct{})
	Go("bg", func() {
		defer close(done)
		panic("后台协程崩溃")
	})
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("后台协程没有执行")
	}

	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(logs(), "panic 已兜底（bg）") {
		if time.Now().After(deadline) {
			t.Fatalf("等待后台 panic 日志超时：%q", logs())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestRecoverInsideOwnGoroutine：需要自己管协程生命周期的场景可以只 defer Recover。
func TestRecoverInsideOwnGoroutine(t *testing.T) {
	logs := captureLog(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer Recover("manual")
		panic("手工协程崩溃")
	}()
	<-done

	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(logs(), "panic 已兜底（manual）") {
		if time.Now().After(deadline) {
			t.Fatalf("等待手工 recover 日志超时：%q", logs())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestStackSummaryOneLineAndTruncated：堆栈摘要压成单行（不污染日志轮转）且长度可控。
func TestStackSummaryOneLineAndTruncated(t *testing.T) {
	s := StackSummary()
	if s == "" {
		t.Fatal("堆栈摘要不应为空")
	}
	if strings.ContainsAny(s, "\r\n") {
		t.Fatalf("堆栈摘要应是单行：%q", s)
	}
	if len(s) > maxStackBytes+64 { // 留出截断后缀的余量
		t.Fatalf("堆栈摘要过长：%d 字节", len(s))
	}
}
