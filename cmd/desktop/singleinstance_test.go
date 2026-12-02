//go:build windows && !bindings

package main

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// siTestSeq 给每个测试造互不相同的命名对象名，避免并行/重跑时撞名。
var siTestSeq int64

// siTestNames 返回一对「当前进程唯一」的测试用互斥体名 / 事件名。
func siTestNames() (mutexName, eventName string) {
	id := atomic.AddInt64(&siTestSeq, 1)
	return fmt.Sprintf(`Local\arbiter-si-test-m-%d-%d`, os.Getpid(), id),
		fmt.Sprintf(`Local\arbiter-si-test-e-%d-%d`, os.Getpid(), id)
}

// TestSingleInstanceNamesAreSessionScoped：名字必须落在 Local\ 会话命名空间，
// 且互斥体与事件名不同（否则会把「第二个实例」误判成「已被唤醒」）。
func TestSingleInstanceNamesAreSessionScoped(t *testing.T) {
	mutexName, eventName := singleInstanceMutexName(), singleInstanceActivateEvent()
	for _, name := range []string{mutexName, eventName} {
		if name == "" {
			t.Fatal("单实例对象名不能为空")
		}
		if !strings.HasPrefix(name, `Local\`) {
			t.Fatalf("单实例对象名必须用 Local\\ 会话命名空间（按用户会话唯一），实际 %q", name)
		}
		if strings.HasPrefix(name, `Global\`) {
			t.Fatalf("不能用 Global\\（那会变成整机唯一，多用户会话互相打架）：%q", name)
		}
	}
	if mutexName == eventName {
		t.Fatalf("互斥体与唤醒事件不能同名：%q", mutexName)
	}
}

// TestSecondInstanceIsRejected：第一个实例拿锁成功后，第二个必须被识别为「已有实例」。
func TestSecondInstanceIsRejected(t *testing.T) {
	mutexName, eventName := siTestNames()

	first, ok, err := acquireDesktopInstance(mutexName, eventName)
	if err != nil || !ok || first == nil {
		t.Fatalf("第一个实例应拿到锁：ok=%v err=%v lock=%v", ok, err, first)
	}
	defer first.Release()

	second, ok, err := acquireDesktopInstance(mutexName, eventName)
	if err != nil {
		t.Fatalf("第二个实例不应报错：%v", err)
	}
	if ok || second != nil {
		t.Fatalf("第二个实例应被拒绝（ok=false），实际 ok=%v lock=%v", ok, second)
	}

	// 第一个实例释放后，新进程应能重新拿到锁（不留残留）。
	first.Release()
	third, ok, err := acquireDesktopInstance(mutexName, eventName)
	if err != nil || !ok || third == nil {
		t.Fatalf("释放后应能重新拿锁：ok=%v err=%v", ok, err)
	}
	third.Release()
}

// TestReleaseIsIdempotentAndNilSafe：Release/listen 对 nil 与重复调用都安全。
func TestReleaseIsIdempotentAndNilSafe(t *testing.T) {
	var nilLock *desktopInstanceLock
	nilLock.listen(func() {})
	nilLock.Release()

	mutexName, eventName := siTestNames()
	lock, ok, err := acquireDesktopInstance(mutexName, eventName)
	if err != nil || !ok {
		t.Fatalf("拿锁失败：ok=%v err=%v", ok, err)
	}
	lock.listen(func() {})
	lock.Release()
	lock.Release() // 第二次必须无 panic
}

// TestActivationListenerReceivesSignal：第二实例发出的唤醒信号必须送到监听协程。
func TestActivationListenerReceivesSignal(t *testing.T) {
	mutexName, eventName := siTestNames()
	lock, ok, err := acquireDesktopInstance(mutexName, eventName)
	if err != nil || !ok {
		t.Fatalf("拿锁失败：ok=%v err=%v", ok, err)
	}
	defer lock.Release()

	activated := make(chan struct{}, 1)
	lock.listen(func() {
		select {
		case activated <- struct{}{}:
		default:
		}
	})

	if err := signalDesktopInstance(eventName); err != nil {
		t.Fatalf("发送唤醒信号失败：%v", err)
	}
	select {
	case <-activated:
	case <-time.After(3 * time.Second):
		t.Fatal("监听协程 3 秒内没收到唤醒信号")
	}
}

// TestSignalBeforeListenIsBuffered：第一个实例还没开始监听时收到的信号不能丢
// （自动重置事件会保持「已触发」直到被 Wait 消费）。
func TestSignalBeforeListenIsBuffered(t *testing.T) {
	mutexName, eventName := siTestNames()
	lock, ok, err := acquireDesktopInstance(mutexName, eventName)
	if err != nil || !ok {
		t.Fatalf("拿锁失败：ok=%v err=%v", ok, err)
	}
	defer lock.Release()

	if err := signalDesktopInstance(eventName); err != nil {
		t.Fatalf("发送唤醒信号失败：%v", err)
	}
	activated := make(chan struct{}, 1)
	lock.listen(func() {
		select {
		case activated <- struct{}{}:
		default:
		}
	})
	select {
	case <-activated:
	case <-time.After(3 * time.Second):
		t.Fatal("监听启动前发出的信号丢失（启动期竞态）")
	}
}

// TestConcurrentAcquireOnlyOneWinner：并发抢锁时恰好一个实例成功，其余全部被拒。
func TestConcurrentAcquireOnlyOneWinner(t *testing.T) {
	mutexName, eventName := siTestNames()

	const contenders = 16
	var (
		wg     sync.WaitGroup
		wins   atomic.Int32
		winner atomic.Value // *desktopInstanceLock
	)
	wg.Add(contenders)
	for i := 0; i < contenders; i++ {
		go func() {
			defer wg.Done()
			lock, ok, err := acquireDesktopInstance(mutexName, eventName)
			if err != nil {
				t.Errorf("并发抢锁不应报错：%v", err)
				return
			}
			if ok {
				wins.Add(1)
				winner.Store(lock)
			}
		}()
	}
	wg.Wait()

	if got := wins.Load(); got != 1 {
		t.Fatalf("并发抢锁应恰好 1 个成功，实际 %d", got)
	}
	if lock, _ := winner.Load().(*desktopInstanceLock); lock != nil {
		lock.Release()
	}
}

// TestSignalWithoutListenerFails：没有实例时发唤醒信号应报错（不是静默成功），
// 调用方据此只记日志、不阻塞退出。重试窗口约 1 秒。
func TestSignalWithoutListenerFails(t *testing.T) {
	_, eventName := siTestNames()
	if err := signalDesktopInstance(eventName); err == nil {
		t.Fatal("没有实例时发送唤醒信号应返回错误")
	}
}
