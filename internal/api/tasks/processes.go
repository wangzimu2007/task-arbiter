package tasks

// T22 抢占阶段 2：进程树上报 + 宽限期后强制终止。
//
// 两条新端点（只增不改，v1 客户端不会调用）：
//
//	POST /api/processes             wrap-task 上报本次运行的进程树（根 PID + 子 PID + 启动时间）
//	POST /api/preempt/force-kill    P-1 任务显式确认后，宽限期过了强制终止持有者进程树
//
// 安全边界（详见 docs/API-v1.md 与 docs/PRIORITY.md）：
//   - 只有「发起让路的任务」是人工钉住的 P-1 时才允许强制终止；
//   - 调用方必须显式 confirm=true（桌面端的二次确认弹窗最后也是落到这个字段）；
//   - 持有者是 签到 / 游戏 / 手动 / P-1 时绝不杀；
//   - 租约必须上报过进程树，且根进程启动时间与上报吻合（防 PID 复用误杀）；
//   - 进程树里出现保护名单/系统关键进程 → 整单拒绝；
//   - 部分/全部终止失败 → 任务标 needsManual，保留租约，不假装成功。

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/preempt"
)

// 进程名上报的最大长度（Windows MAX_PATH 以内足够）。
const maxProcessNameLen = 260

// 结果说明的最大长度（审计/界面展示都够用）。
const maxKillReasonLen = 512

// processRefReq 是上报里的一个进程引用。
type processRefReq struct {
	PID       int        `json:"pid"`
	Name      string     `json:"name"`
	StartedAt *core.Time `json:"startedAt"`
}

// processReportReq 是 POST /api/processes 的请求体。
type processReportReq struct {
	TaskID        string          `json:"taskId"`
	LeaseID       string          `json:"leaseId"`
	RootPID       int             `json:"rootPid"`
	RootName      string          `json:"rootName"`
	RootStartedAt *core.Time      `json:"rootStartedAt"`
	Children      []processRefReq `json:"children"`
	Source        string          `json:"source"`
}

// handleProcessReport 记录持有者上报的进程树（覆盖式：以最新一次为准）。
//
// 只接受当前拥有租约的任务上报：没有租约的快照无法绑定到一次运行，强制终止时
// 也就无法校验归属，所以直接 404 lease_not_found。
func (s *Server) handleProcessReport(w http.ResponseWriter, r *http.Request) {
	var req processReportReq
	if !s.Decode(w, r, &req) {
		return
	}
	taskID := strings.TrimSpace(req.TaskID)
	if taskID == "" {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "taskId 必填"))
		return
	}
	if req.RootPID <= 0 {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "rootPid 必须大于 0"))
		return
	}
	if len(req.Children) > preempt.MaxReportedChildren {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param",
			fmt.Sprintf("children 最多 %d 个", preempt.MaxReportedChildren)))
		return
	}
	leaseID := strings.TrimSpace(req.LeaseID)
	source := clipText(req.Source, 32)
	if source == "" {
		source = "wrap-task"
	}
	root := core.ProcessRef{PID: req.RootPID, Name: clipText(req.RootName, maxProcessNameLen), StartedAt: req.RootStartedAt}
	children := make([]core.ProcessRef, 0, len(req.Children))
	seen := map[int]bool{req.RootPID: true}
	for _, c := range req.Children {
		if c.PID <= 0 || c.PID == req.RootPID || seen[c.PID] {
			continue
		}
		seen[c.PID] = true
		children = append(children, core.ProcessRef{
			PID:       c.PID,
			Name:      clipText(c.Name, maxProcessNameLen),
			StartedAt: c.StartedAt,
		})
	}

	s.WithState(w, func(st *core.State) (int, map[string]any) {
		now := s.CurTime()
		if FindTask(st, taskID) == nil {
			return http.StatusNotFound, errBody("task_not_found", "任务不存在")
		}
		l := findLeaseForReport(st, taskID, leaseID)
		if l == nil {
			return http.StatusNotFound, errBody("lease_not_found", "任务没有活跃租约（可能已经结束）")
		}
		l.ProcessReport = &core.ProcessReport{
			TaskID:     taskID,
			LeaseID:    l.ID,
			Root:       root,
			Children:   children,
			ReportedAt: core.TimeOf(now),
			Source:     source,
		}
		if err := s.Store.Save(st); err != nil {
			return http.StatusInternalServerError, errBody("internal_error", err.Error())
		}
		return http.StatusOK, map[string]any{
			"ok":           true,
			"taskId":       taskID,
			"leaseId":      l.ID,
			"rootPid":      root.PID,
			"processCount": 1 + len(children),
			"reportedAt":   core.TimeOf(now),
			"source":       source,
		}
	})
}

