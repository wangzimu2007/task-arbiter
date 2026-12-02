// query.go：GET /api/metrics/history 的参数解析与分桶聚合（纯函数，单测直接喂数据）。
package metrics

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	// Range24h / Range7d / Range30d 是合法的时间范围。
	Range24h = "24h"
	Range7d  = "7d"
	Range30d = "30d"

	// Bucket1m / Bucket5m / Bucket15m / Bucket1h 是合法的分桶粒度。
	Bucket1m  = "1m"
	Bucket5m  = "5m"
	Bucket15m = "15m"
	Bucket1h  = "1h"
)

var rangeDurations = map[string]time.Duration{
	Range24h: 24 * time.Hour,
	Range7d:  7 * 24 * time.Hour,
	Range30d: 30 * 24 * time.Hour,
}

// defaultBuckets 是「不给 bucket 时按 range 自动选择」的映射（API 文档里写死这一张表）。
var defaultBuckets = map[string]string{
	Range24h: Bucket5m,
	Range7d:  Bucket15m,
	Range30d: Bucket1h,
}

var bucketDurations = map[string]time.Duration{
	Bucket1m:  time.Minute,
	Bucket5m:  5 * time.Minute,
	Bucket15m: 15 * time.Minute,
	Bucket1h:  time.Hour,
}

// Query 是解析后的查询参数。
type Query struct {
	Range          string        // 归一后的 range（24h / 7d / 30d）
	Bucket         string        // 归一后的 bucket（1m / 5m / 15m / 1h）
	Duration       time.Duration // 时间范围
	BucketDuration time.Duration // 每个桶的宽度
}

// ParseQuery 解析并校验 range / bucket 参数（空串用默认值）。
//
// 默认：range=24h；bucket 按 range 自动（24h→5m、7d→15m、30d→1h）。
// 非法值返回 error，调用方转 400 invalid_param。
func ParseQuery(rangeParam, bucketParam string) (Query, error) {
	r := strings.ToLower(strings.TrimSpace(rangeParam))
	if r == "" {
		r = Range24h
	}
	dur, ok := rangeDurations[r]
	if !ok {
		return Query{}, fmt.Errorf("range 只支持 24h / 7d / 30d，收到 %q", rangeParam)
	}
	b := strings.ToLower(strings.TrimSpace(bucketParam))
	if b == "" {
		b = defaultBuckets[r]
	}
	bd, ok := bucketDurations[b]
	if !ok {
		return Query{}, fmt.Errorf("bucket 只支持 1m / 5m / 15m / 1h，收到 %q", bucketParam)
	}
	return Query{Range: r, Bucket: b, Duration: dur, BucketDuration: bd}, nil
}

// Point 是一个桶的聚合点（API 的 points[] 元素）。
//
// 指针字段为空 = 该桶内没有对应的有效采样（探针全挂 / 无 GPU），
// JSON 里输出 null，前端据此断线而不是画成 0。
type Point struct {
	T          string   `json:"t"`          // 桶起点，RFC3339
	CPU        *float64 `json:"cpu"`        // CPU 使用率平均值 %
	CPUMax     *float64 `json:"cpuMax"`     // CPU 使用率最大值 %
	RamPct     *float64 `json:"ramPct"`     // 内存使用率平均值 %
	RamMax     *float64 `json:"ramMax"`     // 内存使用率最大值 %
	RamUsedMB  *float64 `json:"ramUsedMB"`  // 内存已用平均值 MB
	VramPct    *float64 `json:"vramPct"`    // 显存使用率平均值 %
	VramMax    *float64 `json:"vramMax"`    // 显存使用率最大值 %
	VramUsedMB *float64 `json:"vramUsedMB"` // 显存已用平均值 MB
	GPUUtil    *float64 `json:"gpuUtil"`    // GPU 利用率平均值 %
	GPUMax     *float64 `json:"gpuMax"`     // GPU 利用率最大值 %
	Samples    int      `json:"samples"`    // 该桶内的采样行数（含探针全挂的行）

	// T90 扩展字段。
	DiskReadKBps  *float64      `json:"diskReadKBps,omitempty"`
	DiskWriteKBps *float64      `json:"diskWriteKBps,omitempty"`
	NetRxKBps     *float64      `json:"netRxKBps,omitempty"`
	NetTxKBps     *float64      `json:"netTxKBps,omitempty"`
	CommitUsedMB  *float64      `json:"commitUsedMB,omitempty"`
	CommitLimitMB *float64      `json:"commitLimitMB,omitempty"`
	PagefilePct   *float64      `json:"pagefilePct,omitempty"`
	GPUs          []GPUPoint    `json:"gpus,omitempty"`
	Volumes       []VolumePoint `json:"volumes,omitempty"`
}

// GPUPoint 是单张 GPU 在桶内的平均值（按采样里的卡序稳定排列）。
type GPUPoint struct {
	Name        string   `json:"name"`
	UtilPct     *float64 `json:"utilPct"`
	VramUsedMB  *float64 `json:"vramUsedMB"`
	VramTotalMB *float64 `json:"vramTotalMB"`
	VramPct     *float64 `json:"vramPct"`
	TempC       *float64 `json:"tempC"`
	PowerW      *float64 `json:"powerW"`
	ClockMHz    *float64 `json:"clockMHz"`
}

