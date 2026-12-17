package core

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Time 是"本地无时区时间"，与 v1 的约定一致：
//
//	v1 的 state.json / API 里全是 "2026-11-30T20:18:43" 这种不带时区的时间戳，
//	用 time.Time 默认的 RFC3339 解析会失败，所以这里统一用 Time 收发。
type Time struct{ time.Time }

// TimeOf 把标准 time.Time 包成 Time。
func TimeOf(t time.Time) Time { return Time{t} }

// TimePtr 返回 Time 指针（keepUntil 等可选时间字段用）。
func TimePtr(t time.Time) *Time { x := Time{t}; return &x }

// Std 取出标准 time.Time（给 time 包函数用）。
func (t Time) Std() time.Time { return t.Time }

// Format 用 v1 的格式输出。
func (t Time) Format() string { return t.Time.Format("2006-01-02T15:04:05") }

// MarshalJSON 按 v1 格式序列化（无时区）。
func (t Time) MarshalJSON() ([]byte, error) {
	return json.Marshal(t.Format())
}

// UnmarshalJSON 容忍多种格式：v1 的本地时间、RFC3339、带毫秒。
func (t *Time) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	if s == "" || s == "null" {
		t.Time = time.Time{}
		return nil
	}
	layouts := []string{
		"2006-01-02T15:04:05",
		"2006-01-02T15:04:05.000",
		time.RFC3339Nano,
		time.RFC3339,
	}
	for _, l := range layouts {
		if v, err := time.ParseInLocation(l, s, time.Local); err == nil {
			t.Time = v
			return nil
		}
	}
	return fmt.Errorf("无法解析时间：%q", s)
}

// Now 返回当前本地时间。
func Now() Time { return TimeOf(time.Now()) }

// Policy 是时间块的策略：free=可用（自动化能跑），busy=保留（要批准）。
type Policy string

const (
	PolicyFree Policy = "free"
	PolicyBusy Policy = "busy"
)

// Automation 是“允不允许自动化程序使用”的显式覆盖层，独立于 presence(busy/free)。
// 空 = inherit：free 时全放行，busy 时只放行 light 任务。
type Automation string

const (
	AutomationInherit    Automation = ""
	AutomationOpen       Automation = "open"       // 全部自动化可自动
	AutomationBackground Automation = "background" // 后台可自动；foreground 需 fresh 批准
	AutomationLight      Automation = "light"      // 仅 light 自动
	AutomationAsk        Automation = "ask"        // 全部需要 fresh 批准
	AutomationClosed     Automation = "closed"     // 自动化禁止，manual/签到例外
)

func NormalizeAutomation(a Automation) Automation {
	switch Automation(strings.ToLower(strings.TrimSpace(string(a)))) {
	case AutomationOpen, AutomationBackground, AutomationLight, AutomationAsk, AutomationClosed:
		return Automation(strings.ToLower(strings.TrimSpace(string(a))))
	default:
		return AutomationInherit
	}
}

// automationRank 越大越保守；用于重叠块的确定性裁决。
func automationRank(a Automation) int {
	switch NormalizeAutomation(a) {
	case AutomationClosed:
		return 5
	case AutomationAsk:
		return 4
	case AutomationLight:
		return 3
	case AutomationBackground:
		return 2
	case AutomationOpen:
		return 1
	default:
		return 0
	}
}

// WeekSet 兼容两种写法（v1 实际数据里两种都出现过）：
//
//	[15,16,17,18,19]   具体周次数组（v1 的 calendar 里是这种）
//	"1-16" / "单周" / "双周"  范围/奇偶规则
type WeekSet struct {
	Spec string
	List []int
}

// WeekSpec 用规则字符串构造。
func WeekSpec(s string) WeekSet { return WeekSet{Spec: s} }

// UnmarshalJSON 先看是不是数组，再看是不是字符串。
func (w *WeekSet) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "null" || s == "" || s == `""` {
		*w = WeekSet{}
		return nil
	}
	if strings.HasPrefix(s, "[") {
		var list []int
		if err := json.Unmarshal(b, &list); err != nil {
			return err
		}
		*w = WeekSet{List: list}
		return nil
	}
	var spec string
	if err := json.Unmarshal(b, &spec); err != nil {
		return err
	}
	*w = WeekSet{Spec: spec}
	return nil
}

// MarshalJSON 原样回写：有列表就写列表，否则写规则字符串。
func (w WeekSet) MarshalJSON() ([]byte, error) {
	if len(w.List) > 0 {
		return json.Marshal(w.List)
	}
	if w.Spec != "" {
		return json.Marshal(w.Spec)
	}
	return []byte("null"), nil
}

// Matches 判断第 week 周是否命中。
func (w WeekSet) Matches(week int) bool {
	if len(w.List) > 0 {
		for _, x := range w.List {
			if x == week {
				return true
			}
		}
		return false
	}
	return WeekMatches(w.Spec, week)
}

// IsEmpty 表示"不限周次"。
func (w WeekSet) IsEmpty() bool { return len(w.List) == 0 && strings.TrimSpace(w.Spec) == "" }

// Block 是时间块，对应 v1 的 calendar（away→free）与 reserved（busy）。
type Block struct {
	ID string `json:"id"`
	// Date 是一次性事件的 YYYY-MM-DD；非空时只在该日生效，忽略 Days/Weeks。
	Date       string     `json:"date,omitempty"`
	Days       []int      `json:"days"`  // 1=周一 … 7=周日
	Start      string     `json:"start"` // "HH:MM"
	End        string     `json:"end"`   // "HH:MM"，允许 "24:00"
	Policy     Policy     `json:"policy"`
	Automation Automation `json:"automation,omitempty"`
	Weeks      WeekSet    `json:"weeks,omitempty"`
	Label      string     `json:"label,omitempty"`
	// v1 的课表有前后两个缓冲（课前提前进、课后留时间），单字段表达不了，所以分开。
	BufferBefore int    `json:"bufferBefore,omitempty"` // 分钟
	BufferAfter  int    `json:"bufferAfter,omitempty"`  // 分钟
	Source       string `json:"source,omitempty"`       // manual / semester / import / compat
	// Color 是桌面课表的自定义底色（"#rrggbb"）。空 = 按课程名自动配色。
	// 只影响桌面显示，不参与调度判定；v1 没有这个字段，读 state 时忽略即可。
	Color string `json:"color,omitempty"`
	// Priority 是重叠裁决的显式优先级；越大越优先。0 = 未设置（按默认规则）。
	// 合法范围 -100..100（API 校验）。这类重叠以前靠"块在数组里的顺序"裁决，
	// 用户改配置会静默改变行为；有了它，重叠结果只由规则决定（见 docs/TIMETABLE-POLICY.md）。
	Priority int `json:"priority,omitempty"`
}

