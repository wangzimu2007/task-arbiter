package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// 签到窗口的「当前窗口判定 / 标记完成」已搬到 internal/apibase/signin.go：
// 任务准入（internal/api/tasks）、签到动作、/api/state 快照三处共用同一份实现。
// 本文件只剩下签到域自己的处理器。

func signinDoneToday(st *core.State, now time.Time) []core.SigninLogEntry {
	today := now.Format("2006-01-02")
	out := []core.SigninLogEntry{}
	for _, e := range st.SigninLog {
		if e.Date == today {
			out = append(out, e)
		}
	}
	return out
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

var _ = strings.TrimSpace
