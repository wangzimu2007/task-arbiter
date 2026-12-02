package tasks

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/priority"
)

// 任务优先级钉住（T20）：POST /api/tasks/priority。
//
// 优先级 = 机器打分 + 人工钉住（见 docs/PRIORITY.md）：
//   - 机器分由 internal/priority.Score 现场算，不落库；
//   - 人工钉住落在 core.Task.Priority（非空 = 显式，空 = 交给机器）；
//   - P-1 是"最高且只能人工"的档位 —— 自动路径永远不会产生它，所以这个接口是
//     设置 P-1 的唯一入口（建任务时显式传 priority 也行，那是同一份语义）。

// priorityReq 是 POST /api/tasks/priority 的请求体。
type priorityReq struct {
	ID string `json:"id"`
	// Pinned 是钉住档位："" / 缺省 = 清除钉住回到机器判断；
	// P-1 / P0 / P1 / P2 / P3 = 钉住到该档（大小写与首尾空格容错）。
	Pinned string `json:"pinned"`
}

// handleTaskPriority 处理「人工钉住/清除任务优先级」。
//
// 语义：
//   - pinned="" 清除钉住（Priority 清空），之后由机器分决定档位；
//   - 非法档位 → 400 invalid_param；id 缺失 → 400 invalid_param；
//   - 任务不存在 → 404 task_not_found；
//   - 成功返回 {"ok":true,"task":{...}}，task 带读时计算字段
//     （priorityScore / priorityReasons / priorityTier / prioritySource）。
func (s *Server) handleTaskPriority(w http.ResponseWriter, r *http.Request) {
	var req priorityReq
	if !s.Decode(w, r, &req) {
		return
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "id 必填"))
		return
	}
	pinned := ""
	if strings.TrimSpace(req.Pinned) != "" {
		tier, ok := priority.NormalizeTier(req.Pinned)
		if !ok {
			writeJSON(w, http.StatusBadRequest,
				errBody("invalid_param", "pinned 必须是 P-1 / P0 / P1 / P2 / P3，或空串表示清除"))
			return
		}
		pinned = tier
	}
	// T22 加固：钉住 P-1 = 把任务抬成「人工钦定最高档」，只有桌面端（capability）能做。
	// 这个接口在只读白名单里（调度脚本要按天改档），所以不能只靠访问模式兜底。
	if pinned == "P-1" {
		if !s.allowP1Desktop(w, r) {
			return
		}
	}

	s.WithState(w, func(st *core.State) (int, map[string]any) {
		t := FindTask(st, id)
		if t == nil {
			return http.StatusNotFound, errBody("task_not_found", "任务不存在")
		}
		previous := t.Priority
		t.Priority = pinned
		now := s.CurTime()
		if err := s.Store.Save(st); err != nil {
			return http.StatusInternalServerError, errBody("internal_error", err.Error())
		}
		// 审计事件是旁路记录：写失败不影响钉住结果。
		s.recordPriorityEvent(id, previous, pinned, now)
		// 只 enrich 返回体（*t 是副本）：计算字段不进库，避免把某次打分快照固化。
		ctx := apibase.PriorityContext(st, now)
		return http.StatusOK, map[string]any{"ok": true, "task": priority.Enrich(*t, ctx)}
	})
}

// recordPriorityEvent 追加一条优先级变更审计事件（events 表）。
//
// kind=task_priority_pinned；detail 是 JSON（id / from / pinned），便于事后解析
// 「谁在什么时候把它改成了什么」。事件表不影响任何业务逻辑。
func (s *Server) recordPriorityEvent(id, from, to string, now time.Time) {
	if s.Store == nil {
		return
	}
	detail, err := json.Marshal(map[string]string{"id": id, "from": from, "pinned": to})
	if err != nil {
		return
	}
	_ = s.Store.InsertEvent("task_priority_pinned", "desktop", string(detail), core.TimeOf(now).Format())
}