// Timetable 是一周的时间表。课表为空时只看 DefaultPolicy。
type Timetable struct {
	Blocks        []Block `json:"blocks"`
	DefaultPolicy Policy  `json:"defaultPolicy"`
	TermStart     string  `json:"termStart,omitempty"` // YYYY-MM-DD，第 1 周周一
}

// Resource 是一个资源槽的容量定义。
type Resource struct {
	Capacity int    `json:"capacity"`
	Label    string `json:"label,omitempty"`
	Color    string `json:"color,omitempty"`
}

// TaskStatus 是任务状态机的取值。
type TaskStatus string

const (
	TaskPending  TaskStatus = "pending"
	TaskApproved TaskStatus = "approved"
	TaskRunning  TaskStatus = "running"
	// TaskPreempted 是「让路中断」状态（T21 抢占阶段 1）：持有者收到让路请求、到安全点
	// 主动释放后进入。阶段 1 不杀进程，所以进程可能还在跑；任务本身暂停排队，等待冷却到期
	// 自动重排队，或被人工 resume。状态机见 docs/API-v1.md。
	TaskPreempted TaskStatus = "preempted"
	TaskDone      TaskStatus = "done"
	TaskExpired   TaskStatus = "expired"
	// TaskFailed 是「重试用尽后放弃」的终态（T24 任务队列 DAG）。
	// 只有显式声明了重试策略（maxAttempts > 1）的任务才会进入这个状态：
	// 没有重试策略的任务保持 v1 语义（release 一律 done），A/B 契约不变。
	TaskFailed TaskStatus = "failed"
)

