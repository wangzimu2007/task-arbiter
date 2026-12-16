package tasks

// T22 抢占阶段 2：进程树上报 + 宽限期后强制终止。
//
// 两条新端点（只增不改，v1 客户端不会调用）：
//
//	POST /api/processes             wrap-task 上报本次运行的进程树（根 PID + 根启动时间）
//	POST /api/preempt/force-kill    P-1 任务显式确认后，宽限期过了强制终止持有者进程树
//
// 安全边界（详见 docs/API-v1.md 与 docs/PRIORITY.md）：
//   - 只有「发起让路的任务」是人工钉住的 P-1 时才允许强制终止；
//   - 调用方必须显式 confirm=true（桌面端的二次确认弹窗最后也是落到这个字段）；
//   - 持有者是 签到 / 游戏 / 手动 / P-1 时绝不杀；
//   - **进程树由服务端自己枚举**：客户端只能上报 rootPid + rootStartedAt，
//     children 字段仅为兼容旧上报脚本保留、服务端一律忽略（防伪造 PID 树误杀）；
//   - 根进程必须存在、启动时间与上报吻合、且落在本次租约窗口内（防 PID 复用）；
//   - **仅本机**（T52 复审修复）：PID / 进程树都是主机概念，局域网设备（含 lan-write）
//     拿到令牌也没有合法用途；非回环请求 403 unauthorized，在进 handler 前就拦住
//     （此前 lan-write 下会落到 400 invalid_param，与 docs/LAN-ACCESS.md §2.1 不符）。
//     本机调度脚本（wrap-task / report-process-tree.ps1）不受影响 —— 它们本来就不带
//     桌面身份，只靠回环 + reportToken。
//   - 强制终止只读服务端存进租约的进程树（source=server），否则 fail-closed；
//   - 进程树里出现保护名单/系统关键进程 → 整单拒绝；
//   - 部分/全部终止失败 → 任务标 needsManual，保留租约，不假装成功。
//
// 状态迁移用 CAS（review P1-1）：强杀在状态锁外执行，落库前必须在锁内重新读任务，
// 只有「仍是发起强杀时那一轮运行（running + 同一租约）」才允许改状态；否则只写
// task_force_kill_superseded 审计并返回 superseded，绝不覆盖 done/preempted 终态。

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/preempt"
)

// 进程名上报的最大长度（Windows MAX_PATH 以内足够）。
const maxProcessNameLen = 260

// 结果说明的最大长度（审计/界面展示都够用）。
const maxKillReasonLen = 512

// T22 加固第一轮：进程树上报令牌 / 强杀授权令牌的请求头（body 字段也可）。
//
// 令牌放头的目的是让脚本/桌面端不必把秘密拼进 JSON 日志；两者等价、都只用于本次请求。
const (
	// HeaderReportToken 是 per-lease 进程树上报令牌。
	HeaderReportToken = "X-Arbiter-Report-Token" //nolint:gosec // 请求头/文件名/公开端点/环境变量前缀，不是凭据
	// HeaderPreemptToken 是密码换来的短时强杀授权令牌。
	HeaderPreemptToken = "X-Arbiter-Preempt-Token" //nolint:gosec // 请求头/文件名/公开端点/环境变量前缀，不是凭据
)

// processRefReq 是旧上报脚本里的一个进程引用（服务端不再信任，仅作兼容解析）。
type processRefReq struct {
	PID       int        `json:"pid"`
	Name      string     `json:"name"`
	StartedAt *core.Time `json:"startedAt"`
}

// processReportReq 是 POST /api/processes 的请求体。
//
// 只信任 TaskID / LeaseID / RootPID / RootStartedAt / ReportToken：
//   - ReportToken 必填（body 或 X-Arbiter-Report-Token 头）：acquire 时下发的
//     per-lease 令牌，服务端只存 SHA-256，恒定时间比较 —— 只有租约持有者能上报；
//   - RootStartedAt 必填，服务端会与实测启动时间比对（防 PID 复用）；
//   - Children / Source / RootName 保留字段仅为了不打断旧上报脚本，内容一律忽略，
//     服务端用自己的进程快照从 RootPID 重建子树（review P1-2）。
type processReportReq struct {
	TaskID        string          `json:"taskId"`
	LeaseID       string          `json:"leaseId"`
	RootPID       int             `json:"rootPid"`
	RootName      string          `json:"rootName"`
	RootStartedAt *core.Time      `json:"rootStartedAt"`
	Children      []processRefReq `json:"children"`
	Source        string          `json:"source"`
	ReportToken   string          `json:"reportToken"`
}

// serverReport 是服务端枚举 + 校验后的进程树报告（含响应需要的附加事实）。
type serverReport struct {
	report   *core.ProcessReport
	tree     preempt.ProcessTree
	warnings []string
}

