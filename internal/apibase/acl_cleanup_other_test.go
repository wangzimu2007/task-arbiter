//go:build !windows

package apibase

import "testing"

// relaxTestDirACL 在非 Windows 平台是空实现（没有 DACL 收紧，临时目录本来就能删）。
func relaxTestDirACL(t *testing.T, dir string) {}
