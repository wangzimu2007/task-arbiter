package apibase

import (
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

func TestLeaseOwnsForeground(t *testing.T) {
	now := core.TimeOf(time.Now())
	l := &core.Lease{
		ID: "lease-u", HolderPID: 100, TargetPID: 200,
		ProcessReport: &core.ProcessReport{
			Root:       core.ProcessRef{PID: 300, Name: "script.exe"},
			Children:   []core.ProcessRef{{PID: 401, Name: "game.exe"}},
			ReportedAt: now,
		},
	}
	cases := []struct {
		name string
		pid  int
		want bool
	}{
		{"holder", 100, true},
		{"target", 200, true},
		{"root", 300, true},
		{"child", 401, true},
		{"unrelated", 999, false},
		{"zero", 0, false},
	}
	for _, c := range cases {
		if got := leaseOwnsForeground(l, ForegroundReport{PID: c.pid}); got != c.want {
			t.Fatalf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}
