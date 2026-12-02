package cpuplace

import (
	"strings"
	"testing"
)

// utilAll 构造「所有逻辑核同占用」的 util 表。
func utilAll(topo Topology, pct int) []int {
	out := make([]int, len(topo.Cores))
	for i := range out {
		out[i] = pct
	}
	return out
}

func coreMap(topo Topology) map[int]LogicalCore {
	m := make(map[int]LogicalCore, len(topo.Cores))
	for _, c := range topo.Cores {
		m[c.Index] = c
	}
	return m
}

func TestClassify(t *testing.T) {
	cases := []struct {
		name string
		req  Request
		want TaskClass
	}{
		{"前台优先", Request{Slots: 1, DurationMin: 10, Foreground: true}, TaskForeground},
		{"多槽位重后台", Request{Slots: 2, DurationMin: 10}, TaskHeavyBackground},
		{"长时长重后台", Request{Slots: 1, DurationMin: 30}, TaskHeavyBackground},
		{"video 重后台", Request{Slots: 1, DurationMin: 10, Kind: "video"}, TaskHeavyBackground},
		{"game 重后台", Request{Slots: 1, DurationMin: 10, Kind: "Game"}, TaskHeavyBackground},
		{"轻后台", Request{Slots: 1, DurationMin: 10}, TaskLightBackground},
	}
	for _, c := range cases {
		if got := Classify(c.req); got != c.want {
			t.Fatalf("%s：Classify=%s want %s", c.name, got, c.want)
		}
	}
}

func TestNormalizeAndValidStrategy(t *testing.T) {
	for _, s := range []string{"balanced-stagger", "prefer-p", "background-aware", "off"} {
		if !IsValidStrategy(s) || NormalizeStrategy(s) != s {
			t.Fatalf("策略 %q 应合法", s)
		}
	}
	if !IsValidStrategy("") {
		t.Fatalf("空策略应合法（= 默认）")
	}
	if IsValidStrategy("bogus") {
		t.Fatalf("未知策略应非法")
	}
	if got := NormalizeStrategy(""); got != DefaultStrategy {
		t.Fatalf("空策略应归一化为默认，got %s", got)
	}
	if got := NormalizeStrategy("  PREFER-P "); got != StrategyPreferP {
		t.Fatalf("大小写/空格应归一化，got %s", got)
	}
	if got := NormalizeStrategy("bogus"); got != DefaultStrategy {
		t.Fatalf("未知策略读路径应退回默认，got %s", got)
	}
}

// 默认策略下：占用相同（都是空闲）时，重后台优先 P 核、轻后台优先 E 核。
func TestSuggestHeavyPrefersPLightPrefersE(t *testing.T) {
	topo := intelHybrid(nil)
	util := utilAll(topo, 2)
	heavy := Suggest(topo, Input{UtilPct: util}, Request{Slots: 1, DurationMin: 60})
	if len(heavy.SuggestedCores) != 1 || heavy.SuggestedCores[0] != 0 {
		t.Fatalf("重后台应优先选 P 核 0，got %v（理由 %v）", heavy.SuggestedCores, heavy.Reasons)
	}
	if !containsAny(heavy.Reasons, "优先P核") {
		t.Fatalf("理由应说明优先 P 核：%v", heavy.Reasons)
	}
	if heavy.Confidence != 1 {
		t.Fatalf("全部空闲时应为满置信度，got %v", heavy.Confidence)
	}

	light := Suggest(topo, Input{UtilPct: util}, Request{Slots: 1, DurationMin: 10})
	if len(light.SuggestedCores) != 1 || light.SuggestedCores[0] != 16 {
		t.Fatalf("轻后台应优先选 E 核 16，got %v（理由 %v）", light.SuggestedCores, light.Reasons)
	}
	if !containsAny(light.Reasons, "优先E核") {
		t.Fatalf("理由应说明优先 E 核：%v", light.Reasons)
	}
}

// 空闲度优先：E 核全忙时，轻后台任务应改用空闲的 P 核。
func TestSuggestIdleBeatsClassPreference(t *testing.T) {
	topo := intelHybrid(nil)
	util := utilAll(topo, 2)
	for i := 16; i < 24; i++ { // E 核高占用（但仍低于 busy 阈值 80 之外？这里设 90 → 直接算高占用避开）
		util[i] = 90
	}
	light := Suggest(topo, Input{UtilPct: util}, Request{Slots: 1, DurationMin: 10})
	if len(light.SuggestedCores) != 1 || light.SuggestedCores[0] >= 16 {
		t.Fatalf("E 核全忙时应退到空闲 P 核，got %v", light.SuggestedCores)
	}
	if !containsAny(light.Reasons, "核16 近30s 平均90%（避开）") {
		t.Fatalf("理由应具体指出避开的核与占用：%v", light.Reasons)
	}
}

