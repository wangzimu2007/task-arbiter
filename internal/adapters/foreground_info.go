package adapters

import "time"

// ForegroundWindowInfo 是用户会话内真实前台窗口的只读事实。
//
// 只在交互式用户会话里采集才有意义：Windows 服务运行在 Session 0，
// GetForegroundWindow 看不到用户桌面，必须由桌面端/会话代理采集后上报。
type ForegroundWindowInfo struct {
	OK        bool
	PID       uint32
	Process   string
	Path      string
	Title     string
	SessionID uint32
	IdleSec   int64
	Locked    bool
	At        time.Time
}
