package backup

import (
	"os"
	"path/filepath"
	"testing"
)

// R3-V7 C35：work-dir 父链含 reparse/身份不明时 fail-stop，不创建目录。
// 通过测试钩子注入（本机无需 symlink/junction 权限）。
func TestR3V7_C35_ReparseFailStop(t *testing.T) {
	old := checkPathIdentity
	checkPathIdentity = func(string) (bool, error) { return true, nil }
	defer func() { checkPathIdentity = old }()
	dir := t.TempDir()
	from := filepath.Join(dir, "arbiter-20261130-100200.db")
	if err := os.WriteFile(from, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(dir, "new-work")
	if _, err := RecoverIsolated(RecoverOptions{From: from, WorkDir: work}); err == nil {
		t.Fatalf("reparse/identity-unknown work-dir parent must fail-stop")
	}
	if _, err := os.Stat(work); err == nil {
		t.Fatalf("work-dir must not be created on identity failure")
	}
}

// 正常临时目录父链（本机无 reparse）应判定可检查；此测试只验正常路径，不创建 symlink。
func TestR3V7_C35_PathIdentityNormal(t *testing.T) {
	bad, err := pathIdentityIssue(t.TempDir())
	if err != nil || bad {
		t.Fatalf("normal temp parent should have no reparse/identity issue: bad=%v err=%v", bad, err)
	}
}
