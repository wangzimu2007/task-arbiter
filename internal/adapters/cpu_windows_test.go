//go:build windows

package adapters

import (
	"testing"
	"time"
)

// T45：CPU 采样纯函数 + 真机 smoke。
//
// 背景（2026-12-02 实测）：旧实现是「1 秒窗口单点采样」，单核瞬时尖峰会把总体占用
// 抬成高值；日志又把 usage.cpu=1 说成「CPU 1/1 满」。现在改为 3 个约 100ms 样本
// 相邻 delta 求平均，并额外采集每核占用（只做解释，不参与门限）。

func TestDeltaPct(t *testing.T) {
	cases := []struct {
		name   string
		prev   cpuTimes
		cur    cpuTimes
		want   int
		wantOK bool
	}{
		{"一半忙", cpuTimes{idle: 1000, total: 2000}, cpuTimes{idle: 1500, total: 3000}, 50, true},
		{"全忙", cpuTimes{idle: 100, total: 200}, cpuTimes{idle: 100, total: 300}, 100, true},
		{"全闲", cpuTimes{idle: 100, total: 200}, cpuTimes{idle: 200, total: 300}, 0, true},
		{"delta 为 0", cpuTimes{idle: 100, total: 200}, cpuTimes{idle: 100, total: 200}, 0, false},
		{"计数回退", cpuTimes{idle: 200, total: 300}, cpuTimes{idle: 100, total: 200}, 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := deltaPct(c.prev, c.cur)
			if got != c.want || ok != c.wantOK {
				t.Fatalf("deltaPct=%d,%v want %d,%v", got, ok, c.want, c.wantOK)
			}
			if ok && (got < 0 || got > 100) {
				t.Fatalf("占用率必须在 0..100：%d", got)
			}
		})
	}
}

func TestAvgPct(t *testing.T) {
	// 两个窗口 50% 与 95% → 平均 73%（四舍五入）。
	samples := []cpuTimes{
		{idle: 100, total: 200},
		{idle: 150, total: 300}, // +50 idle / +100 total → 50%
		{idle: 155, total: 400}, // +5 idle / +100 total → 95%
	}
	if got, ok := avgPct(samples); !ok || got != 73 {
		t.Fatalf("avgPct=%d,%v want 73,true", got, ok)
	}

	// 样本不足 2 个 → 不可用。
	if _, ok := avgPct([]cpuTimes{{idle: 1, total: 2}}); ok {
		t.Fatalf("单样本不能算出平均占用")
	}
	// 所有 delta 都非正 → 不可用（调用方保留上次结果）。
	if _, ok := avgPct([]cpuTimes{{idle: 5, total: 5}, {idle: 5, total: 5}}); ok {
		t.Fatalf("delta 全为 0 时不应返回占用率")
	}

	// 单核瞬时尖峰被平均稀释：一个窗口 100%、另一个 0% → 50%，不会直接报 100%。
	spike := []cpuTimes{
		{idle: 0, total: 100},
		{idle: 0, total: 200},   // +0 idle / +100 total → 100%
		{idle: 100, total: 300}, // +100 idle / +100 total → 0%
	}
	if got, ok := avgPct(spike); !ok || got != 50 {
		t.Fatalf("尖峰平均应为 50，got %d,%v", got, ok)
	}
}

func TestPerCorePct(t *testing.T) {
	// 两核 × 三个采样点：core0 = (80% + 90%)/2 = 85；core1 = (10% + 95%)/2 = 53。
	samples := [][]cpuTimes{
		{{idle: 0, total: 100}, {idle: 0, total: 100}},
		{{idle: 20, total: 200}, {idle: 90, total: 200}},
		{{idle: 30, total: 300}, {idle: 95, total: 300}},
	}
	got := perCorePct(samples)
	if len(got) != 2 || got[0] != 85 || got[1] != 53 {
		t.Fatalf("perCorePct=%v want [85 53]", got)
	}
	for i, v := range got {
		if v < 0 || v > 100 {
			t.Fatalf("第 %d 核占用率越界：%d", i, v)
		}
	}

	// 单核数据不可得（每核切片为 nil/长度不一）→ 整体返回 nil（上层按无单核数据回退）。
	if got := perCorePct([][]cpuTimes{nil, nil}); got != nil {
		t.Fatalf("无单核数据应返回 nil：%v", got)
	}
	if got := perCorePct([][]cpuTimes{{{idle: 1, total: 1}}, {{idle: 1, total: 1}, {idle: 2, total: 2}}}); got != nil {
		t.Fatalf("每核数量不一致应返回 nil：%v", got)
	}
	if got := perCorePct([][]cpuTimes{{{idle: 1, total: 1}}}); got != nil {
		t.Fatalf("样本不足应返回 nil：%v", got)
	}
}

func TestMaxPct(t *testing.T) {
	if got := maxPct(nil); got != 0 {
		t.Fatalf("空切片应为 0：%d", got)
	}
	if got := maxPct([]int{0, 3, 88, 4}); got != 88 {
		t.Fatalf("maxPct 应取最大值：%d", got)
	}
}

// TestSampleCPURealSmoke 真机 smoke：只要求采样成功、数值在 0..100，
// 不要求具体数值（机器负载随时在变）。采样 3 个点 × 50ms，避免拉长 CI。
func TestSampleCPURealSmoke(t *testing.T) {
	samples, ok := sampleCPU(3, 50*time.Millisecond)
	if !ok {
		t.Fatalf("真机 CPU 采样失败（GetSystemTimes 读不到）")
	}
	if len(samples) != 3 {
		t.Fatalf("应取 3 个样本，got %d", len(samples))
	}
	overall := make([]cpuTimes, len(samples))
	perCoreSamples := make([][]cpuTimes, len(samples))
	for i, s := range samples {
		overall[i] = s.overall
		perCoreSamples[i] = s.perCore
	}
	total, ok := avgPct(overall)
	if !ok || total < 0 || total > 100 {
		t.Fatalf("总体占用率越界或不可用：%d,%v", total, ok)
	}
	// 单核数据在 Windows 上通常可得；取不到也不能让服务不可用（回退为无单核数据）。
	per := perCorePct(perCoreSamples)
	for i, v := range per {
		if v < 0 || v > 100 {
			t.Fatalf("第 %d 核占用率越界：%d", i, v)
		}
	}
	if len(per) > 0 && maxPct(per) < 0 {
		t.Fatalf("单核峰值不能为负")
	}
}

// TestQueryCPURealSmoke 走生产路径（缓存 + 总体 + 单核），要求 ok 且 0..100。
func TestQueryCPURealSmoke(t *testing.T) {
	p := New(nil)
	total, per, maxCore, ok := p.queryCPU()
	if !ok || total < 0 || total > 100 {
		t.Fatalf("queryCPU 真机 smoke 失败：total=%d ok=%v", total, ok)
	}
	if maxCore < 0 || maxCore > 100 {
		t.Fatalf("单核峰值越界：%d", maxCore)
	}
	if len(per) > 0 && maxCore != maxPct(per) {
		t.Fatalf("CPUMaxCorePct 应等于单核最大值：max=%d per=%v", maxCore, per)
	}
	// 1 秒内重复调用走缓存，结果一致（不会每请求付一次采样开销）。
	total2, per2, max2, ok2 := p.queryCPU()
	if !ok2 || total2 != total || max2 != maxCore || len(per2) != len(per) {
		t.Fatalf("缓存内重复调用结果应一致：(%d,%v,%d) vs (%d,%v,%d)", total, per, maxCore, total2, per2, max2)
	}
}
