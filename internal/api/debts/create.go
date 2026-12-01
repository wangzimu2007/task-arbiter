package debts

import (
	"net/http"
	"time"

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
		StaleAfterMin int `json:"staleAfterMin"`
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
		d := core.Debt{
			ID:         "debt-" + core.NewID(8),
			Holder:     holder,
			HolderName: req.HolderName,
			Resource: core.DebtResource{Kind: req.Resource.Kind, AmountGB: req.Resource.AmountGB,
				Backend: req.Resource.Backend, Model: req.Resource.Model,
				Port: req.Resource.Port, Label: req.Resource.Label},
			State:     core.DebtOpen,
			CreatedAt: core.TimeOf(time.Now()),
			Chain: []core.DebtEvent{{
				At: core.TimeOf(time.Now()), Who: holder, Action: "created",
			}},
		}
		st.Debts = append(st.Debts, d)
		return http.StatusOK, map[string]any{"ok": true, "debt": d}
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
