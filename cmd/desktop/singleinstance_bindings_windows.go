//go:build windows && bindings

package main

// wails build 生成前端绑定时会编译并执行一次带 bindings 标签的临时二进制，
// 那次执行会走到 main()。构建期绝不能触发「唤醒已有窗口」——否则在用户桌面上
// 正在运行的主实例会被构建进程弹出来。本文件是构建期的空实现：
// 永远视为「第一个实例」，不创建任何命名内核对象，也不发唤醒信号。
//
// 正式产物不带 bindings 标签，使用 singleinstance_windows.go 的真实实现。

// desktopInstanceLock 是构建期空实现（不持有任何内核句柄）。
type desktopInstanceLock struct{}

// acquireDesktopInstance 在 bindings 构建里永远返回「可以继续启动」。
func acquireDesktopInstance(_, _ string) (*desktopInstanceLock, bool, error) {
	return nil, true, nil
}

// listen 在 bindings 构建里是空操作。
func (l *desktopInstanceLock) listen(func()) {}

// Release 在 bindings 构建里是空操作（可重复调用、对 nil 安全）。
func (l *desktopInstanceLock) Release() {}

// signalDesktopInstance 在 bindings 构建里是空操作。
func signalDesktopInstance(string) error { return nil }
