package apibase

import (
	"os"
	"path/filepath"
	"testing"
)

// TestMain 把 %LOCALAPPDATA% 指到临时目录、并把 %PROGRAMDATA% 清空。
//
// 为什么必须：本包会在生成/读取令牌时同步一份到 %PROGRAMDATA%\arbiter\lan-token.txt、
// 在公布服务地址时写 %PROGRAMDATA%\arbiter\service-addr.json。单元测试绝不能碰
// 这台机器真实的 C:\ProgramData\arbiter（会污染生产服务的公布地址/令牌副本），
// 所以默认把 PROGRAMDATA 清空（路径函数返回空 → 跳过 ProgramData 那一档）；
// 需要覆盖 ProgramData 分支的用例调 useProgramData(t)，写自己的临时目录。
func TestMain(m *testing.M) {
	root, err := os.MkdirTemp("", "arbiter-apibase-test-*")
	if err == nil {
		_ = os.Setenv("PROGRAMDATA", "")
		_ = os.Setenv("LOCALAPPDATA", filepath.Join(root, "LocalAppData"))
	}
	code := m.Run()
	if root != "" {
		_ = os.RemoveAll(root)
	}
	os.Exit(code)
}
