package apibase

import (
	"encoding/json"
	"fmt"
	"math"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// ---------- 恢复令牌（debt）的 v1 兼容视图 ----------
//
// 背景（审计 P0，T82）：v1 的 Python server.py 直接把这些对象吐给客户端：
//
//   - GET /api/state 的 debts[] = 「原始 debt dict + repayable/repayHint/freeRealGB」；
//   - GET /api/debts  = {debts: 原始数组, ledger, check}（check[id] = {repayable,hint,freeRealGB}）；
//   - GET /api/debts/due 的元素 = {id, resource, snapshot, hint}。
//
// v2 的 core.Debt 字段带 omitempty、且当初漏了 staleAfterMin；直接序列化会给老脚本
// （_debt.ps1 / arbiter-executor.ps1）少字段。这里统一按 v1 键集组装兼容视图，让
// 「字段在不在」与 v1 一致；v2 额外字段（如 due 元素里的 debt/freeRealGB）在调用处再叠加。
//
// 判定与文案：CanRepay 的语义、两位小数取整、以及提示文案都逐字对齐 v1 的 can_repay()，
// 这样 GET /api/debts.due[].hint 和老日志里看到的是同一句话。

// debtKind 复刻 v1 的默认：没写 kind 视为 vram。
func debtKind(kind string) string {
	if kind == "" {
		return "vram"
	}
	return kind
}

// round2 是 v1 的 round(x, 2) 在正常量级下的等价实现（Python 的 round 是银行家舍入，
// 差异只可能出现在「恰好 .x5 分」的浮点边界，令牌金额是 GB 两位小数，不影响判定）。
func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

// CanRepay 判断令牌现在能不能还。
//
// 语义（与 v1 can_repay 一致）：归还只是 reserved→used，不新增占用，所以看「装得下吗」
// 而不是「装完还剩多少」——2GB 余量是给新任务准入的，不是给归还的。
// VRAM 归还下限 0.5GB（物理装得下即可）；RAM 归还下限 2GB（内存打满是崩溃主因）。
//
// 返回第三个值时 degraded 分支返回 nil 语义由调用方 FreeRealVal 决定数值展示，
// 这里 avail 用 0 占位（与 v2 既有行为一致）。
func CanRepay(st *core.State, d *core.Debt, p core.ProbeResult) (bool, float64, string) {
	kind := debtKind(d.Resource.Kind)
	// 服务类无需计量：v1 直接返回 (True, 0.0, '服务类无需计量')。
	if kind != "vram" && kind != "ram" {
		return true, 0, "服务类无需计量"
	}
	amount := d.Resource.AmountGB
	var freeNow, floor float64
	if kind == "vram" {
		if !p.VramOK {
			return false, 0, "GPU 探针不可用（degraded），拒绝归还（fail-closed）"
		}
		// v1: total/used 各取两位小数，freeNow = round(total - used)。
		freeNow = round2(round2(p.VramTotalGB) - round2(p.VramUsedGB))
		floor = RestoreFloorVramGB
	} else {
		if !p.RamOK {
			return false, 0, "内存探针不可用（degraded），拒绝归还（fail-closed）"
		}
		// v1: total = round(total)；used = round(total - free)；freeNow = round(total - used)，
		// 化简后就是 round(free)。
		freeNow = round2(p.RamFreeGB)
		floor = RestoreFloorRamGB
	}
	// 已借出未还（含自己这条，v1 的 _reserved 不区分状态、但对同类求和后整体取两位小数）。
	reserved := 0.0
	for _, x := range st.Debts {
		if debtKind(x.Resource.Kind) == kind {
			reserved += x.Resource.AmountGB
		}
	}
	avail := freeNow - (round2(reserved) - amount)
	need := amount + floor
	if avail >= need {
		return true, avail, fmt.Sprintf("装得下：可用 %.1f GB，装完剩 %.1f GB（下限 %.1f）",
			avail, avail-amount, floor)
	}
	return false, avail, fmt.Sprintf("装不下：可用 %.1f GB，需要 %.1f GB（含下限 %.1f）",
		avail, need, floor)
}

// FreeRealVal 把 CanRepay 的 avail 变成 v1 的 freeRealGB 语义：
// 服务类固定 0.0；探针 degraded 时为 null（Python None）；否则两位小数。
func FreeRealVal(kind string, avail float64, p core.ProbeResult) any {
	switch debtKind(kind) {
	case "vram":
		if !p.VramOK {
			return nil
		}
	case "ram":
		if !p.RamOK {
			return nil
		}
	default:
		return 0.0
	}
	return round2(avail)
}

// DebtResourceView 按 v1 的键集输出 resource：五个字段都在（空值也输出），
// v2 的 omitempty 会让老脚本读到的字段「消失」，这里补回。
func DebtResourceView(r core.DebtResource) map[string]any {
	return map[string]any{
		"kind":     debtKind(r.Kind),
		"amountGB": round2(r.AmountGB),
		"backend":  r.Backend,
		"model":    r.Model,
		"port":     r.Port,
		"label":    r.Label,
	}
}

// NormalizeSnapshot 复刻 v1 建令牌时的 `p.get('snapshot') or {}` 语义：
// JSON 里的 falsy 值（null / false / 0 / "" / []）一律落成空快照（nil，兼容视图
// 再统一输出 {}）。不做这一步的话 v2 会把 false/0 原样回吐，与 v1 不同（T82 复审）。
// 非法 JSON 不可能是正常入参（Decode 已校验整包），保守当空。
func NormalizeSnapshot(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil
	}
	switch t := v.(type) {
	case nil:
		return nil
	case bool:
		if !t {
			return nil
		}
	case float64:
		if t == 0 {
			return nil
		}
	case string:
		if t == "" {
			return nil
		}
	case []any:
		if len(t) == 0 {
			return nil
		}
	}
	return raw
}

