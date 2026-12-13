package apibase

import (
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// 锁屏/无可见前台窗口时 provider 会报 OK=false；此时 Locked/IdleSec 仍有效，
// 必须合并进 ProbeResult，否则 acquire 的 userAway 判据失效，会被进程列表兜底拒绝。
func TestApplyForegroundReportKeepsLockedWhenUnavailable(t *testing.T) {
	s := &Server{}
	idle := int64(3600)
	s.SetForegroundReport(ForegroundReport{OK: false, PID: 0, Locked: true, IdleSec: &idle})

	p := core.ProbeResult{Foreground: []string{"starrail.exe"}}
	s.ApplyForegroundReport(&p)

	if p.ForegroundKnown {
		t.Fatal("OK=false 时不应把前台标为已知")
	}
	if !p.ForegroundLocked {
		t.Fatal("锁屏事实必须保留，供 userAway 放行")
	}
	if p.ForegroundIdleSec != idle {
		t.Fatalf("空闲秒数应保留：got %d want %d", p.ForegroundIdleSec, idle)
	}
}
