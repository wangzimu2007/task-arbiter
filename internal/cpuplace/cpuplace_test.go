package cpuplace

import (
	"math/big"
	"strings"
	"testing"
)

// ---------- 假拓扑构造器（纯数据，不碰真实机器） ----------

// intelHybrid 构造「8P + 8E + P 核超线程」的 Intel 大小核拓扑：
//
//	逻辑核 0..15  → 8 个 P 物理核（每核 2 线程，EfficiencyClass=1）
//	逻辑核 16..23 → 8 个 E 物理核（每核 1 线程，EfficiencyClass=0）
//
// 合计 24 逻辑核 / 16 物理核，HasSMT=true、HasEfficiencyClasses=true。
func intelHybrid(usable func(i int) bool) Topology {
	rels := make([]CoreRelation, 0, 24)
	for p := 0; p < 8; p++ {
		rels = append(rels,
			CoreRelation{Index: 2 * p, Group: 0, PhysID: p, EfficiencyClass: 1},
			CoreRelation{Index: 2*p + 1, Group: 0, PhysID: p, EfficiencyClass: 1})
	}
	for e := 0; e < 8; e++ {
		rels = append(rels, CoreRelation{Index: 16 + e, Group: 0, PhysID: 8 + e, EfficiencyClass: 0})
	}
	return buildWith(rels, usable)
}

func buildWith(rels []CoreRelation, usable func(i int) bool) Topology {
	var u []bool
	if usable != nil {
		u = make([]bool, len(rels))
		for i, r := range rels {
			u[i] = usable(r.Index)
		}
	}
	return Build(BuildInput{Relations: rels, Usable: u, Source: "test"})
}

// amdNoSMT 构造 AMD 同质 16 核无超线程（每物理核 1 线程，EfficiencyClass 全 0）。
func amdNoSMT() Topology {
	rels := make([]CoreRelation, 0, 16)
	for i := 0; i < 16; i++ {
		rels = append(rels, CoreRelation{Index: i, Group: 0, PhysID: i, EfficiencyClass: 0})
	}
	return buildWith(rels, nil)
}

// amdSMT 构造 AMD 同质 16 核 32 线程（每物理核 2 线程，EfficiencyClass 全 0）。
func amdSMT() Topology {
	rels := make([]CoreRelation, 0, 32)
	for p := 0; p < 16; p++ {
		rels = append(rels,
			CoreRelation{Index: 2 * p, Group: 0, PhysID: p, EfficiencyClass: 0},
			CoreRelation{Index: 2*p + 1, Group: 0, PhysID: p, EfficiencyClass: 0})
	}
	return buildWith(rels, nil)
}

// dualGroup 构造 >64 逻辑核的双处理器组：每组 64 逻辑核 / 32 物理核（每核 2 线程），
// 进程亲和性只允许第 0 组（第 1 组整组不可用）。
func dualGroup() Topology {
	rels := make([]CoreRelation, 0, 128)
	for p := 0; p < 64; p++ {
		group := p / 32
		base := group*64 + (p%32)*2
		rels = append(rels,
			CoreRelation{Index: base, Group: group, PhysID: p},
			CoreRelation{Index: base + 1, Group: group, PhysID: p})
	}
	return buildWith(rels, func(i int) bool { return i/64 == 0 })
}

// ---------- Build：物理核/SMT 兄弟/P|E 分类 ----------

