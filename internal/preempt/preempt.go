// Package preempt 是「抢占阶段 1」的状态机：让路宽限期（grace）、preempted 中断快照、
// 自动重排队与防抖。用户确认过的阶段 1 边界：
//
//   - **不杀进程**：只有持有者到安全点主动释放（release result=yielded 或 POST /api/yield）
//     才进入 preempted；宽限期过了仍未让路，只标记「需人工处理」；
//   - **中断快照**只记录事实（任务/租约/让路请求/资源/时间点），恢复时据此回到可排队状态；
//   - **自动重排队**带冷却 + 指数退避（同一任务连续被让路会越排越晚），超过次数上限
//     直接转人工，避免两个任务在同一个资源上无限互让；
//   - **签到/游戏/手动/P-1** 的不可让路判定在 core.IsYieldable（本包不重复实现）。
//
// 本包是**纯函数**：不读时钟、不写库、不写日志。时间由调用方传入，事件由调用方写入
// （API 层写审计事件，定时器写 events 表），单测因此可以完全确定性地跑。
package preempt

import (
	"fmt"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// 阶段 1 的默认参数。集中在这里，文档（docs/API-v1.md / docs/PRIORITY.md）与
// /api/state 的 policy 块都从这些常量取事实。
const (
	// DefaultYieldGraceSeconds 是让路请求的宽限期（秒）：持有者应在宽限期内到安全点
	// 主动释放；过了截止时间只标记 TimedOut + 需人工处理，阶段 1 不杀进程。
	// 取 180s：v1 wrap-task 的 YieldPollSec=60，且通常要等子进程跑完才 release，
	// 90s 会让多数运行中任务先撞超时分支。
	DefaultYieldGraceSeconds = 180

	// DefaultRequeueDelaySeconds 是让路中断后自动重排队的**基础**冷却（秒）。
	// 给请求方留出抢占窗口，也避免刚重排又被同一请求方让路。
	DefaultRequeueDelaySeconds = 120

	// MaxRequeueDelaySeconds 是指数退避后的冷却上限（秒）。
	MaxRequeueDelaySeconds = 900

	// MaxPreemptsBeforeManual 是同一任务连续被让路的次数上限：达到后不再自动重排队，
	// 标记需人工处理（防「A 让 B、B 让 A」这类无限循环让路）。
	MaxPreemptsBeforeManual = 3
)

// 审计事件 kind（写进 events.kind）。新增 kind 时同步 docs/AUDIT-LOG.md。
const (
	// KindYieldRequested 是第一次在租约上登记让路请求。
	KindYieldRequested = "task_yield_requested"
	// KindYieldTimeout 是宽限期已过、持有者仍未让路（阶段 1 不杀进程，转人工）。
	KindYieldTimeout = "task_yield_timeout"
	// KindPreempted 是任务进入 preempted（已让路、留了中断快照）。
	KindPreempted = "task_preempted"
	// KindRequeued 是 preempted 任务冷却到期自动重排队。
	KindRequeued = "task_requeued"
	// KindResumed 是人工恢复 preempted 任务。
	KindResumed = "task_resumed"
	// KindNeedsManual 是任务被标记为需人工处理（让路超时 / 连续让路超限）。
	KindNeedsManual = "task_preempt_needs_manual"
)

// Config 是阶段 1 的时间参数。零值时用 DefaultConfig（单测可显式构造短参数）。
type Config struct {
	YieldGrace      time.Duration
	RequeueDelay    time.Duration
	MaxRequeueDelay time.Duration
	MaxPreempts     int
}

// DefaultConfig 返回与常量一致的默认参数。
func DefaultConfig() Config {
	return Config{
		YieldGrace:      DefaultYieldGraceSeconds * time.Second,
		RequeueDelay:    DefaultRequeueDelaySeconds * time.Second,
		MaxRequeueDelay: MaxRequeueDelaySeconds * time.Second,
		MaxPreempts:     MaxPreemptsBeforeManual,
	}
}

// normalize 把零值补成默认值，避免调用方传半套 Config 时出现 0 秒宽限/冷却。
func (c Config) normalize() Config {
	d := DefaultConfig()
	if c.YieldGrace <= 0 {
		c.YieldGrace = d.YieldGrace
	}
	if c.RequeueDelay <= 0 {
		c.RequeueDelay = d.RequeueDelay
	}
	if c.MaxRequeueDelay <= 0 {
		c.MaxRequeueDelay = d.MaxRequeueDelay
	}
	if c.MaxPreempts <= 0 {
		c.MaxPreempts = d.MaxPreempts
	}
	return c
}

// Event 是一条待写入审计事件（kind + detail）。本包不写库：由调用方写入，
// 这样状态计算可以在测试里纯函数地跑。
type Event struct {
	Kind   string
	Detail map[string]any
}

// FindTask 按 id 找任务（本包只依赖 core，不能 import internal/api/tasks）。
func FindTask(st *core.State, id string) *core.Task {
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

// FindLease 按租约 id 或在租约里按任务 id 找租约（找不到返回 nil）。
func FindLease(st *core.State, leaseID, taskID string) *core.Lease {
	if st == nil || (leaseID == "" && taskID == "") {
		return nil
	}
	for i := range st.Leases {
		l := &st.Leases[i]
		if leaseID != "" && l.ID == leaseID {
			return l
		}
		if taskID != "" && l.TaskID == taskID {
			return l
		}
	}
	return nil
}

// RequestYield 在租约上登记让路请求（幂等 + 防抖）。
//
// 返回是否**新建**了请求。已有请求不会被刷新截止时间：否则请求方每次重试都把宽限期
// 往后推，持有者永远不用让路（无限宽限）。
func RequestYield(l *core.Lease, requester core.Task, now time.Time, cfg Config) bool {
	if l == nil || l.YieldRequested != nil {
		return false
	}
	cfg = cfg.normalize()
	deadline := core.TimeOf(now.Add(cfg.YieldGrace))
	l.YieldRequested = &core.YieldRequest{
		By:       requester.ID,
		ByTitle:  requester.Title,
		At:       core.TimeOf(now),
		Deadline: &deadline,
	}
	return true
}

// YieldRemaining 返回宽限期剩余秒数（>=1，已过期或没有截止时间返回 0）。
func YieldRemaining(l *core.Lease, now time.Time) int {
	if l == nil || l.YieldRequested == nil || l.YieldRequested.Deadline == nil {
		return 0
	}
	remain := l.YieldRequested.Deadline.Std().Sub(now)
	if remain <= 0 {
		return 0
	}
	// 向上取整：最后不到 1s 时不能返回 0，否则 API 会退回 graceSec（比实际剩余还大）。
	sec := int((remain + time.Second - 1) / time.Second)
	if sec < 1 {
		return 1
	}
	return sec
}

// YieldExpired 报告宽限期是否已过（没有截止时间的老数据一律 false）。
func YieldExpired(l *core.Lease, now time.Time) bool {
	if l == nil || l.YieldRequested == nil || l.YieldRequested.Deadline == nil {
		return false
	}
	return !now.Before(l.YieldRequested.Deadline.Std())
}

// MarkYieldTimeout 把「宽限期已过但还没让路」的租约标记为超时，并把对应任务标成
// 需人工处理（阶段 1 不杀进程，只能等人处理）。幂等：已超时的不会再产生事件。
// RequesterRulePrefix 是「规则引擎发起的让路请求」的请求方 id 前缀（T24）。
//
// 规则不是任务，没有 task 记录；YieldRequesterLive 用这个前缀去 core.State.Rules
// 里找规则：**规则存在且 Enabled 才算 live**。规则被删除或停用后请求立即失效，
// 下一次 sweep/acquire 会把它当孤儿清掉，不能永久有效。
const RequesterRulePrefix = "rule:"

// YieldRequesterLive 报告租约上的让路请求是否仍由一个有效的请求方持有。
// 请求方被删/已完成/失败后，遗留请求应立即失效，不能继续让持有者让路或超时。
//
// 两类请求方：
//   - 任务（By 是任务 id）：必须存在且仍是 approved；
//   - 规则（By 以 RequesterRulePrefix 开头，T25/T24 规则引擎的 yield 动作）：
//     规则必须存在且 Enabled。停用的规则不再推进，它留下的让路请求也必须作废，
//     否则规则关掉后持有者仍会被要求让路/被标超时。
func YieldRequesterLive(st *core.State, l *core.Lease) bool {
	if l == nil || l.YieldRequested == nil {
		return false
	}
	if strings.HasPrefix(l.YieldRequested.By, RequesterRulePrefix) {
		if st == nil {
			return false
		}
		id := strings.TrimPrefix(l.YieldRequested.By, RequesterRulePrefix)
		r := core.FindRule(st.Rules, id)
		return r != nil && r.Enabled
	}
	t := FindTask(st, l.YieldRequested.By)
	return t != nil && t.Status == core.TaskApproved
}

// YieldRequestIsStale 报告租约上有让路请求、但请求方已经不存在或不再是 approved。
func YieldRequestIsStale(st *core.State, l *core.Lease) bool {
	return l != nil && l.YieldRequested != nil && !YieldRequesterLive(st, l)
}

func MarkYieldTimeout(st *core.State, l *core.Lease, now time.Time) (Event, bool) {
	if l == nil || l.YieldRequested == nil || l.YieldRequested.TimedOut {
		return Event{}, false
	}
	// 请求方可能在宽限期内被删/完成/放弃（例如 acquire 收到 409 就退出）。
	// 每次 sweep 都先清死请求，不等宽限期结束。
	if !YieldRequesterLive(st, l) {
		l.YieldRequested = nil
		return Event{}, true
	}
	if !YieldExpired(l, now) {
		return Event{}, false
	}
	l.YieldRequested.TimedOut = true
	ev := Event{Kind: KindYieldTimeout, Detail: map[string]any{
		"taskId":  l.TaskID,
		"title":   l.Title,
		"by":      l.YieldRequested.By,
		"byTitle": l.YieldRequested.ByTitle,
		"at":      core.TimeOf(now).Format(),
		"detail":  "让路宽限期内未到安全点；阶段 1 不杀进程，转人工处理",
	}}
	if t := FindTask(st, l.TaskID); t != nil {
		t.NeedsManual = true
		t.ManualReason = fmt.Sprintf("让路超时：%s 请求让路，宽限期内未到安全点（阶段 1 不杀进程，需人工处理）",
			displayName(l.YieldRequested))
	}
	return ev, true
}

// SweepLeases 推进所有让路请求的宽限期：过期 → 标超时 + 需人工处理。
func SweepLeases(st *core.State, now time.Time) (events []Event, changed bool) {
	if st == nil {
		return nil, false
	}
	for i := range st.Leases {
		if ev, ok := MarkYieldTimeout(st, &st.Leases[i], now); ok {
			if ev.Kind != "" { // 清孤儿请求只报告 changed，不产生审计事件
				events = append(events, ev)
			}
			changed = true
		}
	}
	return events, changed
}

// RequeueDelay 返回第 count 次被让路后的自动重排队冷却：基础值 × 2^(count-1)，封顶。
// count 从 1 开始（第一次让路 = 基础冷却）。
func RequeueDelay(count int, cfg Config) time.Duration {
	cfg = cfg.normalize()
	if count < 1 {
		count = 1
	}
	d := cfg.RequeueDelay
	for i := 1; i < count; i++ {
		d *= 2
		if d >= cfg.MaxRequeueDelay {
			return cfg.MaxRequeueDelay
		}
	}
	if d > cfg.MaxRequeueDelay {
		d = cfg.MaxRequeueDelay
	}
	return d
}

// RequeueRemaining 返回 preempted 任务自动重排队的剩余秒数；已到期/无需等待返回 0。
func RequeueRemaining(t *core.Task, now time.Time) int {
	if t == nil || t.Status != core.TaskPreempted || t.Interrupt == nil || t.NeedsManual {
		return 0
	}
	remain := t.Interrupt.RequeueAt.Std().Sub(now)
	if remain <= 0 {
		return 0
	}
	sec := int((remain + time.Second - 1) / time.Second)
	if sec < 1 {
		return 1
	}
	return sec
}

// EnterPreempted 把「到安全点让路」的任务推进 preempted 状态并留中断快照。
//
// 触发来源：
//   - POST /api/release result=yielded（v1 wrap-task.ps1 收到让路请求后的标准动作）；
//   - POST /api/yield（持有者主动上报“已到安全点”）。
//
// 只改内存状态：租约由调用方移除、事件由调用方写。连续被让路超过 MaxPreempts 时
// 直接标记需人工处理，不再自动重排队（防无限循环让路）。
func EnterPreempted(st *core.State, t *core.Task, l *core.Lease, now time.Time, cfg Config) (*core.InterruptSnapshot, []Event) {
	if t == nil {
		return nil, nil
	}
	if t.Status == core.TaskPreempted {
		// 重复上报：保持原快照不变（幂等），不重复计数、不刷新冷却。
		return t.Interrupt, nil
	}
	cfg = cfg.normalize()

	at := core.TimeOf(now)
	t.PreemptCount++
	delay := RequeueDelay(t.PreemptCount, cfg)
	snap := &core.InterruptSnapshot{
		TaskID:       t.ID,
		StatusBefore: t.Status,
		Resources:    copyResources(t.Resources),
		At:           at,
		RequeueAt:    core.TimeOf(now.Add(delay)),
	}
	if l != nil {
		snap.LeaseID = l.ID
		if l.YieldRequested != nil {
			req := *l.YieldRequested
			snap.YieldRequested = &req
			t.PreemptedBy = displayName(&req)
		}
	}
	t.Status = core.TaskPreempted
	t.LeaseID = ""
	t.PreemptedAt = &at
	t.PreemptReason = preemptReason(snap.YieldRequested)
	t.Reason = t.PreemptReason
	t.Interrupt = snap

	ev := Event{Kind: KindPreempted, Detail: map[string]any{
		"taskId":       t.ID,
		"title":        t.Title,
		"leaseId":      snap.LeaseID,
		"by":           t.PreemptedBy,
		"preemptCount": t.PreemptCount,
		"requeueAt":    snap.RequeueAt.Format(),
	}}
	events := []Event{ev}
	if t.PreemptCount >= cfg.MaxPreempts {
		t.NeedsManual = true
		t.ManualReason = fmt.Sprintf("连续被让路 %d 次，已停止自动重排队，需人工处理", t.PreemptCount)
		t.Reason = t.PreemptReason + "；" + t.ManualReason
		events = append(events, needsManualEvent(t, now))
	}
	return snap, events
}

// SweepTasks 推进 preempted 任务：冷却到期 → 自动重排队（approved）；需人工的不动。
func SweepTasks(st *core.State, now time.Time) (events []Event, changed bool) {
	if st == nil {
		return nil, false
	}
	for i := range st.Tasks {
		t := &st.Tasks[i]
		if t.Status != core.TaskPreempted || t.NeedsManual {
			continue
		}
		if t.Interrupt == nil {
			// 没有快照的脏数据（例如手工改库）：保守恢复，别让任务永久卡在 preempted。
			recoverTask(t, now, RequeueReasonAuto)
			events = append(events, requeuedEvent(t, now))
			changed = true
			continue
		}
		if now.Before(t.Interrupt.RequeueAt.Std()) {
			continue
		}
		recoverTask(t, now, RequeueReasonAuto)
		events = append(events, requeuedEvent(t, now))
		changed = true
	}
	return events, changed
}

// Sweep 是定时器与 acquire 事务的统一入口：先推进让路宽限期，再推进 preempted 重排队。
func Sweep(st *core.State, now time.Time) (events []Event, changed bool) {
	leaseEvents, leaseChanged := SweepLeases(st, now)
	taskEvents, taskChanged := SweepTasks(st, now)
	events = append(leaseEvents, taskEvents...)
	return events, leaseChanged || taskChanged
}

// RequeueReasonAuto / RequeueReasonManual 是 InterruptSnapshot.RequeueReason 的取值。
const (
	RequeueReasonAuto   = "auto"
	RequeueReasonManual = "manual"
)

// Resume 人工恢复一个 preempted 任务：立即回到 approved（可再次 acquire），
// 并清掉连续让路计数与需人工标记（人已经介入，防抖计数不再有意义）。
//
// 返回 (任务, 事件, 是否真的恢复)。任务不存在 / 不是 preempted 时返回 nil。
func Resume(st *core.State, taskID string, now time.Time) (*core.Task, []Event, bool) {
	t := FindTask(st, taskID)
	if t == nil {
		return nil, nil, false
	}
	// 运行中的任务也可能被遗留让路请求标成 needsManual；允许人工只清标记，
	// 不要求它先进入 preempted（否则没有解除路径）。
	if t.Status != core.TaskPreempted {
		if !t.NeedsManual {
			return nil, nil, false
		}
		t.NeedsManual = false
		t.ManualReason = ""
		return t, []Event{{Kind: KindResumed, Detail: map[string]any{
			"taskId": t.ID,
			"title":  t.Title,
			"at":     core.TimeOf(now).Format(),
			"mode":   "clear_manual",
		}}}, true
	}
	t.PreemptCount = 0
	t.NeedsManual = false
	t.ManualReason = ""
	recoverTask(t, now, RequeueReasonManual)
	t.Reason = "人工恢复（让路中断后重新排队）"
	ev := Event{Kind: KindResumed, Detail: map[string]any{
		"taskId": t.ID,
		"title":  t.Title,
		"at":     core.TimeOf(now).Format(),
	}}
	return t, []Event{ev}, true
}

// recoverTask 把 preempted 任务恢复成可排队状态，并在快照上补恢复时间与方式。
func recoverTask(t *core.Task, now time.Time, reason string) {
	at := core.TimeOf(now)
	t.Status = core.TaskApproved
	if t.Interrupt != nil {
		t.Interrupt.RecoveredAt = &at
		t.Interrupt.RequeueReason = reason
	}
}

// requeuedEvent 构造自动重排队事件。
func requeuedEvent(t *core.Task, now time.Time) Event {
	return Event{Kind: KindRequeued, Detail: map[string]any{
		"taskId":       t.ID,
		"title":        t.Title,
		"at":           core.TimeOf(now).Format(),
		"preemptCount": t.PreemptCount,
		"detail":       "让路冷却到期，自动重新进入排队",
	}}
}

// needsManualEvent 构造「需人工处理」事件。
func needsManualEvent(t *core.Task, now time.Time) Event {
	return Event{Kind: KindNeedsManual, Detail: map[string]any{
		"taskId": t.ID,
		"title":  t.Title,
		"reason": t.ManualReason,
		"at":     core.TimeOf(now).Format(),
	}}
}

// preemptReason 生成给人看的让路原因。
func preemptReason(req *core.YieldRequest) string {
	if req == nil {
		return "主动让路：已到安全点释放资源（阶段 1 不杀进程）"
	}
	return fmt.Sprintf("让路中断：%s 请求让路，已到安全点释放（阶段 1 不杀进程）", displayName(req))
}

// displayName 优先用标题，没有就退回 id。
func displayName(req *core.YieldRequest) string {
	if req == nil {
		return ""
	}
	if req.ByTitle != "" {
		return req.ByTitle
	}
	return req.By
}

// copyResources 复制资源映射（快照不能与被让路任务共享底层 map）。
func copyResources(src map[string]int) map[string]int {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]int, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}
