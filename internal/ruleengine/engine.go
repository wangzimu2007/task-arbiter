package ruleengine

import (
	"math"
	"sort"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// 规则引擎（T24）：推进规则、执行允许的动作。
//
// 与 internal/preempt 同一套分层约定：
//   - **纯函数**：不读时钟（now 由调用方传入）、不写库、不写日志；
//   - 只修改传入的 *core.State（内存），落库由调用方在自己的事务里做；
//   - 返回待写入 events 表的审计事件，由调用方在保存成功后写（旁路语义）。
//
// 幂等/防抖：
//   - 时间触发按「同一分钟只触发一次」去重；
//   - 所有触发都受 cooldownSeconds 冷却约束（0 = 只做同分钟去重）；
//   - queue_task 动作额外做同源去重：同一条规则已经有一个在排队/运行的任务时，
//     不再重复创建（避免调用方拿着未保存的状态重试时重复入队）。
//
// 动作白名单：queue_task / notify / pause_rules / resume_rules / yield。
// **没有**执行 shell/命令行的动作，也不接受未知 kind（Validate 阶段已拒绝）。

// 规则引擎写进 events 表的审计事件 kind（新增 kind 时同步 docs/AUDIT-LOG.md）。
const (
	// KindRuleFired 是一条规则真正执行了动作（所有动作都会记一条）。
	KindRuleFired = "rule_fired"
	// KindRuleNotify 是 notify 动作（T35 通知中心把 events 当数据源之一）。
	KindRuleNotify = "rule_notify"
	// KindRulePaused / KindRuleResumed 是 pause_rules / resume_rules 动作。
	KindRulePaused  = "rule_paused"
	KindRuleResumed = "rule_resumed"
)

// RuleOriginPrefix 是规则创建任务的来源标记（core.Task.Origin = 前缀 + 规则 id）。
// 与 core 里的常量保持同一个值（那里也有一份，便于 API 层判断）。
const RuleOriginPrefix = core.RuleOriginPrefix

// Event 是推进点发生的、可供事件触发规则消费的事件。
//
// 谁产生：API 层的成功状态迁移（acquire → acquire；release → release/task_done/
// task_failed/task_retry；让路 → preempt）。
// 生命周期：只在本次推进调用内有效；不落库（重启会丢未消费的事件，规则本身不受影响）。
type Event struct {
	Kind      string
	TaskID    string
	TaskTitle string
}

// AuditEvent 是引擎产出、由调用方写入 events 表的事件（kind + 可直接序列化的 detail）。
type AuditEvent struct {
	Kind   string
	Detail map[string]any
}

// Fired 是一次规则命中（API 响应与审计共用的事实）。
type Fired struct {
	RuleID   string         `json:"ruleId"`
	RuleName string         `json:"ruleName"`
	Action   string         `json:"action"`
	Detail   map[string]any `json:"detail,omitempty"`
}

// Result 是一次推进的结果。
type Result struct {
	// Changed 表示 state 被改过（调用方需要 Save）；只有 LastFiredAt 变化也算。
	Changed bool
	Fired   []Fired
	Events  []AuditEvent
}

// Advance 推进规则引擎：按优先级顺序评估启用规则，命中且不在冷却期就执行动作。
//
// probes 是本次推进点的探针快照（调用方注入，测试用固定值即可）。
// events 是本次推进点发生的事件（可为空；空时只有 probe/time 触发可能命中）。
func Advance(st *core.State, probes core.ProbeResult, now time.Time, events []Event) Result {
	var res Result
	if st == nil {
		return res
	}
	order := make([]int, 0, len(st.Rules))
	for i := range st.Rules {
		if st.Rules[i].Enabled {
			order = append(order, i)
		}
	}
	if len(order) == 0 {
		return res
	}
	// 高优先级先评估；同优先级按 id 稳定排序（结果确定、可重放）。
	sort.SliceStable(order, func(a, b int) bool {
		ra, rb := st.Rules[order[a]], st.Rules[order[b]]
		if ra.Priority != rb.Priority {
			return ra.Priority > rb.Priority
		}
		return ra.ID < rb.ID
	})

	for _, i := range order {
		r := &st.Rules[i]
		if !r.Enabled {
			continue // 前一条规则可能刚把它暂停
		}
		if !TriggerMatches(st, probes, r.Trigger, now, events) {
			continue
		}
		if !ConditionsMatch(st, probes, r.Conditions, now) {
			continue
		}
		if !CooldownOK(r, now) {
			continue
		}
		detail, extra, applied := applyAction(st, probes, now, r)
		if !applied {
			continue
		}
		firedAt := core.TimeOf(now)
		r.LastFiredAt = &firedAt
		r.FireCount++
		res.Changed = true
		res.Fired = append(res.Fired, Fired{RuleID: r.ID, RuleName: r.Name, Action: r.Action.Kind, Detail: detail})
		res.Events = append(res.Events, extra...)
		res.Events = append(res.Events, AuditEvent{Kind: KindRuleFired, Detail: map[string]any{
			"ruleId":   r.ID,
			"ruleName": r.Name,
			"action":   r.Action.Kind,
			"at":       firedAt.Format(),
			"detail":   detail,
		}})
	}
	return res
}

// TriggerMatches 判断触发源在本次推进点是否命中（不检查条件/冷却）。
func TriggerMatches(st *core.State, probes core.ProbeResult, tr core.RuleTrigger, now time.Time, events []Event) bool {
	switch tr.Kind {
	case core.RuleTriggerProbe:
		v, ok := metricValue(st, probes, tr.Probe)
		if !ok || tr.Value == nil {
			return false
		}
		return compare(tr.Op, v, *tr.Value)
	case core.RuleTriggerTime:
		if !dayAllowed(tr.Days, now) {
			return false
		}
		switch {
		case tr.At != "":
			return atMatches(tr.At, now)
		case tr.Cron != "":
			spec, err := ParseCron(tr.Cron)
			return err == nil && spec.Match(now)
		case tr.EveryMin > 0:
			return now.Minute()%tr.EveryMin == 0
		}
		return false
	case core.RuleTriggerEvent:
		for _, ev := range events {
			if strings.EqualFold(ev.Kind, tr.Event) {
				return true
			}
		}
		return false
	}
	return false
}

// ConditionsMatch 判断条件数组是否全部满足（AND；空数组恒真）。
func ConditionsMatch(st *core.State, probes core.ProbeResult, conds []core.RuleCondition, now time.Time) bool {
	for i := range conds {
		if !conditionMatch(st, probes, conds[i], now) {
			return false
		}
	}
	return true
}

// conditionMatch 判断单条条件。
func conditionMatch(st *core.State, probes core.ProbeResult, c core.RuleCondition, now time.Time) bool {
	switch c.Kind {
	case core.ConditionProbe:
		v, ok := metricValue(st, probes, c.Metric)
		if !ok || c.Value == nil {
			return false // fail-closed：探针读不到 → 不触发
		}
		return compare(c.Op, v, *c.Value)
	case core.ConditionTime:
		days := c.Days
		if len(days) == 0 {
			days = []int{1, 2, 3, 4, 5, 6, 7}
		}
		b := core.Block{Days: days, Start: c.From, End: c.To}
		return b.ActiveAt(nil, now)
	case core.ConditionMode:
		return string(st.Timetable.ModeAt(now)) == c.Metric
	case core.ConditionTaskCount:
		n := countTasks(st, c.Metric)
		if c.Value == nil {
			return false
		}
		return compare(c.Op, float64(n), *c.Value)
	case core.ConditionLease:
		if c.Value == nil {
			return false
		}
		return compare(c.Op, float64(len(st.Leases)), *c.Value)
	}
	return false
}

// CooldownOK 判断规则是否过了冷却期。
//
// 所有触发类型都至少做「同一分钟一次」的分钟级去抖：推进点可能在一分钟内被调用
// 多次（每个成功 acquire 都顺手推进一次），如果 cooldownSeconds=0 表示「不冷却」，
// probe/event 规则会在一分钟内重复建任务/发通知。所以 0 的语义是
// **每分钟最多触发一次**，而不是「每次推进都触发」；要更稀的间隔显式给秒数。
//
// T74 墙钟回拨防护：状态从库里读出来时 Time 已丢失单调读数，只靠墙钟比较。系统
// 时间被往回拨（NTP 校时/手工改时间）后，LastFiredAt 会落在 now 的「未来」，
// 此时分钟字段与 now 不同（例如 10:00 回拨到 09:30），只靠 sameMinute 挡不住，
// 规则会在极短的真实时间内**重复触发**。这里统一把「now 早于上次触发时间」视为
// 回拨窗口：保守阻断，等墙钟追上上次触发时间再继续（跳变本身由 cmd/arbiter 的
// clock_jump 审计暴露，运维可据此判断）。正常运行 now 单调递增，不触发本分支。
func CooldownOK(r *core.Rule, now time.Time) bool {
	if r.LastFiredAt == nil {
		return true
	}
	last := r.LastFiredAt.Std()
	if now.Before(last) {
		// 墙钟回拨：上次触发时间在“未来”，不能把它当成已冷却。
		return false
	}
	if sameMinute(last, now) {
		return false
	}
	if r.CooldownSeconds > 0 && now.Sub(last) < time.Duration(r.CooldownSeconds)*time.Second {
		return false
	}
	return true
}

// sameMinute 判断两个时间是否落在同一分钟。
func sameMinute(a, b time.Time) bool {
	return a.Year() == b.Year() && a.YearDay() == b.YearDay() &&
		a.Hour() == b.Hour() && a.Minute() == b.Minute()
}

// atMatches 判断 now 是否正好是 "HH:MM" 这一分钟。
func atMatches(at string, now time.Time) bool {
	mins, err := core.ParseClock(at)
	if err != nil {
		return false
	}
	return now.Hour()*60+now.Minute() == mins
}

// dayAllowed 判断星期过滤是否放行（空 = 每天）。
func dayAllowed(days []int, now time.Time) bool {
	if len(days) == 0 {
		return true
	}
	day := int(now.Weekday()+6)%7 + 1
	for _, d := range days {
		if d == day {
			return true
		}
	}
	return false
}

// metricValue 从探针/状态里读指标；ok=false 表示读不到（fail-closed）。
//
// leaseCount 来自状态而不是探针（租约数服务自己就知道，且探针挂了也该能判断）。
func metricValue(st *core.State, p core.ProbeResult, metric string) (float64, bool) {
	switch metric {
	case "vramFreeGB":
		if !p.VramOK {
			return 0, false
		}
		return p.VramTotalGB - p.VramUsedGB, true
	case "vramUsedGB":
		if !p.VramOK {
			return 0, false
		}
		return p.VramUsedGB, true
	case "vramUtilPct":
		if !p.VramOK {
			return 0, false
		}
		return float64(p.VramUtilPct), true
	case "ramFreeGB":
		if !p.RamOK {
			return 0, false
		}
		return p.RamFreeGB, true
	case "ramLoadPct":
		if !p.RamOK {
			return 0, false
		}
		return float64(p.RamLoadPct), true
	case "cpuPct":
		if !p.CPUOK {
			return 0, false
		}
		return float64(p.CPUUtilPct), true
	case "foregroundBusy":
		if !p.ForegroundOK {
			return 0, false
		}
		if len(p.Foreground) > 0 {
			return 1, true
		}
		return 0, true
	case "leaseCount":
		if st == nil {
			return 0, false
		}
		return float64(len(st.Leases)), true
	}
	return 0, false
}

// countTasks 统计某状态的任务数（"all" = 全部）。
func countTasks(st *core.State, status string) int {
	if st == nil {
		return 0
	}
	if status == "all" {
		return len(st.Tasks)
	}
	n := 0
	for i := range st.Tasks {
		if string(st.Tasks[i].Status) == status {
			n++
		}
	}
	return n
}

// compare 比较两个浮点数（eq 带回差，避免浮点精度把相等判成不等）。
func compare(op string, left, right float64) bool {
	switch op {
	case core.RuleOpLT:
		return left < right
	case core.RuleOpLTE:
		return left <= right
	case core.RuleOpGT:
		return left > right
	case core.RuleOpGTE:
		return left >= right
	case core.RuleOpEQ:
		return math.Abs(left-right) < 1e-9
	}
	return false
}
