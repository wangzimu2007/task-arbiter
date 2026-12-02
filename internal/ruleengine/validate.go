package ruleengine

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/gpucards"
	"github.com/wangzimu2007/task-arbiter/internal/priority"
)

// 规则校验与规范化（POST /api/rules 的事实来源）。
//
// 安全边界在这里落地：kind 只能是枚举里的取值、动作只能是五种已有语义，
// **没有任何路径能落到「执行命令」**——动作模型里不存在这种取值。

// probeMetrics 是探针指标白名单（触发与条件共用）。
//
// 注意 fail-closed：探针不可用（ok=false）时指标视为「读不到」，规则不触发，
// 绝不把「探针挂了」误判成「VRAM 空出来了」。
var probeMetrics = map[string]bool{
	"vramFreeGB":     true, // 显存空闲（总量-已用）
	"vramUsedGB":     true,
	"vramUtilPct":    true,
	"ramFreeGB":      true, // 内存空闲
	"ramLoadPct":     true,
	"cpuPct":         true,
	"foregroundBusy": true, // 前台是否被游戏占用：1/0
	"leaseCount":     true, // 当前租约数（运行中的任务数）
}

// validOps 是比较运算符白名单。
var validOps = map[string]bool{
	core.RuleOpLT: true, core.RuleOpLTE: true,
	core.RuleOpGT: true, core.RuleOpGTE: true,
	core.RuleOpEQ: true,
}

// validEvents 是事件触发白名单（与 internal/ruleengine 的 Event.Kind 一致）。
var validEvents = map[string]bool{
	core.RuleEventAcquire:   true,
	core.RuleEventRelease:   true,
	core.RuleEventTaskDone:  true,
	core.RuleEventTaskFail:  true,
	core.RuleEventPreempt:   true,
	core.RuleEventTaskRetry: true,
}

// validResourceNames 与 POST /api/tasks 允许的资源名一致。
var validResourceNames = map[string]bool{
	"foreground": true, "gpu": true, "cpu": true, "network": true,
}

// validResourceName 校验规则动作里的资源名：除固定四类外，T49 起接受 GPU 卡键语法
// （gpu:1 / gpu:2 … / igpu）。规则引擎不知道具体机器有几张卡，**存在性**由 acquire
// 按卡模型判定（卡不存在时 acquire 返回 resource_busy + 中文原因），这里只挡语法乱写。
func validResourceName(name string) bool {
	if validResourceNames[name] {
		return true
	}
	return gpucards.IsCardKey(name)
}

// taskStatuses 是 taskCount 条件允许的 metric（任务状态名 + all）。
var taskStatuses = map[string]bool{
	string(core.TaskPending): true, string(core.TaskApproved): true,
	string(core.TaskRunning): true, string(core.TaskPreempted): true,
	string(core.TaskDone): true, string(core.TaskExpired): true,
	string(core.TaskFailed): true, "all": true,
}

// HasEnabledRules 快速判断是否需要推进规则引擎。
//
// 用途：acquire 每个请求都会顺手推一次；库里一条启用规则都没有时直接返回 false，
// 调用方就不必去采一次探针（探针在 Windows 上是真查询，不该为空气付钱）。
func HasEnabledRules(st *core.State) bool {
	if st == nil {
		return false
	}
	for i := range st.Rules {
		if st.Rules[i].Enabled {
			return true
		}
	}
	return false
}

// Normalize 校验并规范化一条规则；返回规范化后的副本（不修改入参）。
//
// now 只用于补 CreatedAt/UpdatedAt 的零值（调用方通常显式传入）。
// 校验失败返回 error，HTTP 层回 400 invalid_param。
func Normalize(r core.Rule, now time.Time) (core.Rule, error) {
	r.Name = strings.TrimSpace(r.Name)
	if r.Name == "" {
		return r, fmt.Errorf("name 必填")
	}
	if len([]rune(r.Name)) > 100 {
		return r, fmt.Errorf("name 最多 100 字符")
	}
	if r.ID == "" {
		return r, fmt.Errorf("id 必填")
	}
	if r.Priority < -100 || r.Priority > 100 {
		return r, fmt.Errorf("priority 必须在 -100..100")
	}
	if r.CooldownSeconds < 0 || r.CooldownSeconds > core.MaxRuleCooldownSeconds {
		return r, fmt.Errorf("cooldownSeconds 必须在 0..%d", core.MaxRuleCooldownSeconds)
	}
	if err := normalizeTrigger(&r.Trigger); err != nil {
		return r, err
	}
	if len(r.Conditions) > core.MaxRuleConditions {
		return r, fmt.Errorf("conditions 最多 %d 条", core.MaxRuleConditions)
	}
	for i := range r.Conditions {
		if err := normalizeCondition(&r.Conditions[i]); err != nil {
			return r, fmt.Errorf("conditions[%d]：%w", i, err)
		}
	}
	if err := normalizeAction(&r.Action); err != nil {
		return r, err
	}
	if r.CreatedAt.IsZero() {
		r.CreatedAt = core.TimeOf(now)
	}
	r.UpdatedAt = core.TimeOf(now)
	return r, nil
}

