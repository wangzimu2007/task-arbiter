package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// ---------- 保护名单 ----------

type protectedReq struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Match   string `json:"match"`
	Kind    string `json:"kind"`
	Reason  string `json:"reason"`
	Enabled *bool  `json:"enabled"`
}

func (s *Server) handleProtected(w http.ResponseWriter, r *http.Request) {
	var req protectedReq
	if !s.decode(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Name) == "" || strings.TrimSpace(req.Match) == "" {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "name 和 match 必填"))
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	if req.Kind == "" {
		req.Kind = "process"
	}
	s.withState(w, func(st *core.State) (int, map[string]any) {
		id := req.ID
		if id == "" {
			id = "prot-" + core.NewID(6)
		}
		p := core.Protected{ID: id, Name: req.Name, Match: req.Match,
			Kind: req.Kind, Reason: req.Reason, Enabled: enabled}
		for i := range st.Protected {
			if st.Protected[i].ID == id {
				st.Protected[i] = p
				return http.StatusOK, map[string]any{"ok": true, "entry": p}
			}
		}
		st.Protected = append(st.Protected, p)
		return http.StatusOK, map[string]any{"ok": true, "entry": p}
	})
}

func (s *Server) handleProtectedDelete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if !s.decode(w, r, &req) {
		return
	}
	s.withState(w, func(st *core.State) (int, map[string]any) {
		for i := range st.Protected {
			if st.Protected[i].ID == req.ID {
				st.Protected = append(st.Protected[:i], st.Protected[i+1:]...)
				return http.StatusOK, map[string]any{"ok": true, "deleted": req.ID}
			}
		}
		return http.StatusNotFound, errBody("not_found", "没有这一条")
	})
}

// handleProtectedDefaults 恢复内置三项（RustDesk / ToDesk / Tailscale）。
func (s *Server) handleProtectedDefaults(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, errBody("method_not_allowed", "只支持 POST"))
		return
	}
	s.withState(w, func(st *core.State) (int, map[string]any) {
		defaults := []core.Protected{
			{ID: "prot-rustdesk", Name: "RustDesk", Match: "rustdesk", Kind: "both", Enabled: true,
				Reason: "远程控制，关掉会断连"},
			{ID: "prot-todesk", Name: "ToDesk", Match: "todesk", Kind: "both", Enabled: true,
				Reason: "远程控制，关掉会断连"},
			{ID: "prot-tailscale", Name: "Tailscale", Match: "tailscale", Kind: "both", Enabled: true,
				Reason: "组网，关掉会掉线"},
		}
		for _, d := range defaults {
			found := false
			for i := range st.Protected {
				if st.Protected[i].ID == d.ID || strings.EqualFold(st.Protected[i].Match, d.Match) {
					found = true
					break
				}
			}
			if !found {
				st.Protected = append(st.Protected, d)
			}
		}
		return http.StatusOK, map[string]any{"ok": true, "protected": st.Protected}
	})
}

// ---------- 签到窗口 ----------

func (s *Server) handleSignin(w http.ResponseWriter, r *http.Request) {
	var req blockReq
	if !s.decode(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Title) == "" || !validDays(req.Days) {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "title 必填，days 必须是 1..7"))
		return
	}
	if !checkClock(req.Start, true) || !checkClock(req.End, true) {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "时间必须是 HH:MM"))
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	s.withState(w, func(st *core.State) (int, map[string]any) {
		id := req.ID
		if id == "" {
			id = "signin-" + core.NewID(6)
		}
		win := core.Window{ID: id, Title: req.Title, Days: req.Days,
			Start: req.Start, End: req.End, Enabled: enabled}
		for i := range st.SigninWindows {
			if st.SigninWindows[i].ID == id {
				st.SigninWindows[i] = win
				return http.StatusOK, map[string]any{"ok": true, "window": win}
			}
		}
		st.SigninWindows = append(st.SigninWindows, win)
		return http.StatusOK, map[string]any{"ok": true, "window": win}
	})
}

func (s *Server) handleSigninDelete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if !s.decode(w, r, &req) {
		return
	}
	s.withState(w, func(st *core.State) (int, map[string]any) {
		for i := range st.SigninWindows {
			if st.SigninWindows[i].ID == req.ID {
				st.SigninWindows = append(st.SigninWindows[:i], st.SigninWindows[i+1:]...)
				return http.StatusOK, map[string]any{"ok": true, "deleted": req.ID}
			}
		}
		return http.StatusNotFound, errBody("not_found", "没有这个签到窗口")
	})
}

// ---------- 令牌 ----------

type debtReq struct {
	Holder      string  `json:"holder"`
	HolderName  string  `json:"holderName"`
	Kind        string  `json:"kind"`
	AmountGB    float64 `json:"amountGB"`
	Backend     string  `json:"backend"`
	Model       string  `json:"model"`
	Port        int     `json:"port"`
	Label       string  `json:"label"`
	StaleMin    int     `json:"staleAfterMin"`
	ResourceKnd string  `json:"-"`
}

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
	if !s.decode(w, r, &req) {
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
	s.withState(w, func(st *core.State) (int, map[string]any) {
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
	if !s.decode(w, r, &req) {
		return
	}
	s.withState(w, func(st *core.State) (int, map[string]any) {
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
	if !s.decode(w, r, &req) {
		return
	}
	s.withState(w, func(st *core.State) (int, map[string]any) {
		for i := range st.Debts {
			if st.Debts[i].ID == req.ID {
				st.Debts = append(st.Debts[:i], st.Debts[i+1:]...)
				return http.StatusOK, map[string]any{"ok": true, "deleted": req.ID}
			}
		}
		return http.StatusNotFound, errBody("not_found", "没有这个令牌")
	})
}

// ---------- 空闲槽位 ----------

func (s *Server) handleFreeSlots(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, errBody("method_not_allowed", "只支持 GET"))
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.Store.Load()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errBody("state_corrupted", err.Error()))
		return
	}
	usage := core.Usage(st.Leases)
	slots := map[string]any{}
	for name, res := range st.Resources {
		slots[name] = map[string]any{
			"capacity": res.Capacity,
			"used":     usage[name],
			"free":     max0(res.Capacity - usage[name]),
		}
	}
	// v1 这个接口返回 {mode, awayWindows}；awayWindows 覆盖今天起 8 天（v1 就是这么算的）
	now := s.now()
	away := []map[string]any{}
	for offset := 0; offset < 8; offset++ {
		day := now.AddDate(0, 0, offset)
		for _, b := range st.Timetable.Blocks {
			if b.Policy != core.PolicyFree || !b.ActiveOnDay(&st.Timetable, day) {
				continue
			}
			start, end, ok := b.SpanOn(day)
			if !ok {
				continue
			}
			away = append(away, map[string]any{
				"id": b.ID, "title": b.Label, "start": core.TimeOf(start), "end": core.TimeOf(end),
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"mode":        string(st.Timetable.ModeAt(now)),
		"awayWindows": away,
		"slots":       slots,
	})
}

func max0(n int) int {
	if n < 0 {
		return 0
	}
	return n
}
