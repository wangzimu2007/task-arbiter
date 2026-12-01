package apibase

import (
	"path/filepath"
	"testing"
)

// useProgramData 让当前用例真的走 %PROGRAMDATA% 分支（单测进程默认不写那里），
// 并把 PROGRAMDATA 指到用例自己的临时目录。
//
// 清理：共享目录/文件被收紧成 SYSTEM/Administrators/Users 三条 ACE 后，普通用户
// 删不掉自己建的临时文件，t.TempDir 的 RemoveAll 会报 Access denied。所以注册一个
// 清理钩子，在临时目录回收前把当前用户的权限放宽（仅测试目录）。
func useProgramData(t *testing.T) (programDataRoot string) {
	t.Helper()
	programDataRoot = t.TempDir()
	t.Setenv("PROGRAMDATA", programDataRoot)
	// LIFO：这个 cleanup 晚于 t.TempDir 注册 → 先于目录回收执行。
	t.Cleanup(func() { relaxTestDirACL(t, filepath.Join(programDataRoot, "arbiter")) })
	return programDataRoot
}
