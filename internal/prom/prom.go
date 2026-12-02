// Package prom 是最小实现的 Prometheus 文本格式 exposition（T70），只用标准库。
//
// 为什么自己写而不引第三方依赖：本项目只有 6 个直接依赖（见 go.mod），
// client_golang 会带来一长串传递依赖与版本维护成本；这里需要的只是
// 「计数器 + 直方图 + 抓取时快照」这几件简单事，标准库足够。
//
// 输出遵循 Prometheus text format 0.0.4：
//
//	# HELP <name> <help>
//	# TYPE <name> counter|gauge|histogram
//	<name>{k="v",…} <value>
//	<name>_bucket{le="0.005",…} <cumulative>
//	<name>_sum <sum>
//	<name>_count <count>
//
// 约定（与 docs/OBSERVABILITY.md 的指标表一致）：
//   - 指标名一律 arbiter_ 前缀、snake_case、计数器以 _total 结尾、时长以 _seconds 结尾；
//   - 标签只放低基数维度（method/path 模板/status/result/reason/probe），
//     禁止把任务 id、request id、绝对路径、token 放进标签（会造成高基数/泄漏）；
//   - 渲染前按指标名排序，输出稳定（测试可以逐行断言，diff 不会抖动）。
package prom

import (
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// DefaultDurationBuckets 是 HTTP 请求时延直方图的默认桶（秒）。
//
// 从 1ms 到 10s：本服务绝大多数请求是毫秒级，超过 10s 的基本就是卡死，
// 没必要再细分（桶太多只增加抓取体积）。
var DefaultDurationBuckets = []float64{
	0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10,
}

// Label 是一个指标标签。
type Label struct {
	Name  string
	Value string
}

// LabelSet 是标签组合的构造辅助。
func LabelSet(name, value string) []Label { return []Label{{Name: name, Value: value}} }

// Labels 按 name/value 交替构造标签：Labels("method", "GET", "status", "200")。
//
// 奇数个参数时最后一个空 value 丢弃（防御性：调用方拼错不该 panic）。
func Labels(kv ...string) []Label {
	out := make([]Label, 0, len(kv)/2)
	for i := 0; i+1 < len(kv); i += 2 {
		out = append(out, Label{Name: kv[i], Value: kv[i+1]})
	}
	return out
}

// Histogram 是直方图的只读快照。
type Histogram struct {
	Buckets    []float64 // 上界（升序，不含 +Inf）
	Cumulative []uint64  // 每个桶的累计计数（len == len(Buckets)）
	Sum        float64
	Count      uint64
}

// Sample 是一条样本：普通指标用 Value，直方图用 Histogram。
type Sample struct {
	Labels    []Label
	Value     float64
	Histogram *Histogram
}

// Metric 是一个指标族（同 name/help/type，多个标签组合）。
type Metric struct {
	Name    string
	Help    string
	Type    string // "counter" / "gauge" / "histogram"
	Samples []Sample
}

// Registry 是进程内指标注册表（并发安全）。
//
// 只支持本项目需要的两类累积指标：计数器（只增）与直方图；瞬时值（租约数、
// goroutine 数等 gauge）在抓取时现算，不进 Registry。
type Registry struct {
	mu      sync.Mutex
	counter map[string]*counterFamily
	histo   map[string]*histogramFamily
}

type counterFamily struct {
	help    string
	samples map[string]*counterSample // key = label values 编码
}

type counterSample struct {
	labels []Label
	value  float64
}

type histogramFamily struct {
	help    string
	buckets []float64
	samples map[string]*histogramSample
}

type histogramSample struct {
	labels []Label
	counts []uint64 // 每个桶的计数（非累计）
	sum    float64
	count  uint64
}

// NewRegistry 创建空注册表。
func NewRegistry() *Registry {
	return &Registry{
		counter: map[string]*counterFamily{},
		histo:   map[string]*histogramFamily{},
	}
}

// Inc 计数器 +1（labels 可为 nil）。
func (r *Registry) Inc(name, help string, labels []Label) {
	r.Add(name, help, labels, 1)
}

// Add 计数器加 delta（delta 应为正；负数只用于测试断言前清零之类的场景）。
func (r *Registry) Add(name, help string, labels []Label, delta float64) {
	if r == nil {
		return
	}
	key := labelKey(labels)
	r.mu.Lock()
	defer r.mu.Unlock()
	fam := r.counter[name]
	if fam == nil {
		fam = &counterFamily{help: help, samples: map[string]*counterSample{}}
		r.counter[name] = fam
	}
	s := fam.samples[key]
	if s == nil {
		s = &counterSample{labels: cloneLabels(labels)}
		fam.samples[key] = s
	}
	s.value += delta
}

// Observe 直方图观测一个值（秒），使用默认桶。
//
// 同一指标名第一次出现时锁定桶边界；之后即使调用方传不同桶也沿用第一份
// （桶边界变化会让 Prometheus 的 delta 计算错乱，必须保持稳定）。
func (r *Registry) Observe(name, help string, labels []Label, v float64) {
	if r == nil {
		return
	}
	r.ObserveWithBuckets(name, help, labels, v, DefaultDurationBuckets)
}

// ObserveWithBuckets 用指定桶观测（桶只在首次创建该指标时生效）。
func (r *Registry) ObserveWithBuckets(name, help string, labels []Label, v float64, buckets []float64) {
	if r == nil {
		return
	}
	if len(buckets) == 0 {
		buckets = DefaultDurationBuckets
	}
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		v = 0 // 负值/NaN 对直方图无意义：按 0 计，保证 exposition 合法
	}
	key := labelKey(labels)
	r.mu.Lock()
	defer r.mu.Unlock()
	fam := r.histo[name]
	if fam == nil {
		bs := append([]float64(nil), buckets...)
		sort.Float64s(bs)
		fam = &histogramFamily{help: help, buckets: bs, samples: map[string]*histogramSample{}}
		r.histo[name] = fam
	}
	s := fam.samples[key]
	if s == nil {
		s = &histogramSample{labels: cloneLabels(labels), counts: make([]uint64, len(fam.buckets))}
		fam.samples[key] = s
	}
	// 只增「第一个 v ≤ 上界」的桶：counts 是非累计计数，累计值在 Snapshot 里算。
	// 超过最大桶的值只计入 +Inf（不写 counts），这是 Prometheus 直方图的约定。
	idx := sort.SearchFloat64s(fam.buckets, v)
	if idx < len(fam.buckets) {
		s.counts[idx]++
	}
	s.sum += v
	s.count++
}