// 高占用（>=80%）核必须被避开，并且理由里点名具体核号与占用。
func TestSuggestAvoidsBusyCore(t *testing.T) {
	topo := intelHybrid(nil)
	util := utilAll(topo, 5)
	util[0] = 88
	p := Suggest(topo, Input{UtilPct: util}, Request{Slots: 1, DurationMin: 60})
	if len(p.SuggestedCores) == 0 || p.SuggestedCores[0] == 0 {
		t.Fatalf("核0 高占用不应被选中：%v", p.SuggestedCores)
	}
	if !containsAny(p.Reasons, "核0 近30s 平均88%（避开）") {
		t.Fatalf("理由应点名核0 与 88%%：%v", p.Reasons)
	}
}

// 租约已建议占用的核尽量避开（若租约记录了建议核组）。
func TestSuggestAvoidsOccupiedCores(t *testing.T) {
	topo := intelHybrid(nil)
	util := utilAll(topo, 2)
	p := Suggest(topo, Input{UtilPct: util, Occupied: []int{0, 2}}, Request{Slots: 1, DurationMin: 60})
	if len(p.SuggestedCores) != 1 || p.SuggestedCores[0] == 0 || p.SuggestedCores[0] == 2 {
		t.Fatalf("应避开租约已占用的核 0/2，got %v", p.SuggestedCores)
	}
	if !containsAny(p.Reasons, "已被在跑任务的租约建议占用") {
		t.Fatalf("理由应说明避开租约占用：%v", p.Reasons)
	}
}

// 槽位 <= 物理核数：每物理核 1 个线程，不拆对（也不会给同一任务两个兄弟线程）。
func TestSuggestOneThreadPerPhysicalCore(t *testing.T) {
	topo := amdSMT()
	util := utilAll(topo, 2)
	p := Suggest(topo, Input{UtilPct: util}, Request{Slots: 2, DurationMin: 60})
	if len(p.SuggestedCores) != 2 {
		t.Fatalf("2 槽位应给 2 个线程，got %v", p.SuggestedCores)
	}
	cm := coreMap(topo)
	if cm[p.SuggestedCores[0]].PhysID == cm[p.SuggestedCores[1]].PhysID {
		t.Fatalf("优先分配不同物理核，不能拆对给同一任务：%v", p.SuggestedCores)
	}
}

// 槽位 > 物理核数：溢出使用 SMT 兄弟，并成对给同一个任务（理由里写清）。
func TestSuggestOverflowUsesSMTWithSiblings(t *testing.T) {
	topo := amdSMT() // 16 物理核 × 2 线程 = 32 逻辑核
	util := utilAll(topo, 2)
	p := Suggest(topo, Input{UtilPct: util}, Request{Slots: 20, DurationMin: 60})
	if len(p.SuggestedCores) != 20 {
		t.Fatalf("20 槽位应尽量给满 20 个线程，got %d", len(p.SuggestedCores))
	}
	cm := coreMap(topo)
	perPhys := map[int]int{}
	for _, idx := range p.SuggestedCores {
		perPhys[cm[idx].PhysID]++
	}
	pairs := 0
	for _, n := range perPhys {
		if n == 2 {
			pairs++
		}
	}
	if pairs != 4 {
		t.Fatalf("16 物理核已占满，溢出 4 个线程应成对使用 4 个物理核，got %d 对（%v）", pairs, perPhys)
	}
	if !containsAny(p.Reasons, "SMT 兄弟") {
		t.Fatalf("理由应说明成对使用 SMT 兄弟：%v", p.Reasons)
	}
}

// 需求超过可用线程：给出全部可用核、降低置信度，并说明不够。
func TestSuggestInsufficientCores(t *testing.T) {
	topo := amdSMT() // 总共 32 线程
	util := utilAll(topo, 2)
	p := Suggest(topo, Input{UtilPct: util}, Request{Slots: 40, DurationMin: 60})
	if len(p.SuggestedCores) != 32 {
		t.Fatalf("应给出全部 32 个可用线程，got %d", len(p.SuggestedCores))
	}
	if p.Confidence >= 0.5 {
		t.Fatalf("给不满时应降低置信度，got %v", p.Confidence)
	}
	if !containsAny(p.Reasons, "可用核不足") {
		t.Fatalf("理由应说明可用核不足：%v", p.Reasons)
	}
}

