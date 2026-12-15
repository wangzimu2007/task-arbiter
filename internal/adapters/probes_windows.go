//go:build windows

package adapters

import (
	"context"
	"errors"
	"math"
	"os/exec"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/cpuplace"
)

var (
	kernel32                     = syscall.NewLazyDLL("kernel32.dll")
	ntdll                        = syscall.NewLazyDLL("ntdll.dll")
	procGetSystemTimes           = kernel32.NewProc("GetSystemTimes")
	procGlobalMemoryStatusEx     = kernel32.NewProc("GlobalMemoryStatusEx")
	procNtQuerySystemInformation = ntdll.NewProc("NtQuerySystemInformation")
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

	// T90 扩展指标（磁盘/网络/提交内存/页面文件/卷容量）缓存：2s 一次。
	extrasAt time.Time
	extras   extrasSample
	// util 是每核利用率的 30s 滚动窗口（T46，见 cpu_util_window_windows.go）。
	// 与 cpu 一样由 p.mu 保护。
	util coreUtilWindow

	// 拓扑只探测一次（T46，见 topology_windows.go）：处理器拓扑在进程生命周期内
	// 基本不变，探测本身要走 GetLogicalProcessorInformationEx，没必要每次请求都付。
	topoOnce sync.Once
	topo     cpuplace.Topology
}

type gpuSample struct {
	totalGB, usedGB float64
	utilPct         int
	ok              bool
	// gpus 是每张卡的明细（T90 多卡趋势用）；无法解析明细时为空。
	gpus []core.GPUStat
}

// cpuSample 是最近一次 CPU 采样的缓存。
//
// 采样本身取 3 个点、间隔约 100ms 求平均（见 sampleCPU），1 秒内的重复调用直接复用，
// 避免 UI 每次拉状态都付一遍约 200ms 的采样开销。
type cpuSample struct {
	pct     int
	perCore []int
	maxCore int
	ok      bool
	at      time.Time
}

// New 创建探针。
func New(foregroundPatterns []string) *Probes {
	return &Probes{ForegroundPatterns: foregroundPatterns}
}

const (
	gpuCacheTTL  = 2 * time.Second
	procCacheTTL = 3 * time.Second
	// extrasCacheTTL：磁盘/网络/提交内存等扩展指标 2s 一次；PDH 速率计数器需要
	// 连续 collect，2s 的频率足够且不会成为负担。
	extrasCacheTTL = 2 * time.Second
	// cpuMinDelta 是 CPU 采样缓存的有效期：1 秒内重复调用直接返回上次结果。
	cpuMinDelta = 1 * time.Second
	// cpuSampleCount / cpuSampleInterval：每次采样取 3 个点、间隔约 100ms 再平均。
	// 单点采样会把单核瞬时尖峰揉进总体占用（2026-12-02 实测误报成「CPU 满」），
	// 短窗口多点平均更稳，也比原来 1 秒单窗口更快给出可用读数。
	cpuSampleCount    = 3
	cpuSampleInterval = 100 * time.Millisecond
)

