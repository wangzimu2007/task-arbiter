//go:build !windows

package adapters

// ForegroundProcessName 在非 Windows 平台没有意义，返回空串。
func ForegroundProcessName() string { return "" }