// 用户预留核永不出现在建议里（物理核语义：兄弟一起排除）。
func TestSuggestNeverUsesReservedCores(t *testing.T) {
	topo := intelHybrid(nil)
	util := utilAll(topo, 2)
	p := Suggest(topo, Input{UtilPct: util, Reserved: map[int]bool{0: true, 1: true}},
		Request{Slots: 1, DurationMin: 60})
	if len(p.SuggestedCores) != 1 || p.SuggestedCores[0] == 0 || p.SuggestedCores[0] == 1 {
		t.Fatalf("预留核 0/1 不应被选中：%v", p.SuggestedCores)
	}
	if !containsAny(p.Reasons, "用户预留核") {
		t.Fatalf("理由应说明预留核被排除：%v", p.Reasons)
	}
}

// 亲和性不可用核（进程 mask 之外）同样永不出现在建议里。
func TestSuggestNeverUsesAffinityExcludedCores(t *testing.T) {
	topo := intelHybrid(func(i int) bool { return i >= 2 })
	util := utilAll(topo, 2)
	p := Suggest(topo, Input{UtilPct: util}, Request{Slots: 1, DurationMin: 60})
	if len(p.SuggestedCores) != 1 || p.SuggestedCores[0] < 2 {
		t.Fatalf("亲和性排除的核 0/1 不应被选中：%v", p.SuggestedCores)
	}
	if !containsAny(p.Reasons, "亲和性不可用核") {
		t.Fatalf("理由应说明亲和性排除：%v", p.Reasons)
	}
}

// AMD 同质核回退：没有 P/E 标签，只做空闲度优先与物理核错开。
func TestSuggestAMDFallbackNoPE(t *testing.T) {
	topo := amdNoSMT()
	util := utilAll(topo, 2)
	p := Suggest(topo, Input{UtilPct: util}, Request{Slots: 2, DurationMin: 60})
	if len(p.SuggestedCores) != 2 {
		t.Fatalf("应给 2 个核，got %v", p.SuggestedCores)
	}
	if !containsAny(p.Reasons, "未检测到P/E差异") {
		t.Fatalf("AMD 回退理由应说明无 P/E 差异：%v", p.Reasons)
	}
	for _, r := range p.Reasons {
		if strings.Contains(r, "P核") && !strings.Contains(r, "本应优先") {
			t.Fatalf("同质核不应给出真实的 P 核偏好：%v", p.Reasons)
		}
	}
}

// 策略 off：不给建议（也不给自动绑定的依据）。
func TestSuggestStrategyOff(t *testing.T) {
	topo := intelHybrid(nil)
	p := Suggest(topo, Input{UtilPct: utilAll(topo, 2)}, Request{Slots: 1, Strategy: StrategyOff})
	if p.Strategy != StrategyOff || len(p.SuggestedCores) != 0 || p.Confidence != 0 {
		t.Fatalf("off 策略不应给建议：%+v", p)
	}
	if len(p.Reasons) == 0 || !containsAny(p.Reasons, "策略=off") {
		t.Fatalf("off 策略应说明原因：%v", p.Reasons)
	}
}

// prefer-p：轻后台也优先 P 核（与默认策略形成对比）。
func TestSuggestPreferPForLightTask(t *testing.T) {
	topo := intelHybrid(nil)
	util := utilAll(topo, 2)
	p := Suggest(topo, Input{UtilPct: util}, Request{Slots: 1, DurationMin: 10, Strategy: StrategyPreferP})
	if len(p.SuggestedCores) != 1 || p.SuggestedCores[0] != 0 {
		t.Fatalf("prefer-p 应选 P 核 0，got %v", p.SuggestedCores)
	}
}

