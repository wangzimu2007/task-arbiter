package ruleengine

import (
	"fmt"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/preempt"
	"github.com/wangzimu2007/task-arbiter/internal/priority"
)

// 规则动作的实现（全部复用已有语义，绝不执行 shell/命令行）。
//
// 每个动作返回 (给审计/响应的 detail, 额外审计事件, 是否真的做了事)。
// applied=false 表示这次虽然触发条件满足，但动作没有可执行对象（例如 yield 找不到
// 可让路的运行中任务）——此时不算「触发」，不写 LastFiredAt，冷却不启动，
// 下一轮推进还会再试（等到真的出现目标才触发）。

// actionOutcome 是 applyAction 的结果。
type actionOutcome struct {
	Detail  map[string]any
	Events  []AuditEvent
	Applied bool
}

// applyAction 执行规则动作。
//
// 返回：(给审计/响应的 detail, 额外审计事件, 是否真的做了事)。
// 额外事件在这里统一补上 ruleId/ruleName（每个动作自己不用重复写）。
func applyAction(st *core.State, probes core.ProbeResult, now time.Time, r *core.Rule) (map[string]any, []AuditEvent, bool) {
	out := runAction(st, probes, now, r)
	if !out.Applied {
		return nil, nil, false
	}
	for i := range out.Events {
		if out.Events[i].Detail == nil {
			out.Events[i].Detail = map[string]any{}
		}
		out.Events[i].Detail["ruleId"] = r.ID
		out.Events[i].Detail["ruleName"] = r.Name
	}
	return out.Detail, out.Events, true
}

// runAction 是动作分派。
func runAction(st *core.State, probes core.ProbeResult, now time.Time, r *core.Rule) actionOutcome {
	switch r.Action.Kind {
	case core.RuleActionQueueTask:
		return queueTaskAction(st, now, r)
	case core.RuleActionNotify:
		at := core.TimeOf(now).Format()
		return actionOutcome{
			Applied: true,
			Detail:  map[string]any{"message": r.Action.Message},
			Events: []AuditEvent{{Kind: KindRuleNotify, Detail: map[string]any{
				"message": r.Action.Message,
				"at":      at,
			}}},
		}
	case core.RuleActionPauseRules:
		return toggleRulesAction(st, r, false)
	case core.RuleActionResumeRules:
		return toggleRulesAction(st, r, true)
	case core.RuleActionYield:
		return yieldAction(st, probes, now, r)
	}
	return actionOutcome{}
}

