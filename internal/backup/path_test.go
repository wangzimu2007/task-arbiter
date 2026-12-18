package backup

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// R3-V7 C35：work-dir 父链含 reparse/身份不明时 fail-stop，不创建目录。
// 通过测试钩子注入（本机无需 symlink/junction 权限）。
func TestR3V7_C35_ReparseFailStop(t *testing.T) {
	old := checkPathIdentity
	hookCalled := false
	checkPathIdentity = func(string) (bool, error) { hookCalled = true; return true, nil }
	defer func() { checkPathIdentity = old }()
	// 源与 work-dir 父目录分开，确保不会先撞“work-dir 位于恢复源目录”而绕过 reparse 钩子。
	fromDir := t.TempDir()
	workParent := t.TempDir()
	from := filepath.Join(fromDir, "arbiter-20261130-100200.db")
	if err := os.WriteFile(from, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(workParent, "new-work")
	_, err := RecoverIsolated(RecoverOptions{From: from, WorkDir: work})
	if err == nil {
		t.Fatalf("reparse/identity-unknown work-dir parent must fail-stop")
	}
	if !hookCalled {
		t.Fatalf("reparse hook was not reached: err=%v", err)
	}
	if !strings.Contains(err.Error(), "符号链接/目录联接") {
		t.Fatalf("expected reparse fail-stop error, got: %v", err)
	}
	if _, err := os.Stat(work); err == nil {
		t.Fatalf("work-dir must not be created on identity failure")
	}
	// 身份检查报错同样 fail-stop。
	checkPathIdentity = func(string) (bool, error) { return true, errors.New("identity check failed") }
	work2 := filepath.Join(t.TempDir(), "new-work2")
	if _, err := RecoverIsolated(RecoverOptions{From: from, WorkDir: work2}); err == nil || !strings.Contains(err.Error(), "身份无法确认") {
		t.Fatalf("identity check error must fail-stop: %v", err)
	}
	if _, err := os.Stat(work2); err == nil {
		t.Fatalf("work-dir2 must not be created on identity error")
	}
}

// 正常临时目录父链（本机无 reparse）应判定可检查；此测试只验正常路径，不创建 symlink。
func TestR3V7_C35_PathIdentityNormal(t *testing.T) {
	bad, err := pathIdentityIssue(t.TempDir())
	if err != nil || bad {
		t.Fatalf("normal temp parent should have no reparse/identity issue: bad=%v err=%v", bad, err)
	}
}
