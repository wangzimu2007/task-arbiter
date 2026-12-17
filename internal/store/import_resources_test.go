package store

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// R3-V3 C17：旧档缺少 resources 字段 → 视为“未配置”，首启可播种默认容量；
// 显式 "resources": {} / 显式零 → 已配置，不能回填默认。
func TestImportLegacyResourcesMissingVsExplicitEmpty(t *testing.T) {
	missingRaw := `{"schemaVersion":1,"tasks":[]}`
	emptyRaw := `{"schemaVersion":1,"resources":{},"tasks":[]}`

	stMissing, err := StateFromLegacy([]byte(missingRaw))
	if err != nil {
		t.Fatal(err)
	}
	if stMissing.Resources != nil {
		t.Fatalf("缺少 resources 字段应保持 nil（未配置），实际 %#v", stMissing.Resources)
	}
	stEmpty, err := StateFromLegacy([]byte(emptyRaw))
	if err != nil {
		t.Fatal(err)
	}
	if stEmpty.Resources == nil || len(stEmpty.Resources) != 0 {
		t.Fatalf("显式 {} 应为非 nil 空 map（显式无槽位），实际 %#v", stEmpty.Resources)
	}

	importFile := func(t *testing.T, raw string) *DB {
		t.Helper()
		dir := t.TempDir()
		src := filepath.Join(dir, "state.json")
		if err := os.WriteFile(src, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		db, err := Open(filepath.Join(dir, "arbiter.db"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ImportLegacyInto(src); err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
		return db
	}

	// 缺 resources：导入后清除 initialized → Ensure 播种默认容量（只播一次）。
	db := importFile(t, missingRaw)
	defer db.Close()
	seeded, err := db.EnsureDefaultResources(core.DefaultEmptyMachineResources())
	if err != nil || !seeded {
		t.Fatalf("缺 resources 的旧档导入后首启应播种默认容量：seeded=%v err=%v", seeded, err)
	}
	st, err := db.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.Resources["cpu"].Capacity != 2 || st.Resources["gpu"].Capacity != 0 || st.Resources["foreground"].Capacity != 1 || st.Resources["network"].Capacity != 1 {
		t.Fatalf("默认容量不对：%#v", st.Resources)
	}
	if seeded2, _ := db.EnsureDefaultResources(core.DefaultEmptyMachineResources()); seeded2 {
		t.Fatalf("播种后不应再播种")
	}

	// 显式 {}：保持显式空，不得回填默认。
	db2 := importFile(t, emptyRaw)
	defer db2.Close()
	if seeded, err := db2.EnsureDefaultResources(core.DefaultEmptyMachineResources()); err != nil || seeded {
		t.Fatalf("显式空 resources 不应回填默认：seeded=%v err=%v", seeded, err)
	}
	st2, err := db2.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(st2.Resources) != 0 {
		t.Fatalf("显式空 resources 应保持为空：%#v", st2.Resources)
	}
}