// findLeaseForReport 按 taskId（+可选 leaseId）找租约；leaseId 不属于该任务时返回 nil。
func findLeaseForReport(st *core.State, taskID, leaseID string) *core.Lease {
	if leaseID != "" {
		for i := range st.Leases {
			if st.Leases[i].ID == leaseID && st.Leases[i].TaskID == taskID {
				return &st.Leases[i]
			}
		}
		return nil
	}
	return core.HolderLease(st.Leases, taskID)
}

// forceKillReq 是 POST /api/preempt/force-kill 的请求体。
type forceKillReq struct {
	TaskID   string `json:"taskId"`
	LeaseID  string `json:"leaseId"`
	ByTaskID string `json:"byTaskId"`
	Confirm  bool   `json:"confirm"`
	Reason   string `json:"reason"`
}

// forceKillPrep 是校验阶段（持锁）拿到的快照；解锁后用它执行终止，避免在持锁期间
// 做可能耗时数秒的 TerminateProcess / 全量进程枚举。
type forceKillPrep struct {
	lease     core.Lease
	task      core.Task
	requester core.Task
	protected []core.Protected
	actor     string
	reason    string
}

// handleForceKill 执行「宽限期后强制终止」。
//
// 分三段：
//  1. 持锁校验（preparedForceKill）：只读，任何不满足的条件直接 4xx；
//  2. 解锁执行（executeForceKill）：枚举真实进程 → 归属/保护校验 → 逐个终止；
//  3. 重新持锁落库（applyForceKill）：全部成功 → preempted 自动重排队；
//     部分/全部失败 → needsManual，保留租约，不假装成功。
//
// 幂等：已经成功强杀过的任务，重复请求返回 200 alreadyKilled，不重复杀、不重复计数。
func (s *Server) handleForceKill(w http.ResponseWriter, r *http.Request) {
	var req forceKillReq
	if !s.Decode(w, r, &req) {
		return
	}
	taskID := strings.TrimSpace(req.TaskID)
	leaseID := strings.TrimSpace(req.LeaseID)
	if taskID == "" && leaseID == "" {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "taskId 或 leaseId 必填"))
		return
	}
	if !req.Confirm {
		writeJSON(w, http.StatusBadRequest, errBody("confirmation_required",
			"强制终止是破坏性操作：只有 P-1 任务、且让路宽限期已过时可用，必须显式传 confirm=true"))
		return
	}
	prep, code, resp := s.prepareForceKill(taskID, leaseID, strings.TrimSpace(req.ByTaskID), req.Reason, ActorOfRequest(r))
	if prep == nil {
		writeJSON(w, code, resp)
		return
	}

	rec, planErr := s.executeForceKill(prep)
	if planErr != nil {
		code, resp := forceKillPlanError(planErr)
		writeJSON(w, code, resp)
		return
	}
	code, resp = s.applyForceKill(prep, rec)
	writeJSON(w, code, resp)
}

