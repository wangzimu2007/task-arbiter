//go:build windows

package adapters

import (
	"math"
	"os"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ProcInfo 是一个进程的只读快照。**只读**：本包不会结束、挂起或修改任何进程，
// 外部占用检测的全部动作就是「看一眼再报给用户」。
type ProcInfo struct {
	PID          int
	Name         string    // 进程名（含 .exe），来自 Toolhelp 快照
	Image        string    // 完整路径；打不开受保护进程时为空
	StartedAt    time.Time // 启动时间；取不到时为零值
	WorkingSetMB float64   // 工作集内存（MB）；取不到时 0
	Foreground   bool      // 是否当前前台窗口所属进程
}

// scanDeadline 是一次全量扫描的总耗时上限。
//
// 桌面端每 10 秒刷新一次外部占用表，几百个进程逐个 OpenProcess + 三次查询通常在
// 几十毫秒内；这里兜 300ms 是为了防止个别假死进程把接口拖住——超时后返回已经
// 拿到的部分结果，宁可少列一条也不阻塞 UI。
const scanDeadline = 300 * time.Millisecond

var (
	scanPsapi  = syscall.NewLazyDLL("psapi.dll")
	scanUser32 = syscall.NewLazyDLL("user32.dll")

	procGetProcessMemoryInfo     = scanPsapi.NewProc("GetProcessMemoryInfo")
	procGetForegroundWindow      = scanUser32.NewProc("GetForegroundWindow")
	procGetWindowThreadProcessID = scanUser32.NewProc("GetWindowThreadProcessId")
)

// processMemoryCounters 与 Win32 的 PROCESS_MEMORY_COUNTERS 布局一致。
type processMemoryCounters struct {
	Cb                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

// ScanProcesses 枚举本机进程并填 ProcInfo（Windows 实现）。
//
// 容错策略：单个进程打不开（系统/受保护进程很常见）就保留 PID+名称、其余字段留空并
// 继续；枚举整体失败才返回 error。绝不 panic，也绝不因为一条记录失败就整轮放弃。
func ScanProcesses() ([]ProcInfo, error) {
	self := os.Getpid()
	fgPID := foregroundPID()
	deadline := time.Now().Add(scanDeadline)

	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = windows.CloseHandle(snap) }()

	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	procs := make([]ProcInfo, 0, 128)
	for err = windows.Process32First(snap, &entry); err == nil; err = windows.Process32Next(snap, &entry) {
		pid := int(entry.ProcessID)
		// 排除 PID<=4（System Idle/System）与自身进程：它们不可能是「外部自动化」。
		if pid > 4 && pid != self {
			p := ProcInfo{
				PID:        pid,
				Name:       windows.UTF16ToString(entry.ExeFile[:]),
				Foreground: pid == fgPID,
			}
			fillProcDetails(&p)
			procs = append(procs, p)
		}
		if time.Now().After(deadline) {
			break
		}
	}
	return procs, nil
}

// fillProcDetails 补路径/启动时间/内存。打不开句柄时保持零值。
func fillProcDetails(p *ProcInfo) {
	if p.PID <= 0 || p.PID > math.MaxUint32 {
		return // G115 守卫：PID 是 DWORD，越界值截断后会打开别的进程
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(p.PID))
	if err != nil {
		return
	}
	defer func() { _ = windows.CloseHandle(h) }()

	var buf [windows.MAX_PATH]uint16
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err == nil {
		p.Image = windows.UTF16ToString(buf[:size])
	}
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &creation, &exit, &kernel, &user); err == nil {
		p.StartedAt = filetimeToTime(creation)
	}
	p.WorkingSetMB = workingSetMB(h)
	if p.WorkingSetMB == 0 {
		// 少数系统上受限句柄读不到内存计数：再试一次完整查询权限的句柄。
		// 仍失败就留 0 —— 检测只做提示，不值当为此报错。
		if h2, err2 := windows.OpenProcess(windows.PROCESS_QUERY_INFORMATION, false, uint32(p.PID)); err2 == nil {
			p.WorkingSetMB = workingSetMB(h2)
			_ = windows.CloseHandle(h2)
		}
	}
}

// filetimeToTime 把 FILETIME 转成 time.Time。
//
// 注意 Filetime.Nanoseconds() 返回的**已经是 Unix 纪元起的纳秒数**（x/sys 内部
// 自己减了 1601 偏移并乘 100）；这里只需要拆成秒+纳秒，别再做一次纪元换算。
// （2026-12-01 真机踩坑：二次换算把启动时间算成 7292 年。）
func filetimeToTime(ft windows.Filetime) time.Time {
	ns := ft.Nanoseconds()
	return time.Unix(ns/1_000_000_000, ns%1_000_000_000)
}

// workingSetMB 读工作集大小（MB）；失败返回 0。
func workingSetMB(h windows.Handle) float64 {
	var c processMemoryCounters
	c.Cb = uint32(unsafe.Sizeof(c))
	ret, _, _ := procGetProcessMemoryInfo.Call(
		uintptr(h),
		uintptr(unsafe.Pointer(&c)), //nolint:gosec // Windows 扫描 API 固定签名，调用经过封装
		uintptr(c.Cb),
	)
	if ret == 0 {
		return 0
	}
	return float64(c.WorkingSetSize) / (1024 * 1024)
}

// foregroundPID 返回当前前台窗口所属 PID；没有前台窗口（如锁屏）时返回 0。
func foregroundPID() int {
	hwnd, _, _ := procGetForegroundWindow.Call()
	if hwnd == 0 {
		return 0
	}
	var pid uint32
	_, _, _ = procGetWindowThreadProcessID.Call(hwnd, uintptr(unsafe.Pointer(&pid))) //nolint:gosec // Windows syscall 输出为固定结构，调用本身无可检查错误
	return int(pid)
}
