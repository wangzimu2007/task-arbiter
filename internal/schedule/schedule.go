// Package schedule 在「实测耗时历史」之上提供只读的排期计算，包含两部分：
//
//   - Build（T25）：每个候选任务的耗时估算与「接下来哪段空窗可用」的排期建议；
//   - BuildForecast（T88，见 forecast.go）：两层时间预测——fixed[] 精确层（保留段/
//     签到窗口/课表块/规则下次触发）与 projected[] 推算层（按优先级 + DAG 拓扑 +
//     资源槽位 + 可用窗口推演预计起止、置信度与阻塞原因）。
//
// 定位：**只算建议/预测，绝不写状态**。不创建任务、不改课表、不动租约；HTTP 层
// （internal/api 的 GET /api/schedule/suggestions、/api/schedule/forecast 与 /api/ics）
// 负责读数据、组装响应；这里保持纯函数，便于把样本不足 / 置信度 / 冲突避让这些边界钉死。
//
// Build 的算法（可解释）：
//  1. 候选 = 启用的登记表任务 + 队列里 pending/approved 的任务（同一标题去重，
//     正在跑/已结束的不再建议）。
//  2. 预计耗时取自 durations.csv 聚合：estimate = max(1, ceil(历史最长 × 1.2))，
//     与校准脚本 / GET /api/duration-stats 的 suggestedMin 同一算法；同时带出
//     中位数、最长值与样本数。
//  3. 置信度只看样本数：>=5 高 / 3-4 中 / 1-2 低 / 0 = 样本不足（不给时间窗，
//     因为没法估算要占多久）。
//  4. 空闲判定按 5 分钟扫一遍时间轴：工作时段内、课表策略为 free（可用）、
//     不在保留段、没有被租约占着。连续可用区间合并成「空闲窗」，再按候选顺序
//     贪心占用，避免不同任务建议到同一个窗里。
//  5. 结果里的 windows 是建议，不是排期承诺；调用方不得据此自动建任务。
package schedule

