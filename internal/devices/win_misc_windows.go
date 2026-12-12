//go:build windows

package devices

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// 本文件采集：虚拟化（Hyper-V / WHPX / VT 固件 / WSL）、安全维护（Defender 扫描、
// Windows Update 安装）、以及进程 CPU 采样（用于判断后台维护是否正在占资源）。
//
// 全部原生实现（无 PowerShell），拿不到就 Unknown，不猜。

var (
	procIsProcessorFeaturePresent = modKernel32.NewProc("IsProcessorFeaturePresent")
	modNtdll                      = syscall.NewLazyDLL("ntdll.dll")
	procNtQuerySystemInformation  = modNtdll.NewProc("NtQuerySystemInformation")
)

// NtQuerySystemInformation 的信息类：SystemProcessInformation=5（每进程 CPU 时间）。
// 用它的原因：MsMpEng.exe（Defender）是 PPL 保护进程，普通权限 OpenProcess 打不开，
// 而系统进程信息（任务管理器同源）能读到 KernelTime/UserTime，不需要管理员。
const (
	systemProcessInformation = 5
	statusInfoLengthMismatch = 0xC0000004
)

// ---------- 进程快照 / CPU 采样 ----------

// snapshotProcesses 枚举进程名（小写）→ PID 列表。只读，不结束/修改任何进程。
func snapshotProcesses() (map[string][]uint32, error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = windows.CloseHandle(snap) }()
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	out := map[string][]uint32{}
	for err = windows.Process32First(snap, &entry); err == nil; err = windows.Process32Next(snap, &entry) {
		name := strings.ToLower(windows.UTF16ToString(entry.ExeFile[:]))
		out[name] = append(out[name], entry.ProcessID)
	}
	if err != nil && !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, err
	}
	return out, nil
}

// processCPUSeconds 读一个进程累计的 kernel+user CPU 秒数。
func processCPUSeconds(pid uint32) (float64, bool) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return 0, false
	}
	defer func() { _ = windows.CloseHandle(h) }()
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &creation, &exit, &kernel, &user); err != nil {
		return 0, false
	}
	secs := float64(kernel.Nanoseconds()+user.Nanoseconds()) / 1e9
	return secs, true
}

// procCPUReading 是一次进程 CPU 读数：present=进程存在；pct=nil 表示还没有上一次
// 采样、算不出增量（首次快照时如此，不伪造 0）。
type procCPUReading struct {
	present bool
	pct     *float64
}

// procCPUSampler 维护「上次采样时间 + 累计 CPU」，用两次快照相减算利用率。
// 阈值按「占单核百分比」：扫描/安装常常吃满 1 个核，整机百分比会被核数稀释。
type procCPUSampler struct {
	mu   sync.Mutex
	last map[string]procCPUSample
}

type procCPUSample struct {
	at  time.Time
	cpu float64
}

var securitySampler = &procCPUSampler{last: map[string]procCPUSample{}}

func (p *procCPUSampler) observe(name string, now time.Time, cpuSeconds float64) procCPUReading {
	p.mu.Lock()
	defer p.mu.Unlock()
	prev, ok := p.last[name]
	p.last[name] = procCPUSample{at: now, cpu: cpuSeconds}
	out := procCPUReading{present: true}
	if !ok {
		return out
	}
	dt := now.Sub(prev.at).Seconds()
	if dt <= 0 {
		return out
	}
	pct := (cpuSeconds - prev.cpu) / dt * 100
	if pct < 0 {
		pct = 0
	}
	pct = round1(pct)
	out.pct = &pct
	return out
}

