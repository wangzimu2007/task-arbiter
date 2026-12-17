package schedule

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/priority"
	"github.com/wangzimu2007/task-arbiter/internal/ruleengine"
	"github.com/wangzimu2007/task-arbiter/internal/taskqueue"
)

// 预测参数的默认值与上限（HTTP 层校验 1..30，纯函数这里兜底 clamp）。
const (
	// ForecastDefaultDays 是 days 缺省值。
	ForecastDefaultDays = 7
	// ForecastMaxDays 是 days 上限（30 天；再长既没有可解释性，也拖慢扫描）。
	ForecastMaxDays = 30
	// ForecastFallbackMinutes 是「无历史样本 + 任务未声明时长」时的兜底预计时长。
	ForecastFallbackMinutes = 30
)

// 固定层 kind（fixed[].kind）。
const (
	// FixedKindRule 是时间规则的下一次触发时刻。
	FixedKindRule = "rule"
	// FixedKindWindow 是保留段（state.reserved）。
	FixedKindWindow = "window"
	// FixedKindSignin 是签到窗口（state.signinWindows）。
	FixedKindSignin = "signin"
	// FixedKindAway 是课表里的可用块（policy=free，v1 的 away）。
	FixedKindAway = "away"
	// FixedKindCalendar 是课表里的占用块（policy=busy，上课/占用）。
	FixedKindCalendar = "calendar"
)

// 时间带类型（windows[].type）。
const (
	WindowTypeFree     = "free"
	WindowTypeReserved = "reserved"
	WindowTypeSignin   = "signin"
	WindowTypeAway     = "away"
	WindowTypeClass    = "class"
)

// 阻塞/等待原因（projected[].blockedBy）。含义见 docs/SCHEDULE-FORECAST.md：
// 已排上的任务也可能带，表示「它为什么不在 now 开始」；estimatedStart 为空才是排不上。
const (
	// BlockReasonPendingApproval：任务还在 pending，需要人工批准。
	BlockReasonPendingApproval = "pending_approval"
	// BlockReasonDependencyBlocked：前驱未完成/失败/缺失/成环，或前驱本身排不上。
	BlockReasonDependencyBlocked = "dependency_blocked"
	// BlockReasonResourceConflict：资源槽位在整个预测区间都等不到释放。
	BlockReasonResourceConflict = "resource_conflict"
	// BlockReasonWindowWait：预测区间内没有足够长的可用窗口（保留/上课/签到占用）。
	BlockReasonWindowWait = "window_wait"
	// BlockReasonSigninWindow：被签到窗口挡住（签到窗口只给签到类任务）。
	BlockReasonSigninWindow = "signin_window"
	// BlockReasonInsufficientHistory：没有历史样本，耗时靠声明/兜底，置信度低。
	BlockReasonInsufficientHistory = "insufficient_history"
)

// 耗时依据（projected[].assumedDuration）。
const (
	// DurationSourceHistory 表示来自 logs/durations.csv 的实测历史。
	DurationSourceHistory = "history"
	// DurationSourceFallback 表示历史样本不足，退回任务声明时长或 30 分钟兜底。
	DurationSourceFallback = "fallback"
)

// FixedEntry 是精确层的一条「已设置 → 精确时间」。
type FixedEntry struct {
	// ID 在响应内唯一（同一窗口跨天出现时带日期）。
	ID string `json:"id"`
	// Kind 见 FixedKind* 常量。
	Kind string `json:"kind"`
	// Title 是给人看的名称（保留段标题 / 课程名 / 规则名）。
	Title string `json:"title"`
	// Start 是开始时刻；End 只在有明确结束时出现（规则触发没有结束时间）。
	Start core.Time  `json:"start"`
	End   *core.Time `json:"end,omitempty"`
	// SourceID 指回原始对象：保留段/签到窗口/课表块的 id，或规则 id。
	SourceID string `json:"sourceId"`
	// Editable 表示这条事实是否由 arbiter 自己的配置决定、可在本页修改：
	// 课表/保留段/签到窗口 = true；规则触发时刻 = false（要改规则本身）。
	Editable bool `json:"editable"`
	// Confidence 恒为 exact：固定层只收「已经确定」的时间。
	Confidence string `json:"confidence"`
}

// ForecastWindow 是时间带的一段（可用性分类，便于前端画时间轴）。
type ForecastWindow struct {
	// Type 见 WindowType* 常量。
	Type string `json:"type"`
	// Title 是给人看的名称。
	Title string `json:"title"`
	// Start/End 是绝对时间；超出 [now, now+days) 的部分已裁剪到边界。
	Start core.Time `json:"start"`
	End   core.Time `json:"end"`
}

// ProjectedTask 是推算层的一条任务预计。
type ProjectedTask struct {
	TaskID string `json:"taskId"`
	Title  string `json:"title"`
	// Priority 是任务上原样写着的档位（可能为空 = 交给机器判断）。
	Priority string `json:"priority"`
	// Tier 是生效档位 P-1/P0..P3（priority.Enrich 同一口径）。
	Tier string `json:"tier"`
	// EstimatedStart/End 是模拟出的预计起止；排不上时为空。
	EstimatedStart *core.Time `json:"estimatedStart,omitempty"`
	EstimatedEnd   *core.Time `json:"estimatedEnd,omitempty"`
	// EarliestStart 是只看窗口（保留/上课/签到）时最早的可行起点（不含资源争用）。
	EarliestStart *core.Time `json:"earliestStart,omitempty"`
	// LatestStart 是还能在预测区间内跑完的最晚窗口起点（不含资源争用）。
	LatestStart *core.Time `json:"latestStart,omitempty"`
	// Confidence 是 high / medium / low（耗时依据 + 是否待批准）。
	Confidence string `json:"confidence"`
	// BlockedBy 是影响开始时间的阻塞因素（码见 BlockReason*）；已排上的任务也可能带。
	BlockedBy []string `json:"blockedBy"`
	// Reasons 是给人看的中文解释（与 BlockedBy 对应，可多于码）。
	Reasons []string `json:"reasons"`
	// DurationMin 是本次估算使用的分钟数。
	DurationMin int `json:"durationMin"`
	// AssumedDuration 是耗时依据：history / fallback。
	AssumedDuration string `json:"assumedDuration"`
}

// Conflict 是一条冲突（固定层内部的矛盾）。
type Conflict struct {
	// Kind 是 rule_in_reserved / rule_in_class / rule_in_signin / rule_collision。
	Kind string `json:"kind"`
	// Start 是冲突发生的时刻（碰撞类为两条规则共同的触发分钟）。
	Start core.Time `json:"start"`
	// Sources 是相关来源 id（规则 id）。
	Sources []string `json:"sources"`
	// Message 是给人看的中文说明。
	Message string `json:"message"`
}

// ForecastSummary 是一次预测的汇总计数。
type ForecastSummary struct {
	// Fixed / Projected 是两层各自的条数。
	Fixed     int `json:"fixed"`
	Projected int `json:"projected"`
	// Scheduled 是推算出起止的条数；Blocked 是排不上的条数。
	Scheduled int `json:"scheduled"`
	Blocked   int `json:"blocked"`
	// ByConfidence 恒含 high/medium/low 三个键（没有就是 0，形状稳定）。
	ByConfidence map[string]int `json:"byConfidence"`
	// ByReason 恒含全部 BlockReason* 键（没有就是 0）。
	ByReason map[string]int `json:"byReason"`
	// 下面四个是预测区间内的时间带分钟数（1 分钟精度）。
	FreeMinutes     int `json:"freeMinutes"`
	ReservedMinutes int `json:"reservedMinutes"`
	SigninMinutes   int `json:"signinMinutes"`
	ClassMinutes    int `json:"classMinutes"`
}