// VolumePoint 是单个磁盘卷在桶内的平均值。
type VolumePoint struct {
	Name    string   `json:"name"`
	FreeGB  *float64 `json:"freeGB"`
	TotalGB *float64 `json:"totalGB"`
	FreePct *float64 `json:"freePct"`
}

// Aggregate 把采样行按时间桶聚合成点序列（按时间升序，跳过空桶）。
//
// 只有落在 [now-Duration, now] 内的采样参与聚合；未来时间戳（时钟回拨/误写）
// 一律忽略。空桶不输出 —— 前端把相邻点按真实时间连线，断档自然断开。
func Aggregate(samples []Sample, q Query, now time.Time) []Point {
	points := make([]Point, 0, 64)
	if q.Duration <= 0 || q.BucketDuration <= 0 {
		return points
	}
	from := now.Add(-q.Duration)

	byStart := make(map[int64]*bucketAcc)
	for _, s := range samples {
		if s.At.IsZero() || s.At.Before(from) || s.At.After(now) {
			continue
		}
		start := s.At.Truncate(q.BucketDuration).Unix()
		acc := byStart[start]
		if acc == nil {
			acc = &bucketAcc{}
			byStart[start] = acc
		}
		acc.add(s)
	}

	starts := make([]int64, 0, len(byStart))
	for st := range byStart {
		starts = append(starts, st)
	}
	sort.Slice(starts, func(i, j int) bool { return starts[i] < starts[j] })

	loc := now.Location()
	for _, st := range starts {
		acc := byStart[st]
		pt := Point{
			T:             time.Unix(st, 0).In(loc).Format(TimeLayout),
			CPU:           avgOrNil(acc.cpuSum, acc.cpuN),
			CPUMax:        acc.cpuMax,
			RamPct:        avgOrNil(acc.ramSum, acc.ramN),
			RamMax:        acc.ramMax,
			RamUsedMB:     avgOrNil(acc.ramUsedSum, acc.ramUsedN),
			VramPct:       avgOrNil(acc.vramSum, acc.vramN),
			VramMax:       acc.vramMax,
			VramUsedMB:    avgOrNil(acc.vramUsedSum, acc.vramUsedN),
			GPUUtil:       avgOrNil(acc.gpuSum, acc.gpuN),
			GPUMax:        acc.gpuMax,
			Samples:       acc.n,
			DiskReadKBps:  avgOrNil(acc.diskReadSum, acc.diskReadN),
			DiskWriteKBps: avgOrNil(acc.diskWriteSum, acc.diskWriteN),
			NetRxKBps:     avgOrNil(acc.netRxSum, acc.netRxN),
			NetTxKBps:     avgOrNil(acc.netTxSum, acc.netTxN),
			CommitUsedMB:  avgOrNil(acc.commitUsedSum, acc.commitUsedN),
			CommitLimitMB: avgOrNil(acc.commitLimitSum, acc.commitLimitN),
			PagefilePct:   avgOrNil(acc.pagefileSum, acc.pagefileN),
			GPUs:          acc.finishGPUs(),
			Volumes:       acc.finishVolumes(),
		}
		points = append(points, pt)
	}
	return points
}

// bucketAcc 是单个桶的累加器（平均 + 最大）。
type bucketAcc struct {
	n int

	cpuSum float64
	cpuN   int
	cpuMax *float64

	ramSum float64
	ramN   int
	ramMax *float64

	ramUsedSum float64
	ramUsedN   int

	vramSum float64
	vramN   int
	vramMax *float64

	vramUsedSum float64
	vramUsedN   int

	gpuSum float64
	gpuN   int
	gpuMax *float64

	diskReadSum    float64
	diskReadN      int
	diskWriteSum   float64
	diskWriteN     int
	netRxSum       float64
	netRxN         int
	netTxSum       float64
	netTxN         int
	commitUsedSum  float64
	commitUsedN    int
	commitLimitSum float64
	commitLimitN   int
	pagefileSum    float64
	pagefileN      int

	gpuAccs []*gpuAcc
	volAccs []*volAcc
}

type gpuAcc struct {
	name                               string
	utilSum, vramUsedSum, vramTotalSum float64
	utilN, vramUsedN, vramTotalN       int
	tempSum, powerSum, clockSum        float64
	tempN, powerN, clockN              int
}

type volAcc struct {
	name              string
	freeSum, totalSum float64
	freeN, totalN     int
}