import (
	"math"
	"sort"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// 置信度取值（前端直接映射成文案，不要在服务端拼中文）。
const (
	ConfidenceHigh         = "high"
	ConfidenceMedium       = "medium"
	ConfidenceLow          = "low"
	ConfidenceInsufficient = "insufficient"
)

// reasonCode 解释「为什么没有时间窗」。
const (
	// ReasonNoSamples：没有实测样本，估不出耗时。
	ReasonNoSamples = "no_samples"
	// ReasonNoFreeWindow：有样本，但时间范围内没有足够长的可用窗。
	ReasonNoFreeWindow = "no_free_window"
)

// 候选来源。
const (
	KindRegistry = "registry"
	KindQueue    = "queue"
)

const (
	defaultDays       = 7
	maxDays           = 60
	defaultHourFrom   = 8 * 60  // 08:00
	defaultHourTo     = 23 * 60 // 23:00
	defaultMaxWindows = 2
	maxMaxWindows     = 5
	defaultStepMin    = 5
)

// Stat 是一条「实测耗时」聚合（来自 logs/durations.csv，字段与
// GET /api/duration-stats 的 items 对齐）。
type Stat struct {
	Name      string
	Samples   int
	MedianMin float64
	MaxMin    float64
}

// Options 是一次建议计算的参数。
//
// 零值可用：Days=7、工作时段 08:00–23:00、每个任务最多 2 个窗。
type Options struct {
	Now        time.Time
	Days       int // 1..60
	HourFrom   int // 分钟数（0..1439）
	HourTo     int // 分钟数（1..1440），必须大于 HourFrom
	MaxWindows int // 每个任务最多几个建议窗（1..5）
}

// Window 是一个建议时间窗（绝对时间，带时区）。
type Window struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

// Suggestion 是单个任务（登记项/队列任务）的建议结果。
type Suggestion struct {
	// TaskID：登记表任务 = 登记名；队列任务 = 任务 id。
	TaskID string `json:"taskId"`
	Title  string `json:"title"`
	Kind   string `json:"kind"`
	// Samples 是耗时历史样本数（0 = 没有样本）。
	Samples int `json:"samples"`
	// EstimateMin 是建议预留的分钟数（历史最长 ×1.2 向上取整，至少 1）。
	EstimateMin int `json:"estimateMin"`
	// MedianMin / MaxMin 是历史中位/最长耗时（分钟），没有样本时为 0。
	MedianMin float64 `json:"medianMin"`
	MaxMin    float64 `json:"maxMin"`
	// Confidence 是 high / medium / low / insufficient（见常量）。
	Confidence string `json:"confidence"`
	// Insufficient=true 表示样本不足，此时 Windows 为空、ReasonCode=no_samples。
	Insufficient bool `json:"insufficient"`
	// ReasonCode 只在没有给出时间窗时出现：no_samples / no_free_window。
	ReasonCode string `json:"reasonCode,omitempty"`
	// Windows 是按时间先后排好的建议窗（可能为空）。
	Windows []Window `json:"windows"`
}

// Result 是一次计算的完整结果，供 JSON 端点与 ICS 事件组装共用。
type Result struct {
	// GeneratedAt 是计算时刻（服务端注入，便于测试固定）。
	GeneratedAt time.Time `json:"generatedAt"`
	// HorizonStart / HorizonEnd 是计算覆盖的时间范围。
	HorizonStart time.Time `json:"horizonStart"`
	HorizonEnd   time.Time `json:"horizonEnd"`
	// DayStartMin / DayEndMin 是使用的工作时段（当天分钟数）。
	DayStartMin int `json:"dayStartMin"`
	DayEndMin   int `json:"dayEndMin"`
	// Items 按候选顺序（调用方按优先级排好）返回，包含样本不足项。
	Items []Suggestion `json:"items"`
	// Insufficient 是样本不足的条数；Unscheduled 是有样本但没有空闲窗的条数。
	Insufficient int `json:"insufficient"`
	Unscheduled  int `json:"unscheduled"`
}

type candidate struct {
	id    string
	title string
	kind  string
}

// Build 计算排期建议。st 为空时返回空结果（不 panic）。
//
// 只读：不会修改 st，也不会写任何文件。
func Build(st *core.State, stats map[string]Stat, opts Options) Result {
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	opts = normalize(opts, now)
	res := Result{
		GeneratedAt:  now,
		HorizonStart: now,
		HorizonEnd:   now.AddDate(0, 0, opts.Days),
		DayStartMin:  opts.HourFrom,
		DayEndMin:    opts.HourTo,
		Items:        []Suggestion{},
	}
	if st == nil {
		return res
	}

	cands := candidates(st)
	if len(cands) == 0 {
		return res
	}

	// 空闲窗只扫一遍，所有候选复用。
	free := freeWindows(st, opts, res.HorizonStart, res.HorizonEnd)

	// taken 记录已经分给前面候选的建议窗：后面的候选不再重复建议同一段时间。
	taken := make([]Window, 0, len(cands))
	for _, c := range cands {
		stat, ok := lookupStat(stats, c)
		sug := Suggestion{
			TaskID:       c.id,
			Title:        c.title,
			Kind:         c.kind,
			MedianMin:    0,
			MaxMin:       0,
			Windows:      []Window{},
			Confidence:   ConfidenceInsufficient,
			Insufficient: true,
			ReasonCode:   ReasonNoSamples,
		}
		if ok && stat.Samples > 0 && !math.IsNaN(stat.MaxMin) && !math.IsInf(stat.MaxMin, 0) && stat.MaxMin >= 0 {
			sug.Samples = stat.Samples
			sug.MedianMin = round2(stat.MedianMin)
			sug.MaxMin = round2(stat.MaxMin)
			sug.EstimateMin = EstimateMinutes(stat.MaxMin)
			sug.Confidence = confidenceFor(stat.Samples)
			sug.Insufficient = false
			sug.ReasonCode = ""
			sug.Windows = allocate(free, taken, sug.EstimateMin, opts.MaxWindows)
			if len(sug.Windows) > 0 {
				taken = append(taken, sug.Windows...)
			} else {
				sug.ReasonCode = ReasonNoFreeWindow
			}
		} else {
			// 有统计行但样本为 0（或数值坏了）同样按样本不足处理，绝不用估算值。
			sug.Samples = 0
		}
		if sug.Insufficient {
			res.Insufficient++
		} else if len(sug.Windows) == 0 {
			res.Unscheduled++
		}
		res.Items = append(res.Items, sug)
	}
	return res
}

// normalize 把参数夹到合法范围（HTTP 层已校验，这里兜底防越界扫描）。
func normalize(opts Options, now time.Time) Options {
	if opts.Days <= 0 {
		opts.Days = defaultDays
	}
	if opts.Days > maxDays {
		opts.Days = maxDays
	}
	// HourFrom/HiurTo 同时为 0 视为「没设置」→ 默认 08:00–23:00；
	// 只设了一个时 0 是合法值（00:00），这样调用方仍能表达「从零点开始」。
	if opts.HourFrom == 0 && opts.HourTo == 0 {
		opts.HourFrom = defaultHourFrom
		opts.HourTo = defaultHourTo
	}
	if opts.HourFrom < 0 || opts.HourFrom >= 24*60 {
		opts.HourFrom = defaultHourFrom
	}
	if opts.HourTo <= 0 || opts.HourTo > 24*60 || opts.HourTo <= opts.HourFrom {
		// 结束早于开始 / 越界：整组回落到默认工作时段（只修一半会得到
		// 「20:00–23:00」这种用户没要过的窗）。
		opts.HourFrom = defaultHourFrom
		opts.HourTo = defaultHourTo
	}
	if opts.MaxWindows <= 0 {
		opts.MaxWindows = defaultMaxWindows
	}
	if opts.MaxWindows > maxMaxWindows {
		opts.MaxWindows = maxMaxWindows
	}
	if opts.Now.IsZero() {
		opts.Now = now
	}
	return opts
}

// candidates 组装候选：启用登记表 + 队列里待跑任务，同一标题只留一个
// （登记表优先），正在跑/已结束的不再建议。
func candidates(st *core.State) []candidate {
	out := make([]candidate, 0, len(st.Registry)+len(st.Tasks))
	seen := map[string]bool{}

	running := map[string]bool{} // 正在持有租约的任务 id / 标题（小写）
	for _, l := range st.Leases {
		if l.TaskID != "" {
			running[strings.ToLower(strings.TrimSpace(l.TaskID))] = true
		}
		if l.Title != "" {
			running[strings.ToLower(strings.TrimSpace(l.Title))] = true
		}
	}
	blocked := func(c candidate) bool {
		return running[strings.ToLower(strings.TrimSpace(c.id))] || running[strings.ToLower(strings.TrimSpace(c.title))]
	}

	for _, r := range st.Registry {
		if !r.Enabled {
			continue
		}
		name := strings.TrimSpace(r.Name)
		title := strings.TrimSpace(r.Title)
		if title == "" {
			title = name
		}
		if name == "" && title == "" {
			continue
		}
		if name == "" {
			name = title
		}
		key := strings.ToLower(title)
		if seen[key] {
			continue
		}
		// 登记任务已经在队列里（同 id 或同标题）时也算「已安排」，不重复建议。
		if running[key] || running[strings.ToLower(name)] {
			continue
		}
		seen[key] = true
		out = append(out, candidate{id: name, title: title, kind: KindRegistry})
	}

	for _, task := range st.Tasks {
		if task.Status != core.TaskPending && task.Status != core.TaskApproved {
			continue
		}
		id := strings.TrimSpace(task.ID)
		title := strings.TrimSpace(task.Title)
		if title == "" {
			title = id
		}
		if id == "" && title == "" {
			continue
		}
		if id == "" {
			id = title
		}
		c := candidate{id: id, title: title, kind: KindQueue}
		if blocked(c) {
			continue
		}
		key := strings.ToLower(title)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, c)
	}
	return out
}