// Task 对应 v1 /api/tasks 的记录。
type Task struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Kind     string `json:"kind"`
	Priority string `json:"priority"`
	// ExclusiveGPU 表示该任务要求整卡独占（本地 LLM/媒体重任务）。
	// 由服务端受控入口设置；普通 /api/tasks 也会保留该字段，但只影响资源准入。
	ExclusiveGPU bool `json:"exclusiveGpu,omitempty"`
	// ---- generic holder 元数据（manual-engine / queue-batch / local-model）----
	HolderKind string `json:"holderKind,omitempty"`
	// KeepUntil 是桌面设定的“保留到”时间；到期前保持 lease 不早于该时间。
	KeepUntil   *Time  `json:"keepUntil,omitempty"`
	Engine      string `json:"engine,omitempty"`
	OwnerDomain string `json:"ownerDomain,omitempty"`
	Port        int    `json:"port,omitempty"`
	// runtime batch 元数据：一个 batch 对应一个 task/lease；batchId 幂等。
	BatchID        string `json:"batchId,omitempty"`
	OnBehalfOf     string `json:"onBehalfOf,omitempty"`
	MaxConcurrent  int    `json:"maxConcurrent,omitempty"`
	EstimatedItems int    `json:"estimatedItems,omitempty"`
	Manual         bool   `json:"manual"`
	// 前台接管意图（P0）：空/avoid=普通前台任务；takeover=明确接管用户当前前台。
	ForegroundIntent string `json:"foregroundIntent,omitempty"`
	// TargetPID 是本次要驱动的已存在进程（可选；用于 takeover 身份校验）。
	TargetPID   int  `json:"targetPid,omitempty"`
	Preapproved bool `json:"preapproved"`
	// PreapprovedSource 是服务端派生的来源（registry/desktop/grant）；空=不可信。
	PreapprovedSource string `json:"preapprovedSource,omitempty"`
	// GrantID 是 U3 短时授权来源（可选；仅审计/追踪，不替代 approvalScope）。
	GrantID     string         `json:"grantId,omitempty"`
	Resources   map[string]int `json:"resources"`
	DurationMin int            `json:"durationMin"`
	// CARD-A Phase1/2：network 显式等级与速率预算（都可选；空/0 走启发式）。
	NetworkClass string     `json:"networkClass,omitempty"`
	NetworkKBps  float64    `json:"networkKBps,omitempty"`
	VramGB       *float64   `json:"vramGB,omitempty"`
	RamGB        *float64   `json:"ramGB,omitempty"`
	Status       TaskStatus `json:"status"`
	Reason       string     `json:"reason,omitempty"`
	LeaseID      string     `json:"leaseId,omitempty"`
	ApprovedAt   *Time      `json:"approvedAt,omitempty"`
	// ApprovalScope 是批准时的时间表 revision；时间表变更后旧批准自动失效。
	// 空值兼容历史数据（旧批准没有 scope，仍按 60 分钟新鲜度处理）。
	ApprovalScope string `json:"approvalScope,omitempty"`
	// ApprovalTTLMin 是人工批准的有效分钟数；0/缺省=旧语义 60 分钟。
	ApprovalTTLMin int      `json:"approvalTtlMin,omitempty"`
	// ApprovalInvalidatedAt 记录批准因过期/负年龄/未来/scope 变化而失效的时刻（R2-18 / B5）。
	// 失效时 ApprovedAt 被清空但任务状态仍为 approved（保持 409 pending_reserved 语义）；
	// 只有带此标记的 approved 任务允许重新 /api/approve（避免把普通已批准任务变成可再批）。
	ApprovalInvalidatedAt *Time `json:"approvalInvalidatedAt,omitempty"`
	CreatedAt             Time  `json:"createdAt"`
	Warnings       []string `json:"warnings,omitempty"`

	// ---- T20 任务优先级：下面四个是「读时计算」字段，**不落库** ----
	//
	// 存储层只保存用户输入（Priority 等）；/api/state 与写接口的响应在返回前用
	// internal/priority.Enrich 现场填充这四个字段。带 omitempty：分数为 0 / 无明细时
	// 不出现，老客户端读到的字节与加字段前一致。
	PriorityScore int `json:"priorityScore,omitempty"`
	// PriorityReasons 是加减分明细（每条形如「签到类 +50」），供界面解释排序结果。
	PriorityReasons []string `json:"priorityReasons,omitempty"`
	// PriorityTier 是最终生效档位 P-1/P0/P1/P2/P3（人工钉住优先，否则由分数映射）。
	PriorityTier string `json:"priorityTier,omitempty"`
	// PrioritySource 是生效档位的来源：auto=机器判断，explicit=人工钉住。
	PrioritySource string `json:"prioritySource,omitempty"`

	// ---- T21 抢占阶段 1：让路中断（preempted）----
	//
	// 这些字段会落库（属于任务生命周期事实，不是读时计算）。全部 omitempty：
	// 从没让过路的任务，响应字节与加字段前一致。
	// 语义与恢复规则见 docs/API-v1.md。
	PreemptedAt   *Time  `json:"preemptedAt,omitempty"`
	PreemptReason string `json:"preemptReason,omitempty"`
	// PreemptedBy 是请求让路的那个任务（"标题" 或 id）；主动释放时为空。
	PreemptedBy string `json:"preemptedBy,omitempty"`
	// PreemptCount 是同一任务累计被让路的次数；用于指数退避与「超限转人工」防抖。
	// 人工 resume 会清零。
	PreemptCount int `json:"preemptCount,omitempty"`
	// NeedsManual 表示这个任务已停止自动恢复、需要人工处理（阶段 1 不杀进程）。
	NeedsManual  bool   `json:"needsManual,omitempty"`
	ManualReason string `json:"manualReason,omitempty"`
	// Interrupt 是最近一次让路的中断快照（恢复后仍保留，便于审计/界面解释）。
	Interrupt *InterruptSnapshot `json:"interrupt,omitempty"`
	// ForceKill 是最近一次强制终止的结果（T22 抢占阶段 2）。成功/部分失败都留档：
	// 成功时界面从这里解释「杀了几个进程」，失败时这里是「为什么没杀干净、要人工处理」。
	ForceKill *ForceKillRecord `json:"forceKill,omitempty"`

	// ---- T24 任务队列 DAG：依赖 / 并发 / 重试 ----
	//
	// 全部 omitempty：没用到 DAG 的任务，响应字节与加字段前完全一致。
	// 语义见 docs/API-v1.md「任务队列 DAG」。
	//
	// DependsOn 是前驱任务 id 列表：只有全部前驱 done，本任务才允许 acquire；
	// 前驱失败（failed）时本任务会被级联标成 failed（依赖失败即放弃，可人工重建）。
	DependsOn []string `json:"dependsOn,omitempty"`
	// MaxAttempts 是「含首次」的尝试次数：<=1 或 0 = 不重试（v1 语义）。
	// >1 时 release result=failed 会按重试策略重新排队，用尽后转 failed。
	MaxAttempts int `json:"maxAttempts,omitempty"`
	// Attempts 是已经失败的次数（只有启用重试策略的任务会累加）。
	Attempts int `json:"attempts,omitempty"`
	// RetryDelaySec 是失败后重新排队的延迟秒数；0 = 默认 60。
	RetryDelaySec int `json:"retryDelaySec,omitempty"`
	// NextRetryAt 是下一次允许开始的时间点：到点前 acquire 返回 retry_pending。
	NextRetryAt *Time `json:"nextRetryAt,omitempty"`
	// ResetAt 是最近一次人工重置（POST /api/tasks/reset）的时刻；只用于清理时的
	// “近期活动”保护（S1-B），不参与调度；omitempty 旧数据/响应字节不变。
	ResetAt *Time `json:"resetAt,omitempty"`
	// RequeuedAt 是失败后重新排队（taskqueue.ApplyRetry 设置 NextRetryAt）的时刻；
	// 用于近期活动保护；仅 approved 重试等待期有值，成功/耗尽/重置时清理。
	RequeuedAt *Time `json:"requeuedAt,omitempty"`
	// FailureReason 是最近一次失败/放弃的原因（给人看）。
	FailureReason string `json:"failureReason,omitempty"`
	// LastResult 是最近一次 release 上报的原始 result（v1 语义里普通任务仍记 done，
	// 但调用方/反馈接口可以看到它实际上报了什么）。
	LastResult string `json:"lastResult,omitempty"`
	// ReportedFailure 是「release result=failed 但未启用重试」时保留的失败事实：
	// 状态仍是 done（v1 契约），但通知/反馈接口可以据此告诉发起方任务报告失败。
	ReportedFailure string `json:"reportedFailure,omitempty"`
	// Origin 标记任务来源：空 = 人工/脚本创建；"rule:<规则id>" = 规则动作建的任务。
	Origin string `json:"origin,omitempty"`

	// ---- T49 多 GPU 按卡分配 ----
	//
	// GPUCard 是 acquire 时实际落到的那张卡的资源键（gpu / gpu:1 / igpu），
	// GPUCardName 是同一张卡的人话名称（"NVIDIA GeForce RTX 5090"）。
	//
	// 全部 omitempty：单卡机器/无设备事实时为空，响应字节与加字段前一致。
	// 任务上记录的是「最近一次运行用的卡」，用于界面/审计解释；真正的占用以
	// Lease 上的同名字段为准（重试可能换卡）。
	GPUCard     string `json:"gpuCard,omitempty"`
	GPUCardName string `json:"gpuCardName,omitempty"`
}

// YieldRequest 记录"谁在请你让路"。
type YieldRequest struct {
	By      string `json:"by"`
	ByTitle string `json:"byTitle"`
	At      Time   `json:"at"`

	// ---- T21 抢占阶段 1：宽限期 ----
	//
	// Deadline 是宽限期截止时间：持有者在这之前到安全点释放算正常让路；过了截止时间
	// 仍未让路 → TimedOut，阶段 1 不杀进程，只把持有者任务标成「需人工处理」。
	// 老数据没有这两个字段（omitempty），按「没有宽限期」处理。
	Deadline *Time `json:"deadline,omitempty"`
	TimedOut bool  `json:"timedOut,omitempty"`
}