func (b *bucketAcc) add(s Sample) {
	b.n++
	if s.CPUPct != nil {
		b.cpuSum += *s.CPUPct
		b.cpuN++
		b.cpuMax = maxPtr(b.cpuMax, *s.CPUPct)
	}
	if s.RAMUsedMB != nil {
		b.ramUsedSum += *s.RAMUsedMB
		b.ramUsedN++
	}
	// 内存使用率由 已用/总量 算，比探针的 loadPct 更自洽（历史行只有 MB 两个字段）。
	if pct := pctOf(s.RAMUsedMB, s.RAMTotalMB); pct != nil {
		b.ramSum += *pct
		b.ramN++
		b.ramMax = maxPtr(b.ramMax, *pct)
	}
	if s.VRAMUsedMB != nil {
		b.vramUsedSum += *s.VRAMUsedMB
		b.vramUsedN++
	}
	if pct := pctOf(s.VRAMUsedMB, s.VRAMTotalMB); pct != nil {
		b.vramSum += *pct
		b.vramN++
		b.vramMax = maxPtr(b.vramMax, *pct)
	}
	if s.GPUUtilPct != nil {
		b.gpuSum += *s.GPUUtilPct
		b.gpuN++
		b.gpuMax = maxPtr(b.gpuMax, *s.GPUUtilPct)
	}
	add := func(v *float64, sum *float64, n *int) {
		if v != nil {
			*sum += *v
			*n++
		}
	}
	add(s.DiskReadKBps, &b.diskReadSum, &b.diskReadN)
	add(s.DiskWriteKBps, &b.diskWriteSum, &b.diskWriteN)
	add(s.NetRxKBps, &b.netRxSum, &b.netRxN)
	add(s.NetTxKBps, &b.netTxSum, &b.netTxN)
	add(s.CommitUsedMB, &b.commitUsedSum, &b.commitUsedN)
	add(s.CommitLimitMB, &b.commitLimitSum, &b.commitLimitN)
	add(s.PagefilePct, &b.pagefileSum, &b.pagefileN)

	for i, g := range s.GPUs {
		for len(b.gpuAccs) <= i {
			b.gpuAccs = append(b.gpuAccs, &gpuAcc{})
		}
		ga := b.gpuAccs[i]
		if ga.name == "" {
			ga.name = g.Name
		}
		add(g.UtilPct, &ga.utilSum, &ga.utilN)
		add(g.VRAMUsedMB, &ga.vramUsedSum, &ga.vramUsedN)
		add(g.VRAMTotalMB, &ga.vramTotalSum, &ga.vramTotalN)
		add(g.TempC, &ga.tempSum, &ga.tempN)
		add(g.PowerW, &ga.powerSum, &ga.powerN)
		add(g.ClockMHz, &ga.clockSum, &ga.clockN)
	}
	for i, v := range s.Volumes {
		for len(b.volAccs) <= i {
			b.volAccs = append(b.volAccs, &volAcc{})
		}
		va := b.volAccs[i]
		if va.name == "" {
			va.name = v.Name
		}
		add(v.FreeGB, &va.freeSum, &va.freeN)
		add(v.TotalGB, &va.totalSum, &va.totalN)
	}
}

func (b *bucketAcc) finishGPUs() []GPUPoint {
	if len(b.gpuAccs) == 0 {
		return nil
	}
	out := make([]GPUPoint, 0, len(b.gpuAccs))
	for _, ga := range b.gpuAccs {
		if ga.name == "" {
			continue
		}
		used := avgOrNil(ga.vramUsedSum, ga.vramUsedN)
		total := avgOrNil(ga.vramTotalSum, ga.vramTotalN)
		out = append(out, GPUPoint{
			Name:        ga.name,
			UtilPct:     avgOrNil(ga.utilSum, ga.utilN),
			VramUsedMB:  used,
			VramTotalMB: total,
			VramPct:     pctOf(used, total),
			TempC:       avgOrNil(ga.tempSum, ga.tempN),
			PowerW:      avgOrNil(ga.powerSum, ga.powerN),
			ClockMHz:    avgOrNil(ga.clockSum, ga.clockN),
		})
	}
	return out
}

func (b *bucketAcc) finishVolumes() []VolumePoint {
	if len(b.volAccs) == 0 {
		return nil
	}
	out := make([]VolumePoint, 0, len(b.volAccs))
	for _, va := range b.volAccs {
		if va.name == "" {
			continue
		}
		free := avgOrNil(va.freeSum, va.freeN)
		total := avgOrNil(va.totalSum, va.totalN)
		out = append(out, VolumePoint{
			Name:    va.name,
			FreeGB:  free,
			TotalGB: total,
			FreePct: pctOf(free, total),
		})
	}
	return out
}

// pctOf 用 已用/总量 算百分比（保留 1 位小数，夹在 0–100）。
func pctOf(used, total *float64) *float64 {
	if used == nil || total == nil || *total <= 0 {
		return nil
	}
	return floatPtr(round1(clampPct(*used / *total * 100)))
}

// maxPtr 返回两个可空值里的较大者（都为 nil 时 nil）。
func maxPtr(cur *float64, v float64) *float64 {
	if cur != nil && *cur >= v {
		return cur
	}
	return floatPtr(round1(v))
}

// avgOrNil 返回 sum/n（n=0 → nil），保留 1 位小数。
func avgOrNil(sum float64, n int) *float64 {
	if n <= 0 {
		return nil
	}
	return floatPtr(round1(sum / float64(n)))
}