// handleProcessReport 记录持有者上报的进程树（覆盖式：以最新一次为准）。
//
// 客户端只说「根进程是谁」；子树由服务端用 procctl 快照按 PPID 关系重建。
// 只接受当前拥有租约的任务上报：没有租约的快照无法绑定到一次运行，强制终止时
// 也就无法校验归属，所以直接 404 lease_not_found。
//
// 分三段，进程枚举**不在状态锁内**（全量 Toolhelp 快照上限 500ms，持锁会卡住
// /api/state 与所有写请求）：
//  1. 持锁取租约快照（租约 id + acquiredAt）；
//  2. 锁外枚举进程树 + root 校验；
//  3. 重新持锁复核租约仍是同一条，再落库（期间任务结束 → 404 lease_not_found）。
func (s *Server) handleProcessReport(w http.ResponseWriter, r *http.Request) {
	// T52 复审修复：进程树上报是主机专属能力，非回环请求一律拒绝（见文件头安全边界）。
	if !s.RequireLoopback(w, r) {
		return
	}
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
	if req.RootStartedAt == nil || req.RootStartedAt.Std().IsZero() {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param",
			"rootStartedAt 必填：服务端要用它和实测启动时间比对，防止 PID 复用"))
		return
	}
	leaseID := strings.TrimSpace(req.LeaseID)
	ignoredChildren := len(req.Children)

	// 1) 持锁：只读出租约快照（不在这里做枚举）。
	s.Lock()
	st, err := s.Store.Load()
	if err != nil {
		s.Unlock()
		writeJSON(w, http.StatusInternalServerError, errBody("state_corrupted", err.Error()))
		return
	}
	if FindTask(st, taskID) == nil {
		s.Unlock()
		writeJSON(w, http.StatusNotFound, errBody("task_not_found", "任务不存在"))
		return
	}
	l := findLeaseForReport(st, taskID, leaseID)
	if l == nil {
		s.Unlock()
		writeJSON(w, http.StatusNotFound, errBody("lease_not_found", "任务没有活跃租约（可能已经结束）"))
		return
	}
	// T22 加固：调用方身份 + per-lease 上报令牌。两者缺一不可：
	//   - holderPid 未知（acquire 反查失败/老租约）→ 无法证明进程归属，fail-closed；
	//   - reportToken 不对（没带 / 别人的租约 / 已释放）→ 403，只有持有者能上报。
	if l.HolderPID <= 0 {
		s.Unlock()
		writeJSON(w, http.StatusForbidden, errBody("holder_unknown",
			"租约没有记录调用方进程 PID（acquire 时反查失败），无法证明进程归属，拒绝记录进程树"))
		return
	}
	reportToken := strings.TrimSpace(req.ReportToken)
	if reportToken == "" {
		reportToken = strings.TrimSpace(r.Header.Get(HeaderReportToken))
	}
	if !s.ValidateLeaseReportToken(l.ID, reportToken) {
		s.Unlock()
		writeJSON(w, http.StatusForbidden, errBody("bad_report_token",
			"进程树上报令牌缺失或不匹配：只有持有该租约的调用方能上报（acquire 响应里的 reportToken）"))
		return
	}
	lease := *l // 快照：锁外用 acquiredAt 校验 root 启动时间窗口
	now := s.CurTime()
	s.Unlock()

	// 2) 锁外：枚举 + 归属校验（可能耗时，不能持锁）。
	res, code, body := s.buildServerReport(&req, &lease, now, ignoredChildren)
	if res == nil {
		writeJSON(w, code, body)
		return
	}

	// 3) 重新持锁：复核租约没在上报期间结束，再写入报告。
	s.WithState(w, func(st *core.State) (int, map[string]any) {
		if FindTask(st, taskID) == nil {
			return http.StatusNotFound, errBody("task_not_found", "任务在枚举期间被删除")
		}
		l2 := findLeaseForReport(st, taskID, lease.ID)
		if l2 == nil {
			return http.StatusNotFound, errBody("lease_not_found", "租约在枚举期间已结束，不再记录进程树")
		}
		l2.ProcessReport = res.report
		if err := s.Store.Save(st); err != nil {
			return http.StatusInternalServerError, errBody("internal_error", err.Error())
		}
		out := map[string]any{
			"ok":              true,
			"taskId":          taskID,
			"leaseId":         l2.ID,
			"rootPid":         res.report.Root.PID,
			"processCount":    1 + len(res.report.Children),
			"reportedAt":      core.TimeOf(now),
			"source":          res.report.Source,
			"childrenSource":  "server",
			"ignoredChildren": ignoredChildren,
			"truncated":       res.tree.Truncated,
		}
		if res.tree.Truncated {
			out["childCount"] = res.tree.Total - 1
		}
		if len(res.warnings) > 0 {
			out["warnings"] = res.warnings
		}
		return http.StatusOK, out
	})
}