// InterruptSnapshot 是让路中断快照（T21 抢占阶段 1）。
//
// 任务在安全点让出资源时，把它当时的关键状态留档（任务/租约/让路请求/资源/时间点），
// 恢复（自动重排队或人工 resume）时据此回到「可重跑」状态；快照只记录事实，
// 不包含任何恢复动作，也不杀进程。
type InterruptSnapshot struct {
	TaskID string `json:"taskId"`
	// LeaseID 是让路前持有的租约；主动释放（没有让路请求）时同样记录。
	LeaseID string `json:"leaseId,omitempty"`
	// StatusBefore 是进入 preempted 之前的任务状态（正常是 running）。
	StatusBefore TaskStatus `json:"statusBefore,omitempty"`
	// Resources 是让出时占用的资源槽（恢复后重新 acquire 要按它来）。
	Resources map[string]int `json:"resources,omitempty"`
	// YieldRequested 是触发这次让路的请求（主动释放时为空）。
	YieldRequested *YieldRequest `json:"yieldRequested,omitempty"`
	// At 是进入 preempted 的时刻。
	At Time `json:"at"`
	// RequeueAt 是自动重排队的时刻（冷却 + 指数退避，防两个任务无限互让）。
	RequeueAt Time `json:"requeueAt"`
	// RecoveredAt 是恢复（自动重排队 / 人工 resume）的时刻；空 = 尚未恢复。
	RecoveredAt *Time `json:"recoveredAt,omitempty"`
	// RequeueReason 记录恢复方式："auto"（冷却到期自动重排队）/ "manual"（人工 resume）。
	RequeueReason string `json:"requeueReason,omitempty"`

	// ---- T22 抢占阶段 2：强制终止 ----
	//
	// ForceKilled 表示这次让路是「宽限期后强制终止」的结果（不是持有者主动让路）。
	// 快照里保留发起方、终止结果与当时的进程树，恢复/审计时能解释清楚发生了什么。
	ForceKilled bool `json:"forceKilled,omitempty"`
	// ForceKill 是强杀结果（成功/部分失败都记）；nil = 不是强杀产生的中断。
	ForceKill *ForceKillRecord `json:"forceKill,omitempty"`
	// ProcessReport 是强杀时租约上的进程树上报（归属校验的事实来源）。
	ProcessReport *ProcessReport `json:"processReport,omitempty"`
}

// ProcessRef 是一个被上报/被终止的进程引用。
//
// StartedAt 是 Windows 的进程创建时间：PID 会被系统复用，只凭 PID 杀进程可能误杀
// 一个新进程，所以归属校验必须同时比对启动时间（见 internal/preempt.PlanForceKill）。
type ProcessRef struct {
	PID  int    `json:"pid"`
	Name string `json:"name,omitempty"`
	// StartedAt 是进程启动时间；取不到时为空（老/精简 wrapper 可能不报）。
	StartedAt *Time `json:"startedAt,omitempty"`
}

// ProcessReport 是 wrap-task 在启动子进程后上报的「本次运行进程树」快照（T22）。
//
// 它只描述事实：根进程（wrapper 实际执行目标脚本的那个子进程）+ 其子进程列表 +
// 上报时间。服务端不盲信客户端时间：ReportedAt 由服务端落库时填写，用于校验
// 「根进程在上报之前就存在」，从而挡住 PID 复用。
type ProcessReport struct {
	TaskID  string `json:"taskId"`
	LeaseID string `json:"leaseId,omitempty"`
	// Root 是本次运行的根进程（wrap-task 直接启动的目标脚本进程）。
	Root ProcessRef `json:"root"`
	// Children 是上报时根进程树里的子进程（不含根）。
	Children []ProcessRef `json:"children,omitempty"`
	// ReportedAt 是服务端收到上报的时刻。
	ReportedAt Time `json:"reportedAt"`
	// Source 是上报来源（当前只有 "wrap-task"；便于以后区分手动/测试上报）。
	Source string `json:"source,omitempty"`
}

// KillResult 是强制终止一个进程的结果。
type KillResult struct {
	PID  int    `json:"pid"`
	Name string `json:"name,omitempty"`
	// Error 为空表示已成功终止；非空是 TerminateProcess 的失败原因。
	Error string `json:"error,omitempty"`
}

// ForceKillRecord 是一次「宽限期后强制终止」的结果（T22 抢占阶段 2）。
//
// 成功：任务进入 preempted，按冷却自动重排队；部分/全部失败：任务标 needsManual，
// 不清租约，**不假装成功**（失败原因逐 PID 留在 Failed 里）。
type ForceKillRecord struct {
	At Time `json:"at"`
	// ByTaskID / ByTitle 是发起强杀的 P-1 任务（人工钦定的最高档）。
	ByTaskID string `json:"byTaskId,omitempty"`
	ByTitle  string `json:"byTitle,omitempty"`
	// Actor 是触发入口：desktop（用户点确认）/ api（脚本调用）。
	Actor string `json:"actor,omitempty"`
	// Confirmed 表示调用方显式确认过（API 层强制要求 confirm=true）。
	Confirmed bool `json:"confirmed"`
	// Success 表示进程树已全部终止并且租约已释放。
	Success bool `json:"success"`
	// Partial 表示部分进程终止失败（此时任务会被标 needsManual）。
	Partial bool `json:"partial,omitempty"`
	// AlreadyExited 表示目标进程树在强杀前已全部退出（无需终止）。
	AlreadyExited bool `json:"alreadyExited,omitempty"`
	// Killed / Failed 分别是成功与失败的进程（按终止顺序）。
	Killed []KillResult `json:"killed,omitempty"`
	Failed []KillResult `json:"failed,omitempty"`
	// Rejected 是上报里因启动时间不符被拒的进程（可能是 PID 复用），
	// 它们没有被终止；非空说明上报之后进程树已发生变化。
	Rejected []ProcessRef `json:"rejected,omitempty"`
	// Reason 是给人看的结果说明（成功/失败都会写）。
	Reason string `json:"reason,omitempty"`
}