// normalizeTrigger 校验触发源参数。
func normalizeTrigger(t *core.RuleTrigger) error {
	t.Kind = strings.ToLower(strings.TrimSpace(t.Kind))
	t.Probe = strings.TrimSpace(t.Probe)
	t.Op = strings.ToLower(strings.TrimSpace(t.Op))
	t.At = strings.TrimSpace(t.At)
	t.Cron = strings.TrimSpace(t.Cron)
	t.Event = strings.ToLower(strings.TrimSpace(t.Event))
	switch t.Kind {
	case core.RuleTriggerProbe:
		if !probeMetrics[t.Probe] {
			return fmt.Errorf("trigger.probe 必须是已知探针指标（%s）", joinKeys(probeMetrics))
		}
		if !validOps[t.Op] {
			return fmt.Errorf("trigger.op 必须是 lt/lte/gt/gte/eq")
		}
		if t.Value == nil {
			return fmt.Errorf("trigger.value 必填（阈值）")
		}
		return nil
	case core.RuleTriggerTime:
		set := 0
		if t.At != "" {
			set++
			if _, err := core.ParseClock(t.At); err != nil || t.At == "24:00" {
				return fmt.Errorf("trigger.at 必须是 00:00..23:59 的 HH:MM")
			}
		}
		if t.Cron != "" {
			set++
			if _, err := ParseCron(t.Cron); err != nil {
				return err
			}
		}
		if t.EveryMin > 0 {
			set++
			if t.EveryMin > 1440 {
				return fmt.Errorf("trigger.everyMin 必须在 1..1440")
			}
		}
		if set != 1 {
			return fmt.Errorf("时间触发必须在 at / cron / everyMin 里恰好给一个")
		}
		return normalizeDays(&t.Days)
	case core.RuleTriggerEvent:
		if !validEvents[t.Event] {
			return fmt.Errorf("trigger.event 必须是 %s 之一", joinKeys(validEvents))
		}
		return nil
	default:
		return fmt.Errorf("trigger.kind 必须是 probe/time/event")
	}
}

// normalizeDays 校验星期数组（1=周一…7=周日），并去重排序。
func normalizeDays(days *[]int) error {
	if len(*days) == 0 {
		return nil
	}
	seen := map[int]bool{}
	out := make([]int, 0, len(*days))
	for _, d := range *days {
		if d < 1 || d > 7 {
			return fmt.Errorf("days 取值必须是 1..7（1=周一）")
		}
		if seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, d)
	}
	sort.Ints(out)
	*days = out
	return nil
}

// normalizeCondition 校验单条条件。
func normalizeCondition(c *core.RuleCondition) error {
	c.Kind = strings.ToLower(strings.TrimSpace(c.Kind))
	c.Metric = strings.TrimSpace(c.Metric)
	c.Op = strings.ToLower(strings.TrimSpace(c.Op))
	c.From = strings.TrimSpace(c.From)
	c.To = strings.TrimSpace(c.To)
	switch c.Kind {
	case core.ConditionProbe:
		if !probeMetrics[c.Metric] {
			return fmt.Errorf("probe 条件 metric 必须是已知探针指标")
		}
		if !validOps[c.Op] {
			return fmt.Errorf("probe 条件 op 必须是 lt/lte/gt/gte/eq")
		}
		if c.Value == nil {
			return fmt.Errorf("probe 条件 value 必填")
		}
		return nil
	case core.ConditionTime:
		if c.From == "" || c.To == "" {
			return fmt.Errorf("time 条件需要 from/to（HH:MM）")
		}
		f, err1 := core.ParseClock(c.From)
		t, err2 := core.ParseClock(c.To)
		if err1 != nil || err2 != nil {
			return fmt.Errorf("time 条件 from/to 必须是 HH:MM")
		}
		if f == t {
			return fmt.Errorf("time 条件的 from/to 不能相同")
		}
		return normalizeDays(&c.Days)
	case core.ConditionMode:
		c.Metric = strings.ToLower(c.Metric)
		if c.Metric != "available" && c.Metric != "reserved" {
			return fmt.Errorf(`mode 条件 metric 必须是 "available" 或 "reserved"`)
		}
		return nil
	case core.ConditionTaskCount:
		c.Metric = strings.ToLower(c.Metric)
		if c.Metric == "" {
			c.Metric = "all"
		}
		if !taskStatuses[c.Metric] {
			return fmt.Errorf("taskCount 条件 metric 必须是任务状态名或 all")
		}
		if !validOps[c.Op] {
			return fmt.Errorf("taskCount 条件 op 必须是 lt/lte/gt/gte/eq")
		}
		if c.Value == nil {
			return fmt.Errorf("taskCount 条件 value 必填")
		}
		return nil
	case core.ConditionLease:
		if !validOps[c.Op] {
			return fmt.Errorf("leaseCount 条件 op 必须是 lt/lte/gt/gte/eq")
		}
		if c.Value == nil {
			return fmt.Errorf("leaseCount 条件 value 必填")
		}
		return nil
	default:
		return fmt.Errorf("condition.kind 必须是 probe/time/mode/taskCount/leaseCount")
	}
}

