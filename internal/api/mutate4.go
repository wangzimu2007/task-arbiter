package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// doneSet 返回"已完成"的 (date|windowId) 集合。
func doneSet(st *core.State) map[string]bool {
	set := map[string]bool{}
	for _, e := range st.SigninLog {
		if e.OK {
			set[e.Date+"|"+e.WindowID] = true
		}
	}
	return set
}

// markSigninDone 标记某窗口今天完成（v1 语义：之后该窗口不再拦别人）。
func markSigninDone(st *core.State, windowID string, ok bool, now time.Time) *core.SigninLogEntry {
	var target *core.Window
	if windowID != "" {
		for i := range st.SigninWindows {
			if st.SigninWindows[i].ID == windowID {
				target = &st.SigninWindows[i]
				break
			}
		}
		if target == nil {
			// 允许写一个不在窗口表里的 id（兼容手工调用）
			target = &core.Window{ID: windowID, Title: "签到"}
		}
	} else {
		target = currentSignin(st, now)
		if target == nil {
			// 窗口刚结束 30 分钟内的也算（签到常在窗口尾部完成）
			var best *core.Window
			var bestEnd time.Time
			for i := range st.SigninWindows {
				w := &st.SigninWindows[i]
				if !w.Enabled {
					continue
				}
				end, err := core.ParseClock(w.End)
				if err != nil {
					continue
				}
				endT := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).
					Add(time.Duration(end) * time.Minute)
				if endT.After(now) || now.Sub(endT) > 30*time.Minute {
					continue
				}
				if best == nil || endT.After(bestEnd) {
					best, bestEnd = w, endT
				}
			}
			target = best
		}
	}
	if target == nil {
		return nil
	}
	entry := core.SigninLogEntry{
		Date:     now.Format("2006-01-02"),
		WindowID: target.ID,
		Title:    target.Title,
		DoneAt:   core.TimeOf(now),
		OK:       ok,
	}
	kept := st.SigninLog[:0]
	for _, e := range st.SigninLog {
		if e.Date == entry.Date && e.WindowID == entry.WindowID {
			continue
		}
		kept = append(kept, e)
	}
	st.SigninLog = append(kept, entry)
	return &entry
}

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
		entry := markSigninDone(st, req.WindowID, ok, now)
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
