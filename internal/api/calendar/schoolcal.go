package calendar

import (
	"encoding/json"
	"errors"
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
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// handleSchoolCalendarInfo GET /api/calendar?date=YYYY-MM-DD
// 返回某天的学期/周次/教学日；未配置或坏 JSON 时 configured=false（fail-open）。
func (s *Server) handleSchoolCalendarInfo(w http.ResponseWriter, r *http.Request) {
	st, err := s.Store.Load()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errBody("state_corrupted", err.Error()))
		return
	}
	loc := s.schoolCalendarLocation(st)
	from := strings.TrimSpace(r.URL.Query().Get("from"))
	to := strings.TrimSpace(r.URL.Query().Get("to"))
	if from != "" || to != "" {
		s.handleSchoolCalendarRange(w, r, from, to)
		return
	}
	dateStr := strings.TrimSpace(r.URL.Query().Get("date"))
	date := s.CurTime()
	if dateStr != "" {
		d, err := time.ParseInLocation("2006-01-02", dateStr, loc)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "date 必须是 YYYY-MM-DD"))
			return
		}
		date = d
	}
	info := apibase.SchoolCalendarInfo(st, date)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "date": info.Date, "term": info.Term, "weekNo": info.WeekNo,
		"isTeachingDay": info.IsTeachingDay, "isWeekend": info.IsWeekend,
		"isMakeupWorkday": info.IsMakeupWorkday, "inBreak": info.InBreak,
		"reason": info.Reason, "configured": info.Configured,
		"version": st.Settings.SchoolCalendarVersion,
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
	ifMatch := strings.Trim(strings.TrimSpace(r.Header.Get("If-Match")), `"`)
	var backup string
	var nextVersion int
	errVersionMismatch := fmt.Errorf("calendar version mismatch")
	if err := s.Store.Update(func(st *core.State) error {
		if ifMatch != "" && ifMatch != fmt.Sprintf("%d", st.Settings.SchoolCalendarVersion) {
			return errVersionMismatch
		}
		old := st.Settings.SchoolCalendar
		if len(old) > 0 {
			var bErr error
			backup, bErr = s.backupSchoolCalendar(old)
			if bErr != nil {
				return fmt.Errorf("备份旧校历失败：%w", bErr)
			}
		}
		st.Settings.SchoolCalendar = append(json.RawMessage(nil), raw...)
		st.Settings.SchoolCalendarVersion++
		nextVersion = st.Settings.SchoolCalendarVersion
		return nil
	}); err != nil {
		if errors.Is(err, errVersionMismatch) {
			writeJSON(w, http.StatusConflict, errBody("calendar_version_mismatch", "If-Match 与当前版本不一致，请重新 GET 后重试"))
			return
		}
		// R3-V6 C29：直连 Store 写入口的冻结错误明确映射 503 write_frozen（不落通用 500）。
		if errors.Is(err, store.ErrWritesFrozen) {
			body := errBody("write_frozen", "写已冻结（恢复流程/双失败后停写保全副本），需人工恢复；请查看 /api/health 或 docs/R3-V5-RECOVERY.md")
			body["writesFrozen"] = true
			body["restartProtected"] = s.Store.RestartProtected()
			writeJSON(w, http.StatusServiceUnavailable, body)
			return
		}
		writeJSON(w, http.StatusInternalServerError, errBody("internal_error", err.Error()))
		return
	}
	info := apibase.SchoolCalendarInfo(&core.State{Settings: core.Settings{SchoolCalendar: raw}}, s.CurTime())
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "backup": backup, "date": info.Date, "term": info.Term,
		"weekNo": info.WeekNo, "isTeachingDay": info.IsTeachingDay,
		"isWeekend": info.IsWeekend, "isMakeupWorkday": info.IsMakeupWorkday,
		"inBreak": info.InBreak, "reason": info.Reason, "version": nextVersion,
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
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", err
	}
	name := "school-calendar.bak-" + s.CurTime().Format("20060102-150405") + ".json"
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, old, 0o600); err != nil {
		return "", err
	}
	return p, nil
}

func (s *Server) handleSchoolCalendarRange(w http.ResponseWriter, r *http.Request, from, to string) {
	st, err := s.Store.Load()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errBody("state_corrupted", err.Error()))
		return
	}
	if from == "" || to == "" {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "from/to 必须同时提供"))
		return
	}
	loc := s.schoolCalendarLocation(st)
	a, err1 := time.ParseInLocation("2006-01-02", from, loc)
	b, err2 := time.ParseInLocation("2006-01-02", to, loc)
	if err1 != nil || err2 != nil || b.Before(a) {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "from/to 必须合法且 to>=from"))
		return
	}
	if int(b.Sub(a).Hours()/24)+1 > 366 {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "区间最多 366 天"))
		return
	}
	days := []map[string]any{}
	for d := a; !d.After(b); d = d.AddDate(0, 0, 1) {
		info := apibase.SchoolCalendarInfo(st, d)
		days = append(days, map[string]any{
			"date": info.Date, "term": info.Term, "weekNo": info.WeekNo,
			"isTeachingDay": info.IsTeachingDay, "isWeekend": info.IsWeekend,
			"isMakeupWorkday": info.IsMakeupWorkday, "inBreak": info.InBreak,
			"reason": info.Reason,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "from": from, "to": to, "days": days, "version": st.Settings.SchoolCalendarVersion})
}

// handleSchoolCalendarMeta GET /api/calendar/meta
func (s *Server) handleSchoolCalendarMeta(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, errBody("method_not_allowed", "只支持 GET"))
		return
	}
	st, err := s.Store.Load()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errBody("state_corrupted", err.Error()))
		return
	}
	tz := "Asia/Shanghai"
	if c, err := schoolcal.Parse(st.Settings.SchoolCalendar); err == nil && c.Timezone != "" {
		tz = c.Timezone
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "configured": len(st.Settings.SchoolCalendar) > 0,
		"version": st.Settings.SchoolCalendarVersion, "timezone": tz,
	})
}

func (s *Server) schoolCalendarLocation(st *core.State) *time.Location {
	if cs, err := schoolcal.Parse(st.Settings.SchoolCalendar); err == nil {
		if loc, err := time.LoadLocation(cs.Timezone); err == nil && loc != nil {
			return loc
		}
	}
	return time.Local
}
