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
		// v1 的 ledger.vram 一直带 error 键（正常时 null，degraded 时是探针错误文本）。
		// v2 的 ProbeResult 不带错误文本，这里补回键并固定 null：契约形状对齐 v1；
		// degraded 的具体原因看探针日志（docs/API-v1.md §9 兼容说明）。
		"error": nil,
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
		// 同上：v1 契约里 ram 也有 error 键。
		"error": nil,
	}
	if p.RamOK {
		ram["totalGB"] = round(p.RamTotalGB)
		ram["usedGB"] = round(p.RamTotalGB - p.RamFreeGB)
		ram["freeNowGB"] = round(p.RamFreeGB)
		ram["freeRealGB"] = round(p.RamFreeGB - reservedRam)
		ram["loadPct"] = p.RamLoadPct
	}

	// CPU 账本（T45，只增字段）：把「槽位」与「利用率」分开写清楚，并给唯一判定口径。
	//   - slotsFree：CPU 槽位剩余名额（capacity − 租约占用的槽位数），与 CPU 忙不忙无关；
	//   - utilPct：历史字段（= utilTotalPct），保留兼容；
	//   - utilTotalPct：总体 CPU 利用率（探针 2–3 次短间隔采样的平均值）；
	//   - utilMaxCorePct：单核峰值，只用于解释「某核很忙」，不参与门限判定；无数据时 null；
	//   - gatePct：当前 CPU 门限（policy.cpuGatePct 同源）；
	//   - verdict / schedulable：slotsFree<=0 → slots_exhausted；否则 utilPct>=gatePct →
	//     util_gate；否则 ok。schedulable = (verdict == ok)。
	cpuSlots := core.SlotsOf(st.Leases, core.CapacityOf(st), "cpu")
	cpuGate := s.Policy.CPUGatePct
	verdict := core.CPUVerdictOf(cpuSlots.Free, p.CPUUtilPct, cpuGate)
	cpu := map[string]any{
		"ok": p.CPUOK, "utilPct": p.CPUUtilPct, "utilTotalPct": p.CPUUtilPct,
		"slotsFree": cpuSlots.Free, "gatePct": cpuGate,
		"verdict": verdict, "schedulable": verdict == core.CPUOKVerdict,
		// 单核数据拿不到时明确给 null（客户端要能区分「没采到」与「真的是 0%」）。
		"utilMaxCorePct": nil,
	}
	if len(p.CPUPerCorePct) > 0 {
		cpu["utilMaxCorePct"] = p.CPUMaxCorePct
	}

	return map[string]any{
		"vram": vram,
		"ram":  ram,
		"cpu":  cpu,
		// T49（只增字段）：每卡显存/槽位账本（与 /api/state.gpuCards 同源）。
		// 聚合 vram 字段保持原语义（v1 兼容）；多卡机器要按卡看就取这里。
		"vramCards": s.GPUCardsView(st, p),
		// T82 复审：v1 的 probe_foreground 空检测恒为 []（Python 列表），不是 null；
		// 用 OrEmpty 让 v2 也输出 []，A/B 就能按真值比较、不必再靠 null→[] 归一化。
		"foreground": map[string]any{
			"ok": p.ForegroundOK, "detected": OrEmpty(p.Foreground),
			// busy 只表示真实前台（provider 事实）；detected 仅表示游戏进程在跑。
			"busy":      p.ForegroundKnown && p.ForegroundPID > 0,
			"known":     p.ForegroundKnown,
			"pid":       p.ForegroundPID,
			"process":   p.ForegroundProcess,
			"title":     p.ForegroundTitle,
			"sessionId": p.ForegroundSessionID,
			"isGame":    p.ForegroundIsGame,
		},
		"openDebts": len(st.Debts),
	}
}