// Forecast 是一次预测的完整结果（供 GET /api/schedule/forecast 直接序列化）。
type Forecast struct {
	GeneratedAt  core.Time        `json:"generatedAt"`
	Days         int              `json:"days"`
	HorizonStart core.Time        `json:"horizonStart"`
	HorizonEnd   core.Time        `json:"horizonEnd"`
	Fixed        []FixedEntry     `json:"fixed"`
	Projected    []ProjectedTask  `json:"projected"`
	Windows      []ForecastWindow `json:"windows"`
	Conflicts    []Conflict       `json:"conflicts"`
	Summary      ForecastSummary  `json:"summary"`
}

// BuildForecast 计算未来 days 天的两层排期预测。
//
// 参数：
//   - st：当前状态快照（只读，不会被修改）；nil 返回空结果；
//   - probes：当前探针快照。只在「提示当前资源紧张、降置信度」时使用：探针是
//     当下事实，不能拿来预测未来 7 天的显存/CPU 占用，所以不参与硬约束；
//   - stats：logs/durations.csv 的耗时聚合（键小写，与 Build 同一份）；
//   - now：计算时刻（零值退回 time.Now，测试必须注入固定值）；
//   - days：预测天数，<=0 用默认 7，>30 夹到 30（HTTP 层对非法值直接 400）。
func BuildForecast(st *core.State, probes core.ProbeResult, stats map[string]Stat, now time.Time, days int) Forecast {
	if now.IsZero() {
		now = time.Now()
	}
	now = now.Truncate(time.Minute)
	days = normalizeForecastDays(days)

	res := Forecast{
		GeneratedAt:  core.TimeOf(now),
		Days:         days,
		HorizonStart: core.TimeOf(now),
		HorizonEnd:   core.TimeOf(now.AddDate(0, 0, days)),
		Fixed:        []FixedEntry{},
		Projected:    []ProjectedTask{},
		Windows:      []ForecastWindow{},
		Conflicts:    []Conflict{},
		Summary: ForecastSummary{
			ByConfidence: map[string]int{ConfidenceHigh: 0, ConfidenceMedium: 0, ConfidenceLow: 0},
			ByReason: map[string]int{
				BlockReasonPendingApproval:     0,
				BlockReasonDependencyBlocked:   0,
				BlockReasonResourceConflict:    0,
				BlockReasonWindowWait:          0,
				BlockReasonSigninWindow:        0,
				BlockReasonInsufficientHistory: 0,
			},
		},
	}
	if st == nil {
		res.Summary.Fixed = 0
		return res
	}

	b := newForecastBuilder(st, probes, stats, now, days)
	res.Fixed = b.buildFixed()
	res.Windows = b.buildWindows()
	res.Conflicts = b.buildConflicts(res.Fixed)
	res.Projected = b.buildProjected()
	b.fillSummary(&res)
	return res
}

// normalizeForecastDays 把天数夹到 [1, ForecastMaxDays]，<=0 用默认值。
func normalizeForecastDays(days int) int {
	if days <= 0 {
		return ForecastDefaultDays
	}
	if days > ForecastMaxDays {
		return ForecastMaxDays
	}
	return days
}

// ---------- 内部的分钟级时间轴 ----------

// forecastBuilder 是一次预测的扫描上下文。
type forecastBuilder struct {
	st     *core.State
	probes core.ProbeResult
	stats  map[string]Stat

	start time.Time // 预测起点（now，取整到分钟）
	end   time.Time // 预测终点
	total int       // 预测区间总分钟数

	capacity map[string]int // 资源槽位容量（state.Resources）
	limit    int            // settings.maxConcurrentTasks（0 = 不限）
	admit    core.AdmitConfig

	// 时间轴分类（长度 = total）：busy=PolicyBusy（不可自动跑）、reserved/signin=窗口、
	// free=非签到类任务可排期（!busy && !reserved && !signin）。
	busy          []bool
	reserved      []bool
	signin        []bool
	free          []bool // 非签到类任务可排期：!busy && !reserved && !signin
	signinAllowed []bool // 签到类任务可排期：!busy && !reserved（签到窗口可用）

	freePrefix   []int // free 前缀和（O(1) 判断区间是否全程可排期）
	signinPrefix []int

	// 模拟租约：已有租约（按 expiresAt 视为释放）+ 已排任务的预计占用。
	sim []simLease
}

// simLease 是模拟中的一条资源占用（分钟索引，[start, end)）。
type simLease struct {
	start int
	end   int
	res   map[string]int
}

// newForecastBuilder 预计算时间轴分类、资源容量与初始租约。
func newForecastBuilder(st *core.State, probes core.ProbeResult, stats map[string]Stat, now time.Time, days int) *forecastBuilder {
	b := &forecastBuilder{
		st:       st,
		probes:   probes,
		stats:    stats,
		start:    now,
		end:      now.AddDate(0, 0, days),
		total:    days * 24 * 60,
		capacity: core.CapacityOf(st),
		limit:    st.Settings.MaxConcurrentTasks,
		admit:    core.DefaultAdmitConfig(),
	}
	b.busy = make([]bool, b.total)
	b.reserved = make([]bool, b.total)
	b.signin = make([]bool, b.total)
	b.free = make([]bool, b.total)
	b.signinAllowed = make([]bool, b.total)

	for i := 0; i < b.total; i++ {
		t := b.start.Add(time.Duration(i) * time.Minute)
		// 课表策略：与 /api/state 的 mode、Build 的空闲判定同一份 PolicyAt。
		policy, _ := st.Timetable.PolicyAt(t)
		b.busy[i] = policy == core.PolicyBusy
		for j := range st.Reserved {
			if st.Reserved[j].Enabled && windowActiveAt(st.Reserved[j], t) {
				b.reserved[i] = true
				break
			}
		}
		for j := range st.SigninWindows {
			if st.SigninWindows[j].Enabled && windowActiveAt(st.SigninWindows[j], t) {
				b.signin[i] = true
				break
			}
		}
		b.free[i] = !b.busy[i] && !b.reserved[i] && !b.signin[i]
		b.signinAllowed[i] = !b.busy[i] && !b.reserved[i]
	}

	b.freePrefix = make([]int, b.total+1)
	b.signinPrefix = make([]int, b.total+1)
	for i := 0; i < b.total; i++ {
		b.freePrefix[i+1] = b.freePrefix[i] + boolToInt(b.free[i])
		b.signinPrefix[i+1] = b.signinPrefix[i] + boolToInt(b.signinAllowed[i])
	}

	// 已有租约：按 expiresAt 视为释放（不假设 expiredGrace / 超期占用；文档已写明）。
	for _, l := range st.Leases {
		ls := minuteCeil(l.StartedAt.Std(), b.start)
		le := minuteCeil(l.ExpiresAt.Std(), b.start)
		if le <= ls || le <= 0 || ls >= b.total {
			continue
		}
		if ls < 0 {
			ls = 0
		}
		if le > b.total {
			le = b.total
		}
		// 已发租约只认发放时的标记，旧租约不按剩余时间反推。
		b.sim = append(b.sim, simLease{start: ls, end: le, res: b.effectiveResources(l.Resources, l.CPUSlotExempt)})
	}
	return b
}