// Lease 是资源租约。过期后仍占槽直到宽限结束（或持有进程已死）。
type Lease struct {
	ID             string         `json:"id"`
	TaskID         string         `json:"taskId"`
	Title          string         `json:"title"`
	BatchID        string         `json:"batchId,omitempty"`
	OnBehalfOf     string         `json:"onBehalfOf,omitempty"`
	MaxConcurrent  int            `json:"maxConcurrent,omitempty"`
	EstimatedItems int            `json:"estimatedItems,omitempty"`
	Resources      map[string]int `json:"resources"`
	// CPUSlotExempt 固化发租时的槽位豁免。保留 CPU 声明，旧租约缺省仍计入槽位。
	CPUSlotExempt bool `json:"cpuSlotExempt,omitempty"`
	// NetworkWeight 是 CARD-A 的 network 权重（stream .8 / bulk .6 / normal .15 / light .01）；
	// 0=旧租约按 stream 兼容。
	NetworkWeight float64 `json:"networkWeight,omitempty"`
	NetworkClass  string  `json:"networkClass,omitempty"`
	NetworkKBps   float64 `json:"networkKBps,omitempty"`
	HolderPID     int     `json:"holderPid,omitempty"`
	// TargetPID/ForegroundMode 是 P0 前台接管的归属事实；旧租约为空/零值。
	TargetPID      int           `json:"targetPid,omitempty"`
	ForegroundMode string        `json:"foregroundMode,omitempty"`
	StartedAt      Time          `json:"startedAt"`
	ExpiresAt      Time          `json:"expiresAt"`
	Expired        bool          `json:"expired,omitempty"`
	ExpiredAt      *Time         `json:"expiredAt,omitempty"`
	Overrun        bool          `json:"overrun,omitempty"`
	Renews         int           `json:"renews,omitempty"`
	YieldRequested *YieldRequest `json:"yieldRequested,omitempty"`
	// ---- T22 抢占阶段 2：进程树上报 ----
	//
	// ProcessReport 是持有者上报的「本次运行进程树」；强制终止前先拿它做归属校验，
	// 没有上报（老 wrapper）就不允许强杀（详见 docs/API-v1.md）。
	ProcessReport *ProcessReport `json:"processReport,omitempty"`

	// ---- T22 加固第一轮：调用方身份 + 上报令牌 ----
	//
	// ReportTokenHash 是 acquire 时下发的一次性上报令牌的 SHA-256 哈希（hex）。
	// **json:"-"**：绝不进 /api/state、不落库、不进日志 —— 明文令牌只在 acquire
	// 响应里返回一次，服务端只留哈希做恒定时间比较（详见 docs/API-v1.md）。
	//
	// 注意：状态每次请求都从 DB 重新 Load，本字段因此是**内存态**；服务端另有一份
	// 「leaseId → 哈希」的内存索引（apibase.Server.reportTokenHashes）在租约存活期间
	// 做校验。服务重启会让旧令牌全部失效（fail-closed：旧租约不能上报，需重新 acquire）。
	ReportTokenHash string `json:"-"`

	// SuggestedCores 是自动绑定时**实际设置到持有进程**的核组（T46）。
	//
	// 只在 settings.cpuAffinityAuto=true、任务有 holderPID、且 SetProcessAffinityMask
	// 成功时写入；之后的放置建议会避开这些核（「当前租约已占核」）。
	// omitempty：未启用自动绑定时响应/落库字节与加字段前完全一致（A/B 契约）。
	SuggestedCores []int `json:"suggestedCores,omitempty"`

	// ---- T49 多 GPU 按卡分配 ----
	//
	// GPUCard 是这条租约实际占用的卡资源键（gpu / gpu:1 / igpu），GPUCardName 是
	// 同一张卡的人话名称。租约的 Resources 里也带同一个卡键（数量 1），所以
	// usage/resources 的卡键与 gpuCard 始终一致。
	//
	// omitempty：单卡机器与无设备事实时为空（旧客户端读到的字节不变）。
	GPUCard     string `json:"gpuCard,omitempty"`
	GPUCardName string `json:"gpuCardName,omitempty"`
}

// DebtState 是恢复令牌的状态。
type DebtState string

const (
	DebtOpen     DebtState = "open"
	DebtRepaying DebtState = "repaying"
)

// DebtResource 描述被借出的资源。
type DebtResource struct {
	Kind     string  `json:"kind"` // vram / ram / service
	AmountGB float64 `json:"amountGB"`
	Backend  string  `json:"backend,omitempty"`
	Model    string  `json:"model,omitempty"`
	Port     int     `json:"port,omitempty"`
	Label    string  `json:"label,omitempty"`
}

// DebtEvent 是令牌传递链上的一环。
type DebtEvent struct {
	At     Time   `json:"at"`
	Who    string `json:"who"`
	Action string `json:"action"`
}

// Debt 是恢复令牌：关掉的资源要还回来。
type Debt struct {
	ID             string          `json:"id"`
	Holder         string          `json:"holder"`
	HolderName     string          `json:"holderName,omitempty"`
	Resource       DebtResource    `json:"resource"`
	Snapshot       json.RawMessage `json:"snapshot,omitempty"`
	State          DebtState       `json:"state"`
	RestoreLeaseID string          `json:"restoreLeaseId,omitempty"`
	Chain          []DebtEvent     `json:"chain,omitempty"`
	CreatedAt      Time            `json:"createdAt"`
	Tries          int             `json:"tries,omitempty"`
	RepayRequested bool            `json:"repayRequested,omitempty"`
	// StaleAfterMin 是 v1 契约里令牌的「多久算陈旧」字段（v1 建令牌默认 240）。
	// v1 只存不用，但 GET /api/debts 与 /api/state.debts 都会原样返回它；
	// 不落库的话兼容视图只能永远输出默认值，故保留（T82）。
	StaleAfterMin int `json:"staleAfterMin,omitempty"`
}

// Protected 是保护名单条目（命中就拒绝关闭）。
type Protected struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Match   string `json:"match"`
	Kind    string `json:"kind,omitempty"`
	Reason  string `json:"reason,omitempty"`
	Enabled bool   `json:"enabled"`
}

// RegistryEntry 是任务登记表的一行。
type RegistryEntry struct {
	Name        string   `json:"name"`
	Title       string   `json:"title"`
	Resources   []string `json:"resources"`
	DurationMin int      `json:"durationMin"`
	Priority    string   `json:"priority"`
	Preapproved bool     `json:"preapproved"`
	Kind        string   `json:"kind,omitempty"`
	Enabled     bool     `json:"enabled"`
	// Mode 是机器可读的运行模式：foreground / cloud / background / headless。
	// 空值兼容历史 registry；不参与调度，只用于校验与工具判断。
	// 不用 omitempty：即使旧条目没有 mode，state 也输出空串，调度侧探测能确认字段已上线。
	Mode string `json:"mode"`
}

// Window 是保留/签到窗口的定义（v1 的 reserved / signinWindows）。
type Window struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Date 是一次性保留段（busy）的 YYYY-MM-DD：仅一次性块输出；循环保留段为空
	// （omitempty 不输出，旧 v1 形状字节不变）；与 Block.Date 同一语义/往返。
	Date       string     `json:"date,omitempty"`
	Days       []int      `json:"days"`
	Start      string     `json:"start"`
	End        string     `json:"end"`
	Enabled    bool       `json:"enabled"`
	Automation Automation `json:"automation,omitempty"`
	// Priority 是重叠裁决的显式优先级（保留段才用；签到窗口忽略）。
	// 与 Block.Priority 同步，默认 0 不序列化 —— 已有数据/响应字节不变。
	Priority int `json:"priority,omitempty"`
}

