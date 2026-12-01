package api

import (
	"os"
	"path/filepath"
	"testing"
)

// TestMain 把 %PROGRAMDATA% / %LOCALAPPDATA% 指到临时目录：本包的处理器会经
// apibase 读/写令牌副本（/api/lan-info、严格模式），单元测试绝不能碰机器上
// 真实的 C:\ProgramData\arbiter 与用户目录。
func TestMain(m *testing.M) {
	root, err := os.MkdirTemp("", "arbiter-api-test-*")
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
