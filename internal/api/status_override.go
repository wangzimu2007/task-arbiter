package api

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// 一次性状态覆盖：用户选择任意日期/起止时间，临时把该段设为 free/reserved。
// 存储为 timetable 里的高优先级 Block（不新增 schema，不改课表本身）；
// 跨日拆成每天一个块，删除时按 base id 前缀清理。
const (
	statusOverridePrefix   = "ovr-"
	statusOverridePriority = 90
)

type statusOverrideReq struct {
	Title   string `json:"title"`
	Date    string `json:"date"`
	EndDate string `json:"endDate"`
	Start   string `json:"start"`
	End     string `json:"end"`
	Status  string `json:"status"` // free|reserved
}

type statusOverrideView struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Status  string `json:"status"`
	StartAt string `json:"startAt"`
	EndAt   string `json:"endAt"`
}

// statusOverrideLocation 返回临时覆盖使用的排期时区；默认 Asia/Shanghai。
func statusOverrideLocation(s *Server) *time.Location {
	if s != nil && s.Store != nil {
		if st, err := s.Store.Load(); err == nil && st != nil {
			if tz := strings.TrimSpace(st.Settings.Timezone); tz != "" {
				if loc, err := time.LoadLocation(tz); err == nil {
					return loc
				}
			}
		}
	}
	return time.FixedZone("Asia/Shanghai", 8*3600)
}

func parseClockAllow24(s string) (int, bool) {
	s = strings.TrimSpace(s)
	if s == "24:00" {
		return 24 * 60, true
	}
	t, err := time.Parse("15:04", s)
	if err != nil {
		return 0, false
	}
	return t.Hour()*60 + t.Minute(), true
}

func clockText(mins int) string {
	if mins >= 24*60 {
		return "24:00"
	}
	return fmt.Sprintf("%02d:%02d", mins/60, mins%60)
}

func (s *Server) handleStatusOverrides(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.listStatusOverrides(w, r)
	case http.MethodPost:
		s.createStatusOverride(w, r)
	default:
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 GET/POST"))
	}
}

func (s *Server) listStatusOverrides(w http.ResponseWriter, _ *http.Request) {
	s.Lock()
	defer s.Unlock()
	st, err := s.Store.Load()
	if err != nil {
		apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("state_corrupted", err.Error()))
		return
	}
	items := []statusOverrideView{}
	now := s.CurTime()
	seen := map[string]bool{}
	for i := range st.Timetable.Blocks {
		b := &st.Timetable.Blocks[i]
		if !strings.HasPrefix(b.ID, statusOverridePrefix) {
			continue
		}
		base := b.ID
		if idx := strings.Index(base, "__"); idx >= 0 {
			base = base[:idx]
		}
		if seen[base] {
			continue
		}
		// 用该 base 的所有块计算最小起/最大止；过期项不再返回。
		startAt, endAt := time.Time{}, time.Time{}
		for j := range st.Timetable.Blocks {
			part := &st.Timetable.Blocks[j]
			if part.ID != base && !strings.HasPrefix(part.ID, base+"__") {
				continue
			}
			d, err := time.ParseInLocation("2006-01-02", part.Date, statusOverrideLocation(s))
			if err != nil {
				continue
			}
			smin, ok1 := parseClockAllow24(part.Start)
			emin, ok2 := parseClockAllow24(part.End)
			if !ok1 || !ok2 || emin <= smin {
				continue
			}
			stAt := d.Add(time.Duration(smin) * time.Minute)
			enAt := d.Add(time.Duration(emin) * time.Minute)
			if startAt.IsZero() || stAt.Before(startAt) {
				startAt = stAt
			}
			if endAt.IsZero() || enAt.After(endAt) {
				endAt = enAt
			}
		}
		if startAt.IsZero() || !endAt.After(now) {
			continue
		}
		status := "free"
		if b.Policy == core.PolicyBusy {
			status = "reserved"
		}
		title := b.Label
		if title == "" {
			title = "临时" + status
		}
		items = append(items, statusOverrideView{
			ID: base, Title: title, Status: status,
			StartAt: startAt.Format(time.RFC3339), EndAt: endAt.Format(time.RFC3339),
		})
		seen[base] = true
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "overrides": items})
}