// Snapshot 采样一次，返回给 core 判定。
func (p *Probes) Snapshot() core.ProbeResult {
	var r core.ProbeResult
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.gpuAt.IsZero() || time.Since(p.gpuAt) >= gpuCacheTTL {
		gpus := p.queryGPUs()
		p.gpuAt = time.Now()
		if len(gpus) == 0 {
			p.gpu = gpuSample{}
		} else {
			// 账本口径保持聚合：显存求和、利用率取最高（保守）。
			var total, used float64
			util := 0
			for _, g := range gpus {
				total += g.VRAMTotalGB
				used += g.VRAMUsedGB
				if g.UtilPct > util {
					util = g.UtilPct
				}
			}
			p.gpu = gpuSample{totalGB: total, usedGB: used, utilPct: util, ok: true, gpus: gpus}
		}
	}
	r.VramTotalGB, r.VramUsedGB, r.VramUtilPct, r.VramOK = p.gpu.totalGB, p.gpu.usedGB, p.gpu.utilPct, p.gpu.ok
	r.GPUs = p.gpu.gpus

	if total, free, load, ok := queryRAM(); ok {
		r.RamTotalGB, r.RamFreeGB, r.RamLoadPct, r.RamOK = total, free, load, true
	}

	r.CPUUtilPct, r.CPUPerCorePct, r.CPUMaxCorePct, r.CPUOK = p.queryCPU()
	// T46：每核 30s 滚动平均（放置建议用）。queryCPU 的 1s 缓存会被这里按
	// coreUtilMinInterval 去重，不会把同一个缓存值重复计进窗口。
	if len(r.CPUPerCorePct) > 0 {
		r.CPUPerCoreAvg30s = p.recordCoreUtilLocked(r.CPUPerCorePct)
	}

	if p.procAt.IsZero() || time.Since(p.procAt) >= procCacheTTL {
		p.procAt = time.Now()
		p.procs = listProcesses()
	}
	if p.procs != nil {
		r.Foreground = MatchForeground(p.procs, p.ForegroundPatterns)
		r.ForegroundOK = true
	}

	if p.extrasAt.IsZero() || time.Since(p.extrasAt) >= extrasCacheTTL {
		p.extrasAt = time.Now()
		p.extras = queryExtras()
	}
	r.Volumes = p.extras.volumes
	r.DiskReadKBps, r.DiskWriteKBps, r.DiskOK = p.extras.diskReadKBps, p.extras.diskWriteKBps, p.extras.diskOK
	r.NetRxKBps, r.NetTxKBps, r.NetOK = p.extras.netRxKBps, p.extras.netTxKBps, p.extras.netOK
	r.CommitUsedMB, r.CommitLimitMB, r.CommitOK = p.extras.commitUsedMB, p.extras.commitLimitMB, p.extras.commitOK
	r.PagefilePct, r.PagefileOK = p.extras.pagefilePct, p.extras.pagefileOK
	return r
}

// runHidden 执行控制台子程序并隐藏其窗口。
//
// 桌面壳是 GUI 进程（wails 以 -H windowsgui 链接，自身没有控制台）。对这种父进程
// 直接 exec 控制台程序（nvidia-smi / tasklist）时，CreateProcess 会为子进程新建一个
// 控制台窗口，并把它显示到前台——每 5 秒一次的探针刷新会持续打断用户的拖拽/打字
// （2026-12-01 实测每次抢前台 477–582ms）。
//
// 两道闸一起上：
//   - HideWindow: true → STARTF_USESHOWWINDOW + SW_HIDE，标准隐藏做法；
//   - CreationFlags: CREATE_NO_WINDOW → 让子进程根本不分配控制台（比 SW_HIDE 更彻底，
//     避免窗口先创建再隐藏的那一下）。
//
// SysProcAttr 只在 Windows 可用，所以 helper 放在本文件（带 windows build tag）。
// 注意：exec.Cmd.Output() 与 SysProcAttr 可共存，这里不接管 stdout，只改进程创建参数。
func runHidden(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // 通用 helper，name/args 均来自本仓库调用方的固定字面量（nvidia-smi×2/tasklist），无外部输入
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NO_WINDOW,
	}
	return cmd.Output()
}

// RunHidden 是 runHidden 的导出形式：供 internal/devices 复用同一套「隐藏窗口执行
// 控制台子程序」的实现（nvidia-smi / 将来的 WMI 兜底），避免两处各写一份把抢前台的
// 坑再踩一遍。仅 Windows 构建可用。
func RunHidden(ctx context.Context, name string, args ...string) ([]byte, error) {
	return runHidden(ctx, name, args...)
}

func (p *Probes) queryGPUs() []core.GPUStat {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := runHidden(ctx, "nvidia-smi",
		"--query-gpu=index,name,memory.total,memory.used,utilization.gpu,temperature.gpu,power.draw,clocks.sm",
		"--format=csv,noheader,nounits")
	if err != nil {
		return nil
	}
	return ParseNvidiaSMIMulti(string(out))
}

// ---------- CPU 采样（T45：2–3 次短间隔平均 + 总体/单核区分）----------

// cpuTimes 是一次 CPU 计数快照：idle 与 total（kernel+user，含 idle）。
//
// 单位只影响绝对数值、不影响相邻两次的 delta 比值，所以总体（GetSystemTimes 的
// FILETIME 折算微秒）与单核（NtQuerySystemInformation 的 100ns 原值）可以共用。
type cpuTimes struct {
	idle  int64
	total int64
}

