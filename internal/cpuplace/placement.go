package cpuplace

import (
	"fmt"
	"sort"
	"strings"
)

// 放置策略（Settings.cpuPlacementStrategy）：
//
//   - balanced-stagger（默认）：空闲度优先 → 物理核错开（每个物理核先取 1 个线程）
//     → P/E 偏好只作为同档内的次级 tie-break；
//   - prefer-p：所有任务都优先 P 核（前台优先的显式选择）；无 P/E 时退化同上；
//   - background-aware：按任务分类**强偏好** P/E（同为空闲档时先按 P/E 选），
//     仍不会用「高占用核」去换 P/E；
//   - off：只给拓扑事实，不给建议（自动绑定也随之停用）。
//
// 任务分类（所有线上策略共用）：
//
//	前台/低延迟      → 优先 P 核
//	重后台           → cpu 槽位 ≥ 2，或 durationMin ≥ 30，或 kind 为 video/game → 优先空闲 P 核
//	轻后台           → cpu 槽位 = 1 且 durationMin < 30 → 优先 E 核
//
// 「空闲度优先于 P/E 偏好」：高占用核（默认 ≥80%）先被排除；P/E 只在剩余候选里排序。
const (
	StrategyBalancedStagger = "balanced-stagger"
	StrategyPreferP         = "prefer-p"
	StrategyBackgroundAware = "background-aware"
	StrategyOff             = "off"

	// DefaultStrategy 是没配置（或历史脏值）时生效的策略。
	DefaultStrategy = StrategyBalancedStagger
	// DefaultBusyThresholdPct 是「高占用、建议避开」的默认阈值（近 30s 平均 %）。
	DefaultBusyThresholdPct = 80
)

// ValidStrategies 返回全部合法策略（设置校验用）。
func ValidStrategies() []string {
	return []string{StrategyBalancedStagger, StrategyPreferP, StrategyBackgroundAware, StrategyOff}
}

// NormalizeStrategy 归一化策略字符串：空/未知值退回默认策略（读路径用，不报错）。
//
// 写路径（POST /api/settings）必须先校验：未知取值要 400，不能静默改成默认。
func NormalizeStrategy(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case StrategyBalancedStagger:
		return StrategyBalancedStagger
	case StrategyPreferP:
		return StrategyPreferP
	case StrategyBackgroundAware:
		return StrategyBackgroundAware
	case StrategyOff:
		return StrategyOff
	}
	return DefaultStrategy
}

// IsValidStrategy 判断策略字符串是否合法（"" 也合法 = 用默认）。
func IsValidStrategy(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", StrategyBalancedStagger, StrategyPreferP, StrategyBackgroundAware, StrategyOff:
		return true
	}
	return false
}

// TaskClass 是放置用的任务分类。
type TaskClass string

const (
	TaskForeground      TaskClass = "foreground"
	TaskHeavyBackground TaskClass = "heavy-background"
	TaskLightBackground TaskClass = "light-background"
)

// Request 是「给某个任务找核」的输入（只包含放置需要的事实，不依赖 core 包）。
type Request struct {
	TaskID string
	// Slots 是任务声明的 cpu 槽位数（resources.cpu）；<1 时按 1 处理。
	Slots int
	// Kind 是任务类别（video / game / image / signin …）。
	Kind string
	// DurationMin 是预估时长；0 = 未声明。
	DurationMin int
	// Foreground 表示任务需要占用前台（低延迟/交互），优先 P 核。
	Foreground bool
	// Manual 表示人工任务（只用于解释，不改变 P/E 偏好）。
	Manual bool
	// Strategy 覆盖策略；空 = 默认策略（调用方通常传设置里的策略）。
	Strategy string
}

// Classify 按规则给任务分类。
func Classify(req Request) TaskClass {
	if req.Foreground {
		return TaskForeground
	}
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if req.Slots >= 2 || req.DurationMin >= 30 || kind == "video" || kind == "game" {
		return TaskHeavyBackground
	}
	return TaskLightBackground
}

// Input 是放置建议的运行时输入。
type Input struct {
	// UtilPct 是每个逻辑核近 30s 平均占用（按 Core.Index 索引；缺失 = 未知，按 0 参与排序）。
	UtilPct []int
	// Reserved 是展开后的预留核（永不参与放置）。
	Reserved map[int]bool
	// Occupied 是当前租约已建议/占用的核（尽量避开）。
	Occupied []int
	// BusyThresholdPct 是「高占用」阈值；0 = DefaultBusyThresholdPct。
	BusyThresholdPct int
}

