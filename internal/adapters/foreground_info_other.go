//go:build !windows

package adapters

import "time"

// ForegroundWindowNow 在非 Windows 平台没有交互前台窗口语义。
func ForegroundWindowNow() ForegroundWindowInfo {
	return ForegroundWindowInfo{At: time.Now()}
}
