//go:build windows

package adapters

import (
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	fgUser32                   = windows.NewLazySystemDLL("user32.dll")
	fgGetForegroundWindow      = fgUser32.NewProc("GetForegroundWindow")
	fgGetWindowThreadProcessID = fgUser32.NewProc("GetWindowThreadProcessId")
	fgIsWindowVisible          = fgUser32.NewProc("IsWindowVisible")
	fgGetLastInputInfo         = fgUser32.NewProc("GetLastInputInfo")
	fgOpenInputDesktop         = fgUser32.NewProc("OpenInputDesktop")
	fgCloseDesktop             = fgUser32.NewProc("CloseDesktop")
	fgGetTickCount64           = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetTickCount64")
	fgSendMessageTimeoutW      = fgUser32.NewProc("SendMessageTimeoutW")
	fgProcessIdToSessionId     = windows.NewLazySystemDLL("kernel32.dll").NewProc("ProcessIdToSessionId")
)

// ForegroundWindowNow 在用户会话内采集真实前台窗口（PID/进程/标题/会话）。
// 在 Session 0 服务进程里调用通常拿不到用户桌面，上层必须识别 OK=false 并降级。
func ForegroundWindowNow() ForegroundWindowInfo {
	now := time.Now()
	idle := foregroundIdleSec()
	locked := inputDesktopLocked()
	hwnd, _, _ := fgGetForegroundWindow.Call()
	if hwnd == 0 {
		return ForegroundWindowInfo{At: now, IdleSec: idle, Locked: locked}
	}
	// 隐藏控制台/非交互窗口不是用户实际前台；不要把它上报成 ForegroundKnown。
	if visible, _, _ := fgIsWindowVisible.Call(hwnd); visible == 0 {
		return ForegroundWindowInfo{At: now, IdleSec: idle, Locked: locked}
	}
	var pid uint32
	_, _, _ = fgGetWindowThreadProcessID.Call(hwnd, uintptr(unsafe.Pointer(&pid))) //nolint:gosec // Windows API 固定签名
	if pid == 0 {
		return ForegroundWindowInfo{At: now}
	}
	name, path := foregroundProcessIdentity(pid)
	title := foregroundWindowTitle(hwnd)
	return ForegroundWindowInfo{
		OK: true, PID: pid, Process: name, Path: path, Title: title,
		SessionID: processSessionID(pid), IdleSec: idle, Locked: locked, At: now,
	}
}

type lastInputInfo struct {
	cbSize uint32
	dwTime uint32
}

// foregroundIdleSec 返回用户最近一次键鼠输入的间隔秒数；拿不到返回 0（保守）。
func foregroundIdleSec() int64 {
	var li lastInputInfo
	li.cbSize = uint32(unsafe.Sizeof(li))
	ok, _, _ := fgGetLastInputInfo.Call(uintptr(unsafe.Pointer(&li))) //nolint:gosec // Windows API 固定签名
	if ok == 0 {
		return 0
	}
	tick, _, _ := fgGetTickCount64.Call()
	return idleSecFromTicks(uint64(tick), li.dwTime)
}

// maxIdlePlausibleMs 是“最近输入”可信的最大间隔（约 24.8 天）。
//
// R2-11 / R3-V1 B2：GetLastInputInfo.dwTime 是 32 位 tick（约 49.7 天回绕），
// 而 GetTickCount64 是 64 位；直接 uint64 相减会在回绕后得到约 4.29e9 秒的假
// “空闲”，把正在使用电脑的用户判成离场并绕过前台保护。这里按 32 位模差计算；
// 模差仍超过可信上限时（真正的超长空闲或系统异常）无法可靠判断 → 返回 0（保守
// 留在场），而不是放大成“离场”。
func idleSecFromTicks(nowTick uint64, lastInputMs uint32) int64 {
	delta := uint32(nowTick) - lastInputMs // uint32 自动回绕；回绕后仍得到真实短差值
	if delta > 0x80000000 {                // > 约 24.8 天：不可信，保守按“刚输入”
		return 0
	}
	return int64(delta / 1000)
}

// inputDesktopLocked 用 OpenInputDesktop 探测锁屏/安全桌面；打不开按锁定处理。
func inputDesktopLocked() bool {
	h, _, _ := fgOpenInputDesktop.Call(0, 0, 0x0001) // DESKTOP_READOBJECTS
	if h == 0 {
		return true
	}
	_, _, _ = fgCloseDesktop.Call(h)
	return false
}

// foregroundProcessIdentity 返回可见前台窗口所属进程的小写 exe 名与完整路径。
// 路径用于按安装目录识别进程名会随版本变化的游戏（例如鸣潮的
// Client-Win64-Shipping.exe）；所有比较都在调用方做小写归一。
func foregroundProcessIdentity(pid uint32) (string, string) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "", ""
	}
	defer func() { _ = windows.CloseHandle(h) }()
	var buf [windows.MAX_PATH]uint16
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return "", ""
	}
	full := strings.ToLower(windows.UTF16ToString(buf[:size]))
	return strings.ToLower(filepath.Base(full)), full
}

func foregroundProcessName(pid uint32) string {
	name, _ := foregroundProcessIdentity(pid)
	return name
}

const (
	wmGetText       = 0x000D
	smtoAbortIfHung = 0x0002
)

func foregroundWindowTitle(hwnd uintptr) string {
	var buf [256]uint16
	var result uintptr
	r, _, _ := fgSendMessageTimeoutW.Call(hwnd, wmGetText, uintptr(len(buf)),
		uintptr(unsafe.Pointer(&buf[0])), smtoAbortIfHung, 50, //nolint:gosec // Windows API 固定签名
		uintptr(unsafe.Pointer(&result))) //nolint:gosec // Windows API 固定签名
	if r == 0 {
		return ""
	}
	n := int(result)
	if n > len(buf) {
		n = len(buf)
	}
	title := strings.TrimSpace(windows.UTF16ToString(buf[:n]))
	// 窗口标题可能含控制字符；截断并压平，避免污染状态/日志。
	title = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, title)
	title = strings.Join(strings.Fields(title), " ")
	runes := []rune(title)
	if len(runes) > 120 {
		title = string(runes[:120]) + "…"
	}
	return title
}

func processSessionID(pid uint32) uint32 {
	var sid uint32
	ok, _, _ := fgProcessIdToSessionId.Call(uintptr(pid), uintptr(unsafe.Pointer(&sid))) //nolint:gosec // Windows API 固定签名
	if ok == 0 {
		return 0
	}
	return sid
}

// ForegroundProcessName 返回当前 Windows 前台窗口所属进程的 exe 文件名（小写）。
//
// 供 ADB 模拟器前台检测做交叉校验：只有模拟器窗口真的在 Windows 前台时，才把
// dumpsys 的包名当作“前台游戏”事实。拿不到（锁屏/无前台窗口/权限不足）返回空串。
func ForegroundProcessName() string {
	hwnd, _, _ := fgGetForegroundWindow.Call()
	if hwnd == 0 {
		return ""
	}
	var pid uint32
	_, _, _ = fgGetWindowThreadProcessID.Call(hwnd, uintptr(unsafe.Pointer(&pid))) //nolint:gosec // Windows API 固定签名
	if pid == 0 {
		return ""
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer func() { _ = windows.CloseHandle(h) }()
	var buf [windows.MAX_PATH]uint16
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return ""
	}
	name := filepath.Base(windows.UTF16ToString(buf[:size]))
	return strings.ToLower(name)
}

// 保持 syscall 导入用于某些构建组合（无实际调用时由编译器裁剪）。
var _ = syscall.Getpid