// effectiveResources 把按卡资源键折叠成聚合键：预测不模拟「落哪张卡」，
// 只比较聚合容量；精确落卡属于 acquire/设备层，见 docs/SCHEDULE-FORECAST.md。
func (b *forecastBuilder) effectiveResources(in map[string]int, cpuSlotExempt bool) map[string]int {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]int, len(in))
	for k, v := range in {
		if k == "cpu" && cpuSlotExempt {
			continue
		}
		out[b.capacityKey(k)] += v
	}
	return out
}

// capacityKey 返回资源键对应的容量键。card 模式下的 gpu / gpu:N / igpu 折叠到
// 聚合 gpu；其它键原样。单卡/legacy 机器上 key 本身就存在，行为不变。
func (b *forecastBuilder) capacityKey(key string) string {
	if _, ok := b.capacity[key]; ok {
		return key
	}
	if key == "gpu" || strings.HasPrefix(key, "gpu:") || key == "igpu" {
		if _, ok := b.capacity["gpu"]; ok {
			return "gpu"
		}
	}
	return key
}

// capacityOf 返回资源键的容量（按 capacityKey 折叠后）。
func (b *forecastBuilder) capacityOf(key string) int {
	return b.capacity[b.capacityKey(key)]
}

// windowFeasible 判断 [from, from+dur) 是否整段满足窗口约束（只看保留/上课/签到）。
func (b *forecastBuilder) windowFeasible(from, dur int, signinTask bool) bool {
	if from < 0 || dur <= 0 || from+dur > b.total {
		return false
	}
	prefix := b.freePrefix
	if signinTask {
		prefix = b.signinPrefix
	}
	return prefix[from+dur]-prefix[from] == dur
}

// firstWindowSlot 找 [from, total) 内最早的整段窗口可行起点（忽略资源）。
func (b *forecastBuilder) firstWindowSlot(from, dur int, signinTask bool) (int, bool) {
	if from < 0 {
		from = 0
	}
	for i := from; i+dur <= b.total; i++ {
		if b.windowFeasible(i, dur, signinTask) {
			return i, true
		}
	}
	return 0, false
}

// lastWindowSlot 找预测区间内最晚的整段窗口可行起点（忽略资源；用于 latestStart）。
func (b *forecastBuilder) lastWindowSlot(from, dur int, signinTask bool) (int, bool) {
	if from < 0 {
		from = 0
	}
	for i := b.total - dur; i >= from; i-- {
		if b.windowFeasible(i, dur, signinTask) {
			return i, true
		}
	}
	return 0, false
}

// resourcesFree 判断 [from, from+dur) 内资源槽位是否一直够用。
//
// 返回 (ok, releaseMinute)：
//   - ok=true：整段够用；
//   - ok=false 且 releaseMinute > from：这段时间有租约占着，早于 releaseMinute 不会释放；
//     调用方应把搜索起点跳到 releaseMinute；
//   - ok=false 且 releaseMinute <= from：永远不够（容量小于需求 / 并发上限 0），
//     调用方应判定为资源阻塞。
//
// 语义与 core.Allocate 一致：某种资源「已占用 + 需求 > 容量」即不够；额外的
// maxConcurrentTasks 按「同一时刻活跃租约数」折算成并发槽位。
func (b *forecastBuilder) resourcesFree(from, dur int, need map[string]int) (bool, int) {
	if len(need) == 0 && b.limit <= 0 {
		return true, 0
	}
	// 永久不可能的容量：直接判死，不做无意义扫描。
	for res, n := range need {
		if n <= 0 {
			continue
		}
		if n > b.capacityOf(res) {
			return false, from
		}
	}
	// 事件边界：区间端点 + 与区间相交的租约的起止（裁剪到区间内）。
	bounds := []int{from, from + dur}
	for _, l := range b.sim {
		if l.end <= from || l.start >= from+dur {
			continue
		}
		if l.start > from {
			bounds = append(bounds, l.start)
		}
		if l.end < from+dur {
			bounds = append(bounds, l.end)
		}
	}
	sort.Ints(bounds)

	for i := 1; i < len(bounds); i++ {
		a, c := bounds[i-1], bounds[i]
		if a == c {
			continue
		}
		// 该分段的活跃租约（已有租约 + 已排任务）—— 转成 core.Lease 后直接交给
		// core.Allocate 判定，与 acquire 走同一套「容量 vs 占用」语义，不另写一份。
		active := make([]core.Lease, 0, len(b.sim))
		for _, l := range b.sim {
			if l.start <= a && l.end > a {
				active = append(active, core.Lease{Resources: l.res})
			}
		}
		if b.limit > 0 && len(active)+1 > b.limit {
			// 等某条活跃租约结束再试；一条都不结束 = 这个区间永远等不到。
			nextRelease := b.nextReleaseAfter(a, func(l simLease) bool {
				return l.start <= a && l.end > a
			})
			if nextRelease <= from {
				return false, from
			}
			return false, nextRelease
		}
		if ok, _ := core.Allocate(active, need, b.capacity); !ok {
			nextRelease := b.nextReleaseAfter(a, func(l simLease) bool {
				return l.start <= a && l.end > a
			})
			if nextRelease <= from {
				return false, from
			}
			return false, nextRelease
		}
	}
	return true, 0
}

// nextReleaseAfter 返回在 a 之后结束、且满足条件的租约中最早的结束分钟。
// 返回 0 表示没有这样的租约（调用方据此判定「这个区间永远等不到资源释放」）。
func (b *forecastBuilder) nextReleaseAfter(a int, match func(simLease) bool) int {
	best := 0
	for _, l := range b.sim {
		if l.end <= a || !match(l) {
			continue
		}
		if best == 0 || l.end < best {
			best = l.end
		}
	}
	return best
}

// firstResourceSlot 从 from 开始找「窗口可行 + 整段资源够用」的最早起点。
//
// 返回 (start, ok, blockedByResource)：
//   - ok=true：找到；
//   - ok=false 且 blockedByResource=false：窗口层面就没有足够长的空窗（window_wait）；
//   - ok=false 且 blockedByResource=true：窗口有，但资源在整个预测区间都等不到（resource_conflict）。
func (b *forecastBuilder) firstResourceSlot(from, dur int, need map[string]int, signinTask bool) (int, bool, bool) {
	if from < 0 {
		from = 0
	}
	if from+dur > b.total {
		return 0, false, false
	}
	windowExists := false
	for i := from; i+dur <= b.total; i++ {
		if !b.windowFeasible(i, dur, signinTask) {
			continue
		}
		windowExists = true
		ok, release := b.resourcesFree(i, dur, need)
		if ok {
			return i, true, false
		}
		if release <= i {
			return 0, false, true
		}
		if release > i {
			i = release - 1 // 下一轮 i++ 到 release
		}
	}
	return 0, false, windowExists
}

// ---------- 固定层 ----------

