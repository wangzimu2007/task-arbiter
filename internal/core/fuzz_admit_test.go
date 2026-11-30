package core

import (
	"math"
	"testing"
)

// FuzzAdmit：随机 kind / 需求 / 探针状态都不能让准入判定 panic，
// 且必须满足两条不变式：
//   - 放行时 reason 必须为空
//   - 拒绝时 reason 必须非空（否则调用方拿不到原因）
func FuzzAdmit(f *testing.F) {
	kinds := []string{"game", "game-bg", "model", "image", "video", "audio",
		"network", "content", "file", "verify", "signin", "未知类型", ""}
	for _, k := range kinds {
		f.Add(k, true, true, 8.0, true, 24.0, 4.0)
		f.Add(k, false, true, 0.0, true, 24.0, 4.0)
		f.Add(k, true, false, 30.0, false, 24.0, 4.0)
	}
	f.Fuzz(func(t *testing.T, kind string, wantsGpu, wantsCpu bool,
		vramNeed float64, probeOK bool, totalGB, usedGB float64) {
		if math.IsNaN(vramNeed) || math.IsInf(vramNeed, 0) || vramNeed < 0 || vramNeed > 1024 {
			return
		}
		if math.IsNaN(totalGB) || math.IsInf(totalGB, 0) || totalGB < 0 || totalGB > 1024 {
			return
		}
		if math.IsNaN(usedGB) || math.IsInf(usedGB, 0) || usedGB < 0 || usedGB > totalGB+1024 {
			return
		}

		st := &State{Resources: map[string]Resource{
			"gpu": {Capacity: 1}, "cpu": {Capacity: 1},
		}}
		res := map[string]int{}
		if wantsGpu {
			res["gpu"] = 1
		}
		if wantsCpu {
			res["cpu"] = 1
		}
		if len(res) == 0 {
			return
		}
		task := &Task{ID: "t", Title: "fuzz", Kind: kind, Resources: res}
		if vramNeed > 0 {
			v := vramNeed
			task.VramGB = &v
		}
		probe := ProbeResult{
			VramTotalGB: totalGB, VramUsedGB: usedGB, VramUtilPct: 5, VramOK: probeOK,
			RamTotalGB: 64, RamFreeGB: 48, RamLoadPct: 20, RamOK: probeOK,
			CPUUtilPct: 10, CPUOK: probeOK, ForegroundOK: true,
		}

		ok, why := Admit(st, task, probe, DefaultAdmitConfig())
		if ok && why != "" {
			t.Fatalf("放行却带原因：%q（kind=%q）", why, kind)
		}
		if !ok && why == "" {
			t.Fatalf("拒绝却没原因（kind=%q）", kind)
		}
		// GPU 探针降级时，需要 gpu 的任务必须被拒
		if wantsGpu && !probeOK {
			if ok {
				t.Fatalf("探针降级却放行了需要 gpu 的任务（kind=%q）", kind)
			}
		}
	})
}
