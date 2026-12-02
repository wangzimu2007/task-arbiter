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
			// 还完了要把还原租约一起释放，否则会白占 5 分钟 gpu 槽
			if lr := st.Debts[i].RestoreLeaseID; lr != "" {
				kept := st.Leases[:0]
				for _, l := range st.Leases {
					if l.ID != lr {
						kept = append(kept, l)
					}
				}
				st.Leases = kept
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
			if st.Debts[i].ID == req.ID {
				st.Debts = append(st.Debts[:i], st.Debts[i+1:]...)
				return http.StatusOK, map[string]any{"ok": true, "deleted": req.ID}
			}
		}
		return http.StatusNotFound, errBody("not_found", "没有这个令牌")
	})
}