// corePerfInfo 与 SYSTEM_PROCESSOR_PERFORMANCE_INFORMATION 布局一致（64 位下 48 字节）。
type corePerfInfo struct {
	IdleTime       int64
	KernelTime     int64
	UserTime       int64
	DpcTime        int64
	InterruptTime  int64
	InterruptCount uint32
	_              uint32 // 对齐填充
}

const (
	// SystemProcessorPerformanceInformation = 8（每核 idle/kernel/user 计数）。
	systemProcessorPerformanceInformation = 8
	// STATUS_INFO_LENGTH_MISMATCH：缓冲区不够，ReturnLength 会给出需要的字节数。
	statusInfoLengthMismatch = 0xC0000004
)

// cpuSampleRaw 是一次采样的结果：总体 + 每核（单核取不到时 perCore 为 nil）。
type cpuSampleRaw struct {
	overall cpuTimes
	perCore []cpuTimes
}

// deltaPct 用相邻两次计数算占用率（0..100）；delta 非正时返回 ok=false。
func deltaPct(prev, cur cpuTimes) (pct int, ok bool) {
	dIdle := cur.idle - prev.idle
	dTotal := cur.total - prev.total
	if dTotal <= 0 {
		return 0, false
	}
	pct = int(100 * (dTotal - dIdle) / dTotal)
	return clampPct(pct), true
}

func clampPct(p int) int {
	if p < 0 {
		return 0
	}
	if p > 100 {
		return 100
	}
	return p
}

// avgPct 对相邻样本两两求 delta 占用率再取平均（四舍五入到整数）。
//
// 这就是「2–3 次短间隔平均」的核心：单个采样点遇到单核瞬时尖峰时会被平均稀释，
// 不再把一次短窗口的尖峰当成总体占用率。
// 样本不足 2 个或所有 delta 都非正时返回 ok=false（调用方保留上一次结果）。
func avgPct(samples []cpuTimes) (int, bool) {
	sum, n := 0, 0
	for i := 1; i < len(samples); i++ {
		if pct, ok := deltaPct(samples[i-1], samples[i]); ok {
			sum += pct
			n++
		}
	}
	if n == 0 {
		return 0, false
	}
	return (sum + n/2) / n, true
}

// perCorePct 对每个逻辑核做与 avgPct 相同的相邻 delta 平均。
//
// 样本不足 2 个、每核数量不一致或没有单核数据时返回 nil（上层按「无单核数据」回退）；
// 某核的 delta 全非正时该位置保留 0。
func perCorePct(samples [][]cpuTimes) []int {
	if len(samples) < 2 || len(samples[0]) == 0 {
		return nil
	}
	n := len(samples[0])
	for _, s := range samples {
		if len(s) != n {
			return nil
		}
	}
	out := make([]int, n)
	for c := 0; c < n; c++ {
		sum, cnt := 0, 0
		for i := 1; i < len(samples); i++ {
			if pct, ok := deltaPct(samples[i-1][c], samples[i][c]); ok {
				sum += pct
				cnt++
			}
		}
		if cnt > 0 {
			out[c] = (sum + cnt/2) / cnt
		}
	}
	return out
}

// maxPct 返回切片里的最大值（空切片/全 0 返回 0）。
func maxPct(xs []int) int {
	m := 0
	for _, x := range xs {
		if x > m {
			m = x
		}
	}
	return m
}

// readCPUTimes 读一次总体计数（GetSystemTimes）与每核计数（NtQuerySystemInformation）。
func readCPUTimes() (cpuSampleRaw, bool) {
	var idle, kern, user filetime
	ret, _, _ := procGetSystemTimes.Call(
		uintptr(unsafe.Pointer(&idle)), //nolint:gosec // Windows 探针 API 固定签名，调用经过封装
		uintptr(unsafe.Pointer(&kern)), //nolint:gosec // Windows 探针 API 固定签名，调用经过封装
		uintptr(unsafe.Pointer(&user)), //nolint:gosec // Windows 探针 API 固定签名，调用经过封装
	)
	if ret == 0 {
		return cpuSampleRaw{}, false
	}
	// kernel 时间包含 idle，所以 total = kernel + user，busy = total − idle。
	out := cpuSampleRaw{overall: cpuTimes{idle: idle.units(), total: kern.units() + user.units()}}
	if per, ok := queryPerCoreTimes(); ok {
		out.perCore = per
	}
	return out, true
}