// Placement 是放置建议（可直接序列化进 /api/state 与 /api/cpu/placement）。
type Placement struct {
	Strategy       string   `json:"strategy"`
	SuggestedCores []int    `json:"suggestedCores"`
	Mask           string   `json:"mask"`
	Reasons        []string `json:"reasons"`
	Confidence     float64  `json:"confidence"`
}

// Suggest 计算放置建议：优先 n 个空闲物理核（每物理核 1 个线程），
// n 超过物理核数时溢出使用同一物理核的 SMT 兄弟（成对给同一个任务）。
//
// 纯函数：拓扑/占用/预留都由调用方喂进来；不读设置、不写库、不改系统状态。
func Suggest(topo Topology, in Input, req Request) Placement {
	strategy := NormalizeStrategy(req.Strategy)
	if strategy == StrategyOff {
		return Placement{
			Strategy:       StrategyOff,
			SuggestedCores: []int{},
			Mask:           MaskHex(nil),
			Reasons:        []string{"策略=off：只提供拓扑事实，不提供放置建议（自动绑定也停用）"},
			Confidence:     0,
		}
	}
	slots := req.Slots
	if slots < 1 {
		slots = 1
	}
	busyTh := in.BusyThresholdPct
	if busyTh <= 0 {
		busyTh = DefaultBusyThresholdPct
	}
	reserved := in.Reserved
	if reserved == nil {
		reserved = map[int]bool{}
	}
	occupied := make(map[int]bool, len(in.Occupied))
	for _, idx := range in.Occupied {
		occupied[idx] = true
	}
	utilOf := func(index int) (int, bool) {
		if index >= 0 && index < len(in.UtilPct) {
			return in.UtilPct[index], true
		}
		return 0, false
	}

	taskClass := Classify(req)
	classPref, classWhy := classPreference(topo, req, strategy)
	reasons := []string{strategyReason(strategy), classWhy}

	type cand struct {
		core      LogicalCore
		util      int
		known     bool
		busy      bool
		occupied  bool
		classRank int
	}
	candidates := make([]cand, 0, len(topo.Cores))
	affinityExcluded := make([]int, 0, 4)
	reservedExcluded := make([]int, 0, 4)
	busyExcluded := make([]int, 0, 4)
	for _, c := range topo.Cores {
		if !c.Usable {
			affinityExcluded = append(affinityExcluded, c.Index)
			continue
		}
		if reserved[c.Index] {
			reservedExcluded = append(reservedExcluded, c.Index)
			continue
		}
		u, known := utilOf(c.Index)
		rank := 0
		if classPref != ClassUnknown && c.Class != ClassUnknown && c.Class != classPref {
			rank = 1
		}
		cd := cand{core: c, util: u, known: known, busy: known && u >= busyTh, occupied: occupied[c.Index], classRank: rank}
		candidates = append(candidates, cd)
		if cd.busy {
			busyExcluded = append(busyExcluded, cd.core.Index)
		}
	}

	if len(reservedExcluded) > 0 {
		reasons = append(reasons, fmt.Sprintf("用户预留核 %s（永不参与放置）", summarizeIndices(reservedExcluded, 8)))
	}
	if len(affinityExcluded) > 0 {
		reasons = append(reasons, fmt.Sprintf("亲和性不可用核 %s（进程 mask 之外，排除）", summarizeIndices(affinityExcluded, 8)))
	}
	// 高占用核：按核给具体理由（最多 4 条，其余汇总），排障时能直接看到是哪个核。
	for i, idx := range busyExcluded {
		if i >= 4 {
			reasons = append(reasons, fmt.Sprintf("另有 %d 个核近30s 平均≥%d%%（避开）", len(busyExcluded)-4, busyTh))
			break
		}
		u, _ := utilOf(idx)
		reasons = append(reasons, fmt.Sprintf("核%d 近30s 平均%d%%（避开）", idx, u))
	}
	occupiedExcluded := make([]int, 0, 4)
	for _, c := range candidates {
		if c.occupied {
			occupiedExcluded = append(occupiedExcluded, c.core.Index)
		}
	}
	if len(occupiedExcluded) > 0 {
		reasons = append(reasons, fmt.Sprintf("核 %s 已被在跑任务的租约建议占用（尽量避开）", summarizeIndices(occupiedExcluded, 4)))
	}

	if len(candidates) == 0 {
		reasons = append(reasons, "没有可用核：全部被用户预留、亲和性排除，或拓扑为空")
		return Placement{Strategy: strategy, SuggestedCores: []int{}, Mask: MaskHex(nil), Reasons: reasons, Confidence: 0}
	}

	// 排序：先避开已占用 → 再避开高占用 → 策略相关的 P/E vs 空闲度次序 → 核序稳定。
	strongClass := strategy == StrategyPreferP || strategy == StrategyBackgroundAware || taskClass == TaskForeground
	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.occupied != b.occupied {
			return !a.occupied
		}
		if a.busy != b.busy {
			return !a.busy
		}
		if strongClass {
			if a.classRank != b.classRank {
				return a.classRank < b.classRank
			}
			if a.util != b.util {
				return a.util < b.util
			}
		} else {
			if a.util != b.util {
				return a.util < b.util
			}
			if a.classRank != b.classRank {
				return a.classRank < b.classRank
			}
		}
		return a.core.Index < b.core.Index
	})

	// chosen 记录每个候选的运行时事实，用于生成理由与置信度。
	chosen := make(map[int]cand, slots)
	selected := make([]int, 0, slots)
	selectedSet := make(map[int]bool, slots)
	selectedPhys := make(map[int]int, slots) // PhysID → 第一个选中的逻辑核
	add := func(c cand) {
		selected = append(selected, c.core.Index)
		selectedSet[c.core.Index] = true
		chosen[c.core.Index] = c
		if _, ok := selectedPhys[c.core.PhysID]; !ok {
			selectedPhys[c.core.PhysID] = c.core.Index
		}
	}

	// 第一轮：每个物理核先取 1 个线程（「优先 n 个空闲物理核」）。
	for _, c := range candidates {
		if len(selected) >= slots {
			break
		}
		if _, used := selectedPhys[c.core.PhysID]; used {
			continue
		}
		add(c)
	}

	// 第二轮：溢出到同一物理核的 SMT 兄弟（成对给同一个任务；缓存友好）。
	pairReasons := make([]string, 0, 2)
	for _, c := range candidates {
		if len(selected) >= slots {
			break
		}
		if selectedSet[c.core.Index] {
			continue
		}
		add(c)
		if first, ok := selectedPhys[c.core.PhysID]; ok && first != c.core.Index {
			if len(pairReasons) < 4 {
				pairReasons = append(pairReasons, fmt.Sprintf(
					"核%d 与核%d 是同一物理核 %d 的 SMT 兄弟，成对分给本任务（缓存友好）", first, c.core.Index, c.core.PhysID))
			}
		}
	}

	// 选择理由：逐核给具体占用（最多 4 条），再给错开/成对说明。
	perCoreReasons := make([]string, 0, 4)
	for _, idx := range selected {
		if len(perCoreReasons) >= 4 {
			break
		}
		c := chosen[idx]
		phys := c.core.PhysID
		switch {
		case c.busy:
			perCoreReasons = append(perCoreReasons, fmt.Sprintf(
				"核%d 近30s 平均%d%%（≥%d%%，空闲核不足被迫使用）", idx, c.util, busyTh))
		case c.occupied:
			perCoreReasons = append(perCoreReasons, fmt.Sprintf(
				"核%d 已被在跑任务建议占用（空闲核不足，共享使用）", idx))
		case c.known:
			perCoreReasons = append(perCoreReasons, fmt.Sprintf(
				"核%d 近30s 平均%d%% 且独占物理核 %d", idx, c.util, phys))
		default:
			perCoreReasons = append(perCoreReasons, fmt.Sprintf(
				"核%d（无30s采样，按空闲处理）独占物理核 %d", idx, phys))
		}
	}
	reasons = append(reasons, perCoreReasons...)
	reasons = append(reasons, pairReasons...)
	firstThread := make([]int, 0, len(selectedPhys))
	for _, idx := range selectedPhys {
		firstThread = append(firstThread, idx)
	}
	if len(firstThread) > 1 {
		reasons = append(reasons, fmt.Sprintf(
			"按物理核错开：每物理核先取 1 个线程（选中物理核 %s）", summarizeIndices(firstThread, 8)))
	}

	hasBusy, hasOccupied, hasUnknown := false, false, false
	for _, idx := range selected {
		c := chosen[idx]
		if c.busy {
			hasBusy = true
		}
		if c.occupied {
			hasOccupied = true
		}
		if !c.known {
			hasUnknown = true
		}
	}
	// 没选满 / 用了高占用核 / 未知占用，都要在理由里说清楚（可解释性优先）。
	if len(selected) < slots {
		reasons = append(reasons, fmt.Sprintf(
			"可用核不足：需求 %d 个线程，实际给出 %d 个（预留/亲和性/占用后没有更多可用核）", slots, len(selected)))
	}
	if hasOccupied && !hasBusy {
		reasons = append(reasons, "空闲核不足：部分核与在跑任务共享（租约已建议占用，仍可并发执行）")
	}
	if hasUnknown {
		reasons = append(reasons, "部分核缺少30s采样：按 0% 保守参与排序（采样器启动后会更准确）")
	}

	sorted := SortIndices(selected)
	confidence := 1.0
	switch {
	case len(sorted) == 0:
		confidence = 0
	case len(sorted) < slots:
		confidence = 0.35
	case hasBusy:
		confidence = 0.6
	case hasOccupied:
		confidence = 0.8
	case hasUnknown:
		confidence = 0.9
	}
	return Placement{
		Strategy:       strategy,
		SuggestedCores: sorted,
		Mask:           MaskHex(sorted),
		Reasons:        reasons,
		Confidence:     confidence,
	}
}