// buildFixed 组装固定层：保留段、签到窗口、课表块、规则下次触发。
func (b *forecastBuilder) buildFixed() []FixedEntry {
	out := make([]FixedEntry, 0, 16)

	// 1) 保留段（state.reserved）。
	for i := range b.st.Reserved {
		w := b.st.Reserved[i]
		if !w.Enabled {
			continue
		}
		block := core.Block{Date: w.Date, Days: w.Days, Start: w.Start, End: w.End}
		for _, occ := range b.occurrences(block) {
			if !b.intersectsHorizon(occ.start, occ.end) {
				continue
			}
			title := strings.TrimSpace(w.Title)
			if title == "" {
				title = w.ID
			}
			out = append(out, FixedEntry{
				ID:         "reserved:" + w.ID + ":" + occ.start.Format("20060102T1504"),
				Kind:       FixedKindWindow,
				Title:      title,
				Start:      core.TimeOf(occ.start),
				End:        timePtr(occ.end),
				SourceID:   w.ID,
				Editable:   true,
				Confidence: "exact",
			})
		}
	}

	// 2) 签到窗口（state.signinWindows）。
	for i := range b.st.SigninWindows {
		w := b.st.SigninWindows[i]
		if !w.Enabled {
			continue
		}
		block := core.Block{Days: w.Days, Start: w.Start, End: w.End}
		for _, occ := range b.occurrences(block) {
			if !b.intersectsHorizon(occ.start, occ.end) {
				continue
			}
			title := strings.TrimSpace(w.Title)
			if title == "" {
				title = w.ID
			}
			if title == "" {
				title = "签到"
			}
			out = append(out, FixedEntry{
				ID:         "signin:" + w.ID + ":" + occ.start.Format("20060102T1504"),
				Kind:       FixedKindSignin,
				Title:      title,
				Start:      core.TimeOf(occ.start),
				End:        timePtr(occ.end),
				SourceID:   w.ID,
				Editable:   true,
				Confidence: "exact",
			})
		}
	}

	// 3) 课表块（v1 calendar 语义）：
	//    - policy=free = 「上课时电脑可自动用」的可用块（allowAutomation），
	//      按来源拆成 calendar（课表导入）/ away（手工添加）；
	//    - policy=busy 的块是保留段的镜像（POST /api/reserved 会同时写 Reserved 与
	//      busy 块），已在 1) 以 window 出现过，这里不重复列；非镜像的 busy 块只在
	//      windows[] 的 class 时间带里体现（见 buildWindows）。
	for i := range b.st.Timetable.Blocks {
		blk := b.st.Timetable.Blocks[i]
		if blk.Policy == core.PolicyBusy {
			continue
		}
		kind := FixedKindAway
		if isCourseSource(blk.Source) {
			kind = FixedKindCalendar
		}
		for _, occ := range b.occurrences(blk) {
			if !b.intersectsHorizon(occ.start, occ.end) {
				continue
			}
			title := strings.TrimSpace(blk.Label)
			if title == "" {
				title = strings.TrimSpace(blk.ID)
			}
			if title == "" {
				title = "可用时段"
			}
			out = append(out, FixedEntry{
				ID:         kind + ":" + blk.ID + ":" + occ.start.Format("20060102T1504"),
				Kind:       kind,
				Title:      title,
				Start:      core.TimeOf(occ.start),
				End:        timePtr(occ.end),
				SourceID:   blk.ID,
				Editable:   true,
				Confidence: "exact",
			})
		}
	}

	// 4) 时间规则的下一次触发（ruleengine.NextFire，与引擎同一套 cron-lite 判定）。
	for i := range b.st.Rules {
		r := b.st.Rules[i]
		if !r.Enabled {
			continue
		}
		next, ok := ruleengine.NextFire(r.Trigger, b.start)
		if !ok || !next.Before(b.end) {
			continue
		}
		title := strings.TrimSpace(r.Name)
		if title == "" {
			title = r.ID
		}
		out = append(out, FixedEntry{
			ID:         "rule:" + r.ID + ":" + next.Format("20060102T1504"),
			Kind:       FixedKindRule,
			Title:      title,
			Start:      core.TimeOf(next),
			SourceID:   r.ID,
			Editable:   false,
			Confidence: "exact",
		})
	}

	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].Start.Std().Equal(out[j].Start.Std()) {
			return out[i].Start.Std().Before(out[j].Start.Std())
		}
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// occurrence 是一次「某天生效的块」展开后的绝对起止。
type occurrence struct {
	start time.Time
	end   time.Time
}

// occurrences 把周块展开成 [今天, 今天+days] 内每天的绝对区间。
// 多算一天是为了跨零点块（例如 23:00–01:00）在最后一天仍能展开；是否落在
// 预测区间内由 intersectsHorizon 再判。
func (b *forecastBuilder) occurrences(block core.Block) []occurrence {
	out := make([]occurrence, 0, b.total/(24*60)+1)
	for off := 0; off <= b.total/(24*60); off++ {
		day := b.start.AddDate(0, 0, off)
		if !block.ActiveOnDay(&b.st.Timetable, day) {
			continue
		}
		start, end, ok := block.SpanOn(day)
		if !ok {
			continue
		}
		out = append(out, occurrence{start: start, end: end})
	}
	return out
}

// isCourseSource 判断课表块的来源是不是「课表导入」：
//   - semester：v1 state.json 的 calendar[] 迁移而来（core.TimetableFromLegacy）；
//   - import：CSV/TSV/XLSX 或 ICS 导入（internal/timetable）；
//
// 手工通过 POST /api/calendar 添加的块是 source=manual，归为 away（可用时段）。
func isCourseSource(source string) bool {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "semester", "import":
		return true
	}
	return false
}

// intersectsHorizon 判断区间是否与预测区间有交集。
func (b *forecastBuilder) intersectsHorizon(start, end time.Time) bool {
	if !end.After(b.start) {
		return false
	}
	return start.Before(b.end)
}

// ---------- 时间带 ----------

// buildWindows 把时间轴分类合并成时间带：
//   - free / class 由分钟分类合并（class = PolicyBusy 且不被保留段覆盖，即「占用」；
//     正常配置下保留段覆盖 busy，所以 class 通常为空）；
//   - reserved / signin / away 由配置块展开（v1 awayWindows 语义：away = 声明可用的
//     课表块），裁剪到预测区间。
func (b *forecastBuilder) buildWindows() []ForecastWindow {
	out := make([]ForecastWindow, 0, 32)

	// free / class：连续分钟合并。
	out = append(out, b.runs(WindowTypeFree, func(i int) bool { return b.free[i] })...)
	out = append(out, b.runs(WindowTypeClass, func(i int) bool { return b.busy[i] && !b.reserved[i] })...)

	// reserved / signin：配置窗口，裁剪到预测区间。
	for i := range b.st.Reserved {
		w := b.st.Reserved[i]
		if !w.Enabled {
			continue
		}
		title := strings.TrimSpace(w.Title)
		if title == "" {
			title = w.ID
		}
		for _, occ := range b.occurrences(core.Block{Date: w.Date, Days: w.Days, Start: w.Start, End: w.End}) {
			if clipped, ok := b.clip(occ.start, occ.end); ok {
				out = append(out, ForecastWindow{Type: WindowTypeReserved, Title: title,
					Start: core.TimeOf(clipped.start), End: core.TimeOf(clipped.end)})
			}
		}
	}
	for i := range b.st.SigninWindows {
		w := b.st.SigninWindows[i]
		if !w.Enabled {
			continue
		}
		title := strings.TrimSpace(w.Title)
		if title == "" {
			title = w.ID
		}
		if title == "" {
			title = "签到"
		}
		for _, occ := range b.occurrences(core.Block{Date: w.Date, Days: w.Days, Start: w.Start, End: w.End}) {
			if clipped, ok := b.clip(occ.start, occ.end); ok {
				out = append(out, ForecastWindow{Type: WindowTypeSignin, Title: title,
					Start: core.TimeOf(clipped.start), End: core.TimeOf(clipped.end)})
			}
		}
	}
	// away：课表里声明的可用块（v1 语义）。
	for i := range b.st.Timetable.Blocks {
		blk := b.st.Timetable.Blocks[i]
		if blk.Policy == core.PolicyBusy {
			continue
		}
		title := strings.TrimSpace(blk.Label)
		if title == "" {
			title = strings.TrimSpace(blk.ID)
		}
		if title == "" {
			title = "可用时段"
		}
		for _, occ := range b.occurrences(blk) {
			if clipped, ok := b.clip(occ.start, occ.end); ok {
				out = append(out, ForecastWindow{Type: WindowTypeAway, Title: title,
					Start: core.TimeOf(clipped.start), End: core.TimeOf(clipped.end)})
			}
		}
	}

	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].Start.Std().Equal(out[j].Start.Std()) {
			return out[i].Start.Std().Before(out[j].Start.Std())
		}
		return out[i].Type < out[j].Type
	})
	return out
}