func (s *Server) createStatusOverride(w http.ResponseWriter, r *http.Request) {
	var req statusOverrideReq
	if !s.Decode(w, r, &req) {
		return
	}
	req.Title = strings.TrimSpace(req.Title)
	req.Date = strings.TrimSpace(req.Date)
	req.EndDate = strings.TrimSpace(req.EndDate)
	req.Start = strings.TrimSpace(req.Start)
	req.End = strings.TrimSpace(req.End)
	req.Status = strings.ToLower(strings.TrimSpace(req.Status))
	if req.Title == "" {
		req.Title = "临时可用"
	}
	if req.Status != "free" && req.Status != "reserved" {
		apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "status 只能是 free/reserved"))
		return
	}
	startDate, err := time.ParseInLocation("2006-01-02", req.Date, statusOverrideLocation(s))
	if err != nil {
		apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "date 必须是 YYYY-MM-DD"))
		return
	}
	smin, ok1 := parseClockAllow24(req.Start)
	emin, ok2 := parseClockAllow24(req.End)
	if !ok1 || !ok2 || smin >= 24*60 || emin > 24*60 {
		apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "start/end 必须是 HH:MM"))
		return
	}
	endDate := startDate
	if req.EndDate != "" {
		endDate, err = time.ParseInLocation("2006-01-02", req.EndDate, statusOverrideLocation(s))
		if err != nil {
			apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "endDate 必须是 YYYY-MM-DD"))
			return
		}
	} else if emin <= smin {
		endDate = startDate.AddDate(0, 0, 1)
	}
	if endDate.Before(startDate) {
		apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "endDate 不能早于 date"))
		return
	}
	startAt := startDate.Add(time.Duration(smin) * time.Minute)
	endAt := endDate.Add(time.Duration(emin) * time.Minute)
	if !endAt.After(startAt) {
		apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "结束时间必须晚于开始时间"))
		return
	}
	if endAt.Sub(startAt) > 31*24*time.Hour {
		apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "临时覆盖最长 31 天"))
		return
	}
	policy := core.PolicyFree
	if req.Status == "reserved" {
		policy = core.PolicyBusy
	}
	baseID := statusOverridePrefix + core.NewID(8)
	blocks := make([]core.Block, 0, 3)
	idx := 0
	for day := startDate; !day.After(endDate); day = day.AddDate(0, 0, 1) {
		dayStart := day
		dayEnd := day.AddDate(0, 0, 1)
		segStart := startAt
		if dayStart.After(segStart) {
			segStart = dayStart
		}
		segEnd := endAt
		if dayEnd.Before(segEnd) {
			segEnd = dayEnd
		}
		if !segEnd.After(segStart) {
			continue
		}
		startMin := int(segStart.Sub(dayStart) / time.Minute)
		endMin := int(segEnd.Sub(dayStart) / time.Minute)
		blocks = append(blocks, core.Block{
			ID: fmt.Sprintf("%s__%d", baseID, idx), Date: day.Format("2006-01-02"),
			Start: clockText(startMin), End: clockText(endMin),
			Policy: policy, Label: req.Title, Source: "manual", Priority: statusOverridePriority,
		})
		idx++
	}
	if len(blocks) == 0 {
		apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "时间窗口为空"))
		return
	}
	var out []core.Block
	err = s.Store.Update(func(st *core.State) error {
		st.Timetable.Blocks = append(st.Timetable.Blocks, blocks...)
		out = blocks
		return nil
	})
	if err != nil {
		if errors.Is(err, store.ErrWritesFrozen) {
			body := apibase.ErrBody("write_frozen", "写已冻结（恢复流程/双失败后停写保全副本），需人工恢复；请查看 /api/health 或 docs/R3-V5-RECOVERY.md")
			body["writesFrozen"] = true
			body["restartProtected"] = s.Store.RestartProtected()
			apibase.WriteJSON(w, http.StatusServiceUnavailable, body)
			return
		}
		apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("internal_error", err.Error()))
		return
	}
	_ = s.Store.AppendEvent("status_override_created", "api", baseID+" "+req.Status+" "+startAt.Format(time.RFC3339)+"~"+endAt.Format(time.RFC3339), s.CurTime().Format("2006-01-02T15:04:05"))
	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"ok": true,
		"override": statusOverrideView{
			ID: baseID, Title: req.Title, Status: req.Status,
			StartAt: startAt.Format(time.RFC3339), EndAt: endAt.Format(time.RFC3339),
		},
		"blocks": out,
	})
}

func (s *Server) handleStatusOverrideDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodDelete {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 POST/DELETE"))
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	id := strings.TrimSpace(req.ID)
	if !strings.HasPrefix(id, statusOverridePrefix) {
		apibase.WriteJSON(w, http.StatusBadRequest, apibase.ErrBody("invalid_param", "id 不是临时覆盖"))
		return
	}
	removed := 0
	err := s.Store.Update(func(st *core.State) error {
		next := st.Timetable.Blocks[:0]
		for _, b := range st.Timetable.Blocks {
			if b.ID == id || strings.HasPrefix(b.ID, id+"__") {
				removed++
				continue
			}
			next = append(next, b)
		}
		st.Timetable.Blocks = next
		return nil
	})
	if err != nil {
		// R3-V6 C29：直连 Store 写入口的冻结错误明确映射 503 write_frozen。
		if errors.Is(err, store.ErrWritesFrozen) {
			body := apibase.ErrBody("write_frozen", "写已冻结（恢复流程/双失败后停写保全副本），需人工恢复；请查看 /api/health 或 docs/R3-V5-RECOVERY.md")
			body["writesFrozen"] = true
			body["restartProtected"] = s.Store.RestartProtected()
			apibase.WriteJSON(w, http.StatusServiceUnavailable, body)
			return
		}
		apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("internal_error", err.Error()))
		return
	}
	_ = s.Store.AppendEvent("status_override_deleted", "api", fmt.Sprintf("%s removed=%d", id, removed), s.CurTime().Format("2006-01-02T15:04:05"))
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": removed})
}