// classPreference 返回 P/E 偏好与理由。
func classPreference(topo Topology, req Request, strategy string) (CoreClass, string) {
	taskClass := Classify(req)
	if !topo.HasEfficiencyClasses {
		switch taskClass {
		case TaskForeground:
			return ClassUnknown, "任务=前台/低延迟 → 本应优先P核；但未检测到P/E差异（AMD/同质核）→ 只按空闲度与物理核错开"
		case TaskHeavyBackground:
			return ClassUnknown, "任务=重后台 → 本应优先P核；但未检测到P/E差异（AMD/同质核）→ 只按空闲度与物理核错开"
		default:
			return ClassUnknown, "任务=轻后台 → 本应优先E核；但未检测到P/E差异（AMD/同质核）→ 只按空闲度与物理核错开"
		}
	}
	pref := ClassP
	label := "P核"
	if taskClass == TaskLightBackground {
		pref, label = ClassE, "E核"
	}
	// prefer-p 是「所有任务都优先 P 核」的显式策略：轻后台也按 P 选。
	if strategy == StrategyPreferP {
		pref, label = ClassP, "P核"
	}
	var why string
	switch taskClass {
	case TaskForeground:
		why = fmt.Sprintf("任务=前台/低延迟 → 优先%s", label)
	case TaskHeavyBackground:
		why = fmt.Sprintf("任务=重后台（%s）→ 优先%s", heavyReason(req), label)
	default:
		why = fmt.Sprintf("任务=轻后台（cpu 1 槽位且 durationMin<30）→ 优先%s", label)
	}
	if strategy == StrategyPreferP && taskClass == TaskLightBackground {
		why = "策略=prefer-p → 轻后台任务也优先P核（前台优先策略的显式选择）"
	}
	return pref, why
}

