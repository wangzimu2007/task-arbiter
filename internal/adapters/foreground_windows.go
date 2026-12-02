//go:build windows

package adapters

import (
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	fgUser32                   = windows.NewLazySystemDLL("user32.dll")
	fgGetForegroundWindow      = fgUser32.NewProc("GetForegroundWindow")
	fgGetWindowThreadProcessID = fgUser32.NewProc("GetWindowThreadProcessId")
)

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
