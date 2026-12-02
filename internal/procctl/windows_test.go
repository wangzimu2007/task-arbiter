//go:build windows

package procctl

import (
	"net"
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

// TestHolderPIDFromLoopbackConnection（T22 加固真机验证）：本进程在本机回环上建一条
// TCP 连接，从「客户端侧源地址」反查应得到本进程 PID；非回环地址必须返回 0。
//
// 这是「调用方身份」的唯一可信来源（客户端自报的 PID 一律不信）：acquire 靠它记录
// holderPid，进程树上报/强杀再要求 root 是 holderPid 的后代。
func TestHolderPIDFromLoopbackConnection(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("本机回环监听不可用（沙箱/无网络栈？）：%v", err)
	}
	defer ln.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		accepted <- c
	}()
	conn, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("建立本机回环连接失败：%v", err)
	}
	defer conn.Close()
	defer func() {
		select {
		case c := <-accepted:
			_ = c.Close()
		default:
		}
	}()
	// 连接还没被 Accept 时 TCP 表里也已经有这条连接（三次握手完成）——重试几次
	// 吸收系统表的写入延迟。
	want := os.Getpid()
	for i := 0; i < 20; i++ {
		if got := HolderPID(conn.LocalAddr().String()); got == want {
			return // 通过
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("从本机回环连接 %s 反查应得到本进程 pid=%d，got=%d",
		conn.LocalAddr().String(), want, HolderPID(conn.LocalAddr().String()))
}

// TestHolderPIDNonLoopbackReturnsZero：非回环来源不猜（局域网客户端的 TCP 表在对方
// 机器上，反查不到 → 0 = holder 未知 → 上报/强杀 fail-closed）。
func TestHolderPIDNonLoopbackReturnsZero(t *testing.T) {
	for _, addr := range []string{
		"10.1.2.3:40000",
		"192.0.2.10:1234",
		"[2001:db8::1]:5555",
		"",
		"not-an-address",
	} {
		if got := HolderPID(addr); got != 0 {
			t.Fatalf("非回环/非法地址 %q 应返回 0，got %d", addr, got)
		}
	}
}

// ---------- T22 身份层（P1）：反查/镜像路径辅助函数 ----------

// TestCallerPIDForLoopbackInvalidInputs：非法/非回环输入一律返回 0（身份层 fail-closed 前提）。
func TestCallerPIDForLoopbackInvalidInputs(t *testing.T) {
	cases := []struct {
		port int
		addr string
	}{
		{0, "127.0.0.1:1234"},
		{-1, "127.0.0.1:1234"},
		{70000, "127.0.0.1:1234"},
		{8787, ""},
		{8787, "127.0.0.1"},
		{8787, "not-an-addr"},
		{8787, "127.0.0.1:0"},
		{8787, "127.0.0.1:99999"},
		{8787, "8.8.8.8:1234"},   // 非回环：TCP 表在对方机器，不能猜
		{8787, "192.0.2.1:1234"}, // TEST-NET
	}
	for _, c := range cases {
		if got := CallerPIDForLoopback(c.port, c.addr); got != 0 {
			t.Fatalf("非法输入 (%d, %q) 应返回 0，实际 %d", c.port, c.addr, got)
		}
	}
}

// TestProcessImagePathInvalidPID：PID<=0 明确报错（不 panic、不把空路径当成功）。
func TestProcessImagePathInvalidPID(t *testing.T) {
	for _, pid := range []int{0, -1} {
		if _, err := ProcessImagePath(pid); err == nil {
			t.Fatalf("PID=%d 应返回错误", pid)
		}
	}
}