// buildServerReport 在状态锁内用服务端进程快照重建本次运行的进程树，并做根校验。
//
// root 校验规则（任一不满足 → 409，绝不记录这份报告）：
//  1. 根进程必须仍在快照里；
//  2. 读得到实测启动时间，且与请求 rootStartedAt 差 ≤ 2s（防 PID 复用/PID 伪造）；
//  3. 实测启动时间必须落在本次租约窗口内：>= 租约 acquiredAt-5s 且 <= now
//     （不是本次运行启动的进程不能当根，否则可能把别的进程树当成自己的）。
//
// 成功后返回的报告 Source 固定为 "server"（强制终止只认这个来源）。
func (s *Server) buildServerReport(req *processReportReq, l *core.Lease, now time.Time, ignoredChildren int) (*serverReport, int, map[string]any) {
	if s.Proc == nil {
		return nil, http.StatusInternalServerError, errBody("process_controller_unavailable",
			"进程控制器未初始化，无法枚举进程树")
	}
	procs, err := s.Proc.Processes()
	if err != nil {
		return nil, http.StatusInternalServerError, errBody("process_scan_failed", "枚举进程失败："+err.Error())
	}
	tree, err := preempt.BuildProcessTree(procs, req.RootPID, preempt.MaxServerTreeChildren)
	if err != nil {
		code, body := processReportTreeError(err)
		return nil, code, body
	}
	// T22 加固：根进程必须是租约调用方（holderPid）本身或其后代 —— 父进程链由
	// 操作系统快照给出，客户端无法伪造；这是「上报的树属于该租约」的硬证据。
	if !preempt.IsSelfOrDescendant(procs, tree.Root.PID, l.HolderPID) {
		return nil, http.StatusForbidden, errBody("root_not_owned",
			"根进程不是租约调用方（holderPid）本身或其后代，拒绝记录进程树")
	}
	measured := tree.Root.StartedAt
	if measured.IsZero() {
		return nil, http.StatusConflict, errBody("root_mismatch",
			"读不到根进程启动时间，无法排除 PID 复用，拒绝记录进程树")
	}
	if !withinTolerance(measured, req.RootStartedAt.Std(), preempt.ProcessStartTolerance) {
		return nil, http.StatusConflict, errBody("root_mismatch",
			"根进程启动时间与上报不符（PID 复用或上报了别人的进程），拒绝记录进程树")
	}
	acquired := l.StartedAt.Std()
	if measured.Before(acquired.Add(-preempt.LeaseStartTolerance)) {
		return nil, http.StatusConflict, errBody("root_too_old",
			"根进程启动时间早于本次租约开始时间，不是本次运行启动的进程，拒绝记录进程树")
	}
	if measured.After(now) {
		return nil, http.StatusConflict, errBody("root_mismatch",
			"根进程启动时间晚于当前时间（数据不可信），拒绝记录进程树")
	}

	children := make([]core.ProcessRef, 0, len(tree.Children))
	for _, c := range tree.Children {
		if c.PID <= 0 || c.PID == tree.Root.PID {
			continue
		}
		children = append(children, processRefOf(c))
	}
	res := &serverReport{
		report: &core.ProcessReport{
			TaskID:     l.TaskID,
			LeaseID:    l.ID,
			Root:       processRefOf(tree.Root),
			Children:   children,
			ReportedAt: core.TimeOf(now),
			Source:     "server",
		},
		tree: tree,
	}
	// 兼容性/截断提示：只警告，不影响上报成功（旧脚本能继续跑）。
	if ignoredChildren > 0 {
		res.warnings = append(res.warnings, fmt.Sprintf(
			"已忽略客户端上报的 %d 个子进程：进程树由服务端从 rootPid 枚举（children 仅兼容保留）",
			ignoredChildren))
	}
	if tree.Truncated {
		res.warnings = append(res.warnings, fmt.Sprintf(
			"子进程数超过上限 %d，已截断（实际枚举到 %d 个）",
			preempt.MaxServerTreeChildren, tree.Total-1))
	}
	return res, 0, nil
}

// processReportTreeError 把进程树枚举错误映射成 API 错误体。
func processReportTreeError(err error) (int, map[string]any) {
	switch {
	case errors.Is(err, preempt.ErrRootNotFound):
		return http.StatusConflict, errBody("root_mismatch",
			"根进程不在当前进程快照里（已退出或 PID 不对），无法记录进程树")
	case errors.Is(err, preempt.ErrProcessReportInvalid):
		return http.StatusBadRequest, errBody("invalid_param", "rootPid 必须大于 0")
	default:
		return http.StatusInternalServerError, errBody("process_scan_failed", err.Error())
	}
}

