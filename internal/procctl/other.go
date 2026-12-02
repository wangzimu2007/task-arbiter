//go:build !windows

// Package procctl 的非 Windows 兜底实现：不枚举、不终止。
//
// v2 的生产目标只有 Windows（计划任务/桌面壳都在 Windows 上），但 `go vet ./...`
// 与 CI 可能跑在 Linux；非 Windows 上明确报「不支持」，避免静默假装成功。
package procctl

import (
	"errors"

	"github.com/wangzimu2007/task-arbiter/internal/preempt"
)

// errUnsupported 表示当前平台不支持进程树强制终止。
var errUnsupported = errors.New("当前平台不支持进程树强制终止（仅 Windows）")

type unsupportedController struct{}

var _ preempt.Controller = unsupportedController{}

// Default 返回平台默认控制器（非 Windows = 明确不支持）。
func Default() preempt.Controller { return unsupportedController{} }

// Processes 在非 Windows 上不可用。
func (unsupportedController) Processes() ([]preempt.ProcInfo, error) {
	return nil, errUnsupported
}

// Terminate 在非 Windows 上不可用（永远不真的终止任何进程）。
func (unsupportedController) Terminate(pid int) error { return errUnsupported }
