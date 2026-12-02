// Package cpuplace 提供 CPU 拓扑事实与「槽位 → 核」放置建议。
//
// 本包是**纯逻辑**：不做任何系统调用、不读设置、不写库，方便用假数据把
// Intel 大小核 / AMD 同质核 / 无 SMT / 多处理器组等机型全部覆盖在单测里。
//
// 分工：
//   - internal/adapters 的 Windows 实现用 GetLogicalProcessorInformationEx 与
//     GetProcessAffinityMask 探测事实，转成 CoreRelation 后调用 Build；
//   - 本包负责逻辑核↔物理核/SMT 兄弟/P|E 分类、用户预留核展开、放置建议与掩码计算；
//   - API 层只负责把设置/探针/租约喂进来并把结果塞进 /api/state。
//
// 事实来源与语义见 docs/CPU-TOPOLOGY.md。
package cpuplace

import (
	"fmt"
	"math/big"
	"sort"
	"strings"
)

// CoreClass 是一个逻辑核的大小核分类。
//
// 只有探测到**不同的** EfficiencyClass 才区分 P/E（Windows 文档：值越大性能越高）；
// 所有核的 EfficiencyClass 相同（AMD、老 Intel、无大小核机型）时一律 unknown，
// 不做任何猜测。
type CoreClass string

const (
	// ClassP 是性能核（大小核机型里 EfficiencyClass 较高的一档）。
	ClassP CoreClass = "P"
	// ClassE 是能效核（大小核机型里 EfficiencyClass 较低的一档）。
	ClassE CoreClass = "E"
	// ClassUnknown 表示同质核 / 无法区分（AMD、无 SMT、老平台）。
	ClassUnknown CoreClass = "unknown"
)

// LogicalCore 是一个逻辑核的拓扑事实 + 当前可用性。
type LogicalCore struct {
	// Index 是全局逻辑核序号：处理器组号*64 + 组内位序。
	// 它与 Windows 的处理器编号、每核采样下标、亲和性掩码位一致，
	// 所以「采样第 i 个核」与「设置掩码第 i 位」指的是同一个核。
	Index int `json:"index"`
	// Group 是处理器组号（>64 逻辑核的机器才会有多个组）。
	Group int `json:"group"`
	// PhysID 是物理核编号（跨组唯一）：同一物理核上的多个逻辑核（SMT 兄弟）共享它。
	PhysID int `json:"physId"`
	// CoreID 是平台原始核心编号。Windows 的 PROCESSOR_RELATIONSHIP 不提供它，
	// 当前与 PhysID 同源；保留该字段是为了将来接入别的平台（如 Linux core_id）。
	CoreID int `json:"coreId"`
	// Class 是 P/E/unknown 分类。
	Class CoreClass `json:"class"`
	// Siblings 是同一物理核的**其它**逻辑核序号（不含自身）。无 SMT 时为空数组。
	Siblings []int `json:"siblings"`
	// Usable 表示当前进程的亲和性是否允许使用该核（GetProcessAffinityMask）。
	Usable bool `json:"usable"`
}

// ProcessorGroup 是一个处理器组的事实。
type ProcessorGroup struct {
	Index        int `json:"index"`
	LogicalCores int `json:"logicalCores"`
	UsableCores  int `json:"usableCores"`
}

// Topology 是一次拓扑探测的纯数据结果。
type Topology struct {
	Cores  []LogicalCore    `json:"cores"`
	Groups []ProcessorGroup `json:"groups"`
	// GroupCount 是探测到的处理器组数（GetActiveProcessorGroupCount；退化为推导值）。
	GroupCount int `json:"groupCount"`
	// AllowedMask 是可用逻辑核位掩码（"0x..."，按 Index 置位；空集合为 "0x0"）。
	AllowedMask string `json:"allowedMask"`
	// HasSMT 表示是否存在「一个物理核多个逻辑线程」。
	HasSMT bool `json:"hasSmt"`
	// HasEfficiencyClasses 表示是否探测到 P/E 差异（true 时 Class 才有 P/E）。
	HasEfficiencyClasses bool `json:"hasEfficiencyClasses"`
	// Source 是探测方式说明（排障用，例如 "GetLogicalProcessorInformationEx+GetProcessAffinityMask"）。
	Source string `json:"source"`
}