// background-aware：分类偏好变强 —— P 核占用略高时，重后台仍先选 P；
// 同一输入下默认 balanced-stagger 会选更空闲的 E 核（空闲度优先）。
func TestSuggestBackgroundAwareStrongPreference(t *testing.T) {
	topo := intelHybrid(nil)
	util := utilAll(topo, 2)
	for i := 0; i < 16; i++ {
		util[i] = 40
	}
	for i := 16; i < 24; i++ {
		util[i] = 5
	}
	balanced := Suggest(topo, Input{UtilPct: util}, Request{Slots: 1, DurationMin: 60})
	if len(balanced.SuggestedCores) != 1 || balanced.SuggestedCores[0] < 16 {
		t.Fatalf("默认策略空闲度优先，应选 E 核，got %v", balanced.SuggestedCores)
	}
	aware := Suggest(topo, Input{UtilPct: util}, Request{Slots: 1, DurationMin: 60, Strategy: StrategyBackgroundAware})
	if len(aware.SuggestedCores) != 1 || aware.SuggestedCores[0] >= 16 {
		t.Fatalf("background-aware 应对重后台强偏好 P 核，got %v", aware.SuggestedCores)
	}
}

// 前台任务优先 P 核（即使默认策略），且前台偏好比轻后台强。
func TestSuggestForegroundPrefersP(t *testing.T) {
	topo := intelHybrid(nil)
	util := utilAll(topo, 2)
	p := Suggest(topo, Input{UtilPct: util}, Request{Slots: 1, DurationMin: 10, Foreground: true})
	if len(p.SuggestedCores) != 1 || p.SuggestedCores[0] != 0 {
		t.Fatalf("前台任务应优先 P 核 0，got %v", p.SuggestedCores)
	}
	if !containsAny(p.Reasons, "前台/低延迟") {
		t.Fatalf("理由应说明前台/低延迟：%v", p.Reasons)
	}
}

// 可解释性：理由非空、具体、掩码与建议核一致、置信度在 0..1。
func TestSuggestExplainableAndMask(t *testing.T) {
	topo := intelHybrid(nil)
	p := Suggest(topo, Input{UtilPct: utilAll(topo, 3)}, Request{Slots: 3, DurationMin: 60})
	if len(p.Reasons) < 3 {
		t.Fatalf("理由应足够具体（至少策略/分类/选择），got %v", p.Reasons)
	}
	if p.Mask != MaskHex(p.SuggestedCores) {
		t.Fatalf("mask 应与建议核一致：mask=%s cores=%v", p.Mask, p.SuggestedCores)
	}
	if p.Confidence < 0 || p.Confidence > 1 {
		t.Fatalf("置信度应在 0..1：%v", p.Confidence)
	}
	for i := 1; i < len(p.SuggestedCores); i++ {
		if p.SuggestedCores[i-1] >= p.SuggestedCores[i] {
			t.Fatalf("建议核应升序：%v", p.SuggestedCores)
		}
	}
	hasSpecific := false
	for _, r := range p.Reasons {
		if strings.Contains(r, "近30s 平均") && strings.Contains(r, "核") {
			hasSpecific = true
		}
	}
	if !hasSpecific {
		t.Fatalf("理由应包含具体核号与占用（例：核4 近30s 平均2%%…）：%v", p.Reasons)
	}
}

// 无 30s 采样时：按 0% 保守排序，置信度略降并说明。
func TestSuggestWithoutUtilSamples(t *testing.T) {
	topo := intelHybrid(nil)
	p := Suggest(topo, Input{}, Request{Slots: 1, DurationMin: 10})
	if len(p.SuggestedCores) != 1 {
		t.Fatalf("无 util 数据仍应给出建议：%v", p.SuggestedCores)
	}
	if p.Confidence != 0.9 {
		t.Fatalf("无采样时置信度应为 0.9，got %v", p.Confidence)
	}
	if !containsAny(p.Reasons, "缺少30s采样") {
		t.Fatalf("理由应说明缺少 30s 采样：%v", p.Reasons)
	}
}

// 全部核都被预留（只要还剩 1 个）时仍能给建议；都不可用时优雅返回空。
func TestSuggestNoCandidates(t *testing.T) {
	topo := Homogeneous(4, "test")
	reserved := map[int]bool{0: true, 1: true, 2: true, 3: true}
	p := Suggest(topo, Input{UtilPct: []int{0, 0, 0, 0}, Reserved: reserved}, Request{Slots: 1})
	if len(p.SuggestedCores) != 0 || p.Confidence != 0 {
		t.Fatalf("无候选核时应返回空建议：%+v", p)
	}
	if !containsAny(p.Reasons, "没有可用核") {
		t.Fatalf("应说明没有可用核：%v", p.Reasons)
	}
}

// 便于断言的包含判断。
func containsAny(items []string, subs ...string) bool {
	for _, it := range items {
		for _, sub := range subs {
			if strings.Contains(it, sub) {
				return true
			}
		}
	}
	return false
}
