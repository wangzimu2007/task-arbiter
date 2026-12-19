package debts

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// ---------- 令牌（债务）CRUD ----------

func (s *Server) handleDebtCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Holder     string `json:"holder"`
		HolderName string `json:"holderName"`
		Resource   struct {
			Kind     string  `json:"kind"`
			AmountGB float64 `json:"amountGB"`
			Backend  string  `json:"backend"`
			Model    string  `json:"model"`
			Port     int     `json:"port"`
			Label    string  `json:"label"`
		} `json:"resource"`
		// T82：v1 建令牌时会带 snapshot（_debt.ps1 的 New-ArbiterDebt 就传了），
		// 它是后台 executor 自动恢复显存的唯一依据。拆分时漏了解析，导致令牌
		// 落库后 snapshot 永远是空的 → executor 判「没有快照，留给人工」。
		Snapshot      json.RawMessage `json:"snapshot"`
		StaleAfterMin int             `json:"staleAfterMin"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	if req.Resource.Kind == "" {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "resource.kind 必填"))
		return
	}
	if req.Resource.AmountGB < 0 || req.Resource.AmountGB > 1024 {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "amountGB 必须在 0..1024"))
		return
	}
	s.WithState(w, func(st *core.State) (int, map[string]any) {
		holder := req.Holder
		if holder == "" {
			holder = "arbiter"
		}
		// v1：holderName 缺省等于 holder；chain 的 who 用 holderName（没有才用 holder）。
		holderName := req.HolderName
		if holderName == "" {
			holderName = holder
		}
		stale := req.StaleAfterMin
		if stale == 0 {
			stale = 240 // v1: int(p.get('staleAfterMin') or 240)，0 视为缺省；负数 v1 原样保留
		}
		d := core.Debt{
			ID:         "debt-" + core.NewID(8),
			Holder:     holder,
			HolderName: holderName,
			Resource: core.DebtResource{Kind: req.Resource.Kind, AmountGB: req.Resource.AmountGB,
				Backend: req.Resource.Backend, Model: req.Resource.Model,
				Port: req.Resource.Port, Label: req.Resource.Label},
			// snapshot 按 v1 的 `or {}` 语义落库：falsy 值存成空快照，其余原样。
			Snapshot:      apibase.NormalizeSnapshot(req.Snapshot),
			State:         core.DebtOpen,
			CreatedAt:     core.TimeOf(time.Now()),
			StaleAfterMin: stale,
			Chain: []core.DebtEvent{{
				At: core.TimeOf(time.Now()), Who: holderName, Action: "created",
			}},
		}
		st.Debts = append(st.Debts, d)
		// 响应按 v1 的原始 debt 形状输出（含 snapshot/staleAfterMin/空 resource 字段）。
		return http.StatusOK, map[string]any{"ok": true, "debt": apibase.DebtView(d)}
	})
}

func (s *Server) handleDebtDone(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
		OK bool   `json:"ok"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	s.WithState(w, func(st *core.State) (int, map[string]any) {
		for i := range st.Debts {
			if st.Debts[i].ID != req.ID {
				continue
			}
			action := "restored"
			if !req.OK {
				action = "restore_failed"
			}
			st.Debts[i].Chain = append(st.Debts[i].Chain,
				core.DebtEvent{At: core.TimeOf(time.Now()), Who: st.Debts[i].Holder, Action: action})
			// 还完了要把还原租约一起释放，否则会白占 5 分钟 gpu 槽；
			// 释放前核对租约确实属于本债务（R3-V8 §2.1），不能按 ID 误删普通任务租约/别的债务租约。
			if lr := st.Debts[i].RestoreLeaseID; lr != "" {
				for j := range st.Leases {
					if st.Leases[j].ID != lr {
						continue
					}
					if !leaseOwnedByDebt(st, &st.Debts[i], &st.Leases[j]) {
						return http.StatusConflict, map[string]any{
							"error":  "debt_lease_mismatch",
							"detail": "归还租约归属不一致（租约不属于本债务或指向普通任务租约），拒绝释放/删除；请人工核查",
						}
					}
					st.Leases = append(st.Leases[:j], st.Leases[j+1:]...)
					break
				}
			}
			st.Debts = append(st.Debts[:i], st.Debts[i+1:]...)
			return http.StatusOK, map[string]any{"ok": true, "deleted": req.ID}
		}
		return http.StatusNotFound, errBody("not_found", "没有这个令牌")
	})
}

func (s *Server) handleDebtDelete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	s.WithState(w, func(st *core.State) (int, map[string]any) {
		for i := range st.Debts {
			if st.Debts[i].ID != req.ID {
				continue
			}
			// R3-V8 / C1 R3-V7 §2.2：归还进行中或还原租约仍未到期时禁止人工清除债务，
			// 否则只删债务会留下真实孤儿租约（恢复/候选核验会拒绝孤儿；不靠跳过检查解决）。
			d := &st.Debts[i]
			if d.State == core.DebtRepaying || (d.RestoreLeaseID != "" && leaseByID(st, d.RestoreLeaseID) != nil) {
				return http.StatusConflict, map[string]any{
					"error":  "debt_repaying",
					"detail": "归还进行中或还原租约尚未到期，不能清除债务；请完成归还或等待还原租约到期后再清除",
				}
			}
			st.Debts = append(st.Debts[:i], st.Debts[i+1:]...)
			return http.StatusOK, map[string]any{"ok": true, "deleted": req.ID}
		}
		return http.StatusNotFound, errBody("not_found", "没有这个令牌")
	})
}