// processRefOf 把实测进程快照转成可落库的进程引用（启动时间为零时不编造）。
func processRefOf(p preempt.ProcInfo) core.ProcessRef {
	ref := core.ProcessRef{PID: p.PID, Name: clipText(p.Name, maxProcessNameLen)}
	if !p.StartedAt.IsZero() {
		t := core.TimeOf(p.StartedAt)
		ref.StartedAt = &t
	}
	return ref
}

// withinTolerance 判断两个时间点相差是否不超过 tol。
func withinTolerance(a, b time.Time, tol time.Duration) bool {
	d := a.Sub(b)
	if d < 0 {
		d = -d
	}
	return d <= tol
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
	// AuthToken 是 /api/preempt/auth 换来的短时令牌（body 或 X-Arbiter-Preempt-Token 头）。
	// T22 加固：强杀默认关闭，必须先由用户在桌面端用密码换令牌才能调用。
	AuthToken string `json:"authToken"`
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
//  1. 持锁校验（prepareForceKill）：只读，任何不满足的条件直接 4xx；
//  2. 解锁执行（executeForceKill）：枚举真实进程 → 归属/保护校验 → 逐个终止；
//  3. 重新持锁落库（applyForceKill）：CAS 通过后，全部成功 → preempted 自动重排队；
//     部分/全部失败 → needsManual，保留租约，不假装成功；CAS 不通过 → superseded
//     （只写审计、不改任务状态）。
//
// 幂等：同一任务+同一租约的结果只写一次。已经成功强杀过的任务重复请求返回
// 200 {alreadyApplied:true,alreadyKilled:true}，不重复杀、不重复迁移、不重复计数。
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
	// ---- T22 加固：强杀入口的四层闸门（缺一不可）----
	// 1) 只允许本机桌面端 + 正确 capability（伪造 X-Arbiter-Client 头不再有用）；
	if !s.RequireDesktopCapability(w, r) {
		return
	}
	// 2) 功能开关（默认关，只有用户在桌面端用密码打开才能强杀）；
	settings, err := s.Store.Settings()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errBody("state_corrupted", err.Error()))
		return
	}
	if !settings.ForceKillEnabled {
		writeJSON(w, http.StatusForbidden, errBody("force_kill_disabled",
			"强制终止功能未启用：请先在桌面端用密码打开（POST /api/preempt/guard/enable）"))
		return
	}
	// 3) 来源未被密码失败限流锁定；
	if remain := s.PreemptLockedRemaining(r.RemoteAddr); remain > 0 {
		body := errBody("preempt_locked",
			fmt.Sprintf("密码错误次数过多，已锁定；请 %d 秒后再试", remain))
		body["retryAfterSec"] = remain
		writeJSON(w, http.StatusTooManyRequests, body)
		return
	}
	// 4) 密码换来的短时授权令牌有效（默认 5 分钟，改密码/关开关即撤销）。
	authToken := strings.TrimSpace(req.AuthToken)
	if authToken == "" {
		authToken = strings.TrimSpace(r.Header.Get(HeaderPreemptToken))
	}
	if !s.ValidatePreemptToken(authToken) {
		writeJSON(w, http.StatusUnauthorized, errBody("bad_auth_token",
			"缺少或无效的强杀授权令牌：先 POST /api/preempt/auth 用密码换取（默认 5 分钟有效）"))
		return
	}
	actor := ActorOfRequest(r)
	prep, code, resp, dupEvent := s.prepareForceKill(taskID, leaseID, strings.TrimSpace(req.ByTaskID), req.Reason, actor)
	if dupEvent != nil {
		s.recordPreemptEvents([]preempt.Event{*dupEvent}, actor)
	}
	if prep == nil {
		writeJSON(w, code, resp)
		return
	}

	rec, planErr := s.executeForceKill(prep)
	if planErr != nil {
		// 并发重复请求：第一发可能已经把进程树杀完，第二发枚举时根进程已不在，
		// 这里复核是否已有成功结果；有就幂等返回，而不是误报 no_live_process。
		if errors.Is(planErr, preempt.ErrNoLiveProcess) {
			if t, prev, _, reason, ok := s.recordedForceKill(prep.task.ID, prep.lease.ID); ok {
				s.recordPreemptEvents([]preempt.Event{
					duplicateEvent(t, prep.lease.ID, reason),
				}, actor)
				writeJSON(w, http.StatusOK, map[string]any{
					"ok":             true,
					"alreadyApplied": true,
					"alreadyKilled":  true,
					"status":         string(t.Status),
					"task":           t,
					"forceKill":      prev,
					"detail":         reason,
				})
				return
			}
		}
		code, resp := forceKillPlanError(planErr)
		writeJSON(w, code, resp)
		return
	}
	code, resp = s.applyForceKill(prep, rec)
	writeJSON(w, code, resp)
}