// RuleP1ForbiddenReason 是「规则 queue_task 不允许 P-1」的固定原因文案。
//
// T22 加固第二轮复审 P0-2：规则创建入口（POST /api/rules）原先接受 priority=P-1，
// 配合 /api/rules/run 就能自助产生 P-1 任务（P-1 是人工钦定的最高档、独占强杀发起权，
// 只能由桌面端人工设置）。保存时直接拒绝；运行期再对历史规则做降档兜底
// （见 queueTaskAction），两道闸都不允许规则产出 P-1。
const RuleP1ForbiddenReason = "action.priority 不允许 P-1：P-1 是人工钦定的最高档，只能在桌面端任务列表里手动钉住"

// normalizeAction 校验并补默认值，同时守住「动作只能是已有语义」这条边界。
func normalizeAction(a *core.RuleAction) error {
	a.Kind = strings.ToLower(strings.TrimSpace(a.Kind))
	switch a.Kind {
	case core.RuleActionQueueTask:
		a.TaskTitle = strings.TrimSpace(a.TaskTitle)
		if len([]rune(a.TaskTitle)) > 200 {
			return fmt.Errorf("action.taskTitle 最多 200 字符")
		}
		a.TaskKind = strings.TrimSpace(a.TaskKind)
		if a.TaskKind == "" {
			a.TaskKind = "file"
		}
		if len(a.Resources) == 0 {
			a.Resources = map[string]int{"cpu": 1}
		}
		for k, n := range a.Resources {
			if !validResourceName(k) {
				return fmt.Errorf("action.resources 未知资源 %s（只允许 foreground/gpu/cpu/network 或 GPU 卡键 gpu:N/igpu）", k)
			}
			if n <= 0 {
				return fmt.Errorf("action.resources 数量必须大于 0")
			}
		}
		if a.DurationMin == 0 {
			a.DurationMin = 30
		}
		if a.DurationMin < 1 || a.DurationMin > 1440 {
			return fmt.Errorf("action.durationMin 必须在 1..1440")
		}
		if a.Priority != "" {
			tier, ok := priority.NormalizeTier(a.Priority)
			if !ok {
				return fmt.Errorf("action.priority 必须是 P-1/P0/P1/P2/P3 或空")
			}
			if tier == priority.TierPinned {
				return fmt.Errorf("%s", RuleP1ForbiddenReason)
			}
			a.Priority = tier
		}
		return nil
	case core.RuleActionNotify:
		a.Message = strings.TrimSpace(a.Message)
		if a.Message == "" {
			return fmt.Errorf("action.message 必填（通知正文）")
		}
		if len([]rune(a.Message)) > 500 {
			return fmt.Errorf("action.message 最多 500 字符")
		}
		return nil
	case core.RuleActionPauseRules, core.RuleActionResumeRules:
		if len(a.RuleIDs) > 50 {
			return fmt.Errorf("action.ruleIds 最多 50 个")
		}
		out := make([]string, 0, len(a.RuleIDs))
		seen := map[string]bool{}
		for _, id := range a.RuleIDs {
			id = strings.TrimSpace(id)
			if id == "" {
				return fmt.Errorf("action.ruleIds 里有空 id")
			}
			if seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, id)
		}
		a.RuleIDs = out
		return nil
	case core.RuleActionYield:
		a.TaskID = strings.TrimSpace(a.TaskID)
		return nil
	default:
		return fmt.Errorf("action.kind 必须是 queue_task/notify/pause_rules/resume_rules/yield")
	}
}

// joinKeys 把 map 的 key 拼成稳定的逗号串（错误信息用）。
func joinKeys(m map[string]bool) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, "/")
}

// ValidateRuleTargets 校验 pause/resume 的目标规则 id 是否存在（需要整份规则表）。
//
// "*" 表示全部规则，永远合法。返回第一个不存在的 id。
func ValidateRuleTargets(rules []core.Rule, action core.RuleAction) error {
	if action.Kind != core.RuleActionPauseRules && action.Kind != core.RuleActionResumeRules {
		return nil
	}
	for _, id := range action.RuleIDs {
		if id == "*" {
			continue
		}
		if core.FindRule(rules, id) == nil {
			return fmt.Errorf("action.ruleIds 指向不存在的规则：%s", id)
		}
	}
	return nil
}
