package gpucards

import (
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/devices"
)

// ---------- 测试夹具 ----------

func f64(v float64) *float64 { return &v }
func iptr(v int) *int        { return &v }

// discreteGPU 造一张带 nvidia-smi 数据的独显（总/已用/利用率齐全）。
func discreteGPU(index int, name string, totalGB, usedGB float64, util int) devices.GPU {
	return devices.GPU{
		Index: index, Name: name, Vendor: "nvidia", Kind: "discrete",
		DedicatedVRAMGB: totalGB, LUID: "0x000000000000000" + string(rune('1'+index)),
		Available: true,
		NVIDIA: &devices.NvidiaGPU{
			Available: true, Index: index, Name: name,
			MemoryTotalMB: f64(totalGB * 1024), MemoryUsedMB: f64(usedGB * 1024), UtilPct: iptr(util),
		},
	}
}

// igpu 造一张核显（没有 nvidia 数据，只有 DXGI 共享显存）。
func igpu(sharedGB float64) devices.GPU {
	return devices.GPU{
		Index: 9, Name: "Intel(R) UHD Graphics", Vendor: "intel", Kind: "integrated",
		Integrated: true, SharedVRAMGB: sharedGB, LUID: "0x00000000000000ff", Available: true,
	}
}

func snapOf(gpus ...devices.GPU) devices.Snapshot {
	return devices.Snapshot{GPUsAvailable: true, GPUs: gpus}
}

func cfgOf() Config {
	return ConfigOf(core.DefaultAdmitConfig())
}

func leaseOn(key string, n int) core.Lease {
	return core.Lease{ID: "lease-" + key, TaskID: "task-" + key, Resources: map[string]int{key: n}}
}

// ---------- Build ----------

func TestBuildLegacySingleDiscrete(t *testing.T) {
	m := Build(snapOf(discreteGPU(0, "RTX 5090", 24, 1, 5)), 64, 8)
	if m.Mode != ModeLegacy {
		t.Fatalf("单独显应走 legacy，got %s", m.Mode)
	}
	if len(m.Cards) != 1 || m.Cards[0].Key != KeyGPU {
		t.Fatalf("单卡模型不对：%+v", m.Cards)
	}
	if res := m.Resources(); len(res) != 0 {
		t.Fatalf("legacy 不应新增卡键：%v", res)
	}
	if m.Cards[0].VRAMTotalGB != 24 || m.Cards[0].VRAMUsedGB == nil || *m.Cards[0].VRAMUsedGB != 1 {
		t.Fatalf("卡事实不对：%+v", m.Cards[0])
	}
	if !m.Cards[0].HasLiveData {
		t.Fatalf("有 nvidia 已用显存应标 HasLiveData")
	}
}

func TestBuildNoDeviceFacts(t *testing.T) {
	m := Build(devices.Snapshot{}, 64, 8)
	if m.Mode != ModeLegacy || m.HasCards() {
		t.Fatalf("无设备事实应为空 legacy 模型：%+v", m)
	}
}

func TestBuildMultiCardKeys(t *testing.T) {
	m := Build(snapOf(
		discreteGPU(0, "RTX 5090", 24, 1, 5),
		discreteGPU(1, "RTX 4090", 24, 2, 10),
		igpu(16),
	), 64, 8)
	if m.Mode != ModeCards {
		t.Fatalf("多卡应走 cards 模式，got %s", m.Mode)
	}
	wantKeys := []string{"gpu", "gpu:1", "igpu"}
	got := m.CardKeys()
	if strings.Join(got, ",") != strings.Join(wantKeys, ",") {
		t.Fatalf("卡键顺序不对：%v（want %v）", got, wantKeys)
	}
	if m.DefaultKey != KeyGPU {
		t.Fatalf("默认卡应为 gpu，got %s", m.DefaultKey)
	}
	res := m.Resources()
	for _, k := range wantKeys {
		if res[k].Capacity != 1 {
			t.Fatalf("卡键 %s capacity 应为 1：%v", k, res)
		}
	}
	if len(res) != 3 {
		t.Fatalf("应只新增 3 个卡键：%v", res)
	}
}