// readProcCPU 对指定的进程名做一轮 CPU 增量采样。
//
// 首选 NtQuerySystemInformation(SystemProcessInformation)：能读到 PPL 保护进程
// （MsMpEng / TrustedInstaller 等）的 CPU，不需要管理员；失败时退回 OpenProcess。
// 首次采样（进程里还没有上一轮读数）会在本函数内补一个 200ms 的短窗口再算一次，
// 避免「服务刚启动后第一份快照永远 Unknown」；窗口很短，对前台无感。
func readProcCPU(names []string) (map[string]procCPUReading, error) {
	now := time.Now()
	out := make(map[string]procCPUReading, len(names))

	all, sysErr := readAllProcessCPUSeconds()
	if sysErr == nil {
		for _, name := range names {
			key := strings.ToLower(name)
			cpu, ok := all[key]
			if !ok {
				out[key] = procCPUReading{}
				continue
			}
			out[key] = securitySampler.observe(key, now, cpu)
		}
	} else {
		fallback, err := readProcCPUByPID(names, now)
		if err != nil {
			return nil, err
		}
		out = fallback
	}

	// 首次没有基准的进程：200ms 后再采一次，拿到短窗口利用率。
	pending := make([]string, 0, len(names))
	for key, r := range out {
		if r.present && r.pct == nil {
			pending = append(pending, key)
		}
	}
	if len(pending) > 0 {
		time.Sleep(200 * time.Millisecond)
		now2 := time.Now()
		if sysErr == nil {
			all2, err := readAllProcessCPUSeconds()
			if err != nil {
				return out, nil
			}
			for _, key := range pending {
				if cpu, ok := all2[key]; ok {
					out[key] = securitySampler.observe(key, now2, cpu)
				}
			}
		} else {
			// 兜底路径：按 PID 重新读（PPL 进程仍会失败，保持 Unknown）。
			pids := procPIDsForNames(pending)
			for _, key := range pending {
				if pid, ok := pids[key]; ok {
					if cpu, ok2 := processCPUSeconds(pid); ok2 {
						out[key] = securitySampler.observe(key, now2, cpu)
					}
				}
			}
		}
	}
	return out, nil
}

// procPIDsForNames 返回指定进程名（小写）→ PID（取第一个）。
func procPIDsForNames(names []string) map[string]uint32 {
	out := map[string]uint32{}
	procs, err := snapshotProcesses()
	if err != nil {
		return out
	}
	for _, name := range names {
		key := strings.ToLower(name)
		if pids := procs[key]; len(pids) > 0 {
			out[key] = pids[0]
		}
	}
	return out
}

// readProcCPUByPID 是 OpenProcess 兜底路径（普通进程可用；PPL 进程读不到）。
func readProcCPUByPID(names []string, now time.Time) (map[string]procCPUReading, error) {
	procs, err := snapshotProcesses()
	if err != nil {
		return nil, err
	}
	out := make(map[string]procCPUReading, len(names))
	for _, name := range names {
		key := strings.ToLower(name)
		pids := procs[key]
		if len(pids) == 0 {
			out[key] = procCPUReading{}
			continue
		}
		cpu, ok := processCPUSeconds(pids[0])
		if !ok {
			out[key] = procCPUReading{present: true}
			continue
		}
		out[key] = securitySampler.observe(key, now, cpu)
	}
	return out, nil
}

// readAllProcessCPUSeconds 通过 NtQuerySystemInformation(SystemProcessInformation)
// 取所有进程的累计 kernel+user CPU 秒数（同名的多条进程累加）。
func readAllProcessCPUSeconds() (map[string]float64, error) {
	size := uint32(1 << 20) // 1 MiB 起步；进程多时按 ReturnLength 扩
	for attempt := 0; attempt < 8; attempt++ {
		bufLen := size // 本次缓冲区长度的 uint32 快照（&size 会被内核回写成 ReturnLength）
		buf := make([]byte, bufLen)
		ret, _, _ := procNtQuerySystemInformation.Call(
			uintptr(systemProcessInformation),
			uintptr(unsafe.Pointer(&buf[0])), //nolint:gosec // G103: NtQuerySystemInformation 内核出参缓冲，调用于解析阶段均保活
			uintptr(len(buf)),
			uintptr(unsafe.Pointer(&size)), //nolint:gosec // G103: NtQuerySystemInformation 栈上 in/out 出参 &size（ReturnLength），调用期间有效
		)
		if ret > uintptr(^uint32(0)) {
			return nil, fmt.Errorf("NtQuerySystemInformation 状态码溢出")
		}
		status := uint32(ret) //nolint:gosec // 上一行已检查 <= MaxUint32
		if status == statusInfoLengthMismatch {
			// ReturnLength 已更新为需要的字节数；留一点余量防进程数又涨。
			size = size + size/4 + 4096
			continue
		}
		if status&0x80000000 != 0 {
			return nil, fmt.Errorf("NtQuerySystemInformation(5) 失败（0x%08X）", status)
		}
		if size == 0 || int(size) > len(buf) {
			// 越界/清零就按本次实际缓冲区长度收窄；bufLen 即 len(buf)（同为 uint32）。
			size = bufLen
		}
		return parseSystemProcessCPU(buf[:size]), nil
	}
	return nil, fmt.Errorf("系统进程信息缓冲区不足")
}

