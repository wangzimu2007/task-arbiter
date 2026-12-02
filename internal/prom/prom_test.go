package prom

import (
	"bytes"
	"math"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// sampleLineRe 是 Prometheus 文本格式的「样本行」近似校验：
// 指标名{标签} 值 —— 用于断言每一行都能被解析器接受（注释行单独校验）。
var sampleLineRe = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*(\{([a-zA-Z_][a-zA-Z0-9_]*="([^"\\]|\\.)*",?)*\})? -?([0-9]+(\.[0-9]+)?([eE][+-]?[0-9]+)?|\+Inf|-Inf|NaN)$`)

// TestCounterRendering：计数器名称/HELP/TYPE/标签/数值格式。
func TestCounterRendering(t *testing.T) {
	r := NewRegistry()
	r.Inc("arbiter_test_total", "测试计数。", Labels("status", "ok"))
	r.Add("arbiter_test_total", "测试计数。", Labels("status", "ok"), 4)
	r.Inc("arbiter_test_total", "测试计数。", Labels("status", "failed"))

	var buf bytes.Buffer
	if err := Serve(&buf, r.Snapshot()); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		"# HELP arbiter_test_total 测试计数。",
		"# TYPE arbiter_test_total counter",
		`arbiter_test_total{status="ok"} 5`,
		`arbiter_test_total{status="failed"} 1`,
	} {
		if !strings.Contains(out, want+"\n") {
			t.Fatalf("输出缺 %q：\n%s", want, out)
		}
	}
	assertParseable(t, out)
}

// TestHistogramRendering：桶累计、+Inf、sum/count，且桶边界排序稳定。
func TestHistogramRendering(t *testing.T) {
	r := NewRegistry()
	labels := Labels("method", "GET", "path", "/api/state")
	r.Observe("arbiter_test_duration_seconds", "测试时延。", labels, 0.004)
	r.Observe("arbiter_test_duration_seconds", "测试时延。", labels, 0.03)

	var buf bytes.Buffer
	if err := Serve(&buf, r.Snapshot()); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		"# TYPE arbiter_test_duration_seconds histogram",
		`arbiter_test_duration_seconds_bucket{method="GET",path="/api/state",le="0.001"} 0`,
		`arbiter_test_duration_seconds_bucket{method="GET",path="/api/state",le="0.005"} 1`,
		`arbiter_test_duration_seconds_bucket{method="GET",path="/api/state",le="0.05"} 2`,
		`arbiter_test_duration_seconds_bucket{method="GET",path="/api/state",le="+Inf"} 2`,
		`arbiter_test_duration_seconds_sum{method="GET",path="/api/state"} 0.034`,
		`arbiter_test_duration_seconds_count{method="GET",path="/api/state"} 2`,
	} {
		if !strings.Contains(out, want+"\n") {
			t.Fatalf("输出缺 %q：\n%s", want, out)
		}
	}
	assertParseable(t, out)
}

// TestLabelEscaping：标签值里的引号/反斜杠/换行必须转义，否则 exposition 非法。
func TestLabelEscaping(t *testing.T) {
	r := NewRegistry()
	r.Inc("arbiter_test_total", "测试。", Labels("reason", "a\"b\\c\nd"))
	var buf bytes.Buffer
	if err := Serve(&buf, r.Snapshot()); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	want := `arbiter_test_total{reason="a\"b\\c\nd"} 1`
	if !strings.Contains(buf.String(), want) {
		t.Fatalf("转义不对：\n%s", buf.String())
	}
	assertParseable(t, buf.String())
}

// TestGaugeAndCounterHelpers：抓取时现算的指标也走同一渲染（含多标签 family）。
func TestGaugeAndCounterHelpers(t *testing.T) {
	metrics := []Metric{
		Gauge("arbiter_uptime_seconds", "运行秒数。", 12.5),
		GaugeFamily("arbiter_tasks", "任务数。", []Sample{
			{Labels: LabelSet("status", "pending"), Value: 2},
			{Labels: LabelSet("status", "done"), Value: 7},
		}),
		Counter("arbiter_notify_sent_total", "通知数。", 3),
	}
	var buf bytes.Buffer
	if err := Serve(&buf, metrics); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		"arbiter_uptime_seconds 12.5",
		`arbiter_tasks{status="pending"} 2`,
		`arbiter_tasks{status="done"} 7`,
		"# TYPE arbiter_notify_sent_total counter",
		"arbiter_notify_sent_total 3",
	} {
		if !strings.Contains(out, want+"\n") {
			t.Fatalf("输出缺 %q：\n%s", want, out)
		}
	}
	assertParseable(t, out)
}