func TestBuildDedupAndSkipSoftware(t *testing.T) {
	dup := discreteGPU(0, "RTX 5090", 24, 1, 5)
	dup.Duplicate = true
	sameLUID := discreteGPU(1, "RTX 5090 (reuse)", 24, 1, 5)
	sameLUID.LUID = "0x0000000000000001" // 与上面同 LUID（Index 0 的 LUID 是 ...31？这里显式覆盖）
	base := discreteGPU(2, "RTX 5090", 24, 1, 5)
	base.LUID = "0x0000000000000001"
	sw := devices.GPU{Index: 3, Name: "Microsoft Basic Render Driver", Kind: "software",
		Software: true, Available: true}
	// 实测 Windows 的 Microsoft Basic Render Driver 有时只有 kind=software、software 标记为空。
	swFlagless := devices.GPU{Index: 4, Name: "Microsoft Basic Render Driver", Kind: "software",
		Available: true}
	m := Build(snapOf(dup, base, sw, swFlagless, sameLUID, igpu(16)), 64, 8)
	// 去重后：1 张独显 + 1 张核显 = 2 卡（不再是 legacy）
	if m.Mode != ModeCards || len(m.Cards) != 2 {
		t.Fatalf("去重后应有 2 张卡、cards 模式：mode=%s cards=%+v", m.Mode, m.Cards)
	}
	if m.Cards[0].Key != "gpu" || m.Cards[1].Key != "igpu" {
		t.Fatalf("去重后卡键不对：%+v", m.Cards)
	}
	// 软件适配器绝不能占一个卡键。
	for _, c := range m.Cards {
		if strings.Contains(c.Name, "Basic Render") {
			t.Fatalf("软件适配器不该进卡模型：%+v", c)
		}
	}
}

func TestBuildIGPUOnly(t *testing.T) {
	m := Build(snapOf(igpu(16)), 32, 8) // RAM 32 → RAM/4 = 8 → budget=8
	if m.Mode != ModeCards {
		t.Fatalf("核显机器应走 cards（要按共享预算判定），got %s", m.Mode)
	}
	if len(m.Cards) != 1 || m.Cards[0].Key != KeyGPU || !m.Cards[0].Integrated {
		t.Fatalf("核显机器应只有一块 gpu 映射的核显：%+v", m.Cards)
	}
	if m.Cards[0].VRAMTotalGB != 8 {
		t.Fatalf("共享预算应为 min(8, 32/4)=8，got %.1f", m.Cards[0].VRAMTotalGB)
	}
	// RAM 很小时预算跟着 RAM 缩
	m2 := Build(snapOf(igpu(16)), 16, 8)
	if m2.Cards[0].VRAMTotalGB != 4 {
		t.Fatalf("RAM 16 → 预算 4，got %.1f", m2.Cards[0].VRAMTotalGB)
	}
}

func TestBuildResourceView(t *testing.T) {
	m := Build(snapOf(
		discreteGPU(0, "RTX 5090", 24, 1, 5),
		discreteGPU(1, "RTX 4090", 24, 2, 10),
	), 64, 8)
	base := map[string]core.Resource{
		"gpu": {Capacity: 2}, "cpu": {Capacity: 4}, "gpu:9": {Capacity: 1},
	}
	view := m.ResourceView(base)
	if view["gpu"].Capacity != 1 {
		t.Fatalf("按卡模式下 gpu 容量应归一为 1：%v", view["gpu"])
	}
	if view["cpu"].Capacity != 4 {
		t.Fatalf("非 GPU 资源不该被改：%v", view["cpu"])
	}
	if _, ok := view["gpu:9"]; ok {
		t.Fatalf("不存在的旧卡键应被清掉：%v", view)
	}
	if _, ok := view["gpu:1"]; !ok {
		t.Fatalf("应补上 gpu:1：%v", view)
	}
	if _, ok := base["gpu:1"]; ok {
		t.Fatalf("ResourceView 不能改写入参 map")
	}
}

// ---------- 键解析与校验 ----------

func TestIsCardKey(t *testing.T) {
	cases := map[string]bool{
		"gpu": true, "igpu": true, "gpu:1": true, "gpu:12": true, "igpu:1": true,
		"gpu:": false, "gpu:x": false, "gpu:1:2": false, "cpu": false, "": false,
	}
	for key, want := range cases {
		if got := IsCardKey(key); got != want {
			t.Fatalf("IsCardKey(%q)=%v，want %v", key, got, want)
		}
	}
	if got := SplitCardKeys(map[string]int{"gpu:1": 1, "cpu": 1}); len(got) != 1 || got[0] != "gpu:1" {
		t.Fatalf("SplitCardKeys 不对：%v", got)
	}
}