// parseSystemProcessCPU 解析 SYSTEM_PROCESS_INFORMATION 链表（x64 布局）。
//
// 只取需要的字段（偏移为 64 位 Windows 固定布局）：
//
//	0x00 NextEntryOffset (ULONG)
//	0x28 UserTime        (LARGE_INTEGER, 100ns)
//	0x30 KernelTime      (LARGE_INTEGER, 100ns)
//	0x38 ImageName.Length (USHORT)
//	0x40 ImageName.Buffer (PWSTR)
//
// 不依赖进程句柄，因此 PPL 保护的 MsMpEng 也能读到。
func parseSystemProcessCPU(buf []byte) map[string]float64 {
	out := map[string]float64{}
	if len(buf) == 0 {
		return out
	}
	base := uintptr(unsafe.Pointer(&buf[0])) //nolint:gosec // G103: 内核返回缓冲起点，buf 在解析函数内保活
	end := base + uintptr(len(buf))
	off := 0
	for off >= 0 && off+0x50 <= len(buf) {
		next := int(*(*uint32)(unsafe.Pointer(&buf[off])))         //nolint:gosec // G103: 按 x64 固定布局读 ULONG 偏移 0；off+0x50<=len(buf) 已校验
		user := *(*int64)(unsafe.Pointer(&buf[off+0x28]))          //nolint:gosec // G103: 按 x64 固定布局读 LARGE_INTEGER 偏移 0x28；循环上界已校验
		kernel := *(*int64)(unsafe.Pointer(&buf[off+0x30]))        //nolint:gosec // G103: 按 x64 固定布局读 LARGE_INTEGER 偏移 0x30；循环上界已校验
		nameLen := int(*(*uint16)(unsafe.Pointer(&buf[off+0x38]))) //nolint:gosec // G103: 按 x64 固定布局读 USHORT 偏移 0x38；循环上界已校验
		nameBuf := *(*uintptr)(unsafe.Pointer(&buf[off+0x40]))     //nolint:gosec // G103: 按 x64 固定布局读 PWSTR 偏移 0x40；循环上界已校验
		// 名字缓冲区由内核写在同一个返回缓冲里：按「相对 buf 起点的偏移」读取，
		// 避免 uintptr→unsafe.Pointer 的 vet 告警与悬垂指针风险；越界则跳过该名字。
		if nameLen > 0 && nameLen <= 520 && nameBuf >= base && nameBuf+uintptr(nameLen) <= end {
			rel := int(nameBuf - base)
			name := strings.ToLower(windows.UTF16ToString(unsafe.Slice((*uint16)(unsafe.Pointer(&buf[rel])), nameLen/2))) //nolint:gosec // G103: nameBuf 经 base/end 校验折算成 buf 内偏移，nameLen 已校验不越界
			if name != "" {
				out[name] += float64(user+kernel) / 1e7 // 100ns → 秒
			}
		}
		if next == 0 {
			break
		}
		if next < 0 || off+next <= off || off+next > len(buf) {
			break // 损坏/截断：保留已解析部分，不 panic
		}
		off += next
	}
	return out
}

// ---------- 注册表小工具 ----------

