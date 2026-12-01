package calendar

import (
	"net/http"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// ---------- 日历（课表块） ----------

func (s *Server) handleCalendar(w http.ResponseWriter, r *http.Request) {
	var req BlockReq
	if !s.Decode(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Title) == "" || !ValidDays(req.Days) {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "title 必填，days 必须是 1..7"))
		return
	}
	if !CheckClock(req.Start, false) || !CheckClock(req.End, false) {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "时间必须是 HH:MM（calendar 不允许 24:00）"))
		return
	}
	for _, v := range []*int{req.BufferBefore, req.BufferAfter} {
		if v != nil && (*v < 0 || *v > 240) {
			writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "缓冲必须在 0..240 分钟"))
			return
		}
	}
	color, ok := NormHexColor(req.Color)
	if !ok {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "color 必须是 #rrggbb 或留空"))
		return
	}

	s.WithState(w, func(st *core.State) (int, map[string]any) {
		id := req.ID
		if id == "" {
			id = "cal-" + core.NewID(8)
		}
		// v1 的 add_calendar：不传 buffer 时用 settings 默认值（默认 10/30 分钟），
		// 不是 0。差这点会让课表实际生效区间短 40 分钟，正好把 12:00-12:30 判成非课表。
		before := defaultBuffer(st.Settings.DefaultBufferBefore, 10)
		after := defaultBuffer(st.Settings.DefaultBufferAfter, 30)
		if req.BufferBefore != nil {
			before = *req.BufferBefore
		}
		if req.BufferAfter != nil {
			after = *req.BufferAfter
		}
		blk := core.Block{
			ID: id, Days: req.Days, Start: req.Start, End: req.End,
			Policy: core.PolicyFree, Weeks: req.Weeks,
			Label: req.Title, BufferBefore: before, BufferAfter: after,
			Source: "manual", Color: color,
		}
		replaced := false
		for i := range st.Timetable.Blocks {
			if st.Timetable.Blocks[i].ID == id {
				st.Timetable.Blocks[i] = blk
				replaced = true
			}
		}
		if !replaced {
			// 课表块必须排在保留段之前（PolicyAt 先定义者优先）
			at := 0
			for i, b := range st.Timetable.Blocks {
				if b.Policy == core.PolicyBusy {
					at = i
					break
				}
				at = i + 1
			}
			st.Timetable.Blocks = append(st.Timetable.Blocks[:at],
				append([]core.Block{blk}, st.Timetable.Blocks[at:]...)...)
		}
		if err := s.Store.Save(st); err != nil {
			return http.StatusInternalServerError, errBody("internal_error", err.Error())
		}
		// v1 的响应是 event 对象，字段名是 title（不是 label）；这里按 v1 形状回
		ev := map[string]any{
			"id": blk.ID, "title": blk.Label, "days": blk.Days,
			"start": blk.Start, "end": blk.End,
			"weeks": blk.Weeks, "bufferBefore": blk.BufferBefore, "bufferAfter": blk.BufferAfter,
			"type": "away", "allowAutomation": true,
		}
		if blk.Color != "" {
			ev["color"] = blk.Color
		}
		return http.StatusOK, map[string]any{"ok": true, "event": ev}
	})
}

func (s *Server) handleCalendarDelete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	s.WithState(w, func(st *core.State) (int, map[string]any) {
		for i, b := range st.Timetable.Blocks {
			if b.ID == req.ID {
				st.Timetable.Blocks = append(st.Timetable.Blocks[:i], st.Timetable.Blocks[i+1:]...)
				if err := s.Store.Save(st); err != nil {
					return http.StatusInternalServerError, errBody("internal_error", err.Error())
				}
				return http.StatusOK, map[string]any{"ok": true, "deleted": req.ID}
			}
		}
		return http.StatusNotFound, errBody("not_found", "没有这个课表块")
	})
}

// ---------- 保留段 ----------

func (s *Server) handleReserved(w http.ResponseWriter, r *http.Request) {
	var req BlockReq
	if !s.Decode(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Title) == "" || !ValidDays(req.Days) {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "title 必填，days 必须是 1..7"))
		return
	}
	if !CheckClock(req.Start, true) || !CheckClock(req.End, true) {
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
			id = "resv-" + core.NewID(8)
		}
		w := core.Window{ID: id, Title: req.Title, Days: req.Days,
			Start: req.Start, End: req.End, Enabled: enabled}
		replaced := false
		for i := range st.Reserved {
			if st.Reserved[i].ID == id {
				st.Reserved[i] = w
				replaced = true
			}
		}
		if !replaced {
			st.Reserved = append(st.Reserved, w)
		}
		// 同步到时间块（busy 永远排后面）
		blk := core.Block{ID: id, Days: req.Days, Start: req.Start, End: req.End,
			Policy: core.PolicyBusy, Label: req.Title, Source: "manual"}
		found := false
		for i := range st.Timetable.Blocks {
			if st.Timetable.Blocks[i].ID == id {
				found = true
				if enabled {
					st.Timetable.Blocks[i] = blk
				} else {
					st.Timetable.Blocks = append(st.Timetable.Blocks[:i], st.Timetable.Blocks[i+1:]...)
				}
				break
			}
		}
		if !found && enabled {
			st.Timetable.Blocks = append(st.Timetable.Blocks, blk)
		}
		if err := s.Store.Save(st); err != nil {
			return http.StatusInternalServerError, errBody("internal_error", err.Error())
		}
		return http.StatusOK, map[string]any{"ok": true, "event": w}
	})
}

func (s *Server) handleReservedDelete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	s.WithState(w, func(st *core.State) (int, map[string]any) {
		idx := -1
		for i := range st.Reserved {
			if st.Reserved[i].ID == req.ID {
				idx = i
				break
			}
		}
		if idx < 0 {
			return http.StatusNotFound, errBody("not_found", "没有这个保留段")
		}
		st.Reserved = append(st.Reserved[:idx], st.Reserved[idx+1:]...)
		for i, b := range st.Timetable.Blocks {
			if b.ID == req.ID {
				st.Timetable.Blocks = append(st.Timetable.Blocks[:i], st.Timetable.Blocks[i+1:]...)
				break
			}
		}
		if err := s.Store.Save(st); err != nil {
			return http.StatusInternalServerError, errBody("internal_error", err.Error())
		}
		return http.StatusOK, map[string]any{"ok": true, "deleted": req.ID}
	})
}
