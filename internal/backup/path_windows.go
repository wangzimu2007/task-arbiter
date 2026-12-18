//go:build windows

package backup

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// pathIdentityIssue 报告 path 的已存在祖先（含 path 自身若存在）是否含 reparse point
// （symlink/junction）或身份无法确认。R3-V7 C35：身份不明即停，避免用目录联接把
// work-dir 指到恢复源下更深子目录而字面父链看不出来。
// 返回 (true, nil) 表示含 reparse；error 表示检查失败/身份不明（调用方必须拒绝）。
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
			ptr, perr := windows.UTF16PtrFromString(p)
			if perr != nil {
				return true, fmt.Errorf("路径编码失败：%w", perr)
			}
			attrs, aerr := windows.GetFileAttributes(ptr)
			if aerr != nil {
				if os.IsNotExist(aerr) {
					// 已存在祖先链上的条目不应消失；消失即身份无法确认（fail-stop）。
					return true, fmt.Errorf("检查路径身份失败：%w", aerr)
				}
				return true, fmt.Errorf("检查路径身份失败：%w", aerr)
			}
			if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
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