// prepareForceKill 持锁做全部业务前置校验；返回 (nil, code, body, dupEvent) 表示直接响应
// （包括幂等成功的 200），返回 (*prep, 0, nil, nil) 表示可以继续执行终止。
func (s *Server) prepareForceKill(taskID, leaseID, byTaskID, reason, actor string) (*forceKillPrep, int, map[string]any, *preempt.Event) {
	s.Lock()
	defer s.Unlock()
	st, err := s.Store.Load()
	if err != nil {
		return nil, http.StatusInternalServerError, errBody("state_corrupted", err.Error()), nil
	}

	var t *core.Task
	var l *core.Lease
	if taskID != "" {
		t = FindTask(st, taskID)
		// R1-12：显式 taskId 不存在时必须拒绝；禁止借 leaseId 反查到别的任务再继续。
		if t == nil {
			return nil, http.StatusNotFound, errBody("task_not_found", "任务不存在"), nil
		}
	}
	if leaseID != "" {
		l = findLeaseByID(st, leaseID)
		if l != nil && t != nil && l.TaskID != t.ID {
			return nil, http.StatusNotFound, errBody("lease_not_found", "租约不属于该任务"), nil
		}
	}
	if t == nil && l != nil {
		// 只传 leaseId：允许按租约所属任务定位；只在 taskId 为空时走这里。
		t = FindTask(st, l.TaskID)
	}
	if t == nil {
		if leaseID != "" {
			return nil, http.StatusNotFound, errBody("lease_not_found", "租约不存在"), nil
		}
		return nil, http.StatusNotFound, errBody("task_not_found", "任务不存在"), nil
	}
	if l == nil && leaseID != "" {
		// R1-12：调用方显式确认的是旧租约；旧租约消失（换轮/已完成）时绝不回退到
		// 当前 HolderLease，否则用户的确认会被作用到新一轮任务。
		// 幂等只在「同一快照」成立时返回：与 force.go CheckForceKillCAS 的 Already 同判据。
		if verdict, reason := preempt.CheckForceKillCAS(t, leaseID, nil); verdict == preempt.ForceKillCASAlready {
			ev := duplicateEvent(t, leaseID, reason)
			return nil, http.StatusOK, map[string]any{
				"ok":             true,
				"alreadyApplied": true,
				"alreadyKilled":  true,
				"status":         string(t.Status),
				"task":           t,
				"forceKill":      forceKillForAlready(t),
				"detail":         reason,
			}, &ev
		}
		return nil, http.StatusConflict, errBody("lease_superseded",
			"确认所针对的租约已不存在（可能已换轮或已完成）；拒绝回退到当前租约，请重新确认当前轮次"), nil
	}
	if l == nil {
		l = core.HolderLease(st.Leases, t.ID)
	}
	if l == nil {
		// 幂等：之前已经成功强杀过 → 返回同样结果，不重复执行、不再迁移状态。
		if preempt.ForceKillSucceeded(t) {
			ev := duplicateEvent(t, recordedForceKillLeaseID(t), "同一租约的强杀成功结果已落库")
			return nil, http.StatusOK, map[string]any{
				"ok":             true,
				"alreadyApplied": true,
				"alreadyKilled":  true,
				"status":         string(t.Status),
				"task":           t,
				"forceKill":      forceKillForAlready(t),
			}, &ev
		}
		return nil, http.StatusConflict, errBody("no_active_lease", "任务没有活跃租约，无法强制终止"), nil
	}
	if reason := preempt.KillForbiddenReason(t); reason != "" {
		return nil, http.StatusConflict, errBody("kill_forbidden", "绝不允许终止："+reason), nil
	}
	if l.YieldRequested == nil {
		return nil, http.StatusConflict, errBody("no_yield_request", "租约上没有让路请求，无需强制终止"), nil
	}
	if !l.YieldRequested.TimedOut {
		return nil, http.StatusConflict, errBody("grace_not_expired",
			"让路宽限期还没过：等持有者到安全点主动释放，或宽限期过后再强制终止"), nil
	}
	byID := byTaskID
	if byID == "" {
		byID = l.YieldRequested.By
	} else if l.YieldRequested.By != "" && byTaskID != l.YieldRequested.By {
		return nil, http.StatusBadRequest, errBody("invalid_param", "byTaskId 与租约上的让路请求方不一致"), nil
	}
	req := FindTask(st, byID)
	if req == nil {
		return nil, http.StatusConflict, errBody("requester_gone", "发起让路的任务已不存在，不再强制终止"), nil
	}
	if !preempt.IsPinnedP1(req) {
		return nil, http.StatusConflict, errBody("not_p1",
			"只有人工钉住的 P-1 任务可以请求强制终止（当前发起方优先级不是 P-1）"), nil
	}
	if !preempt.YieldRequesterLive(st, l) {
		return nil, http.StatusConflict, errBody("requester_gone", "发起让路的 P-1 任务已不在排队，不再强制终止"), nil
	}
	if l.ProcessReport == nil {
		return nil, http.StatusConflict, errBody("no_process_report",
			"租约没有进程树上报，无法确认进程归属，拒绝强制终止"), nil
	}
	// 强制终止只认服务端枚举的进程树：客户端上报的 children 从没有被信任过，
	// 老数据/伪造来源（source != server）一律 fail-closed（review P1-2）。
	if !strings.EqualFold(strings.TrimSpace(l.ProcessReport.Source), "server") {
		return nil, http.StatusConflict, errBody("no_process_report",
			fmt.Sprintf("租约上的进程树来源是 %q、不是服务端枚举（server），无法确认归属，拒绝强制终止",
				l.ProcessReport.Source)), nil
	}
	if s.Proc == nil {
		return nil, http.StatusInternalServerError, errBody("process_controller_unavailable",
			"进程控制器未初始化，无法强制终止"), nil
	}
	prep := &forceKillPrep{
		lease:     *l,
		task:      *t,
		requester: *req,
		protected: append([]core.Protected(nil), st.Protected...),
		actor:     actor,
		reason:    clipText(reason, maxKillReasonLen),
	}
	return prep, 0, nil, nil
}

