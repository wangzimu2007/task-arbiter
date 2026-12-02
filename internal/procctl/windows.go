//go:build windows

// Package procctl 是「进程枚举 + 强制终止」的平台实现。
//
// 只给抢占阶段 2 的强制终止用：枚举全量进程（带父 PID / 启动时间）供
// internal/preempt 做归属校验，然后按计划调用 TerminateProcess。
//
// 安全边界：
//   - 枚举是只读的，不做任何修改；
//   - 终止前会拒绝 PID<=4、拒绝本进程自身；保护名单与系统关键进程的判定在
//     internal/preempt（纯函数）里做，本包只执行已经过校验的单个 PID；
//   - 测试不导入本包的真实行为：API 层通过 preempt.Controller 注入假实现。
package procctl

import (
	"fmt"
	"os"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/wangzimu2007/task-arbiter/internal/preempt"
)

// scanDeadline 是一次全量枚举的总耗时上限：强制终止路径上等太久没有意义，
// 超时后返回已经拿到的部分快照（会因「根进程找不到」而拒绝强杀，宁可少杀）。
const scanDeadline = 500 * time.Millisecond

// terminateTimeout 是 TerminateProcess 之后等待进程退出的上限。
const terminateTimeout = 3000 * time.Millisecond

// waitTimeout 对应 Win32 的 WAIT_TIMEOUT（x/sys/windows 只导出了 WAIT_OBJECT_0）。
const waitTimeout = 0x00000102

// winController 是 Windows 的进程控制器。
type winController struct{}

// 编译期确认实现了 preempt.Controller。
var _ preempt.Controller = winController{}

// Default 返回平台默认控制器（Windows = 真实实现）。
func Default() preempt.Controller { return winController{} }

// Processes 枚举本机进程：PID / 父 PID / 进程名 / 启动时间。
//
// 读不到启动时间的进程（系统/受保护进程很常见）保留 PID 与名称、StartedAt 留零值：
// 归属校验会因为「读不到实测启动时间，无法排除 PID 复用」而拒绝强杀这类进程 ——
// 这是有意的 fail-closed。
func (winController) Processes() ([]preempt.ProcInfo, error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, fmt.Errorf("创建进程快照失败：%w", err)
	}
	defer windows.CloseHandle(snap)

	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	out := make([]preempt.ProcInfo, 0, 256)
	deadline := time.Now().Add(scanDeadline)
	for err = windows.Process32First(snap, &entry); err == nil; err = windows.Process32Next(snap, &entry) {
		pid := int(entry.ProcessID)
		if pid > 4 {
			p := preempt.ProcInfo{
				PID:       pid,
				ParentPID: int(entry.ParentProcessID),
				Name:      windows.UTF16ToString(entry.ExeFile[:]),
			}
			if started, ok := processStartedAt(pid); ok {
				p.StartedAt = started
			}
			out = append(out, p)
		}
		if time.Now().After(deadline) {
			break
		}
	}
	return out, nil
}

// Terminate 强制终止单个进程并等待它退出；失败返回可读的 error。
//
// 注意：调用方必须先通过 internal/preempt.PlanForceKill 的归属/保护校验；
// 这里再兜一层 PID<=4 / 自身进程的硬拒绝，防止调用方写错。
func (winController) Terminate(pid int) error {
	if pid <= 4 {
		return fmt.Errorf("拒绝终止系统进程 pid=%d", pid)
	}
	if pid == os.Getpid() {
		return fmt.Errorf("拒绝终止 arbiter 自身进程 pid=%d", pid)
	}
	const access = windows.PROCESS_TERMINATE | windows.PROCESS_QUERY_LIMITED_INFORMATION | windows.SYNCHRONIZE
	h, err := windows.OpenProcess(access, false, uint32(pid))
	if err != nil {
		return fmt.Errorf("打开进程失败：%w", err)
	}
	defer windows.CloseHandle(h)
	if err := windows.TerminateProcess(h, 1); err != nil {
		return fmt.Errorf("TerminateProcess 失败：%w", err)
	}
	event, err := windows.WaitForSingleObject(h, uint32(terminateTimeout/time.Millisecond))
	if err != nil {
		return nil // 已经发出终止请求；等待失败不影响「已终止」的判定
	}
	if event == waitTimeout {
		return fmt.Errorf("终止请求已发出，但进程在 %s 内未退出", terminateTimeout)
	}
	return nil
}

// processStartedAt 读进程创建时间；读不到时 ok=false。
func processStartedAt(pid int) (time.Time, bool) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return time.Time{}, false
	}
	defer windows.CloseHandle(h)
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &creation, &exit, &kernel, &user); err != nil {
		return time.Time{}, false
	}
	ns := creation.Nanoseconds()
	if ns <= 0 {
		return time.Time{}, false
	}
	return time.Unix(ns/1_000_000_000, ns%1_000_000_000), true
}