// Provider 是可选的探针能力：能提供 CPU 拓扑的探针实现它。
//
// core.Probes 接口保持只有 Snapshot()，这样既有的假探针/单测不用改；
// API 层通过类型断言拿到拓扑，拿不到就退化为 runtime.NumCPU() 同质核。
type Provider interface {
	CPUTopology() Topology
}

// CoreRelation 是平台探测到的「一个逻辑核属于哪个物理核」的关系。
//
// EfficiencyClass 保留 Win32 原始值；Build 只在出现差异时才映射成 P/E。
type CoreRelation struct {
	Index           int
	Group           int
	PhysID          int
	EfficiencyClass int
}

// BuildInput 是 Build 的输入。
type BuildInput struct {
	Relations []CoreRelation
	// Usable 与 Relations 一一对应；nil 表示全部可用（探测不到进程亲和性时）。
	Usable []bool
	// Source 记录探测方式。
	Source string
}

// Build 由逻辑核↔物理核关系构建拓扑（纯函数）。
//
// 规则：
//   - 同一 PhysID 的多个逻辑核互为 SMT 兄弟；
//   - EfficiencyClass 全部相同时不标 P/E（Class=unknown）；存在差异时最高档为 P、其余为 E；
//   - Groups 按组统计逻辑核数与可用数（组号升序）。
func Build(in BuildInput) Topology {
	rels := make([]CoreRelation, 0, len(in.Relations))
	seen := make(map[int]bool, len(in.Relations))
	for _, r := range in.Relations {
		if r.Index < 0 || seen[r.Index] {
			continue
		}
		seen[r.Index] = true
		rels = append(rels, r)
	}
	sort.Slice(rels, func(i, j int) bool { return rels[i].Index < rels[j].Index })

	usable := make([]bool, len(rels))
	for i := range rels {
		if in.Usable == nil {
			usable[i] = true
			continue
		}
		if i < len(in.Usable) {
			usable[i] = in.Usable[i]
		}
	}

	// EfficiencyClass 有差异才标 P/E；最高档 = 性能核。
	effSet := make(map[int]bool, 2)
	maxEff := 0
	for _, r := range rels {
		effSet[r.EfficiencyClass] = true
		if r.EfficiencyClass > maxEff {
			maxEff = r.EfficiencyClass
		}
	}
	hasEff := len(effSet) > 1

	// 同一物理核的逻辑核分组（用于 SMT 兄弟）。
	siblings := make(map[int][]int, len(rels))
	for _, r := range rels {
		siblings[r.PhysID] = append(siblings[r.PhysID], r.Index)
	}
	for k := range siblings {
		sort.Ints(siblings[k])
	}

	classOf := func(r CoreRelation) CoreClass {
		if !hasEff {
			return ClassUnknown
		}
		if r.EfficiencyClass == maxEff {
			return ClassP
		}
		return ClassE
	}

	cores := make([]LogicalCore, 0, len(rels))
	groups := make(map[int]*ProcessorGroup, 4)
	usableIdx := make([]int, 0, len(rels))
	hasSMT := false
	for i, r := range rels {
		sib := make([]int, 0, len(siblings[r.PhysID])-1)
		for _, idx := range siblings[r.PhysID] {
			if idx != r.Index {
				sib = append(sib, idx)
			}
		}
		if len(sib) > 0 {
			hasSMT = true
		}
		cores = append(cores, LogicalCore{
			Index:    r.Index,
			Group:    r.Group,
			PhysID:   r.PhysID,
			CoreID:   r.PhysID,
			Class:    classOf(r),
			Siblings: sib,
			Usable:   usable[i],
		})
		g := groups[r.Group]
		if g == nil {
			g = &ProcessorGroup{Index: r.Group}
			groups[r.Group] = g
		}
		g.LogicalCores++
		if usable[i] {
			g.UsableCores++
			usableIdx = append(usableIdx, r.Index)
		}
	}

	groupList := make([]ProcessorGroup, 0, len(groups))
	for _, g := range groups {
		groupList = append(groupList, *g)
	}
	sort.Slice(groupList, func(i, j int) bool { return groupList[i].Index < groupList[j].Index })
	groupCount := len(groupList)
	if groupCount == 0 {
		groupCount = 1
	}

	source := in.Source
	if source == "" {
		source = "unknown"
	}
	return Topology{
		Cores:                cores,
		Groups:               groupList,
		GroupCount:           groupCount,
		AllowedMask:          MaskHex(usableIdx),
		HasSMT:               hasSMT,
		HasEfficiencyClasses: hasEff,
		Source:               source,
	}
}

