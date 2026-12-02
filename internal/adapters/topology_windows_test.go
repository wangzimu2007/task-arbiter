//go:build windows

package adapters

import (
	"context"
	"encoding/binary"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/cpuplace"
)

// ---------- 关系表解析（布局假设的纯测试） ----------

// buildRelationBuffer 按 Win32 的 SYSTEM_LOGICAL_PROCESSOR_INFORMATION_EX 布局
// 拼一个假缓冲：每个物理核一条 RelationProcessorCore，带 EfficiencyClass 与 GroupMask。
func buildRelationBuffer(cores []struct {
	eff   byte
	group uint16
	mask  uint64
}) []byte {
	stride := groupAffinitySize()
	var out []byte
	for _, c := range cores {
		dataLen := processorRelationshipHeader + stride
		entry := make([]byte, 8+dataLen)
		binary.LittleEndian.PutUint32(entry[0:], relationProcessorCore)
		binary.LittleEndian.PutUint32(entry[4:], uint32(len(entry)))
		entry[8] = 0                                   // Flags
		entry[9] = c.eff                               // EfficiencyClass
		binary.LittleEndian.PutUint16(entry[8+22:], 1) // GroupCount
		base := 8 + processorRelationshipHeader
		if maskWidth == 8 {
			binary.LittleEndian.PutUint64(entry[base:], c.mask)
		} else {
			binary.LittleEndian.PutUint32(entry[base:], uint32(c.mask))
		}
		binary.LittleEndian.PutUint16(entry[base+maskWidth:], c.group)
		out = append(out, entry...)
	}
	return out
}

func TestParseCoreRelationsSynthetic(t *testing.T) {
	buf := buildRelationBuffer([]struct {
		eff   byte
		group uint16
		mask  uint64
	}{
		{eff: 1, group: 0, mask: 0b11},     // 物理核0：逻辑核 0/1（P）
		{eff: 1, group: 0, mask: 0b1100},   // 物理核1：逻辑核 2/3（P）
		{eff: 0, group: 0, mask: 0b1_0000}, // 物理核2：逻辑核 4（E）
	})
	rels, err := parseCoreRelations(buf)
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if len(rels) != 5 {
		t.Fatalf("应解析出 5 个逻辑核，got %d：%+v", len(rels), rels)
	}
	// 已按 Index 升序；同一物理核的兄弟共享 PhysID。
	want := []struct {
		idx  int
		phys int
		eff  int
	}{{0, 0, 1}, {1, 0, 1}, {2, 1, 1}, {3, 1, 1}, {4, 2, 0}}
	for i, w := range want {
		r := rels[i]
		if r.Index != w.idx || r.PhysID != w.phys || r.EfficiencyClass != w.eff {
			t.Fatalf("第 %d 条关系不对：%+v want %+v", i, r, w)
		}
		if r.Group != 0 {
			t.Fatalf("组号应为 0：%+v", r)
		}
	}
	// 交给 Build 后：P/E 标签 + SMT 兄弟都要对。
	usable := make([]bool, len(rels))
	for i := range usable {
		usable[i] = true
	}
	topo := cpuplace.Build(cpuplace.BuildInput{Relations: rels, Usable: usable, Source: "synthetic"})
	if !topo.HasEfficiencyClasses || !topo.HasSMT {
		t.Fatalf("应检测到 P/E 与 SMT：eff=%v smt=%v", topo.HasEfficiencyClasses, topo.HasSMT)
	}
	byIdx := map[int]cpuplace.LogicalCore{}
	for _, c := range topo.Cores {
		byIdx[c.Index] = c
	}
	if byIdx[0].Class != cpuplace.ClassP || len(byIdx[0].Siblings) != 1 || byIdx[0].Siblings[0] != 1 {
		t.Fatalf("核0 应为 P 且兄弟为 1：%+v", byIdx[0])
	}
	if byIdx[4].Class != cpuplace.ClassE || len(byIdx[4].Siblings) != 0 {
		t.Fatalf("核4 应为 E 且无兄弟：%+v", byIdx[4])
	}
}