// lookupStat 按候选的标题（其次登记名）在统计表里查找；大小写/首尾空格不敏感。
func lookupStat(stats map[string]Stat, c candidate) (Stat, bool) {
	if len(stats) == 0 {
		return Stat{}, false
	}
	for _, name := range []string{c.title, c.id} {
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "" {
			continue
		}
		if s, ok := stats[name]; ok {
			return s, true
		}
	}
	return Stat{}, false
}

// confidenceFor 把样本数映射到置信度（阈值即文档里的口径，前端直接展示）。
func confidenceFor(samples int) string {
	switch {
	case samples >= 5:
		return ConfidenceHigh
	case samples >= 3:
		return ConfidenceMedium
	case samples >= 1:
		return ConfidenceLow
	default:
		return ConfidenceInsufficient
	}
}

// EstimateMinutes 返回建议预留分钟数：max(1, ceil(历史最长 × 1.2))。
// 与 GET /api/duration-stats 的 suggestedMin、校准脚本保持同一算法。
func EstimateMinutes(maxMin float64) int {
	if math.IsNaN(maxMin) || math.IsInf(maxMin, 0) || maxMin < 0 {
		return 1
	}
	v := int(math.Ceil(maxMin * 1.2))
	if v < 1 {
		v = 1
	}
	return v
}