// regKeyExists 判断注册表键是否存在（known=false 表示读不了、不能断言）。
func regKeyExists(path string) (exists, known bool) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, path, registry.QUERY_VALUE)
	if err == nil {
		_ = k.Close()
		return true, true
	}
	if errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) || errors.Is(err, registry.ErrNotExist) {
		return false, true
	}
	return false, false
}

// regDWORD 读 DWORD 值；键/值不存在视为 (0,false,true)，无权限视为未知。
func regDWORD(path, name string) (value uint32, exists, known bool) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, path, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) || errors.Is(err, registry.ErrNotExist) {
			return 0, false, true
		}
		return 0, false, false
	}
	defer k.Close()
	v, _, err := k.GetIntegerValue(name)
	if err != nil {
		if errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) || errors.Is(err, registry.ErrNotExist) {
			return 0, false, true
		}
		return 0, false, false
	}
	if v > uint64(^uint32(0)) {
		return 0, false, false
	}
	return uint32(v), true, true
}

// ---------- 虚拟化 ----------

// queryVirtualization 采集 Hyper-V / WHPX / VT 固件 / WSL 运行态。
func queryVirtualization() (Virtualization, error) {
	v := Virtualization{Available: true}

	// 固件是否开启虚拟化：IsProcessorFeaturePresent(PF_VIRT_FIRMWARE_ENABLED=21)。
	// 文档语义就是「virtualization is enabled in firmware」，Windows 8+ 可用。
	if ret, _, _ := procIsProcessorFeaturePresent.Call(21); ret != 0 {
		v.VTFirmwareEnabled, v.VTFirmwareKnown = true, true
	} else {
		v.VTFirmwareEnabled, v.VTFirmwareKnown = false, true
	}

	// Hyper-V 组件是否安装（服务键 / 虚拟化注册表根）。
	vmcomputeExists, vmcomputeKnown := regKeyExists(`SYSTEM\CurrentControlSet\Services\vmcompute`)
	vmmsExists, vmmsKnown := regKeyExists(`SYSTEM\CurrentControlSet\Services\vmms`)
	virtRootExists, virtRootKnown := regKeyExists(`SOFTWARE\Microsoft\Windows NT\CurrentVersion\Virtualization`)
	v.HyperVInstalled = vmcomputeExists || vmmsExists || virtRootExists
	if vmcomputeKnown && vmmsKnown && virtRootKnown {
		v.HyperVKnown = true
	}

	// Windows Hypervisor Platform（WHPX）是否安装：WinHvPlatform.dll 存在。
	if root := os.Getenv("SystemRoot"); root != "" {
		// #nosec G703 -- SystemRoot 来自操作系统环境变量、只拼接固定 DLL 名；不来自请求
		_, statErr := os.Stat(filepath.Join(root, "System32", "WinHvPlatform.dll"))
		v.WHPXAvailable = statErr == nil
		v.WHPXKnown = true
	}

	procs, perr := snapshotProcesses()
	if perr == nil {
		hit := make([]string, 0, 4)
		add := func(name string) bool {
			if _, ok := procs[name]; ok {
				hit = append(hit, name)
				return true
			}
			return false
		}
		hv := add("vmcompute.exe") || add("vmms.exe")
		wsl := add("wslservice.exe") || add("wsl.exe") || add("vmmemwsl")
		v.HyperVPresent, v.HyperVKnown = hv, hv || v.HyperVKnown
		// Hyper-V 正在运行时，固件虚拟化必然已开启；IsProcessorFeaturePresent(PF21)
		// 在部分平台/虚拟化环境下会返回 false（实测 Win11 + Hyper-V 机器如此），
		// 所以用 hypervisor 运行态兜住这个位。
		if hv {
			v.VTFirmwareEnabled, v.VTFirmwareKnown = true, true
		}
		v.WSLRunning, v.WSLKnown = wsl, true
		// vmmemWSL 在部分系统上镜像名是 "VmmemWSL"；Toolhelp 返回的 ExeFile 大小写
		// 因系统而异，这里再按前缀兜一遍。
		if !v.WSLRunning {
			for name := range procs {
				if strings.HasPrefix(name, "vmmemwsl") || strings.HasPrefix(name, "vmmem") && strings.Contains(name, "wsl") {
					v.WSLRunning, v.WSLKnown = true, true
					hit = append(hit, name)
					break
				}
			}
		}
		v.Processes = hit
	} else {
		v.WSLKnown = false
	}
	return v, nil
}