// Settings 是全局设置。
type Settings struct {
	Timezone            string `json:"timezone,omitempty"`
	TermStart           string `json:"termStart,omitempty"`
	DefaultBufferBefore int    `json:"defaultBufferBefore,omitempty"`
	DefaultBufferAfter  int    `json:"defaultBufferAfter,omitempty"`
	// SchoolCalendar 是 D-0 经 PUT /api/calendar 录入的校历原文（同构
	// signin-calendar.json，可选 terms）。空/坏 JSON 时 fail-open 回旧 WeekOf。
	SchoolCalendar json.RawMessage `json:"schoolCalendar,omitempty"`
	// SchoolCalendarVersion 是 PUT /api/calendar 的乐观锁版本；GET 返回，PUT 可用 If-Match。
	SchoolCalendarVersion int `json:"schoolCalendarVersion,omitempty"`
	// HistoryRetentionDays 是「实测耗时历史」的留存天数，可为任意天数：0 = 一直留存。
	// 合法范围 0..3650（POST /api/settings 校验），由 apibase.PruneDurations 执行裁剪；
	// 前端下拉里的 30/90/180/365 只是便利档位，不是唯一合法值。
	HistoryRetentionDays int `json:"historyRetentionDays,omitempty"`
	// NetworkBudgetKBps 是 Phase2 的可选 network 速率预算（KB/s）；0 = 关闭速率预留。
	NetworkBudgetKBps float64 `json:"networkBudgetKBps,omitempty"`
	// 定期测速结果（仅信息/自动预算用；不是用户设置）。
	NetworkMeasuredKBps       float64 `json:"networkMeasuredKBps,omitempty"`
	NetworkMeasuredSingleKBps float64 `json:"networkMeasuredSingleKBps,omitempty"`
	NetworkSpeedTestLatencyMs float64 `json:"networkSpeedTestLatencyMs,omitempty"`
	NetworkSpeedTestJitterMs  float64 `json:"networkSpeedTestJitterMs,omitempty"`
	NetworkSpeedTestSource    string  `json:"networkSpeedTestSource,omitempty"`
	NetworkSpeedTestAt        string  `json:"networkSpeedTestAt,omitempty"`
	NetworkSpeedTestError     string  `json:"networkSpeedTestError,omitempty"`
	// 小时健康检查（不改预算）。
	NetworkHealthAt        string  `json:"networkHealthAt,omitempty"`
	NetworkHealthLatencyMs float64 `json:"networkHealthLatencyMs,omitempty"`
	NetworkHealthError     string  `json:"networkHealthError,omitempty"`
	NetworkHealthSource    string  `json:"networkHealthSource,omitempty"`

	// SigninTitleCompat 是个人兼容开关（默认 false）：仅当显式开启时，标题含“签到”的
	// 普通任务才按签到类处理（R2-14 / R3-V1 B4）。通用默认只认显式 kind=signin；
	// 开启后创建/领取仍会在任务 warnings / 审计中留下兼容标记，便于追溯。
	SigninTitleCompat bool `json:"signinTitleCompat,omitempty"`
	// AIAccessMode 限制本机 AI 代理/脚本的写权限：
	// ""/"readonly"（默认，只读 + 调度脚本白名单）、"readwrite"（不限制）、"off"（只留 /api/health）。
	// 只对非桌面端请求生效（桌面端带 X-Arbiter-Client: desktop 豁免），改完立即生效、无需重启。
	AIAccessMode string `json:"aiAccessMode,omitempty"`

	// LocalAuthRequired 是「严格模式」：连本机请求也必须带 X-Arbiter-Token
	// （/api/health 仍豁免 —— 桌面端发现端口/脚本判活要用）。
	// 默认 false；用于"本机也不信任"的场景（例如浏览器里跑着不可信脚本）。
	// 只影响访问控制，改完立即生效，不需要重启服务。
	LocalAuthRequired bool `json:"localAuthRequired,omitempty"`

	// LANAccess 是否允许局域网访问（绑 0.0.0.0，所有非本机请求必须带令牌）。
	// 默认 false = 只绑 127.0.0.1，行为与加局域网功能前完全一致。
	// 改动需重启服务才生效（监听地址在启动时决定），POST /api/settings 会回 restartRequired。
	LANAccess bool `json:"lanAccess,omitempty"`

	// LANPort 局域网监听端口；0 = 沿用服务端口（8787 起的候选顺序）。
	// 仅 LANAccess=true 时有意义，改动同样需要重启服务才生效。
	LANPort int `json:"lanPort,omitempty"`

	// ServicePort 是用户指定的首选监听端口：0 = 自动（从候选序列里挑空闲的）；
	// >0 = 先试这个端口，被占再回退候选（不静默失败、也不直接起不来）。
	// LANAccess=true 时绑 0.0.0.0:<ServicePort>，否则绑 127.0.0.1:<ServicePort>。
	// 绑定类设置：改动需要重启服务才生效（POST /api/settings 会回 restartRequired）。
	ServicePort int `json:"servicePort,omitempty"`

	// ForeignScanEnabled 是否启用「外部占用检测」（GET /api/foreign-processes）。
	//
	// 用 *bool 而不是 bool：功能默认是**开启**，而 bool + omitempty 表达不了三种状态
	// （没设置过=默认开 / 显式关 / 显式开）——false 会被 omitempty 吞掉，用户关掉也存不住。
	// nil = 默认开启；false = 用户显式关闭；true = 用户显式开启。
	ForeignScanEnabled *bool `json:"foreignScanEnabled,omitempty"`

	// ForeignScanUnknown 是否同时列出「高占用/前台」的未知进程（默认 false）。
	// 默认只列命中签名的已知自动化，避免把用户自己的普通程序也报出来。
	ForeignScanUnknown bool `json:"foreignScanUnknown,omitempty"`

	// IgnoredProcesses 是被用户「永久忽略」的进程名（存储时统一小写、去重，最多 200 条）。
	// 会话级忽略（仅本次）只在内存里，不进这里。
	IgnoredProcesses []string `json:"ignoredProcesses,omitempty"`

	// ---- T32 备份与恢复 ----
	//
	// BackupRetention 是自动快照的**保留份数**（不是天数）：0 = 不自动删除；
	// 1..90 = 最多保留 N 份最新的自动快照（pre-restore-*.db 不受此限制）。
	// 用 *int 而不是 int：默认值是 7，而「没设置过」与「用户显式关掉（0）」必须区分；
	// int + omitempty 会把 0 吞掉，表达不了三态。nil = 默认 7。
	BackupRetention *int `json:"backupRetention,omitempty"`
	// BackupIntervalHours 是自动快照的检查间隔（小时）：0 = 关闭定时快照；
	// 1..720 合法。默认 24（每小时检查一次，距上次自动快照满 24 小时才真的拍）。
	// 与 BackupRetention 同理用 *int 区分「没设置过」（nil = 默认 24）和「显式关闭」（0）。
	BackupIntervalHours *int `json:"backupIntervalHours,omitempty"`

	// BackupEncrypted 控制新建快照/导出是否加密（T50），**默认开启**。
	//
	// 与 ForeignScanEnabled 同理用 *bool 表达三态：nil = 没设置过（默认开）、
	// false = 用户显式关闭（明文，兼容老版本工具/手工用 SQLite 打开）、true = 显式开。
	// 加密细节见 docs/BACKUP.md「加密」章：机器密钥默认（data\backup-key.bin，
	// T60 ACL：SYSTEM/Administrators F，Users 不可读），也可用口令（跨机恢复）。
	// 只剩向后兼容：旧明文备份始终可以恢复，与本设置无关。
	BackupEncrypted *bool `json:"backupEncrypted,omitempty"`

	// ---- T35 通知提醒 ----
	//
	// NotifyEnabled 是应用内通知中心的总开关（默认开）。与 ForeignScanEnabled 同理
	// 用 *bool 表达三态：nil = 没设置过（默认开）、显式 false = 用户关掉、true = 显式开。
	// 关掉后前端不再生成新通知，也不调用桌面 toast / 微信推送。
	NotifyEnabled *bool `json:"notifyEnabled,omitempty"`
	// NotifyToast 是否发送 Windows 系统 toast（默认 false = 只在应用内记录）。
	// 默认关闭：系统通知会打扰用户，必须由用户显式打开。
	NotifyToast bool `json:"notifyToast,omitempty"`
	// NotifySound 控制 toast 是否播放提示音；nil/未设置 = 默认播放（兼容旧行为）。
	NotifySound *bool `json:"notifySound,omitempty"`
	// NotifyWechatURL 是微信推送地址（Server酱等兼容服务，https，≤500 字符）。
	// 空 = 未配置（不推送）；推送失败只提示一次，不阻塞任何主流程。
	NotifyWechatURL string `json:"notifyWechatURL,omitempty"`
	// QuietFrom / QuietTo 是免打扰时段（"HH:MM"，24 小时制）：都空 = 不启用；
	// 支持跨零点（如 23:00–07:00）。免打扰期间不弹系统 toast、不发微信，应用内照常记录。
	QuietFrom string `json:"quietFrom,omitempty"`
	QuietTo   string `json:"quietTo,omitempty"`
	// QuietMuteAll 为 true 时，免打扰期间连应用内轻提示（showToast）一起静音；
	// false（默认）时应用内仍会轻提示，只是不弹系统通知、不发微信。
	QuietMuteAll bool `json:"quietMuteAll,omitempty"`

	// ---- T24 任务队列 DAG 并发上限 ----
	//
	// MaxConcurrentTasks 是「同时运行的任务数」上限（按租约数计）：
	// 0 = 不限（默认，行为与加此字段前一致），1..64 = 超过就拒绝 acquire（409
	// concurrency_limit）。与资源槽位上限（resources 的 capacity）是两道独立的闸门：
	// 槽位管「某类资源用满没有」，这里管「同时在跑的任务总数」。
	MaxConcurrentTasks int `json:"maxConcurrentTasks,omitempty"`

	// ---- T22 加固第一轮：强制终止功能开关 ----
	//
	// ForceKillEnabled 是「宽限期后强制终止」的总开关，**默认关闭**。
	// 只能通过密码保护的 /api/preempt/guard/* 端点启用/关闭；POST /api/settings
	// 故意**不接受**这个字段（带过来也忽略），防止绕过密码直接打开强杀。
	// 密码哈希不在 settings 里，单独存 <数据目录>\force-kill-auth.json（ACL 收紧）。
	ForceKillEnabled bool `json:"forceKillEnabled,omitempty"`
	// ---- T46 CPU 拓扑 / 用户预留核 / 放置建议 ----
	//
	// CPUReservedCores 是用户预留的**逻辑核编号**（与 /api/state 的
	// cpuTopology.cores[].index 一致）。默认语义是**按物理核预留**：
	// 勾选逻辑核 N，则 N 所在物理核的全部 SMT 兄弟一起预留（用户想表达的是
	// 「这个物理核别给我用」，而不是「只留一个线程别用」）。
	// 高级配置 CPUReservedThreads=true 时只预留勾选的那一个逻辑线程。
	// 预留核永不出现在放置建议里、自动绑定永不包含；且不允许把可用核全部预留
	// （至少留 1 个）。校验语义见 internal/cpuplace 与 docs/CPU-TOPOLOGY.md。
	CPUReservedCores []int `json:"cpuReservedCores,omitempty"`
	// CPUReservedThreads 是预留核的高级语义开关：true = 只预留单个逻辑线程；
	// false（默认）= 按物理核连带 SMT 兄弟一起预留。
	CPUReservedThreads bool `json:"cpuReservedThreads,omitempty"`
	// CPUAffinityAuto 是「自动绑定 CPU 亲和性」总开关，**默认关**。
	// 只对 arbiter 管理的任务（有租约、holderPID>0）在 acquire 成功后设置一次；
	// 前台任务/保护名单/系统关键进程一律跳过；失败只记日志、不阻断任务；
	// 成功写审计事件 cpu_affinity_applied。本字段只影响建议与绑定，不改准入规则。
	CPUAffinityAuto bool `json:"cpuAffinityAuto,omitempty"`
	// CPUPlacementStrategy 是放置建议策略（"" = 默认 balanced-stagger）：
	// balanced-stagger / prefer-p / background-aware / off。只影响建议，
	// 不改任何业务准入（cpu 槽位/利用率语义保持原样）。
	CPUPlacementStrategy string `json:"cpuPlacementStrategy,omitempty"`

	// ---- ADB 模拟器前台检测（可选，默认关闭）----
	//
	// 背景：MuMu/雷电等模拟器里跑 Android 游戏时，Windows 只能看到 MuMuPlayer.exe，
	// 看不到模拟器内部当前是哪个应用；本组开关让服务通过 `adb shell dumpsys window`
	// 读取 mCurrentFocus/mFocusedApp，把包名/Activity 作为设备事实暴露在
	// /api/devices 与 /api/state.devices 的 adb 字段（只展示，不参与准入）。
	// 启用前需确保 adb 可用（MuMu 自带 adb，或把 adb 加进 PATH / 配 adbPath）。
	ADBForegroundEnabled bool `json:"adbForegroundEnabled,omitempty"`
	// ADBPath 是 adb 可执行文件路径；空 = PATH 里的 adb（也可用环境变量 ARBITER_ADB_PATH）。
	ADBPath string `json:"adbPath,omitempty"`
	// ADBSerial 是目标设备序列号（adb devices 里的第一列）；空 = 自动选第一个在线设备。
	// MuMu 多开时通常形如 127.0.0.1:16384 / 16386 …
	ADBSerial string `json:"adbSerial,omitempty"`
	// ADBForegroundAdmission=true 时，adb 前台（且模拟器窗口是 Windows 前台）才并入
	// ProbeResult.Foreground，参与 foreground 槽位判定；默认 false（只展示）。
	ADBForegroundAdmission bool `json:"adbForegroundAdmission,omitempty"`

	// NotifyMutedSources 是通知来源静音列表（P2）：命中时跳过自动通知。
	// 手动发送（source=notify_send/test）不受影响；规则/备份/安全等自动来源可分别静音。
	NotifyMutedSources []string `json:"notifyMutedSources,omitempty"`
}