// Homogeneous 构造「同质核」回退拓扑：每个逻辑核就是一个物理核、无 SMT、无 P/E。
//
// 用于：非 Windows、探测失败、或探针不支持拓扑时，仍然让 /api/state 有稳定结构。
func Homogeneous(n int, source string) Topology {
	if n < 1 {
		n = 1
	}
	cores := make([]LogicalCore, 0, n)
	usableIdx := make([]int, 0, n)
	for i := 0; i < n; i++ {
		cores = append(cores, LogicalCore{
			Index:    i,
			Group:    i / 64,
			PhysID:   i,
			CoreID:   i,
			Class:    ClassUnknown,
			Siblings: []int{},
			Usable:   true,
		})
		usableIdx = append(usableIdx, i)
	}
	np := (n + 63) / 64
	groups := make([]ProcessorGroup, 0, np)
	for g := 0; g < np; g++ {
		lo := g * 64
		hi := lo + 64
		if hi > n {
			hi = n
		}
		groups = append(groups, ProcessorGroup{Index: g, LogicalCores: hi - lo, UsableCores: hi - lo})
	}
	if source == "" {
		source = "runtime-fallback"
	}
	return Topology{
		Cores:       cores,
		Groups:      groups,
		GroupCount:  np,
		AllowedMask: MaskHex(usableIdx),
		Source:      source,
	}
}

// MaskHex 把逻辑核序号集合转成 "0x..." 位掩码（按 Index 置位；空集合 = "0x0"）。
//
// 用 math/big 而不是 uint64：>64 逻辑核的机器掩码会超过 64 位，
// 显示/审计里必须如实反映，不能截断。
func MaskHex(indices []int) string {
	m := new(big.Int)
	for _, idx := range indices {
		if idx < 0 || idx > 1<<20 {
			continue
		}
		m.SetBit(m, idx, 1)
	}
	return "0x" + m.Text(16)
}

// MaskUint64 把逻辑核序号集合转成 64 位掩码（SetProcessAffinityMask 用）。
//
// 只适用于单处理器组（全部 Index < 64）；index >= 64 时返回错误，
// 调用方应跳过自动绑定（多组机器的进程级亲和性 API 语义不同，见 docs）。
func MaskUint64(indices []int) (uint64, error) {
	var m uint64
	for _, idx := range indices {
		if idx < 0 || idx >= 64 {
			return 0, fmt.Errorf("逻辑核 %d 超出单处理器组范围（0..63），不支持进程级亲和性掩码", idx)
		}
		m |= 1 << uint(idx)
	}
	return m, nil
}

// SortIndices 返回升序去重后的逻辑核序号（不修改入参）。
func SortIndices(indices []int) []int {
	if len(indices) == 0 {
		return []int{}
	}
	cp := make([]int, 0, len(indices))
	seen := make(map[int]bool, len(indices))
	for _, idx := range indices {
		if seen[idx] {
			continue
		}
		seen[idx] = true
		cp = append(cp, idx)
	}
	sort.Ints(cp)
	return cp
}

// summarizeIndices 生成简洁的核列表文案：最多列 limit 个，之后写「等 N 个」。
func summarizeIndices(indices []int, limit int) string {
	idx := SortIndices(indices)
	if len(idx) == 0 {
		return ""
	}
	if limit <= 0 {
		limit = 4
	}
	shown := idx
	tail := ""
	if len(idx) > limit {
		shown = idx[:limit]
		tail = fmt.Sprintf(" 等 %d 个", len(idx))
	}
	parts := make([]string, 0, len(shown))
	for _, i := range shown {
		parts = append(parts, fmt.Sprintf("%d", i))
	}
	return strings.Join(parts, "/") + tail
}
