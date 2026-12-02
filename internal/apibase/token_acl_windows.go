//go:build windows

package apibase

// 秘密文件 / 共享副本的 ACL 规则已抽到 internal/secretfile（T50：备份加密机器密钥
// data\backup-key.bin 也要用同一套规则）。本文件只保留包内原有的薄封装，行为与抽包
// 前逐字节一致（T60 策略）：
//
//	数据目录秘密文件（lan-token.txt / force-kill-auth.json / notify-channels.json /
//	backup-key.bin）：无继承、3 条 ACE —— SYSTEM(F) + Administrators(F) + 当前进程用户(R)，
//	**不给 BUILTIN\Users**；
//
//	%PROGRAMDATA%\arbiter 共享副本：SYSTEM(F) + Administrators(F) + Users(R)；目录 Users(RX)。
//
// 规则说明与实现见 internal/secretfile/harden_windows.go。

import "github.com/wangzimu2007/task-arbiter/internal/secretfile"

// hardenSecretFile 把数据目录里的秘密/凭据文件 ACL 收紧为「无继承 + 最多 3 条 ACE」。
func hardenSecretFile(path string) error { return secretfile.HardenSecretFile(path) }

// hardenSharedFile 把机器级共享文件收紧为「无继承 + 3 条 ACE」。
func hardenSharedFile(path string) error { return secretfile.HardenSharedFile(path) }

// hardenSharedDir 建目录（不存在时）并收紧为「无继承 + 3 条 ACE」。
func hardenSharedDir(dir string) error { return secretfile.HardenSharedDir(dir) }
