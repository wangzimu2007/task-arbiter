package tasks

// T63：失败任务重置重跑。
//
// `POST /api/tasks/{id}/reset` 把一个 `failed` 任务放回队列：
//   - 接受 `status=failed`，或 `status=done && reportedFailure!=""`（2026-12-03 扩展；
//     普通 done 仍 400 invalid_param，不改状态机）；
//   - 按**建任务批准规则**重新判定（manual / 签到 / 预批准 / 非保留时段 → approved，
//     保留时段 → pending 等批准），不伪造 `approvedAt`、不绕过人工批准；
//   - 清空失败痕迹（attempts / nextRetryAt / failureReason / needsManual /
//     manualReason / leaseId），保留 dependsOn / maxAttempts / retryDelaySec
//     （重试策略是任务定义的一部分，重置的是「这一次的结果」）；
//   - 写 `task_reset` 审计事件，actor 区分桌面端与本机 API；
//   - **不**级联重置依赖它的任务：那些任务各自是独立的失败记录，需要逐个 reset。
//
// 为什么单独一个端点而不是复用 /api/tasks/resume：resume 处理的是 preempted /
// needsManual 的**运行中**任务；failed 是终态，语义不同（要清重试计数、重新过批准
// 规则），混在一个端点里会让状态机判定变得不可解释。

import (
	"errors"
	"net/http"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/obslog"
	"github.com/wangzimu2007/task-arbiter/internal/priority"
)

// handleTaskReset 处理 POST /api/tasks/{id}/reset。
func (s *Server) handleTaskReset(w http.ResponseWriter, r *http.Request) {
	// 只接受 POST：GET 在访问控制里被当作「读」放行（readonly 档也能用），
	// 若这里不拦，一次 GET 就会改状态 —— 写操作必须显式 POST。
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, errBody("method_not_allowed", "只支持 POST"))
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "任务 id 不能为空"))
		return
	}

	var (
		body    map[string]any
		code    = http.StatusOK
		before  core.Task
		reseted *core.Task
	)
	err := s.Store.Update(func(st *core.State) error {
		t := FindTask(st, id)
		if t == nil {
			code, body = http.StatusNotFound, errBody("task_not_found", "任务不存在")
			return apibase.ErrSkipSave
		}
		// 可重置两类：
		//   1) status=failed（重试耗尽/依赖级联的终态）；
		//   2) status=done 且 reportedFailure!=""（普通 release=failed 按 v1 语义记 done，
		//      但用户/发起方需要把这次“报告失败”重新排队）。
		// 普通 done（没有报告失败事实）仍拒绝，避免把已完成任务误重跑。
		reported := strings.TrimSpace(t.ReportedFailure) != ""
		if t.Status != core.TaskFailed && (t.Status != core.TaskDone || !reported) {
			code, body = http.StatusBadRequest, errBody("invalid_param",
				"只有 failed 或「done 但报告失败」的任务可以重置，当前状态 "+string(t.Status))
			return apibase.ErrSkipSave
		}
		now := s.CurTime()
		before = *t
		// S1-B：记录最近重置时间（不伪造 ApprovedAt）；清理保护据此跳过近期重置任务。
		resetAt := core.TimeOf(now)
		t.ResetAt = &resetAt
		t.RequeuedAt = nil

		// 清失败痕迹：这些字段都是「上一次运行的结果」，不是任务定义。
		t.Attempts = 0
		t.NextRetryAt = nil
		t.FailureReason = ""
		t.NeedsManual = false
		t.ManualReason = ""
		t.LeaseID = ""
		// 2026-12-03：普通 release=failed 已记 done 时留下的附加失败事实也要清掉。
		t.ReportedFailure = ""
		t.LastResult = ""
		// 先归一成 approved 再交给批准规则覆盖；规则自己会按 manual/签到/预批准/
		// 保留时段决定最终状态与 reason。
		t.Status = core.TaskApproved
		applyCreateApprovalRule(st, t, now)

		cp := *t
		reseted = &cp
		// 响应带读时计算字段（优先级分/明细/生效档位/来源），与创建任务一致；
		// Enrich 只改这份副本，不会落库。
		out := priority.Enrich(cp, apibase.PriorityContext(st, now))
		body = map[string]any{"ok": true, "task": out, "fromStatus": string(before.Status)}
		return nil
	})
	if err != nil && !errors.Is(err, apibase.ErrSkipSave) {
		body, code = errBody("internal_error", err.Error()), http.StatusInternalServerError
	}
	// 审计事件旁路写（与 task_approved/task_deleted 同一套语义：写失败只记日志）。
	if code == http.StatusOK && reseted != nil {
		RecordTaskReset(s.Server, ActorOfRequest(r), &before, reseted, obslog.RequestID(r))
	}
	writeJSON(w, code, body)
	if code == http.StatusOK && reseted != nil {
		logTaskEvent(r, "task reset", reseted.ID, "", "from", string(core.TaskFailed), "to", string(reseted.Status))
	}
}
