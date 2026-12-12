package metrics

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

type fakeProbes struct{ r core.ProbeResult }

func (f fakeProbes) Snapshot() core.ProbeResult { return f.r }

func f(v float64) *float64 { return &v }

func at(hour int) time.Time {
	return time.Date(2026, 12, 2, hour, 0, 0, 0, time.Local)
}

func readRaw(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读 CSV 失败：%v", err)
	}
	return string(b)
}

func lines(raw string) []string {
	out := []string{}
	for _, line := range strings.Split(raw, "\n") {
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}

// CSV 追加：表头只写一次、每行字段顺序正确、混合精度保留 1 位小数。
func TestAppendHeaderOnceAndFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs", "metrics.csv") // 目录不存在 → Append 自己建
	if err := Append(path, Sample{At: at(1), CPUPct: f(12.34), RAMUsedMB: f(1024), RAMTotalMB: f(4096), VRAMUsedMB: f(512), VRAMTotalMB: f(8192), GPUUtilPct: f(7)}); err != nil {
		t.Fatalf("第一次追加失败：%v", err)
	}
	if err := Append(path, Sample{At: at(1).Add(time.Minute), CPUPct: f(50)}); err != nil {
		t.Fatalf("第二次追加失败：%v", err)
	}
	rows := lines(readRaw(t, path))
	if len(rows) != 3 {
		t.Fatalf("应有 表头+2 行，got %d 行：%v", len(rows), rows)
	}
	if rows[0] != CSVHeaderV2 {
		t.Fatalf("表头不对：%q", rows[0])
	}
	if !strings.HasPrefix(rows[1], "2026-12-02T01:00:00") {
		t.Fatalf("第一列应为 RFC3339 时间：%q", rows[1])
	}
	if !strings.Contains(rows[1], ",12.3,1024.0,4096.0,512.0,8192.0,7.0") {
		t.Fatalf("字段值/顺序不对：%q", rows[1])
	}
}

// 探针失败：该行留空但不能崩、也不能丢行。
func TestAppendProbeFailureLeavesBlankColumns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.csv")
	if err := Append(path, Sample{At: at(2)}); err != nil {
		t.Fatalf("全空采样也应能写：%v", err)
	}
	rows := lines(readRaw(t, path))
	if len(rows) != 2 {
		t.Fatalf("应有 表头+1 行，got %v", rows)
	}
	if !strings.HasPrefix(rows[1], at(2).Format(TimeLayout)+",,,,,,,0,") {
		t.Fatalf("空列格式不对：%q", rows[1])
	}
	samples, err := Read(path)
	if err != nil || len(samples) != 1 {
		t.Fatalf("空行应能被读回：%v %v", samples, err)
	}
	if samples[0].CPUPct != nil || samples[0].RAMUsedMB != nil || samples[0].GPUUtilPct != nil {
		t.Fatalf("全空采样不应解析出数值：%+v", samples[0])
	}
}

// FromProbe：探针 ok 的字段转 MB / %，失败的留空；越界值夹到 0–100。
func TestFromProbe(t *testing.T) {
	s := FromProbe(core.ProbeResult{
		CPUUtilPct: 42, CPUOK: true,
		RamTotalGB: 16, RamFreeGB: 6, RamLoadPct: 62, RamOK: true,
		VramTotalGB: 8, VramUsedGB: 3, VramUtilPct: 120, VramOK: true,
	}, at(3))
	if s.CPUPct == nil || *s.CPUPct != 42 {
		t.Fatalf("CPU 转换不对：%v", s.CPUPct)
	}
	if s.RAMUsedMB == nil || s.RAMTotalMB == nil || *s.RAMUsedMB != 10240 || *s.RAMTotalMB != 16384 {
		t.Fatalf("内存 MB 转换不对：%+v", s)
	}
	if s.VRAMUsedMB == nil || *s.VRAMUsedMB != 3072 || s.GPUUtilPct == nil || *s.GPUUtilPct != 100 {
		t.Fatalf("显存转换/夹取不对：%+v", s)
	}

	// 探针不可用 → 所有值留空（不是 0）
	empty := FromProbe(core.ProbeResult{}, at(3))
	if empty.CPUPct != nil || empty.RAMUsedMB != nil || empty.VRAMUsedMB != nil || empty.GPUUtilPct != nil {
		t.Fatalf("探针失败应为空：%+v", empty)
	}
}

// 读取：坏行跳过、表头跳过；文件不存在返回空切片（不是 nil、不报错）。
func TestReadSkipsBadRowsAndMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.csv")
	raw := CSVHeader + "\n" +
		"not-a-time,1,2,3,4,5,6\n" + // 坏行：时间不合法
		"2026-12-02T04:00:00+08:00,10,,,,\n" + // 列数不够：坏行
		"2026-12-02T05:00:00+08:00,20.5,100,200,300,400,50\n" +
		"\n"
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	samples, err := Read(path)
	if err != nil {
		t.Fatalf("读取不应报错：%v", err)
	}
	if len(samples) != 1 || *samples[0].CPUPct != 20.5 || *samples[0].GPUUtilPct != 50 {
		t.Fatalf("应只解析出 1 条有效行：%+v", samples)
	}

	empty, err := Read(filepath.Join(t.TempDir(), "nope.csv"))
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("文件不存在应返回非 nil 空切片：%v %v", empty, err)
	}
}

