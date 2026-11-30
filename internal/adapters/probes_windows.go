//go:build windows

package adapters

import (
	"context"
	"os/exec"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

var (
	kernel32                 = syscall.NewLazyDLL("kernel32.dll")
	procGetSystemTimes       = kernel32.NewProc("GetSystemTimes")
	procGlobalMemoryStatusEx = kernel32.NewProc("GlobalMemoryStatusEx")
)

// filetime 与 Windows FILETIME 布局一致（100ns 为单位）。
type filetime struct {
	Low  uint32
	High uint32
}

func (f filetime) units() int64 {
	// FILETIME 是 100ns 单位，从 1601 起算，数值约 1.3e17；
	// 乘 100 会溢出 int64（9.2e18），所以这里除以 10 降到微秒级，精度足够算占用率。
	return (int64(f.High)<<32 | int64(f.Low)) / 10
}

// memoryStatusEx 与 MEMORYSTATUSEX 布局一致。
type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

// Probes 是 Windows 实现，带缓存（UI 每 10 秒拉一次状态，探针本身有开销）。
type Probes struct {
	ForegroundPatterns []string

	mu     sync.Mutex
	gpuAt  time.Time
	gpu    gpuSample
	procAt time.Time
	procs  []string
	cpu    cpuSample
}

type gpuSample struct {
	totalGB, usedGB float64
	utilPct         int
	ok              bool
}

type cpuSample struct {
	prevIdle, prevKernel, prevUser int64
	prevAt                         time.Time
	pct                            int
	ok                             bool
}

// New 创建探针。
func New(foregroundPatterns []string) *Probes {
	return &Probes{ForegroundPatterns: foregroundPatterns}
}

const (
	gpuCacheTTL  = 2 * time.Second
	procCacheTTL = 3 * time.Second
	cpuMinDelta  = 1 * time.Second
)

// Snapshot 采样一次，返回给 core 判定。
func (p *Probes) Snapshot() core.ProbeResult {
	var r core.ProbeResult
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.gpuAt.IsZero() || time.Since(p.gpuAt) >= gpuCacheTTL {
		total, used, util, err := p.queryGPU()
		p.gpuAt = time.Now()
		if err != nil {
			p.gpu = gpuSample{}
		} else {
			p.gpu = gpuSample{totalGB: total, usedGB: used, utilPct: util, ok: true}
		}
	}
	r.VramTotalGB, r.VramUsedGB, r.VramUtilPct, r.VramOK = p.gpu.totalGB, p.gpu.usedGB, p.gpu.utilPct, p.gpu.ok

	if total, free, load, ok := queryRAM(); ok {
		r.RamTotalGB, r.RamFreeGB, r.RamLoadPct, r.RamOK = total, free, load, true
	}

	r.CPUUtilPct, r.CPUOK = p.queryCPU()

	if p.procAt.IsZero() || time.Since(p.procAt) >= procCacheTTL {
		p.procAt = time.Now()
		p.procs = listProcesses()
	}
	if p.procs != nil {
		r.Foreground = MatchForeground(p.procs, p.ForegroundPatterns)
		r.ForegroundOK = true
	}
	return r
}

func (p *Probes) queryGPU() (float64, float64, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "nvidia-smi",
		"--query-gpu=memory.total,memory.used,utilization.gpu",
		"--format=csv,noheader,nounits").Output()
	if err != nil {
		return 0, 0, 0, err
	}
	return ParseNvidiaSMI(string(out))
}

func (p *Probes) queryCPU() (int, bool) {
	var idle, kern, user filetime
	ok, _, _ := procGetSystemTimes.Call(
		uintptr(unsafe.Pointer(&idle)),
		uintptr(unsafe.Pointer(&kern)),
		uintptr(unsafe.Pointer(&user)),
	)
	if ok == 0 {
		return 0, false
	}
	now := time.Now()
	ci, ck, cu := idle.units(), kern.units(), user.units()
	defer func() {
		p.cpu.prevIdle, p.cpu.prevKernel, p.cpu.prevUser = ci, ck, cu
		p.cpu.prevAt = now
	}()
	if p.cpu.prevAt.IsZero() || now.Sub(p.cpu.prevAt) < cpuMinDelta {
		return p.cpu.pct, p.cpu.ok
	}
	dIdle := ci - p.cpu.prevIdle
	dTotal := (ck - p.cpu.prevKernel) + (cu - p.cpu.prevUser)
	if dTotal <= 0 {
		return p.cpu.pct, p.cpu.ok
	}
	pct := int(100 * (dTotal - dIdle) / dTotal)
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	p.cpu.pct, p.cpu.ok = pct, true
	return pct, true
}

func queryRAM() (totalGB, freeGB float64, loadPct int, ok bool) {
	var ms memoryStatusEx
	ms.Length = uint32(unsafe.Sizeof(ms))
	ret, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&ms)))
	if ret == 0 {
		return 0, 0, 0, false
	}
	const gb = 1024 * 1024 * 1024
	return float64(ms.TotalPhys) / gb, float64(ms.AvailPhys) / gb, int(ms.MemoryLoad), true
}

func listProcesses() []string {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "tasklist", "/fo", "csv", "/nh").Output()
	if err != nil {
		return nil
	}
	return ParseTasklistNames(string(out))
}

// PIDAlive 判断进程是否还活着（只查询，不终止）。
func PIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	const stillActive = 259
	return code == stillActive
}