func TestBuildIntelHybrid(t *testing.T) {
	topo := intelHybrid(nil)
	if len(topo.Cores) != 24 {
		t.Fatalf("逻辑核数应为 24，got %d", len(topo.Cores))
	}
	if !topo.HasSMT {
		t.Fatalf("8P+8E 且 P 核有超线程，应检测到 SMT")
	}
	if !topo.HasEfficiencyClasses {
		t.Fatalf("EfficiencyClass 有差异，应标 P/E")
	}
	if topo.Source != "test" {
		t.Fatalf("Source 应透传，got %q", topo.Source)
	}
	phys := make(map[int]bool)
	pCores, eCores := 0, 0
	for _, c := range topo.Cores {
		phys[c.PhysID] = true
		switch c.Class {
		case ClassP:
			pCores++
			if len(c.Siblings) != 1 {
				t.Fatalf("P 核 %d 应有 1 个 SMT 兄弟，got %v", c.Index, c.Siblings)
			}
		case ClassE:
			eCores++
			if len(c.Siblings) != 0 {
				t.Fatalf("E 核 %d 不应有 SMT 兄弟，got %v", c.Index, c.Siblings)
			}
		default:
			t.Fatalf("核 %d 分类应为 P/E，got %q", c.Index, c.Class)
		}
	}
	if len(phys) != 16 {
		t.Fatalf("物理核数应为 16，got %d", len(phys))
	}
	if pCores != 16 || eCores != 8 {
		t.Fatalf("逻辑核里 P=16（8 物理核×2 线程）/E=8，got P=%d E=%d", pCores, eCores)
	}
	// 兄弟是双向的：0 的兄弟是 1，1 的兄弟是 0；E 核没有兄弟。
	byIdx := map[int]LogicalCore{}
	for _, c := range topo.Cores {
		byIdx[c.Index] = c
	}
	if len(byIdx[0].Siblings) != 1 || byIdx[0].Siblings[0] != 1 {
		t.Fatalf("核0 的兄弟应为 [1]，got %v", byIdx[0].Siblings)
	}
	if len(byIdx[1].Siblings) != 1 || byIdx[1].Siblings[0] != 0 {
		t.Fatalf("核1 的兄弟应为 [0]，got %v", byIdx[1].Siblings)
	}
	if byIdx[0].PhysID != byIdx[1].PhysID {
		t.Fatalf("核0/1 应属同一物理核，got %d/%d", byIdx[0].PhysID, byIdx[1].PhysID)
	}
	if topo.AllowedMask != "0xffffff" {
		t.Fatalf("24 核全部可用时掩码应为 0xffffff，got %s", topo.AllowedMask)
	}
	if len(topo.Groups) != 1 || topo.Groups[0].LogicalCores != 24 || topo.Groups[0].UsableCores != 24 {
		t.Fatalf("groups 统计不对：%+v", topo.Groups)
	}
}

func TestBuildAMDNoSMT(t *testing.T) {
	topo := amdNoSMT()
	if len(topo.Cores) != 16 {
		t.Fatalf("逻辑核数应为 16，got %d", len(topo.Cores))
	}
	if topo.HasSMT || topo.HasEfficiencyClasses {
		t.Fatalf("AMD 同质无 SMT 不应有 SMT/P/E 标签：smt=%v eff=%v", topo.HasSMT, topo.HasEfficiencyClasses)
	}
	for _, c := range topo.Cores {
		if c.Class != ClassUnknown {
			t.Fatalf("同质核分类应为 unknown，got %q", c.Class)
		}
		if len(c.Siblings) != 0 {
			t.Fatalf("无 SMT 时兄弟应为空，got %v", c.Siblings)
		}
	}
}

func TestBuildAMDSMT(t *testing.T) {
	topo := amdSMT()
	if len(topo.Cores) != 32 {
		t.Fatalf("逻辑核数应为 32，got %d", len(topo.Cores))
	}
	if !topo.HasSMT {
		t.Fatalf("SMT 机器应检测到超线程")
	}
	if topo.HasEfficiencyClasses {
		t.Fatalf("EfficiencyClass 全 0 时不应标 P/E（AMD 退化）")
	}
	for _, c := range topo.Cores {
		if c.Class != ClassUnknown {
			t.Fatalf("AMD SMT 分类应为 unknown，got %q", c.Class)
		}
		if len(c.Siblings) != 1 {
			t.Fatalf("SMT 机器每个核应有 1 个兄弟，核%d got %v", c.Index, c.Siblings)
		}
	}
}

func TestBuildDualGroup(t *testing.T) {
	topo := dualGroup()
	if topo.GroupCount != 2 || len(topo.Groups) != 2 {
		t.Fatalf("应为双处理器组，got count=%d groups=%+v", topo.GroupCount, topo.Groups)
	}
	if topo.Groups[0].LogicalCores != 64 || topo.Groups[1].LogicalCores != 64 {
		t.Fatalf("每组 64 逻辑核，got %+v", topo.Groups)
	}
	if topo.Groups[1].UsableCores != 0 {
		t.Fatalf("第 1 组不在进程亲和性内，可用数应为 0，got %d", topo.Groups[1].UsableCores)
	}
	// 第 1 组的逻辑核序号 >= 64，掩码必须超过 64 位、不能截断。
	m := new(big.Int)
	if _, ok := m.SetString(strings.TrimPrefix(topo.AllowedMask, "0x"), 16); !ok {
		t.Fatalf("allowedMask 不是合法十六进制：%s", topo.AllowedMask)
	}
	if m.Bit(64) != 0 || m.Bit(127) != 0 {
		t.Fatalf("第 1 组不可用，掩码高位不应置位：%s", topo.AllowedMask)
	}
	if m.Bit(0) == 0 || m.Bit(63) == 0 {
		t.Fatalf("第 0 组可用，掩码低 64 位应全置位：%s", topo.AllowedMask)
	}
}

