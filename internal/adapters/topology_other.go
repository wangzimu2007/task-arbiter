//go:build !windows

package adapters

import (
	"fmt"
	"runtime"

	"github.com/wangzimu2007/task-arbiter/internal/cpuplace"
)

// DetectTopology 在非 Windows 平台没有处理器组/SMT 探测：退化为同质核
// （每个逻辑核一个物理核、无 SMT/P-E），只影响建议与展示，不影响准入。
func DetectTopology() cpuplace.Topology {
	return cpuplace.Homogeneous(runtime.NumCPU(), "runtime-fallback（非 Windows，无处理器关系探测）")
}

// SetProcessAffinity 在非 Windows 平台不支持：自动绑定会跳过并记日志。
func SetProcessAffinity(pid int, mask uint64) error {
	return fmt.Errorf("非 Windows 平台不支持设置进程 CPU 亲和性（pid=%d, mask=0x%x）", pid, mask)
}
