//go:build !windows

package main

// 非 Windows 兜底：cmd/desktop 本身是 Windows 专用（main.go 带 windows 构建标签，
// 依赖 wails/systray 的 Windows 实现），此文件只保证单实例辅助函数在其它平台上
// 仍能通过编译，且行为是「不做锁、允许启动」而不是假装成功拿到锁。
//
// 若将来做跨平台桌面壳，应在这里换成对应的单实例实现（Unix 域套接字 / flock），
// 而不是让调用方感知平台差异。

// desktopInstanceLock 是非 Windows 的空实现。
type desktopInstanceLock struct{}

// acquireDesktopInstance 在非 Windows 上不做锁，返回「可以启动」。
func acquireDesktopInstance(_, _ string) (*desktopInstanceLock, bool, error) {
	return nil, true, nil
}

// listen 是非 Windows 的空实现。
func (l *desktopInstanceLock) listen(func()) {}

// Release 是非 Windows 的空实现。
func (l *desktopInstanceLock) Release() {}

// signalDesktopInstance 在非 Windows 上无操作。
func signalDesktopInstance(string) error { return nil }