// heavyReason 拼出「为什么算重后台」的具体依据（便于解释建议）。
func heavyReason(req Request) string {
	parts := make([]string, 0, 3)
	if req.Slots >= 2 {
		parts = append(parts, fmt.Sprintf("cpu %d 槽位", req.Slots))
	}
	if req.DurationMin >= 30 {
		parts = append(parts, fmt.Sprintf("durationMin=%d", req.DurationMin))
	}
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if kind == "video" || kind == "game" {
		parts = append(parts, "kind="+kind)
	}
	if len(parts) == 0 {
		return "cpu 槽位≥2 或 durationMin≥30 或 kind=video/game"
	}
	return strings.Join(parts, " / ")
}

// strategyReason 返回策略的一句话说明。
func strategyReason(strategy string) string {
	switch strategy {
	case StrategyPreferP:
		return "策略=prefer-p：所有任务优先P核（前台/低延迟优先的显式策略）"
	case StrategyBackgroundAware:
		return "策略=background-aware：按任务分类强偏好P/E，但仍不会用高占用核去换P/E"
	case StrategyOff:
		return "策略=off：只提供拓扑事实，不提供放置建议"
	default:
		return "策略=balanced-stagger（默认）：空闲度优先 → 每物理核先取1个线程错开 → P/E 只作为同档次级偏好"
	}
}

// ClassLabel 返回任务分类的中文说明（API 响应/排障用）。
func ClassLabel(c TaskClass) string {
	switch c {
	case TaskForeground:
		return "前台/低延迟"
	case TaskHeavyBackground:
		return "重后台"
	default:
		return "轻后台"
	}
}
