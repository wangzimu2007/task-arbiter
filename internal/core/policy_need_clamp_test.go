package core

// T77：显式 vramGB / ramGB 的非负 clamp —— 入口 400 之外的第二层兜底。
//
// 审计背景：Admit 的显存判定是 `need.VramGB > 0` 才比较、内存判定是
// `realRam < need.RamGB+headroom`；负值会让这两处比较失去意义（传 -1 == 绕过闸门）。

import (
	"math"
	"strings"
	"testing"
)

func clampTestState() *State {
	return &State{Resources: map[string]Resource{"gpu": {Capacity: 1}, "cpu": {Capacity: 2}}}
}

// TestNeedForClampsNegativeExplicitGB：负值 / NaN 归零；缺省沿用 kind 默认；0 合法且生效。
func TestNeedForClampsNegativeExplicitGB(t *testing.T) {
	cfg := DefaultAdmitConfig()
	neg := -5.0
	zero := 0.0
	nan := math.NaN()

	got := cfg.NeedFor("file", &neg, &neg)
	if got.VramGB != 0 || got.RamGB != 0 {
		t.Fatalf("负值应 clamp 成 0，got %+v", got)
	}

	// 缺省（nil）不能被 0 顶掉：沿用 kind 的默认预算。
	def := cfg.NeedFor("image", nil, nil)
	if def.VramGB != 20 || def.RamGB != 16 {
		t.Fatalf("缺省应沿用 image 默认预算，got %+v", def)
	}

	// 0 是合法值：显式「不需要」≠「没声明」。
	z := cfg.NeedFor("image", &zero, &zero)
	if z.VramGB != 0 || z.RamGB != 0 {
		t.Fatalf("显式 0 应保持 0，got %+v", z)
	}

	// NaN 比较恒假，会让闸门静默失效；统一归零。
	if n := cfg.NeedFor("file", &nan, &nan); n.VramGB != 0 || n.RamGB != 0 {
		t.Fatalf("NaN 应 clamp 成 0，got %+v", n)
	}
}

// TestAdmitClampsNegativeNeed：负显式预算不能绕过内存闸门（审计复现场景）。
func TestAdmitClampsNegativeNeed(t *testing.T) {
	neg := -1.0
	task := &Task{
		ID: "task-t77", Title: "负预算", Kind: "file",
		Resources: map[string]int{"cpu": 1},
		VramGB:    &neg, RamGB: &neg,
	}
	// 1GB 空闲 + ramGB=-1：不做 clamp 时 1 < -1+2 不成立 → 误判「内存够」。
	p := ProbeResult{
		VramTotalGB: 24, VramOK: true,
		RamTotalGB: 64, RamFreeGB: 1, RamOK: true,
		CPUOK: true, ForegroundOK: true,
	}
	ok, why := Admit(clampTestState(), task, p, DefaultAdmitConfig())
	if ok {
		t.Fatalf("ramGB=-1 应在 clamp 后因内存不足被拒，实际放行")
	}
	if !strings.Contains(why, "内存不足") {
		t.Fatalf("拒绝原因应说明内存不足，got %q", why)
	}
}