// executeForceKill 在锁外枚举进程、做归属校验、逐个终止。
//
// 只使用租约上服务端存储的 ProcessReport（prepareForceKill 已校验 source=server）；
// 请求里没有任何客户端进程树参与，所以伪造 children 无法影响实际终止列表。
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
		// R1-13：把计划里的 ProcInfo（PID+启动时间）交给控制器，在同一句柄上确认身份后再终止。
		if err := s.Proc.Terminate(target); err != nil {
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
	case errors.Is(err, preempt.ErrProcessIdentityUnknown):
		// R1-13/14：存活进程缺创建时间/父子关系不可信 = 未知身份，不杀、保留租约。
		return http.StatusConflict, errBody("process_identity_unknown",
			"存在无法确认身份的存活进程（缺少创建时间或父子关系不可信）；拒绝强制终止并保留租约，请人工处理")
	case errors.Is(err, preempt.ErrHolderUnknown):
		return http.StatusForbidden, errBody("holder_unknown",
			"租约没有记录调用方进程 PID（holderPid 未知），无法证明进程归属，拒绝强制终止")
	case errors.Is(err, preempt.ErrRootNotDescendant):
		return http.StatusForbidden, errBody("root_not_owned",
			"根进程不是租约调用方（holderPid）本身或其后代，拒绝强制终止")
	case errors.Is(err, preempt.ErrProcessReportMissing):
		return http.StatusConflict, errBody("no_process_report", "租约没有进程树上报，无法确认进程归属")
	case errors.Is(err, preempt.ErrProcessReportInvalid):
		return http.StatusConflict, errBody("invalid_process_report", "进程树上报无效，无法确认进程归属")
	default:
		return http.StatusInternalServerError, errBody("process_scan_failed", err.Error())
	}
}

