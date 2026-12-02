package buildinfo

import (
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// 未注入 ldflags 时（单测就是这种构建）：Version 回落到 core.Version，
// commit/buildTime 明确显示 unknown —— 不能是空串，也不能编一个假 sha。
func TestSnapshotDefaults(t *testing.T) {
	got := Snapshot()
	if got.Version != core.Version {
		t.Fatalf("默认版本应为 core.Version=%q，实际 %q", core.Version, got.Version)
	}
	if got.Commit != CommitUnknown {
		t.Fatalf("未注入 commit 应显示 %q，实际 %q", CommitUnknown, got.Commit)
	}
	if got.BuildTime != CommitUnknown {
		t.Fatalf("未注入 buildTime 应显示 %q，实际 %q", CommitUnknown, got.BuildTime)
	}
}

// 注入值（模拟 ldflags 生效后的变量状态）必须原样透出，且空串归一成 unknown。
func TestSnapshotInjectedAndEmptyNormalization(t *testing.T) {
	oldV, oldC, oldB := Version, Commit, BuildTime
	t.Cleanup(func() { Version, Commit, BuildTime = oldV, oldC, oldB })

	Version, Commit, BuildTime = "9.9.9-test", "deadbee", "2026-12-02T21:00:00Z"
	got := Snapshot()
	if got.Version != "9.9.9-test" || got.Commit != "deadbee" || got.BuildTime != "2026-12-02T21:00:00Z" {
		t.Fatalf("注入值没有原样透出：%+v", got)
	}

	Version, Commit, BuildTime = "", "", ""
	got = Snapshot()
	if got.Version != core.Version || got.Commit != CommitUnknown || got.BuildTime != CommitUnknown {
		t.Fatalf("空串应归一成默认值：%+v", got)
	}
}

// 开发版版本号必须与 core.Version 一致：发布脚本从 DevVersion 读“无 tag 时的版本”，
// 若两者漂移，文档/脚本说的版本与二进制实际默认版本会不一致。
func TestDevVersionMatchesCore(t *testing.T) {
	if DevVersion != core.Version {
		t.Fatalf("DevVersion 应等于 core.Version=%q，实际 %q", core.Version, DevVersion)
	}
	if !IsDev() {
		t.Fatalf("默认构建应为开发版")
	}
}

func TestShortCommit(t *testing.T) {
	old := Commit
	defer func() { Commit = old }()

	cases := map[string]string{
		"":                         CommitUnknown,
		"unknown":                  "unknown",
		"abc1234":                  "abc1234",
		"0123456789abcdef":         "0123456789ab",
		"  0123456789abcdef  ":     "0123456789ab",
		"deadbeefdeadbeefdeadbeef": "deadbeefdead",
	}
	for in, want := range cases {
		Commit = in
		if got := ShortCommit(); got != want {
			t.Errorf("ShortCommit(%q) = %q，期望 %q", in, got, want)
		}
	}
}

func TestFull(t *testing.T) {
	oldV, oldC, oldB := Version, Commit, BuildTime
	defer func() { Version, Commit, BuildTime = oldV, oldC, oldB }()
	Version, Commit, BuildTime = "1.2.3", "abcdef1234567890", "2026-12-02T21:00:00Z"
	got := Full()
	if !strings.Contains(got, "1.2.3") || !strings.Contains(got, "abcdef123456") || !strings.Contains(got, "2026-12-02T21:00:00Z") {
		t.Fatalf("Full() = %q，缺少版本/短 commit/构建时间", got)
	}
}

func TestIsDevVersion(t *testing.T) {
	cases := map[string]bool{
		"":               true,
		"0.0.1-dev":      true,
		"0.0.1-DEV":      true,
		"1.2.3-dev":      true,
		"1.2.3-devel":    true,
		"1.2.3-SNAPSHOT": true,
		"1.2.3":          false,
		"v1.2.3":         false,
		"1.2.3-rc1":      false,
	}
	for in, want := range cases {
		if got := IsDevVersion(in); got != want {
			t.Errorf("IsDevVersion(%q) = %v，期望 %v", in, got, want)
		}
	}
}

func TestValidateVersion(t *testing.T) {
	ok := []struct{ in, want string }{
		{"0.0.1-dev", "0.0.1-dev"},
		{"v1.2.3", "1.2.3"},
		{"V2.0.0", "2.0.0"},
		{"1.2.3-rc.1", "1.2.3-rc.1"},
		{"1.2.3+build.5", "1.2.3+build.5"},
		{"1.2.3-rc.1+build.5", "1.2.3-rc.1+build.5"},
		{" 1.2.3 ", "1.2.3"},
	}
	for _, c := range ok {
		got, err := ValidateVersion(c.in)
		if err != nil {
			t.Errorf("ValidateVersion(%q) 意外失败：%v", c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("ValidateVersion(%q) = %q，期望 %q", c.in, got, c.want)
		}
	}

	bad := []string{
		"", "v", "1.2", "1.2.3.4", "01.2.3", "1.02.3", "1.2.03",
		"1.2.x", "1.2.3-", "1.2.3+", "1.2.3-01", "1.2.3+bad..id", "1.2.3-rc_1",
	}
	for _, in := range bad {
		if _, err := ValidateVersion(in); err == nil {
			t.Errorf("ValidateVersion(%q) 应失败，实际通过", in)
		}
	}
}