// queueTaskAction 创建任务进入既有队列（与 POST /api/tasks 相同的批准规则）。
func queueTaskAction(st *core.State, now time.Time, r *core.Rule) actionOutcome {
	origin := RuleOriginPrefix + r.ID
	// 同源去重：这条规则已经有一个在排队/运行的任务时不再创建第二个。
	// 冷却之外的第二道闸（防止调用方拿未保存状态重试导致重复入队）。
	for i := range st.Tasks {
		t := &st.Tasks[i]
		if t.Origin != origin {
			continue
		}
		switch t.Status {
		case core.TaskPending, core.TaskApproved, core.TaskRunning, core.TaskPreempted:
			return actionOutcome{
				Applied: true, // 算触发（冷却启动），但不再建任务
				Detail: map[string]any{
					"queued": false, "reason": "已有同源任务在队列中",
					"taskId": t.ID, "title": t.Title, "status": string(t.Status),
				},
			}
		}
	}

	title := r.Action.TaskTitle
	if title == "" {
		title = "规则：" + r.Name
	}
	kind := r.Action.TaskKind
	if kind == "" {
		kind = "file"
	}
	// T22 加固第二轮复审 P0-2：保存入口已拒绝 P-1，但历史规则（升级前存的）或绕过
	// API 直接改库的规则仍可能带 P-1。运行期再兜一刀：降档到 P0 并写进 detail，
	// 保证规则**永远**产不出 P-1 任务（P-1 只能人工在桌面端设置）。
	prio := r.Action.Priority
	priorityDowngraded := false
	if tier, ok := priority.NormalizeTier(prio); ok && tier == priority.TierPinned {
		prio = "P0"
		priorityDowngraded = true
	}
	res := make(map[string]int, len(r.Action.Resources))
	for k, v := range r.Action.Resources {
		res[k] = v
	}
	t := core.Task{
		ID:          "task-" + core.NewID(8),
		Title:       title,
		Kind:        kind,
		Priority:    prio,
		Resources:   res,
		DurationMin: r.Action.DurationMin,
		Status:      core.TaskApproved,
		CreatedAt:   core.TimeOf(now),
		Origin:      origin,
		Reason:      "规则触发：" + r.Name,
	}
	// 批准规则与 POST /api/tasks 完全一致（规则不拥有绕过批准的权限）：
	// 签到类不拦截；空闲时段 approved；保留时段 pending 等人工批准。
	// R3-V3 C15：签到分类统一走 core.IsSigninTask（kind=signin；仅 signinTitleCompat
	// 开启时标题含“签到”才算），不再在本入口单独按标题授权。
	signin := core.IsSigninTask(&t, st != nil && st.Settings.SigninTitleCompat)
	switch {
	case signin:
		// 直接 approved
	case st.Timetable.ModeAt(now) == core.ModeAvailable:
		// 空闲时段 approved
	default:
		t.Status = core.TaskPending
		t.Reason = "规则触发，但当前是保留时段，需要批准"
	}
	st.Tasks = append(st.Tasks, t)
	detail := map[string]any{
		"queued": true, "taskId": t.ID, "title": t.Title, "status": string(t.Status),
	}
	if t.Priority != "" {
		detail["priority"] = t.Priority
	}
	if priorityDowngraded {
		// 让调用方/审计能看到「这条历史规则想设 P-1 但被降档」，而不是悄悄改掉。
		detail["priorityDowngraded"] = true
		detail["warning"] = "规则 queue_task 不允许 P-1：已按 P0 入队（历史规则请更新 action.priority）"
	}
	return actionOutcome{Applied: true, Detail: detail}
}

