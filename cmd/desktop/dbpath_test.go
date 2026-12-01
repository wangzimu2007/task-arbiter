//go:build windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 2026-12-01 实测缺陷：装到 C:\Program Files 后双击直接 exit 1 —— dbPath 只会往
// exe 目录/CWD 的 data\ 写，而 Program Files 对普通用户只读，store.Open 失败即 log.Fatalf。
// 修法是加可写性探测 + 退到 %LOCALAPPDATA%\arbiter\data。下面三条钉住这个契约。
func TestDBPathHonorsEnv(t *testing.T) {
	t.Setenv("ARBITER_DB", `X:\custom\arbiter.db`)
	if got := dbPath(); got != `X:\custom\arbiter.db` {
		t.Fatalf("ARBITER_DB 应直接生效，实际 %q", got)
	}
}

func TestDBPathReturnsWritableDir(t *testing.T) {
	t.Setenv("ARBITER_DB", "")
	p := dbPath()
	if !strings.HasSuffix(strings.ToLower(p), "arbiter.db") {
		t.Fatalf("应指向 arbiter.db，实际 %q", p)
	}
	if !dirWritable(filepath.Dir(p)) {
		t.Fatalf("dbPath 返回了不可写目录：%q（装到只读位置会启动即崩）", p)
	}
	// 便携姿势要保住：可写环境下仍落在 data\ 里，而不是一律甩到用户目录
	if !strings.Contains(strings.ToLower(filepath.ToSlash(p)), "/data/") {
		t.Fatalf("可写环境下应仍在 data\\ 下，实际 %q", p)
	}
}

func TestUserDataDirIsUnderLocalAppData(t *testing.T) {
	base := t.TempDir()
	t.Setenv("LOCALAPPDATA", base)
	got := userDataDir()
	want := filepath.Join(base, "arbiter", "data")
	if got != want {
		t.Fatalf("userDataDir 应为 %q，实际 %q", want, got)
	}
}

func TestDirWritableDetectsReadOnly(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sub")
	if !dirWritable(dir) {
		t.Fatal("新建目录应判定可写")
	}
	// 用一个文件冒充目录：MkdirAll 必然失败 → 必须判定不可写
	fake := filepath.Join(t.TempDir(), "notadir")
	if err := os.WriteFile(fake, []byte("x"), 0o644); err != nil {
		t.Fatalf("准备文件失败：%v", err)
	}
	if dirWritable(fake) {
		t.Fatalf("文件路径不应被判定为可写目录：%q", fake)
	}
}