// Snapshot 返回当前指标快照（深拷贝，调用方随便持有/排序）。
//
// 返回顺序：按指标名升序；同一指标内按标签值编码升序（稳定、可测试）。
func (r *Registry) Snapshot() []Metric {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	out := make([]Metric, 0, len(r.counter)+len(r.histo))
	for name, fam := range r.counter {
		m := Metric{Name: name, Help: fam.help, Type: "counter"}
		keys := sortedKeys(fam.samples)
		for _, k := range keys {
			s := fam.samples[k]
			m.Samples = append(m.Samples, Sample{Labels: cloneLabels(s.labels), Value: s.value})
		}
		out = append(out, m)
	}
	for name, fam := range r.histo {
		m := Metric{Name: name, Help: fam.help, Type: "histogram"}
		keys := sortedKeys(fam.samples)
		for _, k := range keys {
			s := fam.samples[k]
			cum := make([]uint64, len(s.counts))
			var running uint64
			for i, c := range s.counts {
				running += c
				cum[i] = running
			}
			m.Samples = append(m.Samples, Sample{
				Labels: cloneLabels(s.labels),
				Histogram: &Histogram{
					Buckets:    append([]float64(nil), fam.buckets...),
					Cumulative: cum,
					Sum:        s.sum,
					Count:      s.count,
				},
			})
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Drop 删除一个指标（仅测试用：让同一进程内多次用例互不污染）。
func (r *Registry) Drop(name string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.counter, name)
	delete(r.histo, name)
}

// Gauge 构造一个 gauge 指标（单样本；labels 可为 nil）。
func Gauge(name, help string, value float64, labels ...Label) Metric {
	return Metric{Name: name, Help: help, Type: "gauge", Samples: []Sample{{Labels: labels, Value: value}}}
}

// GaugeFamily 构造一个多标签组合的 gauge 指标族。
func GaugeFamily(name, help string, samples []Sample) Metric {
	return Metric{Name: name, Help: help, Type: "gauge", Samples: samples}
}

// Counter 构造一个「抓取时现算」的 counter 指标（用于从既有 stats 快照导出的累计值）。
func Counter(name, help string, value float64, labels ...Label) Metric {
	return Metric{Name: name, Help: help, Type: "counter", Samples: []Sample{{Labels: labels, Value: value}}}
}

// Serve 把指标族渲染成 Prometheus 文本格式写入 w。
//
// 会按指标名排序后再输出；同一 name 出现多次（例如 Registry 快照 + 抓取时
// 现算的 gauge 恰好同名）时合并 HELP/TYPE，只写一次——重复 HELP 是非法文本。
func Serve(w io.Writer, metrics []Metric) error {
	if len(metrics) == 0 {
		_, err := io.WriteString(w, "")
		return err
	}
	sorted := append([]Metric(nil), metrics...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Name != sorted[j].Name {
			return sorted[i].Name < sorted[j].Name
		}
		return metricTypeRank(sorted[i].Type) < metricTypeRank(sorted[j].Type)
	})

	var b strings.Builder
	lastName := ""
	for _, m := range sorted {
		if m.Name == "" {
			continue
		}
		if m.Name != lastName {
			if err := validateMetricName(m.Name); err != nil {
				return err
			}
			fmt.Fprintf(&b, "# HELP %s %s\n", m.Name, escapeHelp(m.Help))
			t := m.Type
			if t == "" {
				t = "gauge"
			}
			fmt.Fprintf(&b, "# TYPE %s %s\n", m.Name, t)
			lastName = m.Name
		}
		for _, s := range m.Samples {
			if err := appendSample(&b, m, s); err != nil {
				return err
			}
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// appendSample 渲染一条样本（普通指标一行；直方图展开成 _bucket/_sum/_count）。
func appendSample(b *strings.Builder, m Metric, s Sample) error {
	if m.Type == "histogram" {
		if s.Histogram == nil {
			return fmt.Errorf("prom: 指标 %s 的直方图样本为空", m.Name)
		}
		h := s.Histogram
		for i, ub := range h.Buckets {
			b.WriteString(m.Name)
			b.WriteString("_bucket")
			writeLabels(b, append(cloneLabels(s.Labels), Label{Name: "le", Value: formatFloat(ub)}))
			b.WriteByte(' ')
			b.WriteString(strconv.FormatUint(h.Cumulative[i], 10))
			b.WriteByte('\n')
		}
		b.WriteString(m.Name)
		b.WriteString("_bucket")
		writeLabels(b, append(cloneLabels(s.Labels), Label{Name: "le", Value: "+Inf"}))
		b.WriteByte(' ')
		b.WriteString(strconv.FormatUint(h.Count, 10))
		b.WriteByte('\n')

		b.WriteString(m.Name)
		b.WriteString("_sum")
		writeLabels(b, s.Labels)
		b.WriteByte(' ')
		b.WriteString(formatFloat(h.Sum))
		b.WriteByte('\n')

		b.WriteString(m.Name)
		b.WriteString("_count")
		writeLabels(b, s.Labels)
		b.WriteByte(' ')
		b.WriteString(strconv.FormatUint(h.Count, 10))
		b.WriteByte('\n')
		return nil
	}

	b.WriteString(m.Name)
	writeLabels(b, s.Labels)
	b.WriteByte(' ')
	b.WriteString(formatFloat(s.Value))
	b.WriteByte('\n')
	return nil
}

// writeLabels 写 {k="v",…}（没有标签时什么都不写）。
func writeLabels(b *strings.Builder, labels []Label) {
	if len(labels) == 0 {
		return
	}
	b.WriteByte('{')
	for i, l := range labels {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(l.Name)
		b.WriteString(`="`)
		b.WriteString(escapeLabelValue(l.Value))
		b.WriteByte('"')
	}
	b.WriteByte('}')
}

// escapeLabelValue 转义标签值：\ → \\、" → \"、换行 → \n（Prometheus 文本格式规定）。
func escapeLabelValue(v string) string {
	if !strings.ContainsAny(v, "\\\"\n") {
		return v
	}
	var b strings.Builder
	b.Grow(len(v) + 8)
	for _, r := range v {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// escapeHelp 转义 HELP 文本：\ → \\、换行 → \n（HELP 不允许裸换行）。
func escapeHelp(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	return s
}

// formatFloat 把浮点格式化成 Prometheus 接受的数字：整数值不带 .0，其余用最短表示。
func formatFloat(v float64) string {
	if math.IsNaN(v) {
		return "NaN"
	}
	if math.IsInf(v, 1) {
		return "+Inf"
	}
	if math.IsInf(v, -1) {
		return "-Inf"
	}
	if v == math.Trunc(v) && math.Abs(v) < 1e15 {
		return strconv.FormatInt(int64(v), 10)
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

// labelKey 把标签组合编码成 map key（label 顺序不同但内容相同的组合视为同一序列）。
func labelKey(labels []Label) string {
	if len(labels) == 0 {
		return ""
	}
	sorted := cloneLabels(labels)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	var b strings.Builder
	for _, l := range sorted {
		b.WriteString(l.Name)
		b.WriteByte(0x1f)
		b.WriteString(l.Value)
		b.WriteByte(0x1e)
	}
	return b.String()
}

// cloneLabels 返回标签切片的副本（避免调用方复用的切片被注册表持有）。
func cloneLabels(labels []Label) []Label {
	if len(labels) == 0 {
		return nil
	}
	return append([]Label(nil), labels...)
}

// sortedKeys 返回 map 的 key 升序切片。
func sortedKeys[T any](m map[string]T) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// metricTypeRank 让同名指标的 type 排序稳定（正常情况不会同名）。
func metricTypeRank(t string) int {
	switch t {
	case "counter":
		return 0
	case "gauge":
		return 1
	case "histogram":
		return 2
	}
	return 3
}

// validateMetricName 校验指标名（Prometheus 规则：字母/数字/下划线/冒号，首字符非数字）。
func validateMetricName(name string) error {
	for i, r := range name {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == ':'
		if !ok || (i == 0 && r >= '0' && r <= '9') {
			return fmt.Errorf("prom: 非法指标名 %q", name)
		}
	}
	return nil
}
