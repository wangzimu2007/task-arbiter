package api

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/cpuplace"
)

// GET /api/cpu/placement?taskId=…  或  ?slots=N&kind=…&durationMin=…&foreground=1&manual=1
//
// 返回「某个任务该放哪些核」的建议（纯只读，不设置亲和性、不改任何任务状态）。
//
// 参数（二选一）：
//   - taskId：按任务事实算（cpu 槽位=resources.cpu、kind、durationMin、是否占前台）；
//   - slots/kind/durationMin/foreground/manual：手工指定（缺省 slots=1、durationMin=30）。
//
// 错误：
//   - 400 invalid_param：slots 不是 1..256、durationMin 不是 0..1440、布尔参数非法；
//   - 404 task_not_found：taskId 不存在；
//   - 405 method_not_allowed：非 GET/HEAD。
//
// 这是**新增**只读端点（v1 没有）；不改变任何准入规则。
func (s *Server) handleCPUPlacement(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		apibase.WriteJSON(w, http.StatusMethodNotAllowed, apibase.ErrBody("method_not_allowed", "只支持 GET"))
		return
	}
	q := r.URL.Query()
	taskID := strings.TrimSpace(q.Get("taskId"))

	// 先读一次状态：taskId 用法要校验任务存在；两种用法都要用设置里的策略/预留核。
	s.Lock()
	st, err := s.Store.Load()
	s.Unlock()
	if err != nil {
		apibase.WriteJSON(w, http.StatusInternalServerError, apibase.ErrBody("state_corrupted", err.Error()))
		return
	}

	var req cpuplace.Request
	if taskID != "" {
		var task *core.Task
		for i := range st.Tasks {
			if st.Tasks[i].ID == taskID {
				cp := st.Tasks[i]
				task = &cp
				break
			}
		}
		if task == nil {
			apibase.WriteJSON(w, http.StatusNotFound, apibase.ErrBody("task_not_found", "任务不存在"))
			return
		}
		req = apibase.TaskPlacementRequest(*task)
	} else {
		req = cpuplace.Request{Slots: 1, DurationMin: 30}
		if v := strings.TrimSpace(q.Get("slots")); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > 256 {
				apibase.WriteJSON(w, http.StatusBadRequest,
					apibase.ErrBody("invalid_param", "slots 必须是 1..256 的整数"))
				return
			}
			req.Slots = n
		}
		if v := strings.TrimSpace(q.Get("durationMin")); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 || n > 1440 {
				apibase.WriteJSON(w, http.StatusBadRequest,
					apibase.ErrBody("invalid_param", "durationMin 必须是 0..1440 的整数"))
				return
			}
			req.DurationMin = n
		}
		req.Kind = strings.TrimSpace(q.Get("kind"))
		for _, key := range []string{"foreground", "manual"} {
			v := strings.TrimSpace(q.Get(key))
			if v == "" {
				continue
			}
			b, err := parseQueryBool(v)
			if err != nil {
				apibase.WriteJSON(w, http.StatusBadRequest,
					apibase.ErrBody("invalid_param", key+" 必须是布尔值（1/0/true/false）"))
				return
			}
			if key == "foreground" {
				req.Foreground = b
			} else {
				req.Manual = b
			}
		}
	}

	probe := core.ProbeResult{}
	if s.Probes != nil {
		probe = s.Probes.Snapshot()
	}
	res := s.CPUPlacement(st, probe, req)
	apibase.WriteJSON(w, http.StatusOK, apibase.CPUPlacementHTTPBody(res, req, taskID))
}

// parseQueryBool 解析 URL 里的布尔参数（1/0/true/false/yes/no，大小写不敏感）。
func parseQueryBool(v string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	}
	return false, strconv.ErrSyntax
}
