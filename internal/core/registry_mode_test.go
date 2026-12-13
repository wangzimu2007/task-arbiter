package core

import "testing"

func TestBackfillRegistryModes(t *testing.T) {
	st := &State{Registry: []RegistryEntry{
		{Name: "Runtime-Batch", Kind: "runtime-batch", Mode: "background"},
		{Name: "Runtime-Batch-Manual", Kind: "runtime-batch", Mode: ""},
		{Name: "Runtime-Batch-Auto", Kind: "runtime-batch", Mode: ""},
		{Name: "Daily-All", Kind: "game", Mode: ""},
	}}
	names := BackfillRegistryModes(st)
	if len(names) != 2 {
		t.Fatalf("应补 2 条，实际 %v", names)
	}
	if st.Registry[1].Mode != RegistryModeBackground || st.Registry[2].Mode != RegistryModeBackground {
		t.Fatalf("runtime-batch 应补 background：%+v", st.Registry)
	}
	if st.Registry[3].Mode != "" {
		t.Fatalf("非 runtime-batch 不应被改：%+v", st.Registry[3])
	}
	// 幂等：再跑一次不再返回/修改。
	if again := BackfillRegistryModes(st); len(again) != 0 {
		t.Fatalf("回填应幂等，第二次返回 %v", again)
	}
}
