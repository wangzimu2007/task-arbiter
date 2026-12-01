package apibase

import "github.com/wangzimu2007/task-arbiter/internal/core"

// Ledger 计算三态账本（与 v1 的 ledger() 字段对齐）。
func (s *Server) Ledger(st *core.State, p core.ProbeResult) map[string]any {
	var reservedVram, reservedRam float64
	for _, d := range st.Debts {
		if d.State != core.DebtOpen && d.State != core.DebtRepaying {
			continue
		}
		switch d.Resource.Kind {
		case "vram":
			reservedVram += d.Resource.AmountGB
		case "ram":
			reservedRam += d.Resource.AmountGB
		}
	}
	round := func(v float64) float64 { return float64(int(v*100+0.5)) / 100 }

	vram := map[string]any{
		"totalGB": nil, "usedGB": nil, "reservedGB": round(reservedVram),
		"freeNowGB": nil, "freeRealGB": nil, "utilPct": nil,
		"ok": p.VramOK, "degraded": !p.VramOK,
	}
	if p.VramOK {
		vram["totalGB"] = round(p.VramTotalGB)
		vram["usedGB"] = round(p.VramUsedGB)
		vram["freeNowGB"] = round(p.VramTotalGB - p.VramUsedGB)
		vram["freeRealGB"] = round(p.VramTotalGB - p.VramUsedGB - reservedVram)
		vram["utilPct"] = p.VramUtilPct
	}

	ram := map[string]any{
		"totalGB": nil, "usedGB": nil, "reservedGB": round(reservedRam),
		"freeNowGB": nil, "freeRealGB": nil, "loadPct": nil,
		"ok": p.RamOK, "degraded": !p.RamOK,
	}
	if p.RamOK {
		ram["totalGB"] = round(p.RamTotalGB)
		ram["usedGB"] = round(p.RamTotalGB - p.RamFreeGB)
		ram["freeNowGB"] = round(p.RamFreeGB)
		ram["freeRealGB"] = round(p.RamFreeGB - reservedRam)
		ram["loadPct"] = p.RamLoadPct
	}

	return map[string]any{
		"vram": vram,
		"ram":  ram,
		"cpu":  map[string]any{"ok": p.CPUOK, "utilPct": p.CPUUtilPct},
		"foreground": map[string]any{"ok": p.ForegroundOK, "detected": p.Foreground,
			"busy": len(p.Foreground) > 0},
		"openDebts": len(st.Debts),
	}
}