// freeWindows 扫描时间轴，合并出「工作时段内 + 课表可用 + 无租约」的连续空闲窗。
//
// 按 defaultStepMin 扫描而不是做几何集合运算：课表的重叠裁决（priority /
// 窄块 / busy / 晚开始）与跨零点都在 core.Timetable.PolicyAt 里，逐点问它最省心，
// 也不会因为自己拼区间而漏掉边界。
func freeWindows(st *core.State, opts Options, from, to time.Time) []Window {
	if !to.After(from) {
		return nil
	}
	step := time.Duration(defaultStepMin) * time.Minute
	// 起点对齐到下一个 step 边界，保证同样输入得到同样时间窗。
	start := from.Truncate(time.Minute)
	if rem := start.Minute() % defaultStepMin; rem != 0 {
		start = start.Add(time.Duration(defaultStepMin-rem) * time.Minute)
	}

	var out []Window
	var cur *Window
	for t := start; t.Before(to); t = t.Add(step) {
		ok := slotFree(st, t, step, opts)
		if ok {
			if cur == nil {
				cur = &Window{Start: t, End: t.Add(step)}
			} else {
				cur.End = t.Add(step)
			}
			continue
		}
		if cur != nil {
			out = append(out, *cur)
			cur = nil
		}
	}
	if cur != nil {
		out = append(out, *cur)
	}
	return out
}

// slotFree 判断 [t, t+step) 是否整体落在可用工作时段内。
//
// 跨午夜的切片直接判为不可用：默认工作时段 08:00–23:00 不会跨午夜；即使把时段设到
// 00:00–24:00，23:58 这种起始点的建议也没有实用价值，拒绝它比拆半段更简单。
func slotFree(st *core.State, t time.Time, step time.Duration, opts Options) bool {
	end := t.Add(step)
	if end.Day() != t.Day() || end.Month() != t.Month() || end.Year() != t.Year() {
		return false
	}
	mins := t.Hour()*60 + t.Minute()
	if mins < opts.HourFrom || mins+int(step/time.Minute) > opts.HourTo {
		return false
	}
	if reservedBusyAt(st, t) {
		return false
	}
	if leaseBusyAt(st, t) {
		return false
	}
	if policy, _ := st.Timetable.PolicyAt(t); policy == core.PolicyBusy {
		return false
	}
	return true
}

// reservedBusyAt 判断 t 是否落在某个启用的保留段里。
//
// 为什么还要单独看 st.Reserved：保留段写入时会同步到 Timetable.Blocks，正常数据
// 两者一致；但历史数据 / 手工导入可能只留了一份。多查一次只是 O(保留段数)，却能
// 避免把保留时间建议出去。
func reservedBusyAt(st *core.State, t time.Time) bool {
	for _, w := range st.Reserved {
		if !w.Enabled {
			continue
		}
		if windowActiveAt(w, t) {
			return true
		}
	}
	return false
}

