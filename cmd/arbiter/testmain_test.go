package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestMain 把 %PROGRAMDATA% / %LOCALAPPDATA% 指到临时目录。
//
// 为什么必须：runServeWithDB 监听成功后会公布服务地址（优先 %PROGRAMDATA%\arbiter），
// 单元测试绝不能写这台机器真实的 C:\ProgramData\arbiter —— 那会污染生产服务的公布文件，
// 而且收紧 ACL 后普通用户进程还删不掉。
func TestMain(m *testing.M) {
	root, err := os.MkdirTemp("", "arbiter-cmd-test-*")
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
