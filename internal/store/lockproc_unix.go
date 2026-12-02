//go:build unix

package store

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// lockFileExclusive 用 flock(LOCK_EX|LOCK_NB) 取得排他文件锁。
//
// 与 Windows 的差别：flock 是**协作锁（advisory）**——只有同样调用 flock 的进程会被
// 挡住；不遵守约定的进程仍可直接读写锁文件。v2 的所有写者都走本实现，所以够用；
// 这个边界写在 docs/SINGLE-WRITER.md 里（生产部署是 Windows，采用内核强制共享模式）。
//
// 进程退出/崩溃时操作系统关闭 fd → flock 自动释放，无需判死与人工清理。
func lockFileExclusive(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, fmt.Errorf("%w：%v", errLockHeld, err)
		}
		return nil, err
	}
	return f, nil
}

// currentProcessStart 在 Unix 上没有可移植的「按 PID 读进程启动时间」接口，
// 诊断元数据里留空（元数据不参与锁裁决，缺省不影响正确性）。
func currentProcessStart() string { return "" }
