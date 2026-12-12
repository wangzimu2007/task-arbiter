//go:build windows

package store

import (
	"errors"
	"fmt"
	"math"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

// lockFileExclusive 一次 CreateFileW 就取得内核级排他写句柄。
//
// dwShareMode=FILE_SHARE_READ 的取舍：
//   - 不含 FILE_SHARE_WRITE → 别的进程不可能再拿到写句柄（锁被持有，对方打开得到
//     ERROR_SHARING_VIOLATION），这是排他的来源；
//   - 含 FILE_SHARE_READ → 别的进程可以**只读**打开锁文件，用来在报错时读
//     pid/startedAt 元数据；读的人拿不到写句柄，抢不走锁。
//
// OPEN_ALWAYS：文件不存在就创建，存在就打开（随后由调用方覆盖诊断元数据）。
// 进程正常退出/崩溃/被强杀时，Windows 自动关闭句柄 → 排他自动释放，
// 不需要「判断持有者是否已死」也不需要人工删锁文件。
func lockFileExclusive(path string) (*os.File, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(
		p,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ,
		nil,
		windows.OPEN_ALWAYS,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		if errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return nil, fmt.Errorf("%w：%w", errLockHeld, err)
		}
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

// currentProcessStart 读本进程启动时间，写进锁文件的诊断元数据。
//
// 元数据不参与锁裁决（排他由句柄保证），读不到时返回空串即可。
func currentProcessStart() string {
	pid := os.Getpid()
	if pid <= 0 || pid > math.MaxUint32 {
		// 元数据不参与锁裁决：PID 不落在 Windows PID（DWORD）范围就留空。
		return ""
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return ""
	}
	defer func() { _ = windows.CloseHandle(h) }()

	var creation, exitTime, kernelTime, userTime windows.Filetime
	if err := windows.GetProcessTimes(h, &creation, &exitTime, &kernelTime, &userTime); err != nil {
		return ""
	}
	ns := creation.Nanoseconds()
	if ns <= 0 {
		return ""
	}
	return time.Unix(ns/1_000_000_000, ns%1_000_000_000).Format(time.RFC3339Nano)
}