// prepareForceKill 持锁做全部业务前置校验；返回 (nil, code, body) 表示直接响应
// （包括幂等成功的 200），返回 (*prep, 0, nil) 表示可以继续执行终止。
func (s *Server) prepareForceKill(taskID, leaseID, byTaskID, reason, actor string) (*forceKillPrep, int, map[string]any) {
	s.Lock()
	defer s.Unlock()
	st, err := s.Store.Load()
	if err != nil {
		return nil, http.StatusInternalServerError, errBody("state_corrupted", err.Error())
	}

	var t *core.Task
	var l *core.Lease
	if taskID != "" {
		t = FindTask(st, taskID)
	}
	if leaseID != "" {
		l = findLeaseByID(st, leaseID)
		if l != nil && t != nil && l.TaskID != t.ID {
			return nil, http.StatusNotFound, errBody("lease_not_found", "租约不属于该任务")
		}
	}
	if t == nil && l != nil {
		t = FindTask(st, l.TaskID)
	}
	if t == nil {
		return nil, http.StatusNotFound, errBody("task_not_found", "任务不存在")
	}
	if l == nil {
		l = core.HolderLease(st.Leases, t.ID)
	}
	if l == nil {
		// 幂等：之前已经成功强杀过 → 返回同样结果，不重复执行。
		if preempt.ForceKillSucceeded(t) {
			return nil, http.StatusOK, map[string]any{
				"ok": true, "alreadyKilled": true, "task": t, "forceKill": t.ForceKill,
			}
		}
		return nil, http.StatusConflict, errBody("no_active_lease", "任务没有活跃租约，无法强制终止")
	}
	if reason := preempt.KillForbiddenReason(t); reason != "" {
		return nil, http.StatusConflict, errBody("kill_forbidden", "绝不允许终止："+reason)
	}
	if l.YieldRequested == nil {
		return nil, http.StatusConflict, errBody("no_yield_request", "租约上没有让路请求，无需强制终止")
	}
	if !l.YieldRequested.TimedOut {
		return nil, http.StatusConflict, errBody("grace_not_expired",
			"让路宽限期还没过：等持有者到安全点主动释放，或宽限期过后再强制终止")
	}
	byID := byTaskID
	if byID == "" {
		byID = l.YieldRequested.By
	} else if l.YieldRequested.By != "" && byTaskID != l.YieldRequested.By {
		return nil, http.StatusBadRequest, errBody("invalid_param", "byTaskId 与租约上的让路请求方不一致")
	}
	req := FindTask(st, byID)
	if req == nil {
		return nil, http.StatusConflict, errBody("requester_gone", "发起让路的任务已不存在，不再强制终止")
	}
	if !preempt.IsPinnedP1(req) {
		return nil, http.StatusConflict, errBody("not_p1",
			"只有人工钉住的 P-1 任务可以请求强制终止（当前发起方优先级不是 P-1）")
	}
	if !preempt.YieldRequesterLive(st, l) {
		return nil, http.StatusConflict, errBody("requester_gone", "发起让路的 P-1 任务已不在排队，不再强制终止")
	}
	if l.ProcessReport == nil {
		return nil, http.StatusConflict, errBody("no_process_report",
			"租约没有进程树上报，无法确认进程归属，拒绝强制终止")
	}
	if s.Proc == nil {
		return nil, http.StatusInternalServerError, errBody("process_controller_unavailable",
			"进程控制器未初始化，无法强制终止")
	}
	prep := &forceKillPrep{
		lease:     *l,
		task:      *t,
		requester: *req,
		protected: append([]core.Protected(nil), st.Protected...),
		actor:     actor,
		reason:    clipText(reason, maxKillReasonLen),
	}
	return prep, 0, nil
}

// executeForceKill 在锁外枚举进程、做归属校验、逐个终止。
func (s *Server) executeForceKill(prep *forceKillPrep) (*core.ForceKillRecord, error) {
	procs, err := s.Proc.Processes()
	if err != nil {
		return nil, fmt.Errorf("枚举进程失败：%w", err)
	}
	plan, err := preempt.PlanForceKill(prep.lease.ProcessReport, procs, prep.protected, os.Getpid(), prep.lease.HolderPID)
	if err != nil {
		return nil, err
	}
	rec := &core.ForceKillRecord{
		ByTaskID:  prep.requester.ID,
		ByTitle:   prep.requester.Title,
		Actor:     prep.actor,
		Confirmed: true,
		Reason:    prep.reason,
		Rejected:  append([]core.ProcessRef(nil), plan.Rejected...),
	}
	for _, target := range plan.Targets {
		kr := core.KillResult{PID: target.PID, Name: target.Name}
		if err := s.Proc.Terminate(target.PID); err != nil {
			kr.Error = clipText(err.Error(), maxKillReasonLen)
			rec.Failed = append(rec.Failed, kr)
			continue
		}
		rec.Killed = append(rec.Killed, kr)
	}
	return rec, nil
}

// forceKillPlanError 把归属/保护校验错误映射成 API 错误响应。
func forceKillPlanError(err error) (int, map[string]any) {
	var perr *preempt.ProtectedError
	switch {
	case errors.As(err, &perr):
		procs := make([]map[string]any, 0, len(perr.Procs))
		for _, p := range perr.Procs {
			procs = append(procs, map[string]any{"pid": p.PID, "name": p.Name})
		}
		body := errBody("protected_process", "进程树里命中保护名单/系统关键进程，绝不终止")
		body["processes"] = procs
		return http.StatusConflict, body
	case errors.Is(err, preempt.ErrNoLiveProcess):
		return http.StatusConflict, errBody("no_live_process",
			"上报的进程树里已经没有存活进程（可能已自行退出），无需强制终止")
	case errors.Is(err, preempt.ErrRootNotOwned):
		return http.StatusConflict, errBody("process_not_owned",
			"根进程启动时间与上报不符（PID 可能已被复用），拒绝强制终止")
	case errors.Is(err, preempt.ErrProcessReportMissing):
		return http.StatusConflict, errBody("no_process_report", "租约没有进程树上报，无法确认进程归属")
	case errors.Is(err, preempt.ErrProcessReportInvalid):
		return http.StatusConflict, errBody("invalid_process_report", "进程树上报无效，无法确认进程归属")
	default:
		return http.StatusInternalServerError, errBody("process_scan_failed", err.Error())
	}
}

