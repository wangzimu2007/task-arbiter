package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// ---------- 校验 ----------

func validDays(days []int) bool {
	if len(days) == 0 {
		return false
	}
	for _, d := range days {
		if d < 1 || d > 7 {
			return false
		}
	}
	return true
}

// checkClock 校验 HH:MM；allow24 决定 24:00 是否合法（v1 里只有 reserved 允许）。
func checkClock(s string, allow24 bool) bool {
	s = strings.TrimSpace(s)
	if s == "24:00" {
		return allow24
	}
	_, err := core.ParseClock(s)
	return err == nil
}

// ---------- 日历（课表块） ----------

// normHexColor 校验桌面课表的自定义配色：允许空（自动配色），否则必须是 #rrggbb。
// 只做防注入的最小校验：前端想用哪个颜色都行，但绝不让它变成任意 CSS 值。
func normHexColor(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", true
	}
	if len(s) != 7 || s[0] != '#' {
		return "", false
	}
	body := strings.ToLower(s[1:])
	for i := 0; i < len(body); i++ {
		c := body[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return "", false
		}
	}
	return "#" + body, true
}

type blockReq struct {
	ID    string       `json:"id"`
	Title string       `json:"title"`
	Days  []int        `json:"days"`
	Start string       `json:"start"`
	End   string       `json:"end"`
	Weeks core.WeekSet `json:"weeks"`
	// 指针：区分"没传"（用 settings 默认）和"显式 0"（真的不要缓冲）
	BufferBefore *int           `json:"bufferBefore"`
	BufferAfter  *int           `json:"bufferAfter"`
	Enabled      *bool          `json:"enabled"`
	Extra        map[string]any `json:"-"`
	// Color：桌面课表的自定义底色，"#rrggbb" 或空（空=按课程名自动配色）。
	// 只影响显示，不参与调度；v1 没有这个字段，属于"只增不改"。
	Color string `json:"color"`
}

func (s *Server) handleCalendar(w http.ResponseWriter, r *http.Request) {
	var req blockReq
	if !s.decode(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Title) == "" || !validDays(req.Days) {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "title 必填，days 必须是 1..7"))
		return
	}
	if !checkClock(req.Start, false) || !checkClock(req.End, false) {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "时间必须是 HH:MM（calendar 不允许 24:00）"))
		return
	}
	for _, v := range []*int{req.BufferBefore, req.BufferAfter} {
		if v != nil && (*v < 0 || *v > 240) {
			writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "缓冲必须在 0..240 分钟"))
			return
		}
	}
	color, ok := normHexColor(req.Color)
	if !ok {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "color 必须是 #rrggbb 或留空"))
		return
	}

	s.withState(w, func(st *core.State) (int, map[string]any) {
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
	if !s.decode(w, r, &req) {
		return
	}
	s.withState(w, func(st *core.State) (int, map[string]any) {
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
	if !s.decode(w, r, &req) {
		return
	}
	s.withState(w, func(st *core.State) (int, map[string]any) {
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

// ---------- 让路查询 ----------

func (s *Server) handleYield(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, errBody("method_not_allowed", "只支持 GET"))
		return
	}
	taskID := r.URL.Query().Get("taskId")
	s.mu.Lock()
	defer s.mu.Unlock()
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
	if !s.decode(w, r, &req) {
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
	s.withState(w, func(st *core.State) (int, map[string]any) {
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

// defaultBuffer 取"设置里的默认缓冲"，设置没配时用 v1 的出厂默认。
func defaultBuffer(v, fallback int) int {
	if v <= 0 {
		return fallback
	}
	return v
}