// ---------- 安全 / 维护 ----------

const (
	// 判定「Defender 正在扫描」的 MsMpEng CPU 阈值（占单核百分比）。
	defenderScanCPUThresholdPct = 25.0
	// 判定「Windows Update 正在安装」的 TrustedInstaller CPU 阈值（占单核百分比）。
	windowsUpdateCPUThresholdPct = 10.0
)

// querySecurity 判断 Defender 是否在扫描、Windows Update 是否在装、是否有待重启标记。
//
// 保守实现：
//   - 扫描/安装用进程 CPU 增量判断，首次采样（没有上一轮）时 Known=false；
//   - 进程不存在 = 明确没在扫（Known=true）；
//   - 注册表读不到 → Unknown，不猜。
func querySecurity() (Security, error) {
	sec := Security{Available: true}
	readings, err := readProcCPU([]string{"msmpeng.exe", "trustedinstaller.exe"})
	if err != nil {
		return sec, err
	}

	if r, ok := readings["msmpeng.exe"]; ok {
		switch {
		case !r.present:
			sec.DefenderScanning, sec.DefenderScanningKnown = false, true
		case r.pct != nil:
			sec.DefenderScanning = *r.pct >= defenderScanCPUThresholdPct
			sec.DefenderScanningKnown = true
			sec.DefenderProcessCPUPct = r.pct
		}
	}
	if r, ok := readings["trustedinstaller.exe"]; ok {
		switch {
		case !r.present:
			sec.WindowsUpdateBusy, sec.WindowsUpdateBusyKnown = false, true
		case r.pct != nil:
			sec.WindowsUpdateBusy = *r.pct >= windowsUpdateCPUThresholdPct
			sec.WindowsUpdateBusyKnown = true
			sec.WindowsUpdateCPUPct = r.pct
		}
	}

	// Defender 实时保护：DisableRealtimeMonitoring=0 → 开；策略 DisableAntiSpyware=1 → 关。
	disableRT, _, rtKnown := regDWORD(
		`SOFTWARE\Microsoft\Windows Defender\Real-Time Protection`, "DisableRealtimeMonitoring")
	disableAV, _, avKnown := regDWORD(`SOFTWARE\Policies\Microsoft\Windows Defender`, "DisableAntiSpyware")
	if rtKnown || avKnown {
		sec.DefenderRealtime = disableRT != 1 && disableAV != 1
		sec.DefenderRealtimeKnown = true
	}

	// 待重启：Windows Update / CBS 标记，或会话管理器里有挂起的文件改名。
	pending := false
	known := false
	for _, path := range []string{
		`SOFTWARE\Microsoft\Windows\CurrentVersion\WindowsUpdate\Auto Update\RebootRequired`,
		`SOFTWARE\Microsoft\Windows\CurrentVersion\Component Based Servicing\RebootPending`,
	} {
		if exists, k := regKeyExists(path); k {
			known = true
			pending = pending || exists
		}
	}
	if k, err := registry.OpenKey(registry.LOCAL_MACHINE,
		`SYSTEM\CurrentControlSet\Control\Session Manager`, registry.QUERY_VALUE); err == nil {
		if vals, _, verr := k.GetStringsValue("PendingFileRenameOperations"); verr == nil {
			known = true
			if len(vals) > 0 {
				pending = true
			}
		} else if errors.Is(verr, syscall.ERROR_FILE_NOT_FOUND) || errors.Is(verr, registry.ErrNotExist) {
			known = true
		}
		_ = k.Close()
	}
	sec.PendingReboot, sec.PendingRebootKnown = pending, known

	return sec, nil
}