func TestBuildEfficiencyAllEqualNoLabels(t *testing.T) {
	// 所有核 EfficiencyClass=2（全相同）→ 不应标 P/E。
	rels := []CoreRelation{
		{Index: 0, PhysID: 0, EfficiencyClass: 2},
		{Index: 1, PhysID: 1, EfficiencyClass: 2},
	}
	topo := buildWith(rels, nil)
	if topo.HasEfficiencyClasses {
		t.Fatalf("EfficiencyClass 全相同时不应标 P/E")
	}
	for _, c := range topo.Cores {
		if c.Class != ClassUnknown {
			t.Fatalf("应为 unknown，got %q", c.Class)
		}
	}
}

func TestBuildAffinityMarksUnusable(t *testing.T) {
	topo := intelHybrid(func(i int) bool { return i != 0 && i != 1 })
	byIdx := map[int]LogicalCore{}
	for _, c := range topo.Cores {
		byIdx[c.Index] = c
	}
	if byIdx[0].Usable || byIdx[1].Usable {
		t.Fatalf("被亲和性排除的核 0/1 应 usable=false")
	}
	if !byIdx[2].Usable {
		t.Fatalf("核2 应可用")
	}
	if topo.Groups[0].UsableCores != 22 {
		t.Fatalf("可用核数应为 22，got %d", topo.Groups[0].UsableCores)
	}
}

func TestMaskHexAndUint64(t *testing.T) {
	if got := MaskHex(nil); got != "0x0" {
		t.Fatalf("空集合掩码应为 0x0，got %s", got)
	}
	if got := MaskHex([]int{0, 2, 63}); got != "0x8000000000000005" {
		t.Fatalf("MaskHex 结果不对：%s", got)
	}
	// >64 位不能截断：0 和 64 同时置位。
	got := MaskHex([]int{0, 64})
	want := new(big.Int).SetBit(new(big.Int).SetBit(new(big.Int), 0, 1), 64, 1).Text(16)
	if got != "0x"+want {
		t.Fatalf("多组掩码错误：got %s want 0x%s", got, want)
	}
	m, err := MaskUint64([]int{0, 1, 63})
	if err != nil || m != 1|2|1<<63 {
		t.Fatalf("MaskUint64 结果不对：%x %v", m, err)
	}
	if _, err := MaskUint64([]int{64}); err == nil {
		t.Fatalf(">=64 的核号应返回错误（多处理器组不支持进程级掩码）")
	}
}

func TestSortIndices(t *testing.T) {
	got := SortIndices([]int{5, 1, 5, 2})
	if len(got) != 3 || got[0] != 1 || got[1] != 2 || got[2] != 5 {
		t.Fatalf("SortIndices 应去重升序，got %v", got)
	}
	if len(SortIndices(nil)) != 0 {
		t.Fatalf("nil 应返回空切片")
	}
}

// ---------- 预留核语义 ----------

func TestValidateReservedPhysicalCoreSemantics(t *testing.T) {
	topo := intelHybrid(nil)
	// 默认按物理核预留：勾选 P 核逻辑线程 0 → 兄弟 1 一起预留。
	got, err := ValidateReserved(topo, []int{0}, false)
	if err != nil {
		t.Fatalf("预留核校验失败：%v", err)
	}
	if !got[0] || !got[1] {
		t.Fatalf("默认应按物理核连带兄弟：%v", got)
	}
	// 高级配置：只预留单个逻辑线程。
	got, err = ValidateReserved(topo, []int{0}, true)
	if err != nil {
		t.Fatalf("单线程预留校验失败：%v", err)
	}
	if !got[0] || got[1] {
		t.Fatalf("cpuReservedThreads=true 时只预留 0，got %v", got)
	}
	// E 核没有兄弟，两种语义结果一样。
	got, _ = ValidateReserved(topo, []int{20}, false)
	if !got[20] || len(got) != 1 {
		t.Fatalf("E 核预留不应扩展到别人：%v", got)
	}
}