// queryPerCoreTimes 通过 NtQuerySystemInformation(SystemProcessorPerformanceInformation)
// 取每个逻辑核的 idle/total 计数；失败返回 ok=false（上层按「无单核数据」回退）。
func queryPerCoreTimes() ([]cpuTimes, bool) {
	structSize := int(unsafe.Sizeof(corePerfInfo{}))
	n := 64 // 先按 64 核申请；不够时系统回填所需长度，按需扩一次
	for attempt := 0; attempt < 3; attempt++ {
		buf := make([]corePerfInfo, n)
		var retLen uint32
		status, _, _ := procNtQuerySystemInformation.Call(
			uintptr(systemProcessorPerformanceInformation),
			uintptr(unsafe.Pointer(&buf[0])), //nolint:gosec // Windows 探针 API 固定签名，调用经过封装
			uintptr(n*structSize),
			uintptr(unsafe.Pointer(&retLen)), //nolint:gosec // Windows 探针 API 固定签名，调用经过封装
		)
		if status == 0 {
			count := int(retLen) / structSize
			if count <= 0 || count > n {
				count = n
			}
			out := make([]cpuTimes, count)
			for i := 0; i < count; i++ {
				b := buf[i]
				out[i] = cpuTimes{idle: b.IdleTime, total: b.KernelTime + b.UserTime}
			}
			return out, true
		}
		// G115：NtQuerySystemInformation 返回 NTSTATUS（32 位），显式取低 32 位比较。
		if uint32(status&0xffffffff) != statusInfoLengthMismatch {
			return nil, false
		}
		need := (int(retLen) + structSize - 1) / structSize
		if need <= n {
			return nil, false
		}
		n = need
	}
	return nil, false
}

// sampleCPU 连续取 count 个样本（相邻间隔 interval），供 avgPct / perCorePct 求平均。
func sampleCPU(count int, interval time.Duration) ([]cpuSampleRaw, bool) {
	if count < 2 {
		count = 2
	}
	out := make([]cpuSampleRaw, 0, count)
	for i := 0; i < count; i++ {
		if i > 0 {
			time.Sleep(interval)
		}
		s, ok := readCPUTimes()
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

// queryCPU 采样总体与单核占用率。1 秒内重复调用复用上次结果（UI 每 10 秒拉一次状态，
// 但 acquire / 规则引擎等路径也会触发 Snapshot，采样本身约 200ms，不该每请求付一遍）。
func (p *Probes) queryCPU() (total int, perCore []int, maxCore int, ok bool) {
	if !p.cpu.at.IsZero() && time.Since(p.cpu.at) < cpuMinDelta {
		return p.cpu.pct, p.cpu.perCore, p.cpu.maxCore, p.cpu.ok
	}
	samples, sampled := sampleCPU(cpuSampleCount, cpuSampleInterval)
	p.cpu.at = time.Now()
	if !sampled {
		// 采样失败：保留上一次成功的结果（与旧实现一致）；从没成功过则不可用。
		return p.cpu.pct, p.cpu.perCore, p.cpu.maxCore, p.cpu.ok
	}
	overall := make([]cpuTimes, len(samples))
	perCoreSamples := make([][]cpuTimes, len(samples))
	for i, s := range samples {
		overall[i] = s.overall
		perCoreSamples[i] = s.perCore
	}
	pct, pctOK := avgPct(overall)
	if !pctOK {
		return p.cpu.pct, p.cpu.perCore, p.cpu.maxCore, p.cpu.ok
	}
	p.cpu.pct, p.cpu.ok = pct, true
	if per := perCorePct(perCoreSamples); len(per) > 0 {
		p.cpu.perCore, p.cpu.maxCore = per, maxPct(per)
	} else {
		p.cpu.perCore, p.cpu.maxCore = nil, 0
	}
	return p.cpu.pct, p.cpu.perCore, p.cpu.maxCore, p.cpu.ok
}

func queryRAM() (totalGB, freeGB float64, loadPct int, ok bool) {
	var ms memoryStatusEx
	ms.Length = uint32(unsafe.Sizeof(ms))
	ret, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&ms))) //nolint:gosec // Windows 探针 API 固定签名，调用经过封装
	if ret == 0 {
		return 0, 0, 0, false
	}
	const gb = 1024 * 1024 * 1024
	return float64(ms.TotalPhys) / gb, float64(ms.AvailPhys) / gb, int(ms.MemoryLoad), true
}