// runs 把满足 match 的连续分钟合并成时间带。
func (b *forecastBuilder) runs(kind string, match func(int) bool) []ForecastWindow {
	out := make([]ForecastWindow, 0, 8)
	for i := 0; i < b.total; {
		if !match(i) {
			i++
			continue
		}
		j := i + 1
		for j < b.total && match(j) {
			j++
		}
		title := "可排期"
		if kind == WindowTypeClass {
			title = "上课/占用"
			if policy, block := b.st.Timetable.PolicyAt(b.start.Add(time.Duration(i) * time.Minute)); policy == core.PolicyBusy && block != nil {
				if label := strings.TrimSpace(block.Label); label != "" {
					title = label
				} else if id := strings.TrimSpace(block.ID); id != "" {
					title = id
				}
			}
		}
		out = append(out, ForecastWindow{
			Type:  kind,
			Title: title,
			Start: core.TimeOf(b.start.Add(time.Duration(i) * time.Minute)),
			End:   core.TimeOf(b.start.Add(time.Duration(j) * time.Minute)),
		})
		i = j
	}
	return out
}

// clip 把区间裁剪到预测区间；没有交集返回 ok=false。
func (b *forecastBuilder) clip(start, end time.Time) (occurrence, bool) {
	if !end.After(b.start) || !start.Before(b.end) {
		return occurrence{}, false
	}
	if start.Before(b.start) {
		start = b.start
	}
	if end.After(b.end) {
		end = b.end
	}
	if !end.After(start) {
		return occurrence{}, false
	}
	return occurrence{start: start, end: end}, true
}

// ---------- 冲突 ----------

// buildConflicts 检查固定层内部的矛盾：
//   - 规则触发时刻落在保留/上课/签到（不能跑或要批准）的时间带里；
//   - 多条规则在同一分钟触发（规则引擎会按优先级顺序执行，值得提示）。
//
// 课表与保留段之间的重叠**不算冲突**：保留段默认就覆盖上课时段，两者是不同层的
// 约束，报告它们只会让 conflicts 变成噪音（见 docs/SCHEDULE-FORECAST.md）。
func (b *forecastBuilder) buildConflicts(fixed []FixedEntry) []Conflict {
	const maxConflicts = 100
	out := make([]Conflict, 0, 8)
	byMinute := map[int][]string{}

	for _, f := range fixed {
		if f.Kind != FixedKindRule {
			continue
		}
		idx := minuteFloor(f.Start.Std(), b.start)
		if idx < 0 || idx >= b.total {
			continue
		}
		byMinute[idx] = append(byMinute[idx], f.SourceID)
		if len(out) >= maxConflicts {
			continue
		}
		switch {
		case b.reserved[idx]:
			out = append(out, Conflict{
				Kind:    "rule_in_reserved",
				Start:   f.Start,
				Sources: []string{f.SourceID},
				Message: fmt.Sprintf("规则「%s」在保留时段 %s 触发：建出的任务需要批准才能跑", f.Title, formatClockOf(b.start.Add(time.Duration(idx)*time.Minute))),
			})
		case b.busy[idx]:
			out = append(out, Conflict{
				Kind:    "rule_in_class",
				Start:   f.Start,
				Sources: []string{f.SourceID},
				Message: fmt.Sprintf("规则「%s」在上课/占用时段 %s 触发：前台任务会因保留时段被拦，后台任务也可能抢资源", f.Title, formatClockOf(b.start.Add(time.Duration(idx)*time.Minute))),
			})
		case b.signin[idx]:
			out = append(out, Conflict{
				Kind:    "rule_in_signin",
				Start:   f.Start,
				Sources: []string{f.SourceID},
				Message: fmt.Sprintf("规则「%s」在签到窗口 %s 触发：非签到前台任务会被签到窗口拦住", f.Title, formatClockOf(b.start.Add(time.Duration(idx)*time.Minute))),
			})
		}
	}

	// 同一分钟多条规则触发：按分钟排序，保证输出确定。
	minutes := make([]int, 0, len(byMinute))
	for m := range byMinute {
		if len(byMinute[m]) > 1 {
			minutes = append(minutes, m)
		}
	}
	sort.Ints(minutes)
	for _, m := range minutes {
		if len(out) >= maxConflicts {
			break
		}
		ids := append([]string(nil), byMinute[m]...)
		sort.Strings(ids)
		out = append(out, Conflict{
			Kind:    "rule_collision",
			Start:   core.TimeOf(b.start.Add(time.Duration(m) * time.Minute)),
			Sources: ids,
			Message: fmt.Sprintf("多条规则在同一分钟 %s 触发（%s）：引擎按优先级顺序执行，可能互相影响", formatClockOf(b.start.Add(time.Duration(m)*time.Minute)), strings.Join(ids, "、")),
		})
	}
	return out
}

// ---------- 推算层 ----------

// forecastCandidate 是一个参与推演的候选任务（读时计算的优先级字段填好）。
type forecastCandidate struct {
	id       string
	task     core.Task
	score    int
	tier     string
	durMin   int
	assumed  string // history / fallback
	declared bool   // fallback 时是否用了任务声明时长（用于置信度与原因）
	samples  int
	maxMin   float64
	signin   bool
}

