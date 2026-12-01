package metrics

import (
	"testing"
	"time"
)

func TestParseQueryDefaultsAndAutoBucket(t *testing.T) {
	q, err := ParseQuery("", "")
	if err != nil || q.Range != Range24h || q.Bucket != Bucket5m || q.Duration != 24*time.Hour || q.BucketDuration != 5*time.Minute {
		t.Fatalf("默认参数不对：%+v %v", q, err)
	}
	cases := []struct{ rangeParam, wantRange, wantBucket string }{
		{Range24h, Range24h, Bucket5m},
		{Range7d, Range7d, Bucket15m},
		{Range30d, Range30d, Bucket1h},
		{" 7D ", Range7d, Bucket15m}, // 大小写/空白归一
	}
	for _, c := range cases {
		got, err := ParseQuery(c.rangeParam, "")
		if err != nil || got.Range != c.wantRange || got.Bucket != c.wantBucket {
			t.Fatalf("range=%q 自动桶不对：%+v %v", c.rangeParam, got, err)
		}
	}
	// 显式 bucket 优先
	got, err := ParseQuery(Range7d, Bucket1m)
	if err != nil || got.Bucket != Bucket1m || got.BucketDuration != time.Minute {
		t.Fatalf("显式 bucket 未生效：%+v %v", got, err)
	}
}

func TestParseQueryInvalid(t *testing.T) {
	for _, c := range []struct{ r, b string }{
		{"1h", ""},
		{"week", ""},
		{Range24h, "2m"},
		{Range24h, "hour"},
		{"", "10m"},
	} {
		if _, err := ParseQuery(c.r, c.b); err == nil {
			t.Fatalf("range=%q bucket=%q 应报错", c.r, c.b)
		}
	}
	// 30d 是最长范围，不允许 90d
	if _, err := ParseQuery("90d", ""); err == nil {
		t.Fatalf("90d 应不合法")
	}
}

// 分桶聚合：平均值 + 最大值 + 采样数；ram/vram 百分比由 已用/总量 算。
func TestAggregateAveragesAndMax(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local) // 10:00，桶按 5m 对齐
	q, err := ParseQuery(Range24h, Bucket5m)
	if err != nil {
		t.Fatal(err)
	}
	samples := []Sample{
		{At: now.Add(-12 * time.Minute), CPUPct: f(10), RAMUsedMB: f(2000), RAMTotalMB: f(8000), VRAMUsedMB: f(1000), VRAMTotalMB: f(4000), GPUUtilPct: f(20)},
		{At: now.Add(-11 * time.Minute), CPUPct: f(30), RAMUsedMB: f(4000), RAMTotalMB: f(8000), VRAMUsedMB: f(3000), VRAMTotalMB: f(4000), GPUUtilPct: f(60)},
		{At: now.Add(-9 * time.Minute), CPUPct: f(50), RAMUsedMB: f(6000), RAMTotalMB: f(8000)}, // 另一个桶（-10m 与 -12m 同桶）
	}
	points := Aggregate(samples, q, now)
	if len(points) != 2 {
		t.Fatalf("应聚合出 2 个桶，got %d：%+v", len(points), points)
	}
	p0 := points[0]
	wantT := now.Add(-12 * time.Minute).Truncate(5 * time.Minute).Format(TimeLayout)
	if p0.T != wantT {
		t.Fatalf("桶起点应为对齐后的 5m：got %s want %s", p0.T, wantT)
	}
	if p0.CPU == nil || *p0.CPU != 20 || p0.CPUMax == nil || *p0.CPUMax != 30 {
		t.Fatalf("CPU 平均/最大不对：%+v", p0)
	}
	if p0.RamPct == nil || *p0.RamPct != 37.5 || p0.RamMax == nil || *p0.RamMax != 50 {
		t.Fatalf("内存百分比不对（期望平均 37.5 / 最大 50）：%+v", p0)
	}
	if p0.RamUsedMB == nil || *p0.RamUsedMB != 3000 {
		t.Fatalf("内存 MB 平均不对：%+v", p0)
	}
	if p0.VramPct == nil || *p0.VramPct != 50 || p0.VramMax == nil || *p0.VramMax != 75 {
		t.Fatalf("显存百分比不对（期望平均 50 / 最大 75）：%+v", p0)
	}
	if p0.GPUUtil == nil || *p0.GPUUtil != 40 || p0.GPUMax == nil || *p0.GPUMax != 60 {
		t.Fatalf("GPU 利用率不对：%+v", p0)
	}
	if p0.Samples != 2 {
		t.Fatalf("samples 应数桶内所有采样行（含探针缺失行）：%d", p0.Samples)
	}

	p1 := points[1]
	if p1.CPU == nil || *p1.CPU != 50 || p1.RamPct == nil || *p1.RamPct != 75 {
		t.Fatalf("第二个桶不对：%+v", p1)
	}
	// 无 GPU 字段的桶：显存/GPU 为 nil，不能伪造成 0
	if p1.VramPct != nil || p1.GPUUtil != nil || p1.VramUsedMB != nil {
		t.Fatalf("无 GPU 数据时应为 nil：%+v", p1)
	}
}