// windowActiveAt 判断窗口在 t 时刻生效（支持跨零点，语义与 core.Block.ActiveAt 对齐）。
//
// 一次性 Window（Date 非空，C2/C1）：Date=区间起始日；只看具体日期、忽略 Days；
// 跨午夜（End>24:00 或 e<=s 归一后 >24:00）在次日尾段仍生效；结束时刻不含在内。
// 循环 Window 保持按星期 + 跨零点语义。
func windowActiveAt(w core.Window, t time.Time) bool {
	s, err1 := core.ParseClock(w.Start)
	e, err2 := core.ParseClock(w.End)
	if err1 != nil || err2 != nil {
		return false
	}
	if e <= s {
		e += 24 * 60
	}
	mins := t.Hour()*60 + t.Minute()
	if d := strings.TrimSpace(w.Date); d != "" {
		// 一次性保留段：先算完整 [start,end) 再判 t；End<=Start 已按跨午夜加 24h，
		// 因而可覆盖“起始日+次日+更后一天”的跨第二个午夜区间（C1-A）。
		base, err := time.ParseInLocation("2006-01-02", d, t.Location())
		if err != nil {
			return false
		}
		start := base.Add(time.Duration(s) * time.Minute)
		end := base.Add(time.Duration(e) * time.Minute)
		return !t.Before(start) && t.Before(end)
	}
	day := int(t.Weekday()+6)%7 + 1
	if containsDay(w.Days, day) && mins >= s && mins < e {
		return true
	}
	if e > 24*60 {
		prev := day - 1
		if prev == 0 {
			prev = 7
		}
		if containsDay(w.Days, prev) && mins+24*60 >= s && mins+24*60 < e {
			return true
		}
	}
	return false
}

// leaseBusyAt 判断 t 是否被某个租约占着（租约是「真正在跑」的事实，优先于任何建议）。
func leaseBusyAt(st *core.State, t time.Time) bool {
	for _, l := range st.Leases {
		if t.Before(l.StartedAt.Time) {
			continue
		}
		if !t.Before(l.ExpiresAt.Time) {
			continue
		}
		return true
	}
	return false
}

// allocate 在空闲窗里挑出长度至少 estimate 的片段，返回最多 maxWindows 个建议窗。
// taken 里的时间段视为已建议出去，不能重复分配；分配结果按时间先后返回。
func allocate(free []Window, taken []Window, estimate, maxWindows int) []Window {
	if estimate < 1 || maxWindows < 1 {
		return []Window{}
	}
	need := time.Duration(estimate) * time.Minute
	out := make([]Window, 0, maxWindows)
	for _, fw := range free {
		for _, sub := range subtractWindows(fw, taken) {
			if sub.End.Sub(sub.Start) < need {
				continue
			}
			out = append(out, Window{Start: sub.Start, End: sub.Start.Add(need)})
			if len(out) >= maxWindows {
				return out
			}
		}
	}
	return out
}

// subtractWindows 返回 base 去掉 cuts 之后剩下的片段（按时间排序）。
// 只在单个 base 窗内做减法，cuts 可能与该窗部分重叠。
func subtractWindows(base Window, cuts []Window) []Window {
	if len(cuts) == 0 {
		return []Window{base}
	}
	// 只处理与 base 有交集的 cuts，按开始时间排序后逐段切。
	relevant := make([]Window, 0, len(cuts))
	for _, c := range cuts {
		if c.End.After(base.Start) && c.Start.Before(base.End) {
			relevant = append(relevant, c)
		}
	}
	if len(relevant) == 0 {
		return []Window{base}
	}
	sort.Slice(relevant, func(i, j int) bool { return relevant[i].Start.Before(relevant[j].Start) })

	out := make([]Window, 0, len(relevant)+1)
	cursor := base.Start
	for _, c := range relevant {
		start := c.Start
		if start.Before(cursor) {
			start = cursor
		}
		if !start.Before(base.End) {
			break
		}
		if start.After(cursor) {
			out = append(out, Window{Start: cursor, End: start})
		}
		if c.End.After(cursor) {
			cursor = c.End
		}
		if !cursor.Before(base.End) {
			break
		}
	}
	if cursor.Before(base.End) {
		out = append(out, Window{Start: cursor, End: base.End})
	}
	return out
}

// containsDay 判断 1..7 的星期集合是否包含 day。
func containsDay(days []int, day int) bool {
	for _, d := range days {
		if d == day {
			return true
		}
	}
	return false
}

// dayStart 返回 t 所在自然日的 0 点（保留给按天拆窗/测试使用）。
// round2 与 /api/duration-stats 的数值精度一致（两位小数，前端不用再格式化）。
func round2(v float64) float64 {
	return math.Round(v*100) / 100
}
