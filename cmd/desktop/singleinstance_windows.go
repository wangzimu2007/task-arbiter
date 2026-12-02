//go:build windows && !bindings

package main

// T62 桌面单实例：Windows 命名 Mutex + 命名事件。
//
// 为什么不用「找窗口标题」：窗口标题会变、窗口可能还没创建、多显示器/隐藏窗口也不
// 可靠；命名内核对象由操作系统保证唯一性，进程被强杀时句柄随进程消失，不会留下
// 需要手工清理的锁文件。
//
// 为什么用 //go:build !bindings：`wails build` 会编译并**执行**一个带 bindings
// 标签的临时二进制来生成前端绑定（见 wails 的 pkg/commands/bindings）。那次执行会
// 走到 main()，如果启用真实唤醒逻辑，构建机桌面上正在运行的窗口会被弹出来。构建期
// 用 singleinstance_bindings_windows.go 的空实现规避，正式产物（不带 bindings 标签）
// 用本文件的真实实现。

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sys/windows"
)

// desktopInstanceLock 是单实例锁的句柄集合；Release 幂等。
type desktopInstanceLock struct {
	mutex windows.Handle
	event windows.Handle
	stop  chan struct{}
	done  chan struct{}
	once  sync.Once
	// listening 由 listen 置位；Release 需要知道要不要等监听协程退出再关句柄。
	listening bool
}

// acquireDesktopInstance 尝试取得「当前会话唯一」的桌面实例锁。
//
// 返回 (锁, true, nil) = 本进程是第一个实例，必须持有并最终 Release；
// 返回 (nil, false, nil) = 已有实例在跑，调用方应唤醒它后退出；
// 返回 (nil, false, err) = 锁机制不可用，调用方应按 fail-open 继续启动（不拦用户）。
func acquireDesktopInstance(mutexName, eventName string) (*desktopInstanceLock, bool, error) {
	mutexPtr, err := windows.UTF16PtrFromString(mutexName)
	if err != nil {
		return nil, false, fmt.Errorf("单实例互斥体名非法：%w", err)
	}
	mutexHandle, err := windows.CreateMutex(nil, false, mutexPtr)
	// 注意 x/sys/windows 的语义：同名对象已存在时 CreateMutex **仍返回有效句柄**，
	// 但把 ERROR_ALREADY_EXISTS 作为 err 返回（见 zsyscall 生成代码）。所以这里要
	// 按 err 分类，而不是像 Win32 原始 API 那样再查 GetLastError。
	if err != nil {
		if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			if mutexHandle != 0 {
				_ = windows.CloseHandle(mutexHandle)
			}
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("创建单实例互斥体失败：%w", err)
	}

	eventPtr, err := windows.UTF16PtrFromString(eventName)
	if err != nil {
		_ = windows.CloseHandle(mutexHandle)
		return nil, false, fmt.Errorf("唤醒事件名非法：%w", err)
	}
	// 自动重置事件：一次 SetEvent 只唤醒一次等待，避免旧信号堆积。
	eventHandle, err := windows.CreateEvent(nil, 0, 0, eventPtr)
	if err != nil {
		_ = windows.CloseHandle(mutexHandle)
		return nil, false, fmt.Errorf("创建唤醒事件失败：%w", err)
	}

	return &desktopInstanceLock{
		mutex: mutexHandle,
		event: eventHandle,
		stop:  make(chan struct{}),
		done:  make(chan struct{}),
	}, true, nil
}

// listen 起一个协程等待第二实例的唤醒信号；收到信号就调用 onActivate。
//
// 用 250ms 超时轮询而不是无限等待：Release 关闭 stop 后，最多 250ms 协程就退出，
// Release 再关闭内核句柄，避免「关句柄时还有线程在 Wait」的未定义行为。
func (l *desktopInstanceLock) listen(onActivate func()) {
	if l == nil || onActivate == nil {
		return
	}
	l.listening = true
	go func() {
		defer close(l.done)
		for {
			select {
			case <-l.stop:
				return
			default:
			}
			state, err := windows.WaitForSingleObject(l.event, 250)
			if err != nil {
				return
			}
			if state == windows.WAIT_OBJECT_0 {
				onActivate()
			}
		}
	}()
}

// Release 释放单实例锁：先停监听协程，再关事件/互斥体句柄。可重复调用。
func (l *desktopInstanceLock) Release() {
	if l == nil {
		return
	}
	l.once.Do(func() {
		if l.stop != nil {
			close(l.stop)
		}
		if l.listening && l.done != nil {
			select {
			case <-l.done:
			case <-time.After(2 * time.Second):
			}
		}
		if l.event != 0 {
			_ = windows.CloseHandle(l.event)
			l.event = 0
		}
		if l.mutex != 0 {
			_ = windows.CloseHandle(l.mutex)
			l.mutex = 0
		}
	})
}

// signalDesktopInstance 给「已有实例」发一次唤醒信号（尝试打开它创建的命名事件）。
//
// 第一个实例刚启动时事件可能还没创建：短间隔重试最多 1 秒，避免「明明有实例却
// 唤不醒」。1 秒后仍打不开才返回错误（调用方只记日志后退出，不阻塞用户）。
func signalDesktopInstance(eventName string) error {
	eventPtr, err := windows.UTF16PtrFromString(eventName)
	if err != nil {
		return fmt.Errorf("唤醒事件名非法：%w", err)
	}
	var lastErr error
	for attempt := 0; attempt < 20; attempt++ {
		handle, oerr := windows.OpenEvent(windows.EVENT_MODIFY_STATE, false, eventPtr)
		if oerr == nil {
			serr := windows.SetEvent(handle)
			_ = windows.CloseHandle(handle)
			if serr != nil {
				return fmt.Errorf("发送唤醒信号失败：%w", serr)
			}
			return nil
		}
		lastErr = oerr
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("打开唤醒事件失败：%w", lastErr)
}
