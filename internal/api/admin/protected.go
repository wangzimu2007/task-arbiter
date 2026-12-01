package admin

import (
	"net/http"
	"strings"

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
	if !s.Decode(w, r, &req) {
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
	s.WithState(w, func(st *core.State) (int, map[string]any) {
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
	if !s.Decode(w, r, &req) {
		return
	}
	s.WithState(w, func(st *core.State) (int, map[string]any) {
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
	s.WithState(w, func(st *core.State) (int, map[string]any) {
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
