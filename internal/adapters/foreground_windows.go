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
	fgSendMessageTimeoutW      = fgUser32.NewProc("SendMessageTimeoutW")
	fgProcessIdToSessionId     = windows.NewLazySystemDLL("kernel32.dll").NewProc("ProcessIdToSessionId")
)

// ForegroundWindowNow 在用户会话内采集真实前台窗口（PID/进程/标题/会话）。
// 在 Session 0 服务进程里调用通常拿不到用户桌面，上层必须识别 OK=false 并降级。
func ForegroundWindowNow() ForegroundWindowInfo {
	now := time.Now()
	hwnd, _, _ := fgGetForegroundWindow.Call()
	if hwnd == 0 {
		return ForegroundWindowInfo{At: now}
	}
	// 隐藏控制台/非交互窗口不是用户实际前台；不要把它上报成 ForegroundKnown。
	if visible, _, _ := fgIsWindowVisible.Call(hwnd); visible == 0 {
		return ForegroundWindowInfo{At: now}
	}
	var pid uint32
	fgGetWindowThreadProcessID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid == 0 {
		return ForegroundWindowInfo{At: now}
	}
	name := foregroundProcessName(pid)
	title := foregroundWindowTitle(hwnd)
	return ForegroundWindowInfo{
		OK: true, PID: pid, Process: name, Title: title,
		SessionID: processSessionID(pid), At: now,
	}
}

func foregroundProcessName(pid uint32) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	var buf [windows.MAX_PATH]uint16
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return ""
	}
	return strings.ToLower(filepath.Base(windows.UTF16ToString(buf[:size])))
}

const (
	wmGetText       = 0x000D
	smtoAbortIfHung = 0x0002
)

func foregroundWindowTitle(hwnd uintptr) string {
	var buf [256]uint16
	var result uintptr
	r, _, _ := fgSendMessageTimeoutW.Call(hwnd, wmGetText, uintptr(len(buf)),
		uintptr(unsafe.Pointer(&buf[0])), smtoAbortIfHung, 50,
		uintptr(unsafe.Pointer(&result)))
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
	ok, _, _ := fgProcessIdToSessionId.Call(uintptr(pid), uintptr(unsafe.Pointer(&sid)))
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
	fgGetWindowThreadProcessID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid == 0 {
		return ""
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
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
