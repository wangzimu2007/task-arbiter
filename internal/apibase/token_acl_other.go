//go:build !windows

package apibase

// hardenSecretFile 在非 Windows 平台上是空实现。
//
// POSIX 下没有 Windows 的 DACL/ACE 模型，秘密文件的访问控制由落盘权限位（0600）
// 承担；保持这个函数的空实现是为了让整包在 Linux/macOS 上照常编译与测试。
func hardenSecretFile(path string) error {
	return nil
}