func TestParseCoreRelationsRejectsEmpty(t *testing.T) {
	if _, err := parseCoreRelations(nil); err == nil {
		t.Fatalf("空缓冲应返回错误")
	}
	// 非处理器核关系（如 RelationCache=2）应被跳过 → 仍算空表。
	buf := make([]byte, 16)
	binary.LittleEndian.PutUint32(buf[0:], 2)
	binary.LittleEndian.PutUint32(buf[4:], 16)
	if _, err := parseCoreRelations(buf); err == nil {
		t.Fatalf("没有 RelationProcessorCore 时应返回错误")
	}
}

func TestGroupAffinitySize(t *testing.T) {
	if maskWidth == 8 && groupAffinitySize() != 16 {
		t.Fatalf("64 位下 GROUP_AFFINITY 应为 16 字节，got %d", groupAffinitySize())
	}
	if maskWidth == 4 && groupAffinitySize() != 12 {
		t.Fatalf("32 位下 GROUP_AFFINITY 应为 12 字节，got %d", groupAffinitySize())
	}
}

// ---------- 真机拓扑 smoke ----------

// TestDetectTopologyRealSmoke 在真实机器上验证探测结果自洽（不依赖具体机型）：
// 逻辑核数、物理核数、兄弟对称性、P/E 成对出现、亲和性掩码非空、组统计一致。
func TestDetectTopologyRealSmoke(t *testing.T) {
	topo := DetectTopology()
	if len(topo.Cores) == 0 {
		t.Fatalf("真机拓扑探测失败：没有逻辑核（source=%s）", topo.Source)
	}
	if topo.GroupCount < 1 || len(topo.Groups) < 1 {
		t.Fatalf("处理器组统计为空：count=%d groups=%+v", topo.GroupCount, topo.Groups)
	}
	phys := make(map[int]bool)
	classCount := map[cpuplace.CoreClass]int{}
	byIdx := map[int]cpuplace.LogicalCore{}
	for _, c := range topo.Cores {
		byIdx[c.Index] = c
		phys[c.PhysID] = true
		classCount[c.Class]++
	}
	if len(phys) > len(topo.Cores) {
		t.Fatalf("物理核数不能超过逻辑核数：%d > %d", len(phys), len(topo.Cores))
	}
	// 兄弟关系必须双向对称。
	for _, c := range topo.Cores {
		for _, sib := range c.Siblings {
			other, ok := byIdx[sib]
			if !ok {
				t.Fatalf("核%d 的兄弟 %d 不在拓扑里", c.Index, sib)
			}
			found := false
			for _, back := range other.Siblings {
				if back == c.Index {
					found = true
				}
			}
			if !found {
				t.Fatalf("兄弟关系不对称：%d ↔ %d", c.Index, sib)
			}
			if other.PhysID != c.PhysID {
				t.Fatalf("兄弟必须同物理核：%d/%d", c.PhysID, other.PhysID)
			}
		}
	}
	// P/E 只有「两边都有」才合规（存在差异才标）。
	if topo.HasEfficiencyClasses {
		if classCount[cpuplace.ClassP] == 0 || classCount[cpuplace.ClassE] == 0 {
			t.Fatalf("标了 P/E 却只有一档：%v", classCount)
		}
	} else if classCount[cpuplace.ClassUnknown] != len(topo.Cores) {
		t.Fatalf("未检测到差异时所有核都应为 unknown：%v", classCount)
	}
	// 进程至少有一个可用核（否则服务本身都没法跑）。
	if topo.AllowedMask == "0x0" {
		t.Fatalf("亲和性掩码为空，探测异常")
	}
	// 每组可用数不能超过逻辑核数。
	for _, g := range topo.Groups {
		if g.UsableCores > g.LogicalCores || g.LogicalCores <= 0 {
			t.Fatalf("处理器组统计异常：%+v", g)
		}
	}
	t.Logf("真机拓扑：逻辑核=%d 物理核=%d SMT=%v P/E=%v 组=%d allowedMask=%s source=%s",
		len(topo.Cores), len(phys), topo.HasSMT, topo.HasEfficiencyClasses,
		topo.GroupCount, topo.AllowedMask, topo.Source)
	if topo.HasEfficiencyClasses {
		t.Logf("P/E 逻辑核数：P=%d E=%d", classCount[cpuplace.ClassP], classCount[cpuplace.ClassE])
	}
}