// TestSortStable：指标按名字排序输出，同一次快照两次渲染字节一致。
func TestSortStable(t *testing.T) {
	r := NewRegistry()
	for _, name := range []string{"arbiter_b_total", "arbiter_a_total", "arbiter_c_total"} {
		r.Inc(name, "测试。", nil)
	}
	first, _ := renderString(r)
	second, _ := renderString(r)
	if first != second {
		t.Fatalf("渲染不稳定：\n%s\n---\n%s", first, second)
	}
	if !(strings.Index(first, "arbiter_a_total") < strings.Index(first, "arbiter_b_total") &&
		strings.Index(first, "arbiter_b_total") < strings.Index(first, "arbiter_c_total")) {
		t.Fatalf("指标名未排序：\n%s", first)
	}
}

// TestInvalidMetricName：非法指标名必须报错而不是输出坏文本。
func TestInvalidMetricName(t *testing.T) {
	var buf bytes.Buffer
	if err := Serve(&buf, []Metric{Gauge("9bad", "x", 1)}); err == nil {
		t.Fatal("非法指标名应报错")
	}
	if err := Serve(&buf, []Metric{Gauge("bad-name", "x", 1)}); err == nil {
		t.Fatal("带连字符的指标名应报错")
	}
}

// TestObserveNegativeClampsToZero：负值/NaN 按 0 计（exposition 不允许负的直方图观测）。
func TestObserveNegativeClampsToZero(t *testing.T) {
	r := NewRegistry()
	r.Observe("arbiter_test_duration_seconds", "测试。", nil, -1)
	r.Observe("arbiter_test_duration_seconds", "测试。", nil, math.NaN())
	out, _ := renderString(r)
	if !strings.Contains(out, "arbiter_test_duration_seconds_count 2") {
		t.Fatalf("两次观测都应计数：\n%s", out)
	}
	if strings.Contains(out, "-1") || strings.Contains(out, "NaN") {
		t.Fatalf("负值/NaN 不应出现在输出里：\n%s", out)
	}
}

// TestLabelsHelper：奇数组参数不 panic，成对组装。
func TestLabelsHelper(t *testing.T) {
	got := Labels("a", "1", "b", "2", "orphan")
	if len(got) != 2 || got[0].Name != "a" || got[1].Value != "2" {
		t.Fatalf("Labels 组装不对：%+v", got)
	}
}

// renderString 把注册表渲染成字符串（测试辅助）。
func renderString(r *Registry) (string, error) {
	var buf bytes.Buffer
	err := Serve(&buf, r.Snapshot())
	return buf.String(), err
}

// assertParseable 逐行校验：注释行必须前缀 # HELP/# TYPE，样本行要匹配格式。
func assertParseable(t *testing.T, out string) {
	t.Helper()
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "# ") {
			if !strings.HasPrefix(line, "# HELP ") && !strings.HasPrefix(line, "# TYPE ") {
				t.Fatalf("非法注释行：%q", line)
			}
			continue
		}
		if !sampleLineRe.MatchString(line) {
			t.Fatalf("不是合法样本行：%q", line)
		}
	}
}

// TestSnapshotIsCopy：快照与注册表隔离（改快照不影响注册表）。
func TestSnapshotIsCopy(t *testing.T) {
	r := NewRegistry()
	r.Inc("arbiter_test_total", "测试。", nil)
	snap := r.Snapshot()
	snap[0].Samples[0].Value = 999
	r.Inc("arbiter_test_total", "测试。", nil)
	snap2 := r.Snapshot()
	var values []float64
	for _, m := range snap2 {
		for _, s := range m.Samples {
			values = append(values, s.Value)
		}
	}
	sort.Float64s(values)
	if len(values) != 1 || values[0] != 2 {
		t.Fatalf("快照不应污染注册表：%v", values)
	}
}