func listProcesses() []string {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	out, err := runHidden(ctx, "tasklist", "/fo", "csv", "/nh")
	if err != nil {
		return nil
	}
	return ParseTasklistNames(string(out))
}

// ProcessState 是进程存活判断的三态结果。R1-07：查询失败/拒绝访问不等于
// “明确死亡”；只有 ProcessDead 才允许调用方按死进程处理。
type ProcessState int

const (
	// ProcessUnknown 表示无法确认（例如 OpenProcess 拒绝访问、GetExitCodeProcess 失败）。
	// 调用方必须按“仍可能存活”保守处理，不能据此回收租约或放行 dead-holder release。
	ProcessUnknown ProcessState = iota
	// ProcessAlive 表示进程明确仍在运行。
	ProcessAlive
	// ProcessDead 表示进程明确不存在/已退出（含 PID 越界、OpenProcess 报参数无效）。
	ProcessDead
)

// classifyOpenProcessError 把 OpenProcess 的错误分成“明确不存在”与“未知”：
// Windows 对不存在的 PID 返回 ERROR_INVALID_PARAMETER；拒绝访问/其他错误不能证明进程已死。
func classifyOpenProcessError(err error) ProcessState {
	if err == nil {
		return ProcessUnknown
	}
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return ProcessDead
	}
	return ProcessUnknown
}

// classifyWaitResult 把 WaitForSingleObject 的结果分成三态：
// WAIT_OBJECT_0（已 signaled，进程已退出）→ Dead；WAIT_TIMEOUT（仍运行）→ Alive；
// WAIT_FAILED/其他/带错误 → Unknown。不再用退出码 259 判“仍在运行”——句柄被保留时
// 真实退出码可能正好是 259（STILL_ACTIVE），单看 GetExitCodeProcess 会误判为活。
func classifyWaitResult(event uint32, err error) ProcessState {
	if err != nil {
		return ProcessUnknown
	}
	switch event {
	case waitObject0:
		return ProcessDead
	case waitTimeout:
		return ProcessAlive
	default:
		return ProcessUnknown
	}
}

const (
	waitObject0 = 0x00000000
	waitTimeout = 258
)

// pidStateFn 是 PIDState 的测试 seam：单测可替换为返回 Unknown/Dead/Alive 的假探针，
// 验证 PIDAlive 对 Unknown 的保守映射；生产保持默认 PIDState。
var pidStateFn = PIDState

// PIDState 查询单个 PID 的三态（只查询，不终止）。
//
// R1-07：旧实现把 OpenProcess/GetExitCodeProcess 的所有失败都当作 false（死亡），
// 会在进程仍活但暂时查不到时提前回收租约、放行 dead-holder release，甚至误伤仍
// 在运行的任务。现在只有明确证据（PID 越界、ERROR_INVALID_PARAMETER、WaitForSingleObject
// 已 signaled）才判 Dead；其余查询失败判 Unknown，由 PIDAlive 保守映射为“存活”。
func PIDState(pid int) ProcessState {
	if pid <= 0 || pid > math.MaxUint32 {
		return ProcessDead // G115 守卫：PID 是 DWORD，越界值截断后会查到别的进程
	}
	// SYNCHRONIZE 才能 WaitForSingleObject；若受保护进程拒绝该权限，按 Unknown 处理。
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return classifyOpenProcessError(err)
	}
	defer func() { _ = windows.CloseHandle(h) }()
	event, waitErr := windows.WaitForSingleObject(h, 0)
	return classifyWaitResult(event, waitErr)
}

// PIDAlive 判断进程是否“可以按存活对待”（只查询，不终止）。
//
// 兼容既有 bool 调用方：只有 PIDState 明确为 ProcessDead 才返回 false；Unknown 返回 true。
// 因此 R1-07 的未知/拒绝访问不会触发 ReapDeadHolders、MarkExpired 的提前释放或
// holder_guard 的 dead-holder 放行；需要区分三态的调用方直接使用 PIDState。
func PIDAlive(pid int) bool {
	return pidStateFn(pid) != ProcessDead
}