// applyForceKill 重新持锁落库：CAS 通过才迁移状态；不通过只写审计、返回真实终态。
//
// 迁移写完后在同一把锁内重新读一次任务（final），响应里的 status/task 都取自它，
// 不用执行前的旧快照（review P1-1 要求）。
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
	leaseID := prep.lease.ID

	// ---- 状态迁移 CAS：只有「仍是发起时那一轮运行」才允许改任务状态 ----
	verdict, reason := preempt.CheckForceKillCAS(t, leaseID, rec)
	switch verdict {
	case preempt.ForceKillCASAlready:
		// 此前**成功**强杀过：幂等返回成功语义（ok:true/alreadyKilled:true）。
		ev := duplicateEvent(t, leaseID, reason)
		s.recordPreemptEvents([]preempt.Event{ev}, prep.actor)
		return http.StatusOK, map[string]any{
			"ok":             true,
			"alreadyApplied": true,
			"alreadyKilled":  true,
			"status":         string(t.Status),
			"task":           t,
			"forceKill":      forceKillForAlready(t),
			"detail":         reason,
		}
	case preempt.ForceKillCASDuplicate:
		// 此前**失败**过（needsManual，租约保留）：重复请求不能假装成功 ——
		// 返回 ok:false / needsManual:true + 409，与首次失败的语义一致。
		ev := duplicateEvent(t, leaseID, reason)
		s.recordPreemptEvents([]preempt.Event{ev}, prep.actor)
		return http.StatusConflict, duplicateFailureBody(t, leaseID, reason)
	case preempt.ForceKillCASSuperseded:
		s.recordPreemptEvents([]preempt.Event{
			supersededEvent(t, leaseID, reason, rec),
		}, prep.actor)
		return http.StatusOK, supersededBody(t, leaseID, reason, rec)
	}
	// CAS 允许迁移；此时任务仍 running 且 t.LeaseID == leaseID，但租约可能已被并发
	// 删除（状态自相矛盾）：保守按 superseded 处理，绝不改状态。
	if l == nil {
		const why = "任务仍指向该租约但租约已不存在（状态不一致）"
		s.recordPreemptEvents([]preempt.Event{supersededEvent(t, leaseID, why, rec)}, prep.actor)
		return http.StatusOK, supersededBody(t, leaseID, why, rec)
	}

	if len(rec.Failed) == 0 {
		// 全部成功：preempted（自动重排队）+ 中断快照 + 强杀记录。
		rec.Reason = "进程树已全部终止"
		events, ok := preempt.ApplyForceKill(st, t, l, rec, now, preempt.DefaultConfig())
		if !ok {
			const why = "状态迁移 CAS 复核未通过（任务状态已变化）"
			s.recordPreemptEvents([]preempt.Event{supersededEvent(t, leaseID, why, rec)}, prep.actor)
			return http.StatusOK, supersededBody(t, leaseID, why, rec)
		}
		removeLease(st, l.ID)
		// T22 加固：租约结束即作废上报令牌（内存索引删除后不可再上报）。
		s.ForgetLeaseReportToken(l.ID)
		if err := s.Store.Save(st); err != nil {
			return http.StatusInternalServerError, errBody("internal_error", err.Error())
		}
		s.recordPreemptEvents(events, prep.actor)
		final := rereadTask(st, prep.task.ID, t)
		body := map[string]any{
			"ok": true, "preempted": true, "killed": rec.Killed, "failed": []core.KillResult{},
			"rejected": rec.Rejected, "status": string(final.Status),
			"task": final, "forceKill": rec,
		}
		if final.Interrupt != nil {
			body["interrupt"] = final.Interrupt
			body["requeueAt"] = final.Interrupt.RequeueAt
		}
		return http.StatusOK, body
	}

	// 部分/全部失败：CAS 同样必须先过，才允许标 needsManual。
	events, ok := preempt.MarkForceKillFailed(t, l, rec, now)
	if !ok {
		const why = "状态迁移 CAS 复核未通过（任务状态已变化）"
		s.recordPreemptEvents([]preempt.Event{supersededEvent(t, leaseID, why, rec)}, prep.actor)
		return http.StatusOK, supersededBody(t, leaseID, why, rec)
	}
	if err := s.Store.Save(st); err != nil {
		return http.StatusInternalServerError, errBody("internal_error", err.Error())
	}
	s.recordPreemptEvents(events, prep.actor)
	final := rereadTask(st, prep.task.ID, t)
	body := map[string]any{
		"ok": false, "error": "force_kill_failed",
		"detail":      fmt.Sprintf("强制终止 %d 个进程失败，已标记需人工处理（不假装成功）", len(rec.Failed)),
		"killed":      rec.Killed,
		"failed":      rec.Failed,
		"rejected":    rec.Rejected,
		"needsManual": true,
		"status":      string(final.Status),
		"task":        final,
		"forceKill":   rec,
	}
	return http.StatusConflict, body
}

// rereadTask 在状态锁内重新读一次任务（返回锁内最新快照；找不到时退回 fallback）。
//
// 响应里的 status/task 必须来自迁移后的真实状态，不能用执行前抓的旧副本。
func rereadTask(st *core.State, taskID string, fallback *core.Task) *core.Task {
	if t := FindTask(st, taskID); t != nil {
		cp := *t
		return &cp
	}
	if fallback != nil {
		cp := *fallback
		return &cp
	}
	return &core.Task{ID: taskID}
}

// supersededBody 是「本次强杀结果被丢弃」的 200 响应体。
//
// HTTP 层用 200 而不是 4xx：强杀本身执行了（可能真的杀掉了进程），只是任务终态
// 已经不允许改写；调用方据 superseded/status 决定是否展示「已结束，无需处理」。
func supersededBody(t *core.Task, leaseID, reason string, rec *core.ForceKillRecord) map[string]any {
	body := map[string]any{
		"ok": false, "superseded": true,
		"taskId": t.ID, "title": t.Title, "leaseId": leaseID,
		"status": string(t.Status), "task": t,
		"detail": reason + "；本次强杀结果未写入任务状态",
	}
	if rec != nil {
		body["killed"] = rec.Killed
		body["failed"] = rec.Failed
		body["rejected"] = rec.Rejected
	}
	return body
}

