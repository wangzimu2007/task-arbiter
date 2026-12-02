package core

// 规则引擎的数据模型（T24）。
//
// 设计边界（安全红线，见 docs/API-v1.md §规则引擎）：
//   - **触发源只有三类**：探针（VRAM/RAM/CPU/前台/租约状态）、时间（时刻/星期/cron-lite）、
//     事件（acquire/release/task done/task failed/preempt）；
//   - **动作只有五种**，全部复用已有语义：建任务入队、发通知（events 表）、暂停规则、
//     恢复规则、请求让路；
//   - **不允许**任何形式的 shell/命令行执行：动作模型里根本没有「执行命令」这种取值，
//     校验层（internal/ruleengine.Validate）会拒绝未知 kind。
//
// 与 T20/T21 同样的分层：core 只放类型与常量，判定/推进在 internal/ruleengine（纯函数），
// 落库在 internal/store，HTTP 在 internal/api/rules。

// 规则触发源 kind。
const (
	// RuleTriggerProbe 探针触发：每个推进点比较一次探针指标。
	RuleTriggerProbe = "probe"
	// RuleTriggerTime 时间触发：at（每天 HH:MM）/ cron（cron-lite）/ everyMin（每 N 分钟）。
	RuleTriggerTime = "time"
	// RuleTriggerEvent 事件触发：acquire / release / task_done / task_failed / preempt。
	RuleTriggerEvent = "event"
)

// RuleOriginPrefix 是规则创建任务的来源标记前缀（Task.Origin = 前缀 + 规则 id）。
// 规则引擎的动作实现（internal/ruleengine）也引用它做同源去重。
const RuleOriginPrefix = "rule:"

// 规则动作 kind（全部复用已有语义，没有「执行命令」）。
const (
	RuleActionQueueTask   = "queue_task"   // 创建任务进入已有任务队列（走 DAG 依赖/重试字段）
	RuleActionNotify      = "notify"       // 发通知：写 events 表 kind=rule_notify（T35 通知中心读取）
	RuleActionPauseRules  = "pause_rules"  // 暂停规则（停用，enabled=false）
	RuleActionResumeRules = "resume_rules" // 恢复规则（启用，enabled=true）
	RuleActionYield       = "yield"        // 请求让路：给运行中任务发让路请求（复用 T21 语义）
)

// 比较运算符（探针/条件/任务计数共用）。
const (
	RuleOpLT  = "lt"
	RuleOpLTE = "lte"
	RuleOpGT  = "gt"
	RuleOpGTE = "gte"
	RuleOpEQ  = "eq"
)

// 事件触发允许的事件 kind（与 internal/ruleengine 的分发保持一致）。
const (
	RuleEventAcquire   = "acquire"
	RuleEventRelease   = "release"
	RuleEventTaskDone  = "task_done"
	RuleEventTaskFail  = "task_failed"
	RuleEventPreempt   = "preempt"
	RuleEventTaskRetry = "task_retry"
)

// 条件 kind（AND 语义；空条件数组 = 只由触发源决定）。
const (
	ConditionProbe     = "probe"
	ConditionTime      = "time"
	ConditionMode      = "mode"      // 当前时段：available / reserved
	ConditionTaskCount = "taskCount" // 某状态任务数；metric = 状态名（或 all）
	ConditionLease     = "leaseCount"
)

// 规则/任务队列的硬上限（API 校验与文档共用同一组事实来源）。
const (
	// MaxRules 是单库最多规则数：规则每轮都评估，太多会拖慢推进点。
	MaxRules = 200
	// MaxRuleConditions 是单条规则最多条件数（AND）。
	MaxRuleConditions = 8
	// DefaultRuleCooldownSeconds 是规则冷却默认值：没填 cooldown 时用它。
	DefaultRuleCooldownSeconds = 300
	// MaxRuleCooldownSeconds 是冷却上限（24 小时）。
	MaxRuleCooldownSeconds = 24 * 3600
	// MaxRuleRetryDelaySeconds 是任务重试延迟上限（24 小时）。
	MaxRuleRetryDelaySeconds = 24 * 3600
	// MaxTaskDependsOn 是单任务最多依赖数。
	MaxTaskDependsOn = 32
	// MaxTaskAttempts 是重试策略里的尝试次数上限（含首次）。
	MaxTaskAttempts = 20
	// MaxConcurrentTasksLimit 是全局并发上限的可设上限。
	MaxConcurrentTasksLimit = 64
)

