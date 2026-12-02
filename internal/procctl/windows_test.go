//go:build windows

package procctl

import (
	"os"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/preempt"
)

// TestProcessesIncludesSelf 只做**只读**枚举验证：真实终止进程的行为不在单测里跑
// （API 层用假控制器覆盖），这里只确认枚举能拿到本进程及启动时间。
func TestProcessesIncludesSelf(t *testing.T) {
	procs, err := Default().Processes()
	if err != nil {
		t.Fatalf("枚举进程失败：%v", err)
	}
	if len(procs) == 0 {
		t.Fatalf("应至少枚举到本进程")
	}
	self := os.Getpid()
	var me *preempt.ProcInfo
	for i := range procs {
		if procs[i].PID == self {
			me = &procs[i]
			break
		}
	}
	if me == nil {
		t.Fatalf("枚举结果里应包含本进程 pid=%d", self)
	}
	if me.Name == "" {
		t.Fatalf("本进程名不应为空")
	}
	if me.StartedAt.IsZero() || me.StartedAt.Year() < 2020 || me.StartedAt.After(time.Now().Add(time.Minute)) {
		t.Fatalf("本进程启动时间不合理：%v", me.StartedAt)
	}
	// 父进程关系应可用（用于重建进程树）：至少部分进程有父 PID。
	hasParent := false
	for _, p := range procs {
		if p.ParentPID > 0 {
			hasParent = true
			break
		}
	}
	if !hasParent {
		t.Fatalf("应能枚举到父 PID（进程树重建依赖它）")
	}
}
