package admin

import (
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// 历史留存的可设范围：0=一直留存，其余为任意天数。
//
// 不再写死白名单 —— 30/90/180/365 只是前端下拉的便利档位，不是唯一合法值；
// 但也不能完全不设防（误填 1 天会让启动裁剪把历史一次删光），所以留一个
// 够宽的上限 3650 天（10 年）挡住手滑输入的离谱大数。
const (
	historyRetentionMin = 0
	historyRetentionMax = 3650
)

// ---------- 设置 ----------

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TermStart           *string `json:"termStart"`
		DefaultBufferBefore *int    `json:"defaultBufferBefore"`
		DefaultBufferAfter  *int    `json:"defaultBufferAfter"`
		// 历史留存天数：0=一直留存。用指针才能区分「没传」和「传了 0」。
		HistoryRetentionDays *int `json:"historyRetentionDays"`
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
	if req.HistoryRetentionDays != nil && (*req.HistoryRetentionDays < historyRetentionMin || *req.HistoryRetentionDays > historyRetentionMax) {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "historyRetentionDays 必须在 0..3650（0=一直留存）"))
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
		if req.HistoryRetentionDays != nil {
			st.Settings.HistoryRetentionDays = *req.HistoryRetentionDays
		}
		if err := s.Store.Save(st); err != nil {
			return http.StatusInternalServerError, errBody("internal_error", err.Error())
		}
		// 保存成功后立刻按新设置裁一次：用户把「一直留存」改成 30 天时，
		// 不该等下次重启才生效。失败只记日志，不影响保存结果。
		if n, err := s.PruneDurations(st.Settings.HistoryRetentionDays, s.CurTime()); err != nil {
			log.Printf("按新留存设置裁剪历史失败：%v", err)
		} else if n > 0 {
			log.Printf("按新留存设置裁剪历史：删除 %d 条", n)
		}
		return http.StatusOK, map[string]any{"ok": true, "settings": st.Settings}
	})
}
