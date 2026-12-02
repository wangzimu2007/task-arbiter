package buildinfo

import (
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