// DebtSnapshotView 按 v1 语义输出 snapshot：没有快照 / falsy 快照时是 {}
// （不是 null，也不是缺键）。v1 建令牌时是 `p.get('snapshot') or {}`。
func DebtSnapshotView(raw json.RawMessage) any {
	if len(NormalizeSnapshot(raw)) == 0 {
		return map[string]any{}
	}
	return raw
}

// DebtChainView 输出令牌传递链（v1 的 chain 元素形状 {at,who,action}）。
func DebtChainView(chain []core.DebtEvent) []map[string]any {
	out := make([]map[string]any, 0, len(chain))
	for _, e := range chain {
		out = append(out, map[string]any{"at": e.At, "who": e.Who, "action": e.Action})
	}
	return out
}

// v1DebtStaleAfterMin 是 v1 建令牌时 `staleAfterMin` 的默认值（240 分钟）。
const v1DebtStaleAfterMin = 240

// DebtView 把一个令牌按 v1 的原始对象形状输出。
//
// 注意：不含 /api/state 的读时计算字段（repayable/repayHint/freeRealGB）；
// 需要它们用 DebtStatusView。
func DebtView(d core.Debt) map[string]any {
	holderName := d.HolderName
	if holderName == "" {
		holderName = d.Holder
	}
	stale := d.StaleAfterMin
	if stale == 0 {
		stale = v1DebtStaleAfterMin
	}
	out := map[string]any{
		"id":             d.ID,
		"holder":         d.Holder,
		"holderName":     holderName,
		"chain":          DebtChainView(d.Chain),
		"resource":       DebtResourceView(d.Resource),
		"snapshot":       DebtSnapshotView(d.Snapshot),
		"state":          string(d.State),
		"createdAt":      d.CreatedAt,
		"staleAfterMin":  stale,
		"repayRequested": d.RepayRequested,
		"tries":          d.Tries,
	}
	if d.RestoreLeaseID != "" {
		out["restoreLeaseId"] = d.RestoreLeaseID
	}
	return out
}

// DebtCheckView 是 GET /api/debts 的 check[id] 值（v1 键名就是 hint，不是 repayHint）。
func DebtCheckView(st *core.State, d *core.Debt, p core.ProbeResult) map[string]any {
	ok, avail, why := CanRepay(st, d, p)
	return map[string]any{
		"repayable":  ok,
		"hint":       why,
		"freeRealGB": FreeRealVal(d.Resource.Kind, avail, p),
	}
}

// DebtStatusView 是 GET /api/state 的 debts[] 元素：v1 原始形状 + 三个读时计算字段。
func DebtStatusView(st *core.State, d *core.Debt, p core.ProbeResult) map[string]any {
	out := DebtView(*d)
	ok, avail, why := CanRepay(st, d, p)
	out["repayable"] = ok
	out["repayHint"] = why
	out["freeRealGB"] = FreeRealVal(d.Resource.Kind, avail, p)
	return out
}

// DebtViews 输出整个 debts 数组（空时是 [] 而不是 null，与 v1 的列表语义一致）。
func DebtViews(st *core.State, p core.ProbeResult) []map[string]any {
	out := make([]map[string]any, 0, len(st.Debts))
	for i := range st.Debts {
		out = append(out, DebtStatusView(st, &st.Debts[i], p))
	}
	return out
}
