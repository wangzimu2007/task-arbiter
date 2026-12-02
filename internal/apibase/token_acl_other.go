//go:build !windows

package apibase

// 非 Windows 平台上的 ACL 收紧全部是空实现（规则与实现见 internal/secretfile）。
//
// POSIX 下没有 Windows 的 DACL/ACE 模型，秘密文件的访问控制由落盘权限位承担；
// 保持这些函数的空实现是为了让整包在 Linux/macOS 上照常编译与测试。

import "github.com/wangzimu2007/task-arbiter/internal/secretfile"

// hardenSecretFile 在非 Windows 平台上是空实现。
func hardenSecretFile(path string) error { return secretfile.HardenSecretFile(path) }

// hardenSharedFile 在非 Windows 平台上是空实现。
func hardenSharedFile(path string) error { return secretfile.HardenSharedFile(path) }

// hardenSharedDir 在非 Windows 平台上是空实现。
func hardenSharedDir(dir string) error { return secretfile.HardenSharedDir(dir) }
