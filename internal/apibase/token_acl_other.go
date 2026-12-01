//go:build !windows

package apibase

// 非 Windows 平台上的 ACL 收紧全部是空实现。
//
// POSIX 下没有 Windows 的 DACL/ACE 模型，秘密文件的访问控制由落盘权限位（目录 0755、
// 令牌文件 0600）承担；保持这些函数的空实现是为了让整包在 Linux/macOS 上照常编译与测试。
// 另外非 Windows 下 PROGRAMDATA 通常为空，ProgramData 相关逻辑本来就不会执行。

// hardenSecretFile 在非 Windows 平台上是空实现。
func hardenSecretFile(path string) error {
	return nil
}

// hardenSharedFile 在非 Windows 平台上是空实现。
func hardenSharedFile(path string) error {
	return nil
}

// hardenSharedDir 在非 Windows 平台上是空实现。
func hardenSharedDir(dir string) error {
	return nil
}
