//go:build !windows

package devices

import (
	"context"
	"time"
)

// collectAll 在非 Windows 平台返回「全部不可用」的空快照：不 panic、不伪造 0。
//
// /api/state.devices 与 /api/devices 仍然存在（结构稳定），只是每个分类
// available=false 且 error 说明平台不支持；前端显示「不可用」。
func collectAll(ctx context.Context, _ AdbOptions) Snapshot {
	s := Unavailable("仅支持 Windows 设备探测")
	s.At = time.Now().Format(time.RFC3339)
	s.DurationMS = 0
	return s
}
