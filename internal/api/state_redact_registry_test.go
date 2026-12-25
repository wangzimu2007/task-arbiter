package api

import (
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// TestExternalStatePreservesRegistryNames 钉住非桌面 /api/state 的 registry.name
// 仍可被 wrap-task 等本机执行器按 name 匹配；display title 与自由文本脱敏不放松。
func TestExternalStatePreservesRegistryNames(t *testing.T) {
	st := freeState()
	st.Registry = []core.RegistryEntry{
		{
			Name: "Daily-All", Title: "每日原神日常",
			Resources: []string{"foreground", "gpu", "cpu"}, DurationMin: 120,
			Priority: "P1", Preapproved: true, Kind: "game", Enabled: true, Mode: "foreground",
		},
		{
			// 回归：name 与 title 同名时，曾经 name 也被替换为 [redacted]。
			Name: "Runtime-Batch-Manual", Title: "Runtime-Batch-Manual",
			Resources: []string{"cpu"}, DurationMin: 10,
			Priority: "P2", Preapproved: true, Kind: "runtime-batch", Enabled: true, Mode: "background",
		},
	}
	s := newTestServer(t, st, goodProbe())

	code, ext := get(t, s, "/api/state")
	if code != 200 {
		t.Fatalf("external state: %d", code)
	}
	reg, ok := ext["registry"].([]any)
	if !ok || len(reg) != 2 {
		t.Fatalf("external registry shape: %v", ext["registry"])
	}
	first := reg[0].(map[string]any)
	if first["name"] != "Daily-All" {
		t.Fatalf("external registry[0].name 应保留标识符，实际 %v", first["name"])
	}
	if first["title"] != "[redacted]" {
		t.Fatalf("external registry[0].title 应仍脱敏，实际 %v", first["title"])
	}
	second := reg[1].(map[string]any)
	if second["name"] != "Runtime-Batch-Manual" {
		t.Fatalf("external registry[1].name 应保留标识符，实际 %v", second["name"])
	}
	if second["title"] != "[redacted]" {
		t.Fatalf("external registry[1].title 应仍脱敏，实际 %v", second["title"])
	}

	// 受信桌面继续拿到完整展示（与原先一致）。
	code, desk := getDesktop(t, s, "/api/state")
	if code != 200 {
		t.Fatalf("desktop state: %d", code)
	}
	dreg := desk["registry"].([]any)
	if dreg[0].(map[string]any)["title"] != "每日原神日常" {
		t.Fatalf("desktop registry[0].title 应保留，实际 %v", dreg[0])
	}
	if dreg[1].(map[string]any)["name"] != "Runtime-Batch-Manual" {
		t.Fatalf("desktop registry[1].name 应保留，实际 %v", dreg[1])
	}
}