// 通知设置的默认值（T35）：校验与前端都从这里取事实来源。
const (
	// DefaultNotifyEnabled 是应用内通知中心的默认状态（开）。
	DefaultNotifyEnabled = true
	// DefaultNotifyToast 是系统 toast 的默认状态（关）。
	DefaultNotifyToast = false
	// DefaultQuietMuteAll 是「免打扰时连应用内轻提示一起静音」的默认状态（关）。
	DefaultQuietMuteAll = false
)

// EffectiveNotifyEnabled 返回生效的「应用内通知中心」开关：nil（没设置过）→ 默认开。
func (s Settings) EffectiveNotifyEnabled() bool {
	if s.NotifyEnabled == nil {
		return DefaultNotifyEnabled
	}
	return *s.NotifyEnabled
}

// EffectiveNotifySound 返回 toast 声音开关：未设置时默认播放，兼容旧版行为。
func (s Settings) EffectiveNotifySound() bool {
	if s.NotifySound == nil {
		return true
	}
	return *s.NotifySound
}

// 备份设置的范围与默认值（T32）。校验在 POST /api/settings；这里只提供事实来源。
const (
	// DefaultBackupRetention 是自动快照默认保留份数（0 = 不自动删除）。
	DefaultBackupRetention = 7
	// MaxBackupRetention 是保留份数上限：再大意义不大（磁盘也会说话）。
	MaxBackupRetention = 90

	// DefaultBackupIntervalHours 是自动快照默认间隔（小时）；0 = 关闭定时快照。
	DefaultBackupIntervalHours = 24
	// MaxBackupIntervalHours 是间隔上限（30 天）。
	MaxBackupIntervalHours = 720

	// DefaultBackupEncrypted 是新建快照/导出默认是否加密（T50：默认开）。
	//
	// 为什么默认开：arbiter.db 快照内含微信推送 URL 等密钥明文（T36 只能脱敏
	// settings.json/events.json，改不了库结构），备份文件一旦被拷走/同步到网盘
	// 就等于泄漏。默认加密把「离线可读」降级成「拿到文件也打不开」；
	// 需要明文（例如用 SQLite 手工查看）的用户可在设置里显式关闭。
	DefaultBackupEncrypted = true
)