// TestCPUTopologyCached 确认拓扑进程内只探测一次（缓存命中结果一致）。
func TestCPUTopologyCached(t *testing.T) {
	p := New(nil)
	a := p.CPUTopology()
	b := p.CPUTopology()
	if len(a.Cores) != len(b.Cores) || a.AllowedMask != b.AllowedMask || a.Source != b.Source {
		t.Fatalf("缓存前后拓扑应一致：%+v vs %+v", a, b)
	}
}

// TestSetProcessAffinityRejectsInvalid 只验证参数闸门，不碰任何真实进程。
func TestSetProcessAffinityRejectsInvalid(t *testing.T) {
	if err := SetProcessAffinity(0, 1); err == nil {
		t.Fatalf("pid=0 应被拒绝")
	}
	if err := SetProcessAffinity(-5, 1); err == nil {
		t.Fatalf("负 pid 应被拒绝")
	}
	if err := SetProcessAffinity(1, 0); err == nil {
		t.Fatalf("空掩码应被拒绝")
	}
}

// ---------- 30s 每核滚动窗口 ----------

func TestCoreUtilWindowAverageAndPrune(t *testing.T) {
	base := time.Now()
	w := &coreUtilWindow{}
	// 手动塞入 3 个样本（间隔 5s）：核0 = 10/20/30 → 20；核1 = 0/50/100 → 50。
	w.samples = []coreUtilSample{
		{at: base.Add(-10 * time.Second), perCore: []int{10, 0}},
		{at: base.Add(-5 * time.Second), perCore: []int{20, 50}},
		{at: base, perCore: []int{30, 100}},
	}
	w.appendAt = base
	got := w.avg(2)
	if len(got) != 2 || got[0] != 20 || got[1] != 50 {
		t.Fatalf("窗口平均不对：%v，want [20 50]", got)
	}
	// 超过 30s 的样本应被裁掉。
	w.prune(base.Add(40 * time.Second))
	if len(w.samples) != 0 {
		t.Fatalf("40s 后旧样本应全部裁掉：%d", len(w.samples))
	}
	if got := w.avg(2); got != nil {
		t.Fatalf("空窗口平均应为 nil：%v", got)
	}
}

func TestCoreUtilWindowDedup(t *testing.T) {
	p := New(nil)
	now := time.Now()
	p.util.append([]int{10}, now)
	p.util.append([]int{90}, now.Add(time.Second)) // 5s 内重复调用：忽略
	if len(p.util.samples) != 1 {
		t.Fatalf("5s 内重复入窗应被去重：%d", len(p.util.samples))
	}
	p.util.append([]int{90}, now.Add(6*time.Second)) // 超过 5s：正常计入
	if len(p.util.samples) != 2 {
		t.Fatalf("超过 5s 应入窗：%d", len(p.util.samples))
	}
}

// TestSnapshotCarriesCoreAvg30s 走生产路径：Snapshot 返回的 30s 平均长度与每核一致。
func TestSnapshotCarriesCoreAvg30s(t *testing.T) {
	p := New(nil)
	r := p.Snapshot()
	if len(r.CPUPerCorePct) == 0 {
		t.Skip("本机拿不到每核采样，跳过 30s 窗口断言")
	}
	if len(r.CPUPerCoreAvg30s) != len(r.CPUPerCorePct) {
		t.Fatalf("30s 平均长度应与每核数一致：avg=%d per=%d",
			len(r.CPUPerCoreAvg30s), len(r.CPUPerCorePct))
	}
	for i, v := range r.CPUPerCoreAvg30s {
		if v < 0 || v > 100 {
			t.Fatalf("第 %d 核 30s 平均越界：%d", i, v)
		}
	}
}

// TestCoreUtilSamplerSmoke 启动采样器跑一小段（5s tick 不触发也能验证基准点路径不 panic）。
func TestCoreUtilSamplerSmoke(t *testing.T) {
	p := New(nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go p.StartCoreUtilSampler(ctx)
	time.Sleep(50 * time.Millisecond)
	p.sampleCoreUtilOnce()
	time.Sleep(20 * time.Millisecond)
	p.sampleCoreUtilOnce()
	p.mu.Lock()
	n := len(p.util.samples)
	p.mu.Unlock()
	if n == 0 {
		t.Skip("两次 delta 之间没有有效计数（或拿不到每核数据），跳过")
	}
}
