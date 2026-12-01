package admin

import (
	"net/http"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/api/calendar"
	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// ---------- 签到窗口 ----------

func (s *Server) handleSignin(w http.ResponseWriter, r *http.Request) {
	var req calendar.BlockReq
	if !s.Decode(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Title) == "" || !calendar.ValidDays(req.Days) {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "title 必填，days 必须是 1..7"))
		return
	}
	if !calendar.CheckClock(req.Start, true) || !calendar.CheckClock(req.End, true) {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "时间必须是 HH:MM"))
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	s.WithState(w, func(st *core.State) (int, map[string]any) {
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
	if !s.Decode(w, r, &req) {
		return
	}
	s.WithState(w, func(st *core.State) (int, map[string]any) {
		for i := range st.SigninWindows {
			if st.SigninWindows[i].ID == req.ID {
				st.SigninWindows = append(st.SigninWindows[:i], st.SigninWindows[i+1:]...)
				return http.StatusOK, map[string]any{"ok": true, "deleted": req.ID}
			}
		}
		return http.StatusNotFound, errBody("not_found", "没有这个签到窗口")
	})
}

func (s *Server) handleSigninDone(w http.ResponseWriter, r *http.Request) {
	var req struct {
		WindowID string `json:"windowId"`
		OK       *bool  `json:"ok"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	s.WithState(w, func(st *core.State) (int, map[string]any) {
		ok := true
		if req.OK != nil {
			ok = *req.OK
		}
		now := s.CurTime()
		entry := apibase.MarkSigninDone(st, req.WindowID, ok, now)
		if entry == nil {
			return http.StatusConflict, errBody("no_window", "当前没有可标记的签到窗口")
		}
		return http.StatusOK, map[string]any{"ok": true, "entry": entry}
	})
}

func (s *Server) handleSigninReset(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Date     string `json:"date"`
		WindowID string `json:"windowId"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	s.WithState(w, func(st *core.State) (int, map[string]any) {
		now := s.CurTime()
		date := req.Date
		if date == "" {
			date = now.Format("2006-01-02")
		}
		kept := st.SigninLog[:0]
		removed := 0
		for _, e := range st.SigninLog {
			match := e.Date == date && (req.WindowID == "" || e.WindowID == req.WindowID)
			if match {
				removed++
				continue
			}
			kept = append(kept, e)
		}
		st.SigninLog = kept
		return http.StatusOK, map[string]any{"ok": true, "removed": removed}
	})
}