// RuleTrigger 描述「什么时候评估这条规则」。
//
// 三种 kind 各用其中一组字段：
//
//	probe: metric/op/value
//	time:  at 或 cron 或 everyMin（三选一），可选 days（1=周一…7=周日）
//	event: event（RuleEventXxx）
type RuleTrigger struct {
	Kind  string   `json:"kind"`
	Probe string   `json:"probe,omitempty"` // vramFreeGB/vramUsedGB/vramUtilPct/ramFreeGB/ramLoadPct/cpuPct/foregroundBusy/leaseCount
	Op    string   `json:"op,omitempty"`    // lt/lte/gt/gte/eq
	Value *float64 `json:"value,omitempty"`

	At       string `json:"at,omitempty"`       // "HH:MM"，每天该时刻触发
	Cron     string `json:"cron,omitempty"`     // cron-lite：分 时 * * 星期（"*/5 * * * *"）
	EveryMin int    `json:"everyMin,omitempty"` // 每 N 分钟触发（cron-lite 的等价简写）
	Days     []int  `json:"days,omitempty"`     // 1=周一…7=周日；空=每天

	Event string `json:"event,omitempty"` // acquire/release/task_done/task_failed/preempt/task_retry
}

// RuleCondition 是触发之后的附加条件（数组内全部满足 = AND）。
type RuleCondition struct {
	Kind   string   `json:"kind"`             // probe/time/mode/taskCount/leaseCount
	Metric string   `json:"metric,omitempty"` // 探针指标 / 任务状态 / 时段取值
	Op     string   `json:"op,omitempty"`     // 比较运算符（time/mode 忽略）
	Value  *float64 `json:"value,omitempty"`
	From   string   `json:"from,omitempty"` // time 条件窗口 "HH:MM"
	To     string   `json:"to,omitempty"`   // "HH:MM"，允许 "24:00"
	Days   []int    `json:"days,omitempty"` // time 条件限定星期
}

// RuleAction 是规则命中后要做的动作。只有五种 kind，参数按 kind 取用。
type RuleAction struct {
	Kind string `json:"kind"`

	// queue_task：创建一个任务进已有队列（字段与 POST /api/tasks 同名同义）。
	// 注意：规则建任务走与人工建任务**完全相同的批准规则**（空闲时段 approved、
	// 保留时段 pending 等人工批准），规则不拥有「绕过批准」的权限。
	TaskTitle   string         `json:"taskTitle,omitempty"`
	TaskKind    string         `json:"taskKind,omitempty"`
	Resources   map[string]int `json:"resources,omitempty"`
	DurationMin int            `json:"durationMin,omitempty"`
	Priority    string         `json:"priority,omitempty"`

	// notify：消息正文（写 events 表，同时被通知中心读取）。
	Message string `json:"message,omitempty"`

	// pause_rules / resume_rules：目标规则 id；空或 ["*"] = 全部规则。
	RuleIDs []string `json:"ruleIds,omitempty"`

	// yield：目标任务 id；空 = 挑当前运行中「最低优先级且可让路」的任务。
	TaskID string `json:"taskId,omitempty"`
}

// Rule 是一条持久化的条件-动作规则。
//
// 字段是规格要求的最小集合：id/name/enabled/trigger/condition/action/cooldown/priority。
// Conditions 对应「condition」（数组 = AND，0 条表示只由 trigger 决定）。
// LastFiredAt / FireCount 是引擎运行时事实（落库，重启后保留冷却与计数）。
type Rule struct {
	ID         string          `json:"id"`
	Name       string          `json:"name"`
	Enabled    bool            `json:"enabled"`
	Trigger    RuleTrigger     `json:"trigger"`
	Conditions []RuleCondition `json:"conditions,omitempty"`
	Action     RuleAction      `json:"action"`
	// CooldownSeconds 是两条触发之间的最小间隔（秒）；0（默认档）表示
	// **分钟级去抖**：同一分钟最多触发一次（所有触发类型），不是「每次推进都触发」。
	CooldownSeconds int `json:"cooldownSeconds"`
	// Priority 越大越先评估（同轮多条规则命中时决定动作顺序）。
	Priority int `json:"priority"`

	CreatedAt Time `json:"createdAt"`
	UpdatedAt Time `json:"updatedAt"`
	// LastFiredAt 是最近一次真正执行动作的时间（冷却与幂等的依据）。
	LastFiredAt *Time `json:"lastFiredAt,omitempty"`
	// FireCount 是累计触发次数（审计/界面用，跨重启保留）。
	FireCount int `json:"fireCount,omitempty"`
}

// FindRule 按 id 找规则（返回指针，便于原地修改）。
func FindRule(rules []Rule, id string) *Rule {
	for i := range rules {
		if rules[i].ID == id {
			return &rules[i]
		}
	}
	return nil
}

// RuleByID 按 id 找规则（值拷贝；找不到返回 ok=false）。
func RuleByID(rules []Rule, id string) (Rule, bool) {
	if r := FindRule(rules, id); r != nil {
		return *r, true
	}
	return Rule{}, false
}