// toggleRulesAction 暂停/恢复规则（目标为空或包含 "*" = 全部）。
func toggleRulesAction(st *core.State, r *core.Rule, enabled bool) actionOutcome {
	targets := r.Action.RuleIDs
	all := len(targets) == 0
	for _, id := range targets {
		if id == "*" {
			all = true
		}
	}
	var changed []string
	for i := range st.Rules {
		target := &st.Rules[i]
		if !all {
			found := false
			for _, id := range targets {
				if id == target.ID {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		if target.Enabled == enabled {
			continue
		}
		target.Enabled = enabled
		changed = append(changed, target.ID)
	}
	if len(changed) == 0 {
		return actionOutcome{} // 没有可改的：不算触发，避免空转
	}
	kind := KindRulePaused
	if enabled {
		kind = KindRuleResumed
	}
	return actionOutcome{
		Applied: true,
		Detail:  map[string]any{"enabled": enabled, "ruleIds": changed},
		Events: []AuditEvent{{Kind: kind, Detail: map[string]any{
			"ruleIds": changed,
			"all":     all,
		}}},
	}
}

// yieldAction 给运行中的任务发让路请求（复用 T21 语义：只请求、不杀进程）。
//
// 目标：action.taskId 指定，或自动挑「当前运行中、可让路、优先级最低」的任务。
func yieldAction(st *core.State, probes core.ProbeResult, now time.Time, r *core.Rule) actionOutcome {
	idx := -1
	if r.Action.TaskID != "" {
		for i := range st.Leases {
			if st.Leases[i].TaskID == r.Action.TaskID {
				idx = i
				break
			}
		}
	} else {
		idx = pickLowestYieldable(st, now)
	}
	if idx < 0 {
		return actionOutcome{}
	}
	l := &st.Leases[idx]
	if l.YieldRequested != nil {
		// 已经请求过让路：幂等，不刷新截止时间，也不算新的触发。
		return actionOutcome{}
	}
	requester := core.Task{ID: RuleOriginPrefix + r.ID, Title: r.Name}
	if !preempt.RequestYield(l, requester, now, preempt.DefaultConfig()) {
		return actionOutcome{}
	}
	detail := map[string]any{
		"taskId":  l.TaskID,
		"title":   l.Title,
		"leaseId": l.ID,
		"by":      requester.ID,
	}
	if l.YieldRequested != nil && l.YieldRequested.Deadline != nil {
		detail["deadline"] = l.YieldRequested.Deadline.Format()
		detail["graceSec"] = int(preempt.DefaultConfig().YieldGrace / time.Second)
	}
	return actionOutcome{
		Applied: true,
		Detail:  detail,
		Events: []AuditEvent{{Kind: preempt.KindYieldRequested, Detail: map[string]any{
			"taskId": l.TaskID, "title": l.Title, "leaseId": l.ID,
			"by": requester.ID, "byTitle": r.Name,
			"graceSec": int(preempt.DefaultConfig().YieldGrace / time.Second),
			"deadline": l.YieldRequested.Deadline.Format(),
		}}},
	}
}

// pickLowestYieldable 挑当前运行中「可让路、优先级最低」的租约下标；没有返回 -1。
//
// 优先级用 T20 的同一份口径：生效档位（人工钉住优先，否则机器分映射）越低越先让；
// 同档比机器分（低者先）；再同比创建时间（新任务先让，老任务已经等更久）。
func pickLowestYieldable(st *core.State, now time.Time) int {
	// R3-V4 / C1 C15：自动挑选让路对象必须与 acquire/priority 同一签到口径（含
	// settings.signinTitleCompat）；否则兼容开启时仅标题识别的运行任务仍会被自动选中让路。
	// 显式指定目标（r.Action.TaskID）是另一分支：由规则作者明确点名，保留原行为。
	compat := st != nil && st.Settings.SigninTitleCompat
	ctx := priority.Context{Now: now, Mode: st.Timetable.ModeAt(now), SigninTitleCompat: compat}
	best := -1
	var bestTier int
	var bestScore int
	var bestCreated time.Time
	for i := range st.Leases {
		l := &st.Leases[i]
		t := findTask(st, l.TaskID)
		if t == nil || !core.IsYieldableWith(t, compat) {
			continue
		}
		score, _ := priority.Score(*t, ctx)
		tier, _ := priority.Effective(*t, score)
		rank := priorityRank(tier)
		created := t.CreatedAt.Std()
		if best < 0 {
			best, bestTier, bestScore, bestCreated = i, rank, score, created
			continue
		}
		better := false
		switch {
		case rank != bestTier:
			better = rank > bestTier // P3 比 P0 低，先让
		case score != bestScore:
			better = score < bestScore
		default:
			better = created.After(bestCreated) // 新任务先让
		}
		if better {
			best, bestTier, bestScore, bestCreated = i, rank, score, created
		}
	}
	return best
}

// findTask 按 id 找任务（本包内部用；rules 只依赖 core/priority/preempt）。
func findTask(st *core.State, id string) *core.Task {
	if st == nil {
		return nil
	}
	for i := range st.Tasks {
		if st.Tasks[i].ID == id {
			return &st.Tasks[i]
		}
	}
	return nil
}

// priorityRank 把档位转成「越小越高」（与 core.PriorityRank 一致，这里不重复语义）。
func priorityRank(tier string) int { return core.PriorityRank(tier) }

// String 便于调试/日志（规则摘要）。
func (f Fired) String() string {
	return fmt.Sprintf("%s(%s) → %s", f.RuleName, f.RuleID, f.Action)
}
