package core

import "testing"

// A-1 2026-12-26 口径 A+C：runtime-batch 非 exclusive 不套 2GB 全局余量，按
// vramGB≤freeReal 判；其他 kind 仍 +2GB；22GB 在 21.3GB 真可用仍被拦。
func TestRuntimeBatchHeadroomExemption(t *testing.T) {
	cfg := DefaultAdmitConfig()
	st := &State{Resources: map[string]Resource{"gpu": {Capacity: 1}, "cpu": {Capacity: 2}}}
	// 23.89 - 2.59 = 21.3GB freeReal（C-0 2026-12-26 实测口径）。
	probe := ProbeResult{VramTotalGB: 23.89, VramUsedGB: 2.59, VramOK: true, VramUtilPct: 10,
		RamTotalGB: 64, RamFreeGB: 48, RamOK: true, CPUOK: true, CPUUtilPct: 10}
	p := func(v float64) *float64 { return &v }
	mk := func(kind string, v *float64, exclusive bool) *Task {
		return &Task{ID: "t", Title: "x", Kind: kind, Resources: map[string]int{"gpu": 1}, VramGB: v, ExclusiveGPU: exclusive}
	}
	if ok, why := Admit(st, mk("runtime-batch", p(21), false), probe, cfg); !ok {
		t.Fatalf("runtime-batch vram=21 在 freeReal=21.3 应放行（不套2GB）：%s", why)
	}
	if ok, _ := Admit(st, mk("runtime-batch", p(22), false), probe, cfg); ok {
		t.Fatal("runtime-batch vram=22 在 freeReal=21.3 应拒（不允许超卖）")
	}
	if ok, _ := Admit(st, mk("image", p(21), false), probe, cfg); ok {
		t.Fatal("非 runtime-batch 的 21GB 仍应套 2GB 余量被拒")
	}
	if ok, _ := Admit(st, mk("runtime-batch", p(21), true), probe, cfg); ok {
		t.Fatal("exclusiveGpu 仍应走 0.5GB 独占余量：21+0.5>21.3 应拒")
	}
	// 13.8GB 真可用时 zimage 14GB 应拒（B-4 原始诉求：不要与约 10GB 游戏叠压）。
	low := probe
	low.VramUsedGB = 23.89 - 13.8
	if ok, _ := Admit(st, mk("runtime-batch", p(14), false), low, cfg); ok {
		t.Fatal("runtime-batch vram=14 在 freeReal=13.8 应拒")
	}
}

func TestAdmitConfigForTaskKeepsHeadroomForOthers(t *testing.T) {
	cfg := DefaultAdmitConfig()
	if got := AdmitConfigForTask(cfg, &Task{Kind: "image"}); got.VramHeadroomGB != 2 {
		t.Fatalf("普通 image headroom 应仍为 2，got %v", got.VramHeadroomGB)
	}
	if got := AdmitConfigForTask(cfg, &Task{Kind: "runtime-batch"}); got.VramHeadroomGB != 0 {
		t.Fatalf("runtime-batch headroom 应为 0，got %v", got.VramHeadroomGB)
	}
	if got := AdmitConfigForTask(cfg, &Task{Kind: "runtime-batch", ExclusiveGPU: true}); got.VramHeadroomGB != 2 {
		t.Fatalf("runtime-batch exclusiveGpu 应走独占余量配置（不改 VramHeadroomGB），got %v", got.VramHeadroomGB)
	}
}
