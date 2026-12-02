//go:build !windows

// Package secretfile 统一「秘密文件 / 共享副本」的 Windows DACL 收紧规则
// （Windows 版见 harden_windows.go；本文件是非 Windows 平台的空实现）。
package secretfile

// HardenSecretFile 在非 Windows 平台上是空实现。
//
// POSIX 下没有 Windows 的 DACL/ACE 模型，秘密文件的访问控制由落盘权限位承担
// （调用方负责 0600 / 0700）；保持空实现是为了让整包在 Linux/macOS 上照常编译。
func HardenSecretFile(path string) error {
	return nil
}

// HardenSharedFile 在非 Windows 平台上是空实现。
func HardenSharedFile(path string) error {
	return nil
}

// HardenSharedDir 在非 Windows 平台上是空实现。
func HardenSharedDir(dir string) error {
	return nil
}

// HardenSecretDir 在非 Windows 平台上是空实现：调用方仍应自己 os.MkdirAll(dir, 0700)，
// 秘密目录在 POSIX 上靠目录权限位（0700）保证不可被其它用户读取。
func HardenSecretDir(dir string) error {
	return nil
}
