package calendar

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/schoolcal"
)

// handleSchoolCalendarInfo GET /api/calendar?date=YYYY-MM-DD
// 返回某天的学期/周次/教学日；未配置或坏 JSON 时 configured=false（fail-open）。
func (s *Server) handleSchoolCalendarInfo(w http.ResponseWriter, r *http.Request) {
	dateStr := strings.TrimSpace(r.URL.Query().Get("date"))
	date := s.CurTime()
	if dateStr != "" {
		d, err := time.ParseInLocation("2006-01-02", dateStr, time.Local)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "date 必须是 YYYY-MM-DD"))
			return
		}
		date = d
	}
	st, err := s.Store.Load()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errBody("state_corrupted", err.Error()))
		return
	}
	info := apibase.SchoolCalendarInfo(st, date)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "date": info.Date, "term": info.Term, "weekNo": info.WeekNo,
		"isTeachingDay": info.IsTeachingDay, "isWeekend": info.IsWeekend,
		"isMakeupWorkday": info.IsMakeupWorkday, "inBreak": info.InBreak,
		"reason": info.Reason, "configured": info.Configured,
	})
}

// handleSchoolCalendarPut PUT /api/calendar
// 整份覆盖校历；写前把旧 JSON 备份到 data/school-calendar.bak-<时间戳>.json。
func (s *Server) handleSchoolCalendarPut(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 256<<10))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_json", "读取请求体失败"))
		return
	}
	if _, err := schoolcal.Parse(raw); err != nil {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_calendar", err.Error()))
		return
	}
	var backup string
	if err := s.Store.Update(func(st *core.State) error {
		old := st.Settings.SchoolCalendar
		if len(old) > 0 {
			var bErr error
			backup, bErr = s.backupSchoolCalendar(old)
			if bErr != nil {
				return fmt.Errorf("备份旧校历失败：%w", bErr)
			}
		}
		st.Settings.SchoolCalendar = append(json.RawMessage(nil), raw...)
		return nil
	}); err != nil {
		writeJSON(w, http.StatusInternalServerError, errBody("internal_error", err.Error()))
		return
	}
	info := apibase.SchoolCalendarInfo(&core.State{Settings: core.Settings{SchoolCalendar: raw}}, s.CurTime())
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "backup": backup, "date": info.Date, "term": info.Term,
		"weekNo": info.WeekNo, "isTeachingDay": info.IsTeachingDay,
		"isWeekend": info.IsWeekend, "isMakeupWorkday": info.IsMakeupWorkday,
		"inBreak": info.InBreak, "reason": info.Reason,
	})
}

func (s *Server) backupSchoolCalendar(old []byte) (string, error) {
	dir := strings.TrimSpace(s.DataDir)
	if dir == "" && s.Store != nil {
		if p := s.Store.Path(); p != "" {
			dir = filepath.Dir(p)
		}
	}
	if dir == "" {
		dir = "data"
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	name := "school-calendar.bak-" + s.CurTime().Format("20060102-150405") + ".json"
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, old, 0o644); err != nil {
		return "", err
	}
	return p, nil
}