// supersededEvent 构造 task_force_kill_superseded 审计事件。
//
// detail 含 taskId / leaseId / 当前状态 / 原因（review 要求可解释），并保留本次实际
// 终止/失败的进程数（任务状态不写，但审计要能查到「强杀确实执行过」）。
func supersededEvent(t *core.Task, leaseID, reason string, rec *core.ForceKillRecord) preempt.Event {
	detail := map[string]any{
		"taskId": "", "title": "", "leaseId": leaseID,
		"status": "", "reason": reason,
		"killedCount": 0, "failedCount": 0,
	}
	if t != nil {
		detail["taskId"] = t.ID
		detail["title"] = t.Title
		detail["status"] = string(t.Status)
	}
	if rec != nil {
		detail["killedCount"] = len(rec.Killed)
		detail["failedCount"] = len(rec.Failed)
	}
	return preempt.Event{Kind: preempt.KindForceKillSuperseded, Detail: detail}
}

// duplicateFailureBody 是「此前已失败过的强杀请求」的重复响应（409，不假装成功）。
//
// 与首次失败保持同一语义：ok:false + needsManual:true；额外标 alreadyApplied:true
// 让桌面端知道「不用再点了，结果已经落库」。status 取任务真实状态（仍是 running，
// 因为失败路径保留租约，等人工处理）。
func duplicateFailureBody(t *core.Task, leaseID, reason string) map[string]any {
	body := map[string]any{
		"ok":             false,
		"error":          "force_kill_failed",
		"alreadyApplied": true,
		"needsManual":    true,
		"taskId":         "",
		"leaseId":        leaseID,
		"detail":         reason + "；重复请求不会重复终止进程，请按需人工处理",
		"rejected":       []core.KillResult{},
	}
	if t != nil {
		body["taskId"] = t.ID
		body["status"] = string(t.Status)
		body["task"] = t
		prev := recordedForceKillRecord(t)
		body["forceKill"] = prev
		if prev != nil {
			body["killed"] = prev.Killed
			body["failed"] = prev.Failed
			body["rejected"] = prev.Rejected
		}
	}
	return body
}

// duplicateEvent 构造 task_force_kill_duplicate 审计事件（幂等命中，只留痕）。
func duplicateEvent(t *core.Task, leaseID, reason string) preempt.Event {
	detail := map[string]any{
		"taskId": "", "title": "", "leaseId": leaseID, "alreadyApplied": true, "reason": reason,
	}
	if t != nil {
		detail["taskId"] = t.ID
		detail["title"] = t.Title
		detail["status"] = string(t.Status)
	}
	return preempt.Event{Kind: preempt.KindForceKillDuplicate, Detail: detail}
}

// recordedForceKill 复核任务上是否已落库本次租约的成功强杀结果。
//
// 用于「并发重复请求：第一发把进程树杀完后，第二发枚举已无活进程」的场景 ——
// 此时应该幂等返回已有结果，而不是 409 no_live_process。
func (s *Server) recordedForceKill(taskID, leaseID string) (*core.Task, *core.ForceKillRecord, preempt.ForceKillCASVerdict, string, bool) {
	s.Lock()
	defer s.Unlock()
	st, err := s.Store.Load()
	if err != nil {
		return nil, nil, 0, "", false
	}
	t := FindTask(st, taskID)
	if t == nil {
		return nil, nil, 0, "", false
	}
	verdict, reason := preempt.CheckForceKillCAS(t, leaseID, nil)
	if verdict != preempt.ForceKillCASAlready {
		return nil, nil, 0, "", false
	}
	return t, forceKillForAlready(t), verdict, reason, true
}

// forceKillForAlready 取「命中 Already 快照」对应的强杀记录：命中快照即
// Interrupt.ForceKilled && LeaseID 匹配时，返回 Interrupt.ForceKill；绝不回退
// 当前 t.ForceKill（可能已被新轮失败记录覆盖），避免旧轮成功响应串到新轮明细。
// 仅用于 Already/成功幂等响应；失败响应仍用 recordedForceKillRecord 取当前失败记录。
func forceKillForAlready(t *core.Task) *core.ForceKillRecord {
	if t != nil && t.Interrupt != nil && t.Interrupt.ForceKilled {
		return t.Interrupt.ForceKill
	}
	return recordedForceKillRecord(t)
}

// recordedForceKillRecord 取任务上已落库的强杀记录（优先任务级，其次中断快照）。
func recordedForceKillRecord(t *core.Task) *core.ForceKillRecord {
	if t == nil {
		return nil
	}
	if t.ForceKill != nil {
		return t.ForceKill
	}
	if t.Interrupt != nil {
		return t.Interrupt.ForceKill
	}
	return nil
}

// recordedForceKillLeaseID 取已成功强杀的租约 id（用于幂等审计）。
func recordedForceKillLeaseID(t *core.Task) string {
	if t == nil || t.Interrupt == nil {
		return ""
	}
	return t.Interrupt.LeaseID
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