func TestValidateKey(t *testing.T) {
	multi := Build(snapOf(discreteGPU(0, "A", 24, 1, 0), discreteGPU(1, "B", 24, 1, 0), igpu(8)), 64, 8)
	for _, k := range []string{"gpu", "gpu:1", "igpu"} {
		if ok, why := multi.ValidateKey(k); !ok {
			t.Fatalf("%s 应合法：%s", k, why)
		}
	}
	ok, why := multi.ValidateKey("gpu:2")
	if ok || !strings.Contains(why, "GPU 卡不存在") || !strings.Contains(why, "gpu:1") {
		t.Fatalf("gpu:2 应被拒且列出可用卡：ok=%v why=%q", ok, why)
	}
	legacy := Build(snapOf(discreteGPU(0, "A", 24, 1, 0)), 64, 8)
	if ok, _ := legacy.ValidateKey("gpu"); !ok {
		t.Fatalf("单卡机器 gpu 应合法")
	}
	if ok, why := legacy.ValidateKey("igpu"); ok || !strings.Contains(why, "gpu") {
		t.Fatalf("单卡机器不应接受 igpu：ok=%v why=%q", ok, why)
	}
	var none Model
	if ok, why := none.ValidateKey("igpu"); ok || why == "" {
		t.Fatalf("无设备事实时 igpu 应被拒并说明：ok=%v why=%q", ok, why)
	}
	if ok, _ := none.ValidateKey("gpu"); !ok {
		t.Fatalf("无设备事实时 gpu 仍应合法（旧客户端兼容）")
	}
}

// ---------- Resolve ----------

func TestResolveLegacy(t *testing.T) {
	m := Build(snapOf(discreteGPU(0, "A", 24, 1, 0)), 64, 8)
	d := Resolve(m, map[string]int{"gpu": 1}, 0, nil, core.ProbeResult{}, 0, cfgOf())
	if !d.OK || d.Key != KeyGPU {
		t.Fatalf("legacy 应直接放行 gpu：%+v", d)
	}
}

func TestResolvePrefersFreeDiscrete(t *testing.T) {
	m := Build(snapOf(
		discreteGPU(0, "RTX 5090", 24, 1, 5),
		discreteGPU(1, "RTX 4090", 24, 2, 10),
		igpu(8),
	), 64, 8)
	// 默认卡空 → 选 gpu
	if d := Resolve(m, map[string]int{"gpu": 1}, 4, nil, core.ProbeResult{}, 0, cfgOf()); !d.OK || d.Key != "gpu" {
		t.Fatalf("默认卡空闲应选 gpu：%+v", d)
	}
	// 默认卡被占 → 自动落到第二块独显
	if d := Resolve(m, map[string]int{"gpu": 1}, 4, []core.Lease{leaseOn("gpu", 1)}, core.ProbeResult{}, 0, cfgOf()); !d.OK || d.Key != "gpu:1" {
		t.Fatalf("默认卡被占应落到 gpu:1：%+v", d)
	}
	// 两块独显都被占 → 落到核显（小任务）
	if d := Resolve(m, map[string]int{"gpu": 1}, 4,
		[]core.Lease{leaseOn("gpu", 1), leaseOn("gpu:1", 1)}, core.ProbeResult{}, 0, cfgOf()); !d.OK || d.Key != "igpu" {
		t.Fatalf("独显占满应可落到核显：%+v", d)
	}
	// 三张都被占 → 拒绝，且 Reason 指向槽位不足（可继续走让路流程）
	d := Resolve(m, map[string]int{"gpu": 1}, 4,
		[]core.Lease{leaseOn("gpu", 1), leaseOn("gpu:1", 1), leaseOn("igpu", 1)}, core.ProbeResult{}, 0, cfgOf())
	if d.OK || !strings.Contains(d.Reason, "槽位不足") || d.Key == "" {
		t.Fatalf("全占满应拒绝并给槽位原因：%+v", d)
	}
}

func TestResolveExplicitCard(t *testing.T) {
	m := Build(snapOf(discreteGPU(0, "A", 24, 1, 0), discreteGPU(1, "B", 24, 1, 0), igpu(8)), 64, 8)
	d := Resolve(m, map[string]int{"gpu:1": 1}, 0, nil, core.ProbeResult{}, 0, cfgOf())
	if !d.OK || d.Key != "gpu:1" || d.Card.Name != "B" {
		t.Fatalf("显式 gpu:1 应落到第二块卡：%+v", d)
	}
	d = Resolve(m, map[string]int{"gpu:2": 1}, 0, nil, core.ProbeResult{}, 0, cfgOf())
	if d.OK || !strings.Contains(d.Reason, "GPU 卡不存在") || !strings.Contains(d.Reason, "gpu:1") {
		t.Fatalf("不存在的卡应带中文原因：%+v", d)
	}
}