// buildProjected 推演未来任务：优先级 + DAG 拓扑 + 窗口 + 资源槽位。
func (b *forecastBuilder) buildProjected() []ProjectedTask {
	cands := b.candidates()
	if len(cands) == 0 {
		return []ProjectedTask{}
	}
	candByID := make(map[string]forecastCandidate, len(cands))
	rank := make(map[string]int, len(cands))
	for i := range cands {
		candByID[cands[i].id] = cands[i]
		rank[cands[i].id] = i
	}

	// 候选子图上的入度/后继（只算「前驱也在候选里」的依赖；其余前驱按已存在状态处理）。
	indeg := make(map[string]int, len(cands))
	children := make(map[string][]string, len(cands))
	for i := range cands {
		indeg[cands[i].id] = 0
	}
	for i := range cands {
		seen := map[string]bool{}
		for _, dep := range cands[i].task.DependsOn {
			if _, ok := candByID[dep]; !ok || seen[dep] {
				continue
			}
			seen[dep] = true
			indeg[cands[i].id]++
			children[dep] = append(children[dep], cands[i].id)
		}
	}

	// Kahn：每轮从 ready 里取优先级最高（rank 最小）的候选，保证
	// 「前驱先排」与「高优先级先排」同时成立。
	ready := make([]string, 0, len(cands))
	for i := range cands {
		if indeg[cands[i].id] == 0 {
			ready = append(ready, cands[i].id)
		}
	}

	out := make([]ProjectedTask, 0, len(cands))
	outcome := make(map[string]ProjectedTask, len(cands))
	for len(ready) > 0 {
		sort.SliceStable(ready, func(i, j int) bool { return rank[ready[i]] < rank[ready[j]] })
		id := ready[0]
		ready = ready[1:]
		c := candByID[id]
		pt := b.projectOne(c, outcome)
		outcome[id] = pt
		out = append(out, pt)
		for _, child := range children[id] {
			indeg[child]--
			if indeg[child] == 0 {
				ready = append(ready, child)
			}
		}
	}

	// 剩下入度 > 0 的是环（正常写入路径会被 ValidateDeps 挡住，这里保守处理）。
	if len(out) < len(cands) {
		for i := range cands {
			id := cands[i].id
			if _, done := outcome[id]; done {
				continue
			}
			out = append(out, b.blockedResult(cands[i], []string{BlockReasonDependencyBlocked},
				"依赖成环，无法确定执行顺序"))
		}
	}
	return out
}

// candidates 收集候选任务并排好优先级序：pending/approved，按 priority 口径排序。
func (b *forecastBuilder) candidates() []forecastCandidate {
	ctx := priority.Context{
		Now:                      b.start,
		Mode:                     b.st.Timetable.ModeAt(b.start),
		SigninWindowRemainingMin: b.signinWindowRemaining(),
		SigninTitleCompat:        b.st != nil && b.st.Settings.SigninTitleCompat,
	}
	tasks := make([]core.Task, 0, len(b.st.Tasks))
	scores := make(map[string]int, len(b.st.Tasks))
	seen := make(map[string]bool, len(b.st.Tasks))
	for i := range b.st.Tasks {
		t := b.st.Tasks[i]
		if t.Status != core.TaskPending && t.Status != core.TaskApproved {
			continue
		}
		id := strings.TrimSpace(t.ID)
		if id == "" {
			id = strings.TrimSpace(t.Title)
		}
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		enriched := priority.Enrich(t, ctx) // 返回副本，不写回 st.Tasks
		tasks = append(tasks, enriched)
		scores[enriched.ID] = enriched.PriorityScore
	}
	sorted := priority.SortTasks(tasks, scores)

	out := make([]forecastCandidate, 0, len(sorted))
	for i := range sorted {
		t := sorted[i]
		c := forecastCandidate{task: t, score: t.PriorityScore, tier: t.PriorityTier}
		c.id = strings.TrimSpace(t.ID)
		if c.id == "" {
			c.id = strings.TrimSpace(t.Title)
		}
		c.durMin, c.assumed, c.samples, c.maxMin, c.declared = b.durationOf(t)
		c.signin = priority.IsSigninTaskWithCompat(t, ctx.SigninTitleCompat)
		out = append(out, c)
	}
	return out
}

// durationOf 决定预计耗时与依据：
//  1. logs/durations.csv 有样本 → T25 的 EstimateMinutes（最长×1.2），assumed=history；
//  2. 没样本但任务声明了 durationMin → 用声明值，assumed=fallback（declared=true）；
//  3. 都没有 → ForecastFallbackMinutes（30 分钟），低置信。
func (b *forecastBuilder) durationOf(t core.Task) (dur int, assumed string, samples int, maxMin float64, declared bool) {
	if stat, ok := lookupStat(b.stats, candidate{id: strings.TrimSpace(t.ID), title: strings.TrimSpace(t.Title)}); ok &&
		stat.Samples > 0 && !math.IsNaN(stat.MaxMin) && !math.IsInf(stat.MaxMin, 0) && stat.MaxMin >= 0 {
		return EstimateMinutes(stat.MaxMin), DurationSourceHistory, stat.Samples, stat.MaxMin, false
	}
	if t.DurationMin > 0 {
		return t.DurationMin, DurationSourceFallback, 0, 0, true
	}
	return ForecastFallbackMinutes, DurationSourceFallback, 0, 0, false
}

// projectOne 推演单个候选：检查依赖 → 找窗口+资源起点 → 产出结果。
func (b *forecastBuilder) projectOne(c forecastCandidate, outcome map[string]ProjectedTask) ProjectedTask {
	// 1) 依赖：候选内的前驱按推算结果排；已存在任务按状态判定；running 按租约到期。
	depUntil, depBlocked, depReasons := b.dependencyState(c, outcome)
	if len(depBlocked) > 0 {
		return b.blockedResult(c, depBlocked, depReasons...)
	}

	// 2) 起点游标：now / 前驱预计完成 / 重试冷却。
	reasons := append([]string{}, depReasons...)
	blockedBy := []string{}
	if c.task.Status == core.TaskPending {
		blockedBy = append(blockedBy, BlockReasonPendingApproval)
		reasons = append(reasons, "任务待批准：预计起点按「批准后立即可跑」计算")
	}
	cursor := 0
	if !depUntil.IsZero() {
		cursor = minuteCeil(depUntil, b.start)
		if cursor < 0 {
			cursor = 0
		}
	}
	if c.task.NextRetryAt != nil {
		if retryAt := c.task.NextRetryAt.Std(); retryAt.After(b.start) {
			if idx := minuteCeil(retryAt, b.start); idx > cursor {
				cursor = idx
				reasons = append(reasons, fmt.Sprintf("重试冷却到 %s 之后才能再跑", formatClockOf(retryAt)))
			}
		}
	}

	// 3) 纯窗口口径的最早/最晚起点（不含资源争用，给界面画范围）。
	var earliest, latest *core.Time
	earliestIdx, hasEarliest := b.firstWindowSlot(cursor, c.durMin, c.signin)
	if hasEarliest {
		t := b.start.Add(time.Duration(earliestIdx) * time.Minute)
		et := core.TimeOf(t)
		earliest = &et
		if lastIdx, ok := b.lastWindowSlot(cursor, c.durMin, c.signin); ok {
			lt := core.TimeOf(b.start.Add(time.Duration(lastIdx) * time.Minute))
			latest = &lt
		}
	}

	// 4) 与 acquire 相同，短任务按声明时长判定，历史估时仅影响预测区间。
	need := b.effectiveResources(c.task.Resources, !c.signin && c.task.CPUSlotExempt())

	// 5) 找「窗口 + 资源」都可用的最早起点。
	startIdx, ok, blockedByResource := b.firstResourceSlot(cursor, c.durMin, need, c.signin)
	if !ok {
		var pt ProjectedTask
		if blockedByResource {
			pt = b.blockedResult(c, append(blockedBy, BlockReasonResourceConflict),
				append(reasons, b.resourceBlockReason(need))...)
		} else {
			// 窗口本身就不够：纯窗口口径也找不到。
			msg := fmt.Sprintf("预测范围内没有 %d 分钟连续可用窗口（保留/上课/签到占用）", c.durMin)
			if c.signin {
				msg = fmt.Sprintf("预测范围内没有 %d 分钟连续可用窗口（上课/保留占用）", c.durMin)
			}
			pt = b.blockedResult(c, append(blockedBy, BlockReasonWindowWait), append(reasons, msg)...)
		}
		// 起点虽然没排上，但「纯窗口口径」的范围仍能帮人判断瓶颈在哪。
		pt.EarliestStart = earliest
		pt.LatestStart = latest
		return pt
	}

	// 6) 复用刚才检查的槽位需求。即使免掉了唯一的 CPU 槽位，仍计一份并发。
	start := b.start.Add(time.Duration(startIdx) * time.Minute)
	end := start.Add(time.Duration(c.durMin) * time.Minute)
	b.sim = append(b.sim, simLease{start: startIdx, end: startIdx + c.durMin, res: need})

	// 7) 解释「为什么不是 now 开始」。
	if hasEarliest && earliestIdx > cursor {
		blockedBy = append(blockedBy, BlockReasonWindowWait)
		reasons = append(reasons, fmt.Sprintf("等待可用窗口：最早 %s 才有 %d 分钟连续空闲", formatClockOf(earliest.Std()), c.durMin))
	}
	if hasEarliest && startIdx > earliestIdx {
		blockedBy = append(blockedBy, BlockReasonResourceConflict)
		reasons = append(reasons, fmt.Sprintf("资源等待：窗口 %s 可用，但要等到 %s 才有空闲资源", formatClockOf(earliest.Std()), formatClockOf(start)))
	}
	if cursor < b.total && b.signin[cursor] && !c.signin {
		blockedBy = append(blockedBy, BlockReasonSigninWindow)
		reasons = append(reasons, "当前处于签到窗口（只给签到类任务），非签到任务需等窗口结束")
	}
	if c.assumed == DurationSourceFallback && !c.declared {
		blockedBy = append(blockedBy, BlockReasonInsufficientHistory)
		reasons = append(reasons, "无历史样本且任务未声明时长，按 30 分钟兜底估算（低置信）")
	}
	if msg := b.probePressure(c); msg != "" {
		reasons = append(reasons, msg)
	}
	reasons = append(reasons, b.durationReason(c))

	return ProjectedTask{
		TaskID:          c.id,
		Title:           c.task.Title,
		Priority:        c.task.Priority,
		Tier:            c.tier,
		EstimatedStart:  timePtr(start),
		EstimatedEnd:    timePtr(end),
		EarliestStart:   earliest,
		LatestStart:     latest,
		Confidence:      b.confidenceOf(c),
		BlockedBy:       dedupeStrings(blockedBy),
		Reasons:         dedupeStrings(reasons),
		DurationMin:     c.durMin,
		AssumedDuration: c.assumed,
	}
}