// EffectiveBackupEncrypted 返回生效的「备份是否加密」：nil（没设置过）→ 默认开启。
func (s Settings) EffectiveBackupEncrypted() bool {
	if s.BackupEncrypted == nil {
		return DefaultBackupEncrypted
	}
	return *s.BackupEncrypted
}

// EffectiveBackupRetention 返回生效的保留份数：nil（没设置过）→ 默认 7。
func (s Settings) EffectiveBackupRetention() int {
	if s.BackupRetention == nil {
		return DefaultBackupRetention
	}
	return *s.BackupRetention
}

// EffectiveBackupIntervalHours 返回生效的自动快照间隔：nil（没设置过）→ 默认 24。
func (s Settings) EffectiveBackupIntervalHours() int {
	if s.BackupIntervalHours == nil {
		return DefaultBackupIntervalHours
	}
	return *s.BackupIntervalHours
}

// SigninLogEntry 记录"某个签到窗口在某天已完成"，之后当天不再拦别人。
type SigninLogEntry struct {
	Date     string `json:"date"`
	WindowID string `json:"windowId"`
	Title    string `json:"title,omitempty"`
	DoneAt   Time   `json:"doneAt"`
	OK       bool   `json:"ok"`
}

// State 是持久化根对象（v2 用 SQLite 存，这里保留等价结构便于迁移与测试）。
type State struct {
	SchemaVersion int                 `json:"schemaVersion"`
	Settings      Settings            `json:"settings"`
	Resources     map[string]Resource `json:"resources"`
	Tasks         []Task              `json:"tasks"`
	Leases        []Lease             `json:"leases"`
	Debts         []Debt              `json:"debts"`
	Protected     []Protected         `json:"protected"`
	Registry      []RegistryEntry     `json:"registry"`
	Reserved      []Window            `json:"reserved"`
	Calendar      []Block             `json:"calendar"`
	SigninWindows []Window            `json:"signinWindows"`
	SigninLog     []SigninLogEntry    `json:"signinLog,omitempty"`
	Timetable     Timetable           `json:"timetable"`
	// Rules 是条件-动作规则（T24）。规则引擎/动作语义见 internal/ruleengine。
	Rules []Rule `json:"rules,omitempty"`
}
