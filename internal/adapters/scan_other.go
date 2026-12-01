//go:build !windows

package adapters

import "time"

// ProcInfo 是一个进程的只读快照（非 Windows 平台的占位定义，字段与 scan_windows.go 一致）。
type ProcInfo struct {
	PID          int
	Name         string
	Image        string
	StartedAt    time.Time
	WorkingSetMB float64
	Foreground   bool
}

// ScanProcesses 在非 Windows 平台没有对应实现：外部占用检测面向的是本机 Windows
// 桌面（BetterGI / 三月七小助手 / 模拟器这类），其它平台返回空列表而不是报错。
func ScanProcesses() ([]ProcInfo, error) { return nil, nil }
