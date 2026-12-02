//go:build !windows && !unix

package store

import (
	"fmt"
	"os"
)

// lockFileExclusive 在不支持文件排他锁的平台（plan9/wasm 等）上明确失败，fail-closed：
// 宁可不启动，也不假装拿到了锁（假装拿到 = 允许两个写者同时写库）。
//
// v2 的部署目标只有 Windows；Unix 用 flock 兜底；其余平台不提供猜测式实现。
func lockFileExclusive(path string) (*os.File, error) {
	return nil, fmt.Errorf("当前平台不支持库写锁（仅 Windows / Unix 支持）：%s", path)
}

// currentProcessStart 在不可达平台上不提供启动时间（诊断元数据可缺省）。
func currentProcessStart() string { return "" }