// 保留裁剪：7 天前的行删除、边界保留、表头只剩一行、文件里不留临时文件。
func TestPruneRetention(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.csv")
	now := at(12)
	old := now.Add(-8 * 24 * time.Hour)
	edge := now.Add(-7 * 24 * time.Hour) // 正好 7 天前：按 Before(cutoff) 语义保留
	for _, ts := range []time.Time{old, edge, now.Add(-time.Hour)} {
		if err := Append(path, Sample{At: ts, CPUPct: f(9)}); err != nil {
			t.Fatal(err)
		}
	}
	deleted, err := Prune(path, now, RetentionDays)
	if err != nil {
		t.Fatalf("裁剪失败：%v", err)
	}
	if deleted != 1 {
		t.Fatalf("应删除 1 行，got %d", deleted)
	}
	rows := lines(readRaw(t, path))
	if len(rows) != 3 || rows[0] != CSVHeaderV2 {
		t.Fatalf("裁剪后应为 表头+2 行：%v", rows)
	}
	if strings.Count(readRaw(t, path), CSVHeaderV2) != 1 {
		t.Fatalf("表头只能有一行")
	}
	// 临时文件不能残留
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "metrics.csv" {
		t.Fatalf("目录里只应剩 metrics.csv：%v", entries)
	}
}

// 裁剪无删除时不碰文件；坏行 / 表头原样保留（无法证明过期）。
func TestPruneNoopAndKeepsBadRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.csv")
	now := at(12)
	raw := CSVHeaderV2 + "\n" +
		"this-is-bad-row\n" +
		now.Add(-time.Hour).Format(TimeLayout) + ",1,2,3,4,5,6\n"
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	deleted, err := Prune(path, now, RetentionDays)
	if err != nil || deleted != 0 {
		t.Fatalf("没有过期行应返回 0：%d %v", deleted, err)
	}
	if got := readRaw(t, path); got != raw {
		t.Fatalf("无删除时不应改文件：%q", got)
	}

	// 再加一条过期行：删除后坏行仍保留、表头单行
	if err := Append(path, Sample{At: now.Add(-30 * 24 * time.Hour), CPUPct: f(1)}); err != nil {
		t.Fatal(err)
	}
	if deleted, err = Prune(path, now, RetentionDays); err != nil || deleted != 1 {
		t.Fatalf("应删除 1 行：%d %v", deleted, err)
	}
	rows := lines(readRaw(t, path))
	if len(rows) != 3 || rows[0] != CSVHeaderV2 || !strings.Contains(strings.Join(rows, "\n"), "this-is-bad-row") {
		t.Fatalf("坏行应保留、表头单行：%v", rows)
	}
}

// retentionDays<=0：一直留存，不裁剪。
func TestPruneDisabled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.csv")
	if err := Append(path, Sample{At: at(0).Add(-100 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	before := readRaw(t, path)
	if deleted, err := Prune(path, at(12), 0); err != nil || deleted != 0 {
		t.Fatalf("retention=0 应不裁剪：%d %v", deleted, err)
	}
	if readRaw(t, path) != before {
		t.Fatalf("文件不应变化")
	}
}

// Sampler.SampleOnce：探针结果落成一行；探针为 nil 也不崩。
func TestSamplerSampleOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.csv")
	s := NewSampler(path, fakeProbes{r: core.ProbeResult{CPUUtilPct: 33, CPUOK: true}})
	s.Now = func() time.Time { return at(6) }
	if err := s.SampleOnce(); err != nil {
		t.Fatalf("采样失败：%v", err)
	}
	samples, err := Read(path)
	if err != nil || len(samples) != 1 || samples[0].CPUPct == nil || *samples[0].CPUPct != 33 {
		t.Fatalf("落盘内容不对：%+v %v", samples, err)
	}

	// 探针为 nil：照样写行（全空列），不 panic
	nilSampler := NewSampler(filepath.Join(t.TempDir(), "metrics.csv"), nil)
	nilSampler.Now = func() time.Time { return at(7) }
	if err := nilSampler.SampleOnce(); err != nil {
		t.Fatalf("nil 探针应写空行：%v", err)
	}
}

// Start：启动即采一次（不依赖 60s 定时器），ctx 取消后退出。
func TestSamplerStartSamplesImmediately(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.csv")
	s := NewSampler(path, fakeProbes{r: core.ProbeResult{CPUUtilPct: 11, CPUOK: true}})
	s.Interval = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	s.Start(ctx)
	defer cancel()

	deadline := time.Now().Add(2 * time.Second)
	for {
		samples, err := Read(path)
		if err == nil && len(samples) >= 1 {
			if *samples[0].CPUPct != 11 {
				t.Fatalf("采样值不对：%+v", samples[0])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("启动后没有立即采样：%v %v", samples, err)
		}
		time.Sleep(5 * time.Millisecond)
	}

	// 至少再采到 2 行（证明 ticker 循环在跑）
	deadline = time.Now().Add(2 * time.Second)
	for {
		if samples, err := Read(path); err == nil && len(samples) >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("定时采样没有运行")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	s.Wait() // 等采样 goroutine 退出，避免 TempDir cleanup 与写 CSV 竞态（CI flake）
}

// TestSamplerRetriesInitialFailure：首次写 CSV 失败后，RetryDelay 到点重试一次并成功。
func TestSamplerRetriesInitialFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "metrics.csv")
	if err := os.Mkdir(path, 0o755); err != nil { //nolint:gosec // 测试目录权限
		t.Fatal(err)
	}
	s := NewSampler(path, fakeProbes{r: core.ProbeResult{CPUUtilPct: 7, CPUOK: true}})
	s.RetryDelay = 30 * time.Millisecond
	s.Interval = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	s.Start(ctx)
	// 让首次采样先撞上“路径是目录”的错误，再把目录移走。
	time.Sleep(10 * time.Millisecond)
	if err := os.Remove(path); err != nil {
		cancel()
		s.Wait()
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if st, err := os.Stat(path); err == nil && st.Size() > 0 {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			s.Wait()
			t.Fatal("首次采样失败后没有在重试窗口内生成 CSV")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	s.Wait()
}
