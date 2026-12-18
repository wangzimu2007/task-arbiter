//go:build !windows

package backup

import (
	"fmt"
	"os"
	"path/filepath"
)

// pathIdentityIssue 的非 Windows 回退：仅检查 symlink（无 Windows reparse 属性）。
func pathIdentityIssue(path string) (bool, error) {
	p, err := filepath.Abs(path)
	if err != nil {
		return true, err
	}
	for {
		fi, lerr := os.Lstat(p)
		if lerr == nil {
			if fi.Mode()&os.ModeSymlink != 0 {
				return true, nil
			}
		} else if !os.IsNotExist(lerr) {
			return true, fmt.Errorf("检查路径身份失败：%w", lerr)
		}
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		p = parent
	}
	return false, nil
}