func TestResolveSlotMessageHasCardName(t *testing.T) {
	m := Build(snapOf(discreteGPU(0, "A", 24, 1, 0), discreteGPU(1, "RTX 4090", 24, 1, 0), igpu(8)), 64, 8)
	d := Resolve(m, map[string]int{"gpu:1": 1}, 0, []core.Lease{leaseOn("gpu:1", 1)}, core.ProbeResult{}, 0, cfgOf())
	if d.OK {
		t.Fatalf("同卡第二个任务应被拒")
	}
	if !strings.Contains(d.Reason, "槽位不足") || !strings.Contains(d.Reason, "RTX 4090") {
		t.Fatalf("槽位不足文案要含卡名：%q", d.Reason)
	}
}

func TestResolveVRAMPerCard(t *testing.T) {
	m := Build(snapOf(
		discreteGPU(0, "满卡", 24, 22, 5), // 真可用 2GB
		discreteGPU(1, "空卡", 24, 0, 5),  // 真可用 24GB
	), 64, 8)
	// 需 15GB + headroom 2：第一张放不下、第二张放得下 → 自动选第二张。
	d := Resolve(m, map[string]int{"gpu": 1}, 15, nil, core.ProbeResult{}, 0, cfgOf())
	if !d.OK || d.Key != "gpu:1" {
		t.Fatalf("第一卡显存不足应调度到第二卡：%+v", d)
	}
	// 显式锁定某张卡时不会被自动改派：gpu:1 是空卡 → 放行。
	if d := Resolve(m, map[string]int{"gpu:1": 1}, 15, nil, core.ProbeResult{}, 0, cfgOf()); !d.OK {
		t.Fatalf("显式指定空卡应放行：%+v", d)
	}
	// 两张都放不下（都满）→ 拒绝，文案含「显存不足」与卡名。
	m3 := Build(snapOf(
		discreteGPU(0, "满卡A", 24, 22, 5),
		discreteGPU(1, "满卡B", 24, 22, 5),
	), 64, 8)
	d = Resolve(m3, map[string]int{"gpu": 1}, 15, nil, core.ProbeResult{}, 0, cfgOf())
	if d.OK || !strings.Contains(d.Reason, "显存不足") || !strings.Contains(d.Reason, "满卡") {
		t.Fatalf("显存不足文案不对：%+v", d)
	}
	// 显式指定满卡 → 拒绝，且原因含卡名与「显存不足」，不会被改派。
	d = Resolve(m3, map[string]int{"gpu:1": 1}, 15, nil, core.ProbeResult{}, 0, cfgOf())
	if d.OK || !strings.Contains(d.Reason, "显存不足") || !strings.Contains(d.Reason, "满卡B") {
		t.Fatalf("显式指定满卡应拒绝：%+v", d)
	}
}

func TestResolveUtilGate(t *testing.T) {
	// 两块独显都在高占用、且没有核显可兜底 → 拒绝。
	m := Build(snapOf(discreteGPU(0, "A", 24, 1, 90), discreteGPU(1, "B", 24, 1, 88)), 64, 8)
	d := Resolve(m, map[string]int{"gpu": 1}, 4, nil, core.ProbeResult{}, 0, cfgOf())
	if d.OK || !strings.Contains(d.Reason, "算力已占") {
		t.Fatalf("利用率超上限应拒绝：%+v", d)
	}
	// 显式指定高占用卡同样拒绝。
	d = Resolve(m, map[string]int{"gpu:1": 1}, 4, nil, core.ProbeResult{}, 0, cfgOf())
	if d.OK || !strings.Contains(d.Reason, "算力已占") {
		t.Fatalf("显式高占用卡应拒绝：%+v", d)
	}
	// 有核显兜底时，小任务应自动落到核显（不被算力门限一刀切）。
	m2 := Build(snapOf(discreteGPU(0, "A", 24, 1, 90), igpu(8)), 64, 8)
	if d := Resolve(m2, map[string]int{"gpu": 1}, 4, nil, core.ProbeResult{}, 0, cfgOf()); !d.OK || d.Key != "igpu" {
		t.Fatalf("独显满载时应落到核显：%+v", d)
	}
}

