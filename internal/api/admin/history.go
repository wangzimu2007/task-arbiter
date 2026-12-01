package admin

import (
	"net/http"
	"strconv"
	"strings"
)

// handleHistory 返回最近实测耗时记录（GET /api/history?limit=N）。
//
// 响应：{"items":[...], "total":M, "retentionDays":N}
//   - items：按时间倒序的前 limit 条（limit 缺省 200，上限 1000，由 apibase.ReadDurations 夹取）
//   - total：CSV 里的有效记录总数（不受 limit 影响）
//   - retentionDays：当前留存设置，0=一直留存（前端用它显示标题行）
//
// 这是新增端点，v1 没有；不影响任何既有响应（A/B 46 步不包含它）。
func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeJSON(w, http.StatusMethodNotAllowed, errBody("method_not_allowed", "只支持 GET"))
		return
	}

	limit := 0
	if v := strings.TrimSpace(r.URL.Query().Get("limit")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "limit 必须是非负整数"))
			return
		}
		limit = n
	}

	items, total, err := s.ReadDurations(limit)
	if err != nil {
		// 权限/IO 错误不能假装成功（文件不存在由 ReadDurations 当成空历史）
		writeJSON(w, http.StatusInternalServerError, errBody("io_error", err.Error()))
		return
	}

	retention := 0
	s.Lock()
	st, lerr := s.Store.Load()
	s.Unlock()
	if lerr == nil {
		retention = st.Settings.HistoryRetentionDays
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"items":         items,
		"total":         total,
		"retentionDays": retention,
	})
}
