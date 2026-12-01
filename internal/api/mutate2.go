package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// 本文件原先还放着课表（calendar）与保留段（reserved）的处理器、请求体与校验，
// 已整体迁到 internal/api/calendar 子包（见该包 Register）。剩下的是不属于课表域、
// 仍留在领域根包的两条：让路查询与设置。

// ---------- 让路查询 ----------

func (s *Server) handleYield(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, errBody("method_not_allowed", "只支持 GET"))
		return
	}
	taskID := r.URL.Query().Get("taskId")
	s.Lock()
	defer s.Unlock()
	st, err := s.Store.Load()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errBody("state_corrupted", err.Error()))
		return
	}
	l := core.HolderLease(st.Leases, taskID)
	if l == nil {
		writeJSON(w, http.StatusOK, map[string]any{"yield": false})
		return
	}
	if l.YieldRequested == nil {
		writeJSON(w, http.StatusOK, map[string]any{"yield": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"yield": true, "request": l.YieldRequested})
}

// ---------- 设置 ----------

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TermStart           *string `json:"termStart"`
		DefaultBufferBefore *int    `json:"defaultBufferBefore"`
		DefaultBufferAfter  *int    `json:"defaultBufferAfter"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	if req.TermStart != nil {
		if _, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(*req.TermStart), time.Local); err != nil {
			writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "termStart 必须是 YYYY-MM-DD"))
			return
		}
	}
	if req.DefaultBufferBefore != nil && (*req.DefaultBufferBefore < 0 || *req.DefaultBufferBefore > 240) {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "defaultBufferBefore 必须在 0..240"))
		return
	}
	if req.DefaultBufferAfter != nil && (*req.DefaultBufferAfter < 0 || *req.DefaultBufferAfter > 240) {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "defaultBufferAfter 必须在 0..240"))
		return
	}
	s.WithState(w, func(st *core.State) (int, map[string]any) {
		if req.TermStart != nil {
			st.Settings.TermStart = strings.TrimSpace(*req.TermStart)
			st.Timetable.TermStart = st.Settings.TermStart
		}
		if req.DefaultBufferBefore != nil {
			st.Settings.DefaultBufferBefore = *req.DefaultBufferBefore
		}
		if req.DefaultBufferAfter != nil {
			st.Settings.DefaultBufferAfter = *req.DefaultBufferAfter
		}
		if err := s.Store.Save(st); err != nil {
			return http.StatusInternalServerError, errBody("internal_error", err.Error())
		}
		return http.StatusOK, map[string]any{"ok": true, "settings": st.Settings}
	})
}
