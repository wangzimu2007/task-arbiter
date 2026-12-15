//go:build windows

package adapters

import (
	"errors"
	"os"
	"testing"

	"golang.org/x/sys/windows"
)

// R1-07：只有“明确不存在”才是 Dead；拒绝访问/其他查询错误必须是 Unknown，
// 由 PIDAlive 保守映射为存活。
func TestClassifyOpenProcessError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want ProcessState
	}{
		{"invalid_parameter_dead", windows.ERROR_INVALID_PARAMETER, ProcessDead},
		{"access_denied_unknown", windows.ERROR_ACCESS_DENIED, ProcessUnknown},
		{"other_unknown", errors.New("transient query failure"), ProcessUnknown},
		{"nil_unknown", nil, ProcessUnknown},
	}
	for _, tc := range cases {
		if got := classifyOpenProcessError(tc.err); got != tc.want {
			t.Fatalf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}

func TestClassifyWaitResult(t *testing.T) {
	cases := []struct {
		name  string
		event uint32
		err   error
		want  ProcessState
	}{
		{"signaled_dead", waitObject0, nil, ProcessDead},
		{"timeout_alive", waitTimeout, nil, ProcessAlive},
		{"wait_failed_unknown", 0xFFFFFFFF, errors.New("wait failed"), ProcessUnknown},
		{"unknown_event", 123, nil, ProcessUnknown},
		{"error_unknown", waitObject0, errors.New("query failed"), ProcessUnknown},
	}
	for _, tc := range cases {
		if got := classifyWaitResult(tc.event, tc.err); got != tc.want {
			t.Fatalf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}

// R1-07：PIDAlive 必须把 Unknown 当存活；只有 Dead 才 false。用 seam 直接验证，
// 避免“Unknown 与 Alive 在 bool 层不可区分”的夹具盲区。
func TestPIDAliveUnknownIsConservative(t *testing.T) {
	old := pidStateFn
	t.Cleanup(func() { pidStateFn = old })
	for _, tc := range []struct {
		state ProcessState
		want  bool
	}{
		{ProcessAlive, true},
		{ProcessUnknown, true},
		{ProcessDead, false},
	} {
		pidStateFn = func(int) ProcessState { return tc.state }
		if got := PIDAlive(1234); got != tc.want {
			t.Fatalf("state=%v: PIDAlive=%v want %v", tc.state, got, tc.want)
		}
	}
}

func TestPIDStateEdgeCases(t *testing.T) {
	if got := PIDState(0); got != ProcessDead {
		t.Fatalf("PID 0 应为 Dead：%v", got)
	}
	if got := PIDState(-1); got != ProcessDead {
		t.Fatalf("负 PID 应为 Dead：%v", got)
	}
	// 当前测试进程必然存活；同时验证 PIDAlive 对明确存活返回 true。
	pid := os.Getpid()
	if got := PIDState(pid); got != ProcessAlive {
		t.Fatalf("当前进程应为 Alive：%v", got)
	}
	if !PIDAlive(pid) {
		t.Fatal("PIDAlive(当前进程) 应为 true")
	}
	if PIDAlive(0) {
		t.Fatal("PIDAlive(0) 不应为 true")
	}
}