// applyForceKill 重新持锁落库：成功 → preempted（自动重排队）；失败 → needsManual。
func (s *Server) applyForceKill(prep *forceKillPrep, rec *core.ForceKillRecord) (int, map[string]any) {
	s.Lock()
	defer s.Unlock()
	st, err := s.Store.Load()
	if err != nil {
		return http.StatusInternalServerError, errBody("state_corrupted", err.Error())
	}
	now := s.CurTime()
	t := FindTask(st, prep.task.ID)
	if t == nil {
		return http.StatusNotFound, errBody("task_not_found", "任务在强杀过程中被删除")
	}
	l := findLeaseByID(st, prep.lease.ID)
	rec.At = core.TimeOf(now)

	if len(rec.Failed) == 0 {
		rec.Success = true
		rec.Reason = "进程树已全部终止"
		if l == nil || t.Status != core.TaskRunning {
			// 并发：进程终止期间持有者已自行释放/结束。只把结果记到任务上，
			// 不改状态（不假装又中断了一次）。
			rec.Reason = "进程树已全部终止；租约在此之前已自行释放"
			t.ForceKill = rec
			if err := s.Store.Save(st); err != nil {
				return http.StatusInternalServerError, errBody("internal_error", err.Error())
			}
			return http.StatusOK, map[string]any{
				"ok": true, "alreadyReleased": true, "killed": rec.Killed,
				"rejected": rec.Rejected, "forceKill": rec, "task": t,
			}
		}
		events, ok := preempt.ApplyForceKill(st, t, l, rec, now, preempt.DefaultConfig())
		if !ok {
			return http.StatusConflict, errBody("bad_state", "任务状态已变化，未能进入 preempted")
		}
		removeLease(st, l.ID)
		if err := s.Store.Save(st); err != nil {
			return http.StatusInternalServerError, errBody("internal_error", err.Error())
		}
		s.recordPreemptEvents(events, prep.actor)
		body := map[string]any{
			"ok": true, "preempted": true, "killed": rec.Killed, "failed": []core.KillResult{},
			"rejected": rec.Rejected, "task": t, "forceKill": rec,
		}
		if t.Interrupt != nil {
			body["interrupt"] = t.Interrupt
			body["requeueAt"] = t.Interrupt.RequeueAt
		}
		return http.StatusOK, body
	}

	// 部分/全部失败：标 needsManual、保留租约，不假装成功。
	events := preempt.MarkForceKillFailed(t, rec, now)
	if err := s.Store.Save(st); err != nil {
		return http.StatusInternalServerError, errBody("internal_error", err.Error())
	}
	s.recordPreemptEvents(events, prep.actor)
	body := map[string]any{
		"ok": false, "error": "force_kill_failed",
		"detail":      fmt.Sprintf("强制终止 %d 个进程失败，已标记需人工处理（不假装成功）", len(rec.Failed)),
		"killed":      rec.Killed,
		"failed":      rec.Failed,
		"rejected":    rec.Rejected,
		"needsManual": true,
		"task":        t,
		"forceKill":   rec,
	}
	return http.StatusConflict, body
}

// findLeaseByID 按租约 id 找租约。
func findLeaseByID(st *core.State, id string) *core.Lease {
	for i := range st.Leases {
		if st.Leases[i].ID == id {
			return &st.Leases[i]
		}
	}
	return nil
}

// removeLease 从状态里移除租约（按 id）。
func removeLease(st *core.State, id string) {
	for i := range st.Leases {
		if st.Leases[i].ID == id {
			st.Leases = append(st.Leases[:i], st.Leases[i+1:]...)
			return
		}
	}
}

// clipText 去掉首尾空白并截断到 max 个字符（按 rune，避免把中文截成半个）。
func clipText(s string, max int) string {
	s = strings.TrimSpace(s)
	if max <= 0 || len(s) <= max {
		return s
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max])
}