// blockedResult 生成一条「排不上」的结果：不带 estimatedStart/End，但保留原因。
func (b *forecastBuilder) blockedResult(c forecastCandidate, blockedBy []string, reasons ...string) ProjectedTask {
	all := append([]string{}, reasons...)
	if msg := b.probePressure(c); msg != "" {
		all = append(all, msg)
	}
	all = append(all, b.durationReason(c))
	return ProjectedTask{
		TaskID:          c.id,
		Title:           c.task.Title,
		Priority:        c.task.Priority,
		Tier:            c.tier,
		Confidence:      b.confidenceOf(c),
		BlockedBy:       dedupeStrings(blockedBy),
		Reasons:         dedupeStrings(all),
		DurationMin:     c.durMin,
		AssumedDuration: c.assumed,
	}
}

// probePressure 返回「当前探针显示资源紧张」的提示（空 = 没有）。
//
// 边界：探针是**当下快照**，不能拿来预测未来 7 天的显存/CPU/前台占用，所以它
// 不参与排期硬约束；这里只用于解释「实际开始时间可能比预测更晚」并降一档置信度。
func (b *forecastBuilder) probePressure(c forecastCandidate) string {
	if !c.signin {
		if _, wantsFG := c.task.Resources["foreground"]; wantsFG && b.probes.ForegroundOK && len(b.probes.Foreground) > 0 {
			return "当前前台被占用（检测到 " + strings.Join(b.probes.Foreground, "、") + "），实际开始可能推迟"
		}
	}
	if hasGPUResource(c.task.Resources) && b.probes.VramOK && b.probes.VramTotalGB > 0 {
		need := b.admit.NeedFor(c.task.Kind, c.task.VramGB, c.task.RamGB)
		freeReal := b.probes.VramTotalGB - b.probes.VramUsedGB - core.ReservedAmount(b.st, "vram")
		if need.VramGB > 0 && freeReal < need.VramGB+b.admit.VramHeadroomGB {
			return fmt.Sprintf("当前真可用显存 %.1fGB < 需 %.1fGB+%.1fGB，实际开始可能推迟",
				freeReal, need.VramGB, b.admit.VramHeadroomGB)
		}
	}
	if _, wantsCPU := c.task.Resources["cpu"]; wantsCPU && b.probes.CPUOK && b.probes.CPUUtilPct >= b.admit.CPUGatePct {
		return fmt.Sprintf("当前 CPU 利用率 %d%% ≥ 门限 %d%%，实际开始可能推迟", b.probes.CPUUtilPct, b.admit.CPUGatePct)
	}
	return ""
}

// hasGPUResource 判断任务声明里是否要 GPU（含 T49 的按卡键）。
func hasGPUResource(res map[string]int) bool {
	if _, ok := res["gpu"]; ok {
		return true
	}
	for k := range res {
		if strings.HasPrefix(k, "gpu:") || k == "igpu" {
			return true
		}
	}
	return false
}

// dependencyState 计算前驱是否满足，并返回「最早可以开始」的时间。
//
// 口径与 taskqueue.DependenciesMet 一致：done 才算满足；failed/缺失 = 永远阻塞。
// 候选内的前驱用推算结果（前驱先排）；running 的前驱按租约 expiresAt 预计完成；
// preempted/expired 等未完成状态按阻塞处理（预测不假设它们会自动恢复）。
func (b *forecastBuilder) dependencyState(c forecastCandidate, outcome map[string]ProjectedTask) (until time.Time, blocked []string, reasons []string) {
	for _, dep := range c.task.DependsOn {
		dep = strings.TrimSpace(dep)
		if dep == "" {
			continue
		}
		if oc, ok := outcome[dep]; ok {
			if oc.EstimatedEnd == nil {
				blocked = append(blocked, BlockReasonDependencyBlocked)
				reasons = append(reasons, fmt.Sprintf("依赖任务「%s」本身排不上（%s）", oc.Title, strings.Join(oc.BlockedBy, "、")))
				continue
			}
			if t := oc.EstimatedEnd.Std(); t.After(until) {
				until = t
			}
			reasons = append(reasons, fmt.Sprintf("依赖「%s」预计 %s 完成", oc.Title, formatClockOf(oc.EstimatedEnd.Std())))
			continue
		}
		dt := taskqueue.FindTask(b.st.Tasks, dep)
		if dt == nil {
			blocked = append(blocked, BlockReasonDependencyBlocked)
			reasons = append(reasons, fmt.Sprintf("依赖任务 %s 已不存在", dep))
			continue
		}
		switch dt.Status {
		case core.TaskDone:
			// 已完成，不影响起点。
		case core.TaskRunning:
			if lease := core.HolderLease(b.st.Leases, dep); lease != nil {
				if t := lease.ExpiresAt.Std(); t.After(until) {
					until = t
				}
				reasons = append(reasons, fmt.Sprintf("依赖「%s」正在运行，按租约预计 %s 结束", titleOf(dt), formatClockOf(lease.ExpiresAt.Std())))
			}
		case core.TaskFailed:
			blocked = append(blocked, BlockReasonDependencyBlocked)
			reasons = append(reasons, fmt.Sprintf("依赖「%s」已失败，本任务不会再自动开始", titleOf(dt)))
		default:
			blocked = append(blocked, BlockReasonDependencyBlocked)
			reasons = append(reasons, fmt.Sprintf("依赖「%s」处于未完成状态（%s），预测不假设它会自动恢复", titleOf(dt), dt.Status))
		}
	}
	return until, dedupeStrings(blocked), dedupeStrings(reasons)
}