func TestValidateReservedRejectsInvalid(t *testing.T) {
	topo := intelHybrid(nil)
	if _, err := ValidateReserved(topo, []int{24}, false); err == nil {
		t.Fatalf("超出范围的核号应被拒绝")
	}
	if _, err := ValidateReserved(topo, []int{-1}, false); err == nil {
		t.Fatalf("负数核号应被拒绝")
	}
	if _, err := ValidateReserved(topo, []int{3, 99}, false); err == nil || !strings.Contains(err.Error(), "99") {
		t.Fatalf("错误里应指出非法编号，got %v", err)
	}
}

func TestValidateReservedRejectsAllUsableCores(t *testing.T) {
	// 4 核同质：全部预留应被拒绝（至少留 1 个可用核）。
	topo := Homogeneous(4, "test")
	if _, err := ValidateReserved(topo, []int{0, 1, 2, 3}, true); err == nil {
		t.Fatalf("预留全部可用核应被拒绝")
	}
	// Intel SMT：勾满全部物理核（按物理核语义）也等于预留全部。
	topo = intelHybrid(nil)
	onePerPhys := make([]int, 0, 16)
	for _, c := range topo.Cores {
		if c.Index%2 == 0 || c.Index >= 16 {
			onePerPhys = append(onePerPhys, c.Index)
		}
	}
	if _, err := ValidateReserved(topo, onePerPhys, false); err == nil {
		t.Fatalf("按物理核预留全部物理核应被拒绝")
	}
	// 只留一个可用核是可以的。
	if _, err := ValidateReserved(Homogeneous(4, "test"), []int{0, 1, 2}, true); err != nil {
		t.Fatalf("留 1 个可用核应允许：%v", err)
	}
}

func TestValidateReservedIgnoresAffinityExcludedCount(t *testing.T) {
	// 核 0/1 已被进程亲和性排除；预留剩下的全部可用核仍应被拒绝，
	// 但预留「不可用核」本身不消耗可用余量。
	topo := intelHybrid(func(i int) bool { return i != 0 && i != 1 })
	if _, err := ValidateReserved(topo, []int{0, 1}, true); err != nil {
		t.Fatalf("预留亲和性之外的核不应报错：%v", err)
	}
	rest := make([]int, 0, 22)
	for _, c := range topo.Cores {
		if c.Usable {
			rest = append(rest, c.Index)
		}
	}
	if _, err := ValidateReserved(topo, rest, true); err == nil {
		t.Fatalf("预留全部可用核应被拒绝")
	}
}

func TestEffectiveReservedBestEffort(t *testing.T) {
	topo := intelHybrid(nil)
	got := EffectiveReserved(topo, []int{0, 99}, false)
	if !got[0] || !got[1] {
		t.Fatalf("有效核应正常展开：%v", got)
	}
	if got[99] {
		t.Fatalf("非法核号应被忽略")
	}
	if len(EffectiveReserved(topo, nil, false)) != 0 {
		t.Fatalf("空预留应为空集合")
	}
	idx := ReservedIndices(map[int]bool{3: true, 1: true})
	if len(idx) != 2 || idx[0] != 1 || idx[1] != 3 {
		t.Fatalf("ReservedIndices 应升序，got %v", idx)
	}
}

func TestHomogeneous(t *testing.T) {
	topo := Homogeneous(24, "")
	if len(topo.Cores) != 24 || topo.GroupCount != 1 {
		t.Fatalf("同质回退拓扑不对：cores=%d groups=%d", len(topo.Cores), topo.GroupCount)
	}
	if topo.HasSMT || topo.HasEfficiencyClasses {
		t.Fatalf("同质回退不应有 SMT/P/E")
	}
	if topo.Source != "runtime-fallback" {
		t.Fatalf("默认来源应为 runtime-fallback，got %q", topo.Source)
	}
	// 0 也应被兜底成 1 个核，避免除零/空拓扑。
	if got := Homogeneous(0, "x"); len(got.Cores) != 1 {
		t.Fatalf("0 应兜底为 1 个核，got %d", len(got.Cores))
	}
}