func TestResolveIGPUBudget(t *testing.T) {
	m := Build(snapOf(igpu(16)), 32, 8) // budget = min(8, 8) = 8
	// 小任务（4GB）可跑
	if d := Resolve(m, map[string]int{"gpu": 1}, 4, nil, core.ProbeResult{}, 0, cfgOf()); !d.OK {
		t.Fatalf("核显小任务应放行：%+v", d)
	}
	// 显存需求超共享预算 → 拒绝且文案说「核显共享预算」
	d := Resolve(m, map[string]int{"gpu": 1}, 10, nil, core.ProbeResult{}, 0, cfgOf())
	if d.OK || !strings.Contains(d.Reason, "核显共享预算") {
		t.Fatalf("超预算应拒绝并说明共享预算：%+v", d)
	}
	// 预算内但超过小任务上限（SmallTaskMaxVramGB=6）→ 拒绝且文案说「只放小任务」
	d = Resolve(m, map[string]int{"gpu": 1}, 7, nil, core.ProbeResult{}, 0, cfgOf())
	if d.OK || !strings.Contains(d.Reason, "只放小任务") {
		t.Fatalf("核显只应放小任务：%+v", d)
	}
	// 不声明显存需求（file 类 0GB）→ 放行
	if d := Resolve(m, map[string]int{"gpu": 1}, 0, nil, core.ProbeResult{}, 0, cfgOf()); !d.OK {
		t.Fatalf("0 显存需求的小任务应放行：%+v", d)
	}
}

func TestResolveMultipleCardKeysRejected(t *testing.T) {
	m := Build(snapOf(discreteGPU(0, "A", 24, 1, 0), igpu(8)), 64, 8)
	d := Resolve(m, map[string]int{"gpu": 1, "igpu": 1}, 0, nil, core.ProbeResult{}, 0, cfgOf())
	if d.OK || !strings.Contains(d.Reason, "一次只能指定一张") {
		t.Fatalf("多卡键应被拒：%+v", d)
	}
}

func TestResolveDiscreteWithoutLiveDataUsesAggregateProbe(t *testing.T) {
	// 卡有 DXGI 总量但没有 nvidia 已用数据、且是整机唯一独显 → 允许聚合探针兜底。
	noLive := devices.GPU{Index: 0, Name: "RTX 5090", Kind: "discrete", DedicatedVRAMGB: 24,
		LUID: "0x11", Available: true}
	m := Build(snapOf(noLive, igpu(8)), 64, 8)
	probe := core.ProbeResult{VramTotalGB: 24, VramUsedGB: 4, VramUtilPct: 10, VramOK: true}
	if d := Resolve(m, map[string]int{"gpu": 1}, 4, nil, probe, 0, cfgOf()); !d.OK || d.Key != "gpu" {
		t.Fatalf("唯一独显应允许聚合探针兜底：%+v", d)
	}
	// 没有核显兜底 + 探针降级 → 拒绝，不能把「查不到」当空闲。
	noLive2 := noLive
	noLive2.Index = 1
	noLive2.LUID = "0x12"
	noLive2.Name = "RTX 4090"
	m2 := Build(snapOf(noLive, noLive2), 64, 8)
	if d := Resolve(m2, map[string]int{"gpu": 1}, 4, nil, core.ProbeResult{}, 0, cfgOf()); d.OK {
		t.Fatalf("无数据又无探针时应拒绝")
	}
}

func TestResolveReservedVramDeducted(t *testing.T) {
	// 两块都只剩 2GB 真可用，再扣 3GB 借出未还 → 都放不下 4GB(+2 headroom)。
	m := Build(snapOf(discreteGPU(0, "A", 24, 22, 5), discreteGPU(1, "B", 24, 22, 5)), 64, 8)
	d := Resolve(m, map[string]int{"gpu": 1}, 4, nil, core.ProbeResult{}, 3, cfgOf())
	if d.OK || !strings.Contains(d.Reason, "显存不足") {
		t.Fatalf("借出未还应从真可用里扣掉：%+v", d)
	}
}

// ---------- CardsState ----------

