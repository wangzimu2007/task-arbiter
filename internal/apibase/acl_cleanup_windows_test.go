//go:build windows

package apibase

import (
	"os"
	"runtime"
	"testing"

	"golang.org/x/sys/windows"
)

// relaxTestDirACL 把测试临时目录的 DACL 放宽成「当前用户完全控制」，好让 t.TempDir
// 在用例结束时能删掉被 hardenSharedDir/hardenSharedFile 收紧过的文件。
//
// 只用于测试清理，生产代码不会调用。目录不存在时静默返回（用例可能提前失败）。
func relaxTestDirACL(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat(dir); err != nil {
		return
	}
	sid, err := currentProcessUserSID()
	if err != nil {
		t.Logf("放宽测试目录 ACL：取当前用户 SID 失败（跳过）：%v", err)
		return
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{
		grantACEEntry(sid, windows.TRUSTEE_IS_USER, fileAllAccess),
	}, nil)
	if err != nil {
		t.Logf("放宽测试目录 ACL：构造 ACL 失败（跳过）：%v", err)
		return
	}
	err = windows.SetNamedSecurityInfo(
		dir,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION,
		nil, nil, acl, nil,
	)
	runtime.KeepAlive(sid)
	if err != nil {
		t.Logf("放宽测试目录 ACL 失败（跳过）：%v", err)
	}
}