// 空桶跳过 + 范围过滤 + 边界（正好落在 from 上保留、未来时间忽略）。
func TestAggregateRangeAndEmptyBuckets(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)
	q, _ := ParseQuery(Range24h, Bucket5m)
	from := now.Add(-24 * time.Hour)

	samples := []Sample{
		{At: from},                    // 正好在窗口起点：保留（早于才丢）
		{At: from.Add(-time.Second)},  // 出窗口：丢
		{At: now.Add(time.Minute)},    // 未来：丢
		{At: now.Add(-2 * time.Hour)}, // 第二个桶（中间隔很多空桶）
		{At: time.Time{}},             // 零值时间：丢
	}
	points := Aggregate(samples, q, now)
	if len(points) != 2 {
		t.Fatalf("空桶应跳过，只输出有数据的 2 个桶，got %d：%+v", len(points), points)
	}
	if points[0].T != from.Truncate(5*time.Minute).Format(TimeLayout) {
		t.Fatalf("第一个点应是窗口起点所在桶：%+v", points[0])
	}
	if points[1].T != now.Add(-2*time.Hour).Truncate(5*time.Minute).Format(TimeLayout) {
		t.Fatalf("第二个点应是 -2h 所在桶：%+v", points[1])
	}
	// 只有一个采样且该行全空 → samples=1，所有指标 nil（保留「采过样但探针全挂」的语义）
	if points[0].Samples != 1 || points[0].CPU != nil {
		t.Fatalf("全空采样桶语义不对：%+v", points[0])
	}
}

// 空输入 / 非法桶宽：返回非 nil 空切片（JSON 序列化成 []，不是 null）。
func TestAggregateEmptyInput(t *testing.T) {
	now := time.Now()
	q, _ := ParseQuery("", "")
	points := Aggregate(nil, q, now)
	if points == nil || len(points) != 0 {
		t.Fatalf("空输入应返回非 nil 空切片：%v", points)
	}
	// 直接构造零值 Query（桶宽为 0）：防御性返回空
	if got := Aggregate([]Sample{{At: now}}, Query{}, now); len(got) != 0 {
		t.Fatalf("零值 Query 应返回空：%+v", got)
	}
}

// 桶边界：同一毫秒边界上的采样归入该桶；相邻桶不串。
func TestAggregateBucketBoundary(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)
	q, _ := ParseQuery(Range24h, Bucket5m)
	start := now.Add(-10 * time.Minute) // 09:50；5m 桶边界
	samples := []Sample{
		{At: start.Add(-time.Millisecond), CPUPct: f(1)}, // 09:49:59.999 → 09:45 桶
		{At: start, CPUPct: f(2)},                        // 09:50:00 → 09:50 桶
	}
	points := Aggregate(samples, q, now)
	if len(points) != 2 {
		t.Fatalf("边界两侧应分属两个桶：%+v", points)
	}
	if points[0].T != start.Add(-5*time.Minute).Format(TimeLayout) || points[1].T != start.Format(TimeLayout) {
		t.Fatalf("桶对齐不对：%+v", points)
	}
	if *points[0].CPU != 1 || *points[1].CPU != 2 {
		t.Fatalf("边界采样归桶不对：%+v", points)
	}
}

// maxPtr / pctOf 细节：0 总量不除零、百分比夹 0–100。
func TestPctHelpers(t *testing.T) {
	if pct := pctOf(f(1), f(0)); pct != nil {
		t.Fatalf("总量 0 应返回 nil：%v", *pct)
	}
	if pct := pctOf(nil, f(10)); pct != nil {
		t.Fatalf("已用为 nil 应返回 nil：%v", *pct)
	}
	if pct := pctOf(f(20), f(10)); pct == nil || *pct != 100 {
		t.Fatalf("超总量应夹到 100：%v", pct)
	}
	if got := maxPtr(f(5), 3); *got != 5 {
		t.Fatalf("max 应保留较大者：%v", *got)
	}
	if got := maxPtr(nil, 3); got == nil || *got != 3 {
		t.Fatalf("nil max 应取新值：%v", got)
	}
	if got := avgOrNil(0, 0); got != nil {
		t.Fatalf("样本数 0 应返回 nil：%v", got)
	}
}