func TestCardsState(t *testing.T) {
	m := Build(snapOf(
		discreteGPU(0, "RTX 5090", 24, 4, 10),
		discreteGPU(1, "RTX 4090", 24, 0, 0),
		igpu(16),
	), 64, 8)
	views := CardsState(m, []core.Lease{
		leaseOn("gpu", 1),
		{ID: "l2", TaskID: "task-x", Resources: map[string]int{"igpu": 1}},
	})
	if len(views) != 3 {
		t.Fatalf("应有 3 张卡：%v", views)
	}
	g := views[0]
	if g.Key != "gpu" || g.Kind != "discrete" || g.Capacity != 1 || g.Used != 1 {
		t.Fatalf("默认卡视图不对：%+v", g)
	}
	if len(g.Leases) != 1 || g.Leases[0] != "task-gpu" {
		t.Fatalf("卡上租约任务应可见：%+v", g.Leases)
	}
	if g.VRAMUsedGB == nil || *g.VRAMUsedGB != 4 || g.VRAMFreeGB == nil || *g.VRAMFreeGB != 20 {
		t.Fatalf("独显显存视图不对：%+v", g)
	}
	if g.Source != "nvidia-smi" {
		t.Fatalf("Source 应为 nvidia-smi：%+v", g)
	}
	i := views[2]
	if i.Kind != "integrated" || i.Used != 1 || i.VRAMUsedGB != nil || i.VRAMFreeGB == nil || *i.VRAMFreeGB != 8 {
		t.Fatalf("核显视图不对（used 应为 null、free=预算）：%+v", i)
	}
	if i.Source != "shared-budget" {
		t.Fatalf("核显 Source 应为 shared-budget：%+v", i)
	}
}

func TestCardsStateLegacySingleCard(t *testing.T) {
	m := Build(snapOf(discreteGPU(0, "RTX 5090", 24, 4, 10)), 64, 8)
	views := CardsState(m, nil)
	if len(views) != 1 || views[0].Key != "gpu" {
		t.Fatalf("单卡机器也应展示 gpuCards：%+v", views)
	}
}

// R1-exclusive-headroom：卡模式显存准入必须按任务 ExclusiveGPU 选余量：
// 独占任务用 ExclusiveVramHeadroomGB（0.5），普通任务仍用 VramHeadroomGB（2.0）。
func TestResolveExclusiveHeadroom(t *testing.T) {
	// 两张独显各 24GB、已用 2.8GB → 真可用 21.2GB；需 20.0GB。
	// 独占：20.0+0.5=20.5 ≤ 21.2 → 放行；普通：20.0+2.0=22 > 21.2 → 拒绝。
	m := Build(snapOf(
		discreteGPU(0, "RTX 5090 Laptop GPU", 24, 2.8, 5),
		discreteGPU(1, "RTX 4090", 24, 2.8, 5),
	), 64, 8)
	if m.Mode != ModeCards {
		t.Fatalf("两张独显应走卡模式，got %s", m.Mode)
	}

	d := Resolve(m, map[string]int{"gpu": 1}, 20, nil, core.ProbeResult{}, 0, cfgOf(), true)
	if !d.OK {
		t.Fatalf("exclusiveGpu=true 需 20.0+0.5=20.5，真可用 21.2 应放行：%+v", d)
	}

	// 非独占仍按 20.0+2.0=22 判 → 两张都放不下（不能降低普通任务安全垫）。
	d = Resolve(m, map[string]int{"gpu": 1}, 20, nil, core.ProbeResult{}, 0, cfgOf(), false)
	if d.OK || !strings.Contains(d.Reason, "显存不足") || !strings.Contains(d.Reason, "20.0+2.0") {
		t.Fatalf("exclusiveGpu=false 应按 2.0GB 余量拒绝（20.0+2.0）：%+v", d)
	}
	d = Resolve(m, map[string]int{"gpu": 1}, 20, nil, core.ProbeResult{}, 0, cfgOf())
	if d.OK || !strings.Contains(d.Reason, "20.0+2.0") {
		t.Fatalf("未传 exclusive 的旧调用仍按 2.0GB 余量拒绝：%+v", d)
	}

	// 独占任务仍受卡槽位互斥：显式指定已占卡 → 槽位不足，不能与其它 GPU 租约共存。
	busy := leaseOn("gpu:1", 1)
	d = Resolve(m, map[string]int{"gpu:1": 1}, 20, []core.Lease{busy}, core.ProbeResult{}, 0, cfgOf(), true)
	if d.OK || !strings.Contains(d.Reason, "槽位不足") {
		t.Fatalf("独占任务也不能与同卡租约共存：%+v", d)
	}

	// 边界：20.8+0.5=21.3 > 21.2 → 仍拒绝，且文案显示 0.5 余量。
	d = Resolve(m, map[string]int{"gpu": 1}, 20.8, nil, core.ProbeResult{}, 0, cfgOf(), true)
	if d.OK || !strings.Contains(d.Reason, "20.8+0.5") {
		t.Fatalf("exclusive 超出 0.5GB 余量仍应拒绝并显示 0.5：%+v", d)
	}
}