// resourceBlockReason 解释资源为什么一直不够。
func (b *forecastBuilder) resourceBlockReason(need map[string]int) string {
	for res, n := range need {
		if n <= 0 {
			continue
		}
		if cap := b.capacityOf(res); n > cap {
			return fmt.Sprintf("资源不足：%s 需求 %d 超过容量 %d", resourceDisplay(res), n, cap)
		}
	}
	if b.limit > 0 {
		return fmt.Sprintf("资源不足：同时运行任务数已达上限 %d，预测区间内等不到释放", b.limit)
	}
	return "资源不足：资源槽位在预测区间内一直被占用（没有租约在区间内到期）"
}

// durationReason 解释本次耗时依据（与 assumedDuration 对应）。
func (b *forecastBuilder) durationReason(c forecastCandidate) string {
	if c.assumed == DurationSourceHistory {
		return fmt.Sprintf("耗时依据：历史实测样本 %d 条，最长 %g 分钟 ×1.2（T25 口径）", c.samples, c.maxMin)
	}
	if c.declared {
		return fmt.Sprintf("耗时依据：无足够历史样本，使用任务声明时长 %d 分钟", c.durMin)
	}
	return fmt.Sprintf("耗时依据：无历史样本且未声明时长，按兜底 %d 分钟估算", c.durMin)
}

// confidenceOf 计算置信度：
//   - 历史 >=5 条 high，3–4 条 medium，1–2 条 low（与 T25 同一阈值）；
//   - 无历史但任务声明了时长 → medium；
//   - 30 分钟兜底 → low；
//   - pending 任务再降一档（批准与否决定它能不能开始）。
func (b *forecastBuilder) confidenceOf(c forecastCandidate) string {
	conf := ConfidenceLow
	switch {
	case c.assumed == DurationSourceHistory && c.samples >= 5:
		conf = ConfidenceHigh
	case c.assumed == DurationSourceHistory && c.samples >= 3:
		conf = ConfidenceMedium
	case c.assumed == DurationSourceHistory:
		conf = ConfidenceLow
	case c.declared:
		conf = ConfidenceMedium
	}
	if c.task.Status == core.TaskPending {
		conf = downgradeConfidence(conf)
	}
	if b.probePressure(c) != "" {
		conf = downgradeConfidence(conf)
	}
	return conf
}

// downgradeConfidence 把置信度降一档（low 保持 low）。
func downgradeConfidence(conf string) string {
	switch conf {
	case ConfidenceHigh:
		return ConfidenceMedium
	case ConfidenceMedium:
		return ConfidenceLow
	default:
		return ConfidenceLow
	}
}

// signinWindowRemaining 返回当前签到窗口剩余分钟（0 = 当前没有签到窗口）。
// 与 apibase.CurrentSignin 同一判定口径，但只用于 priority 打分的紧迫加分。
func (b *forecastBuilder) signinWindowRemaining() int {
	for i := range b.st.SigninWindows {
		w := &b.st.SigninWindows[i]
		if !w.Enabled || !windowActiveAt(*w, b.start) {
			continue
		}
		// 找包含现在的那个「某天展开区间」（跨零点窗口看前一天）。
		for off := 0; off >= -1; off-- {
			day := b.start.AddDate(0, 0, off)
			start, end, ok := core.Block{Days: w.Days, Start: w.Start, End: w.End}.SpanOn(day)
			if !ok || b.start.Before(start) || !b.start.Before(end) {
				continue
			}
			mins := int(end.Sub(b.start)/time.Minute) + 1
			if mins > 0 {
				return mins
			}
		}
	}
	return 0
}

// fillSummary 填汇总计数（时间带分钟数来自时间轴分类）。
func (b *forecastBuilder) fillSummary(res *Forecast) {
	res.Summary.Fixed = len(res.Fixed)
	res.Summary.Projected = len(res.Projected)
	for _, p := range res.Projected {
		if p.EstimatedStart != nil {
			res.Summary.Scheduled++
		} else {
			res.Summary.Blocked++
		}
		res.Summary.ByConfidence[p.Confidence]++
		for _, r := range p.BlockedBy {
			res.Summary.ByReason[r]++
		}
	}
	// 时间带分钟数按「互斥口径」统计，四者之和 = days×1440：
	// 签到窗口 → free（非签到类可排期）→ class（PolicyBusy 占用）→ 其余保留。
	for i := 0; i < b.total; i++ {
		switch {
		case b.signin[i]:
			res.Summary.SigninMinutes++
		case b.free[i]:
			res.Summary.FreeMinutes++
		case b.busy[i]:
			res.Summary.ClassMinutes++
		default:
			res.Summary.ReservedMinutes++
		}
	}
}

// ---------- 小工具 ----------

// minuteFloor 返回 t 相对 base 的分钟索引（向下取整），可为负。
func minuteFloor(t, base time.Time) int {
	return int(t.Sub(base) / time.Minute)
}

// minuteCeil 返回 t 相对 base 的分钟索引（向上取整），可为负。
func minuteCeil(t, base time.Time) int {
	d := t.Sub(base)
	if d <= 0 {
		return int(math.Floor(d.Minutes()))
	}
	return int(math.Ceil(d.Minutes()))
}

// timePtr 把 time.Time 包成 core.Time 指针（omitempty 用）。
func timePtr(t time.Time) *core.Time {
	v := core.TimeOf(t)
	return &v
}

// formatClockOf 格式化时刻给人看：始终带月日与时分（预测跨天，只给 HH:MM 会误读）。
func formatClockOf(t time.Time) string {
	return t.Format("01-02 15:04")
}

// titleOf 返回任务标题（空则用 id）。
func titleOf(t *core.Task) string {
	if t == nil {
		return ""
	}
	if s := strings.TrimSpace(t.Title); s != "" {
		return s
	}
	return t.ID
}

// boolToInt 把布尔转 0/1（前缀和用）。
func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// dedupeStrings 去重并保持首次出现顺序（原因/阻塞码不重复）。
func dedupeStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// resourceDisplay 是资源键在给人看文案里的显示名（只影响文案）。
func resourceDisplay(res string) string {
	switch strings.ToLower(res) {
	case "gpu":
		return "GPU"
	case "cpu":
		return "CPU"
	case "vram":
		return "VRAM"
	case "ram":
		return "RAM"
	case "network":
		return "网络"
	case "foreground":
		return "前台"
	}
	return res
}
