// Package metrics 采集资源趋势（CPU / 内存 / 显存）并落成 CSV，供
// GET /api/metrics/history 做分桶聚合。不做通知、不碰 sqlite / HTTP：
// 采样循环、CSV 追加与裁剪都是纯逻辑，单测里可直接喂合成数据。
//
// 存储约定：<数据目录>/logs/metrics.csv
//   - 数据目录 = ARBITER_DATA_DIR，或库文件所在目录（apibase.Server 的 DataDir /
//     数据库路径），详见 apibase.Server.MetricsLogPath；
//   - 每 60s 追加一行（启动时先采一次），保留 7 天（启动时 + 每天裁一次）。
//
// CSV 表头固定：at,cpu_pct,ram_used_mb,ram_total_mb,vram_used_mb,vram_total_mb,gpu_util_pct
// 探针不可用时该列留空（行仍写入，用来表达「这个时刻采过样」）。
package metrics

import (
	"context"
	"encoding/csv"
	"errors"
	"io"
	"io/fs"
	"log"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/safego"
)

const (
	// FileName 是资源趋势 CSV 的文件名。
	FileName = "metrics.csv"
	// DirName 是数据目录下的子目录名（与 logs/ 约定一致）。
	DirName = "logs"
	// SampleInterval 是采样间隔：每 60 秒一次。
	SampleInterval = 60 * time.Second
	// RetentionDays 是历史保留天数：默认 7 天。
	RetentionDays = 7
	// TimeLayout 是 CSV 与 API 共用的时间格式（RFC3339，带时区偏移）。
	TimeLayout = time.RFC3339
	// CSVHeader 是固定表头（写入 / 裁剪 / 文档三处共用，避免手抄漂移）。
	CSVHeader = "at,cpu_pct,ram_used_mb,ram_total_mb,vram_used_mb,vram_total_mb,gpu_util_pct"
)

// Path 返回数据目录下的趋势 CSV 路径（dataDir 为空时按当前目录）。
func Path(dataDir string) string {
	if strings.TrimSpace(dataDir) == "" {
		dataDir = "."
	}
	return filepath.Join(dataDir, DirName, FileName)
}

// Sample 是一行采样：每个字段都可能为空（对应探针不可用）。
//
// 用指针而不是 0：探针失败与「真的 0%」是两件事，前端/聚合要能区分，
// CSV 里也才能把该列留空。
type Sample struct {
	At          time.Time
	CPUPct      *float64
	RAMUsedMB   *float64
	RAMTotalMB  *float64
	VRAMUsedMB  *float64
	VRAMTotalMB *float64
	GPUUtilPct  *float64

	// T90 扩展字段（v2 CSV；旧 v1 文件读出来这些为空）。
	GPUs          []GPUSample
	Volumes       []VolumeSample
	DiskReadKBps  *float64
	DiskWriteKBps *float64
	NetRxKBps     *float64
	NetTxKBps     *float64
	CommitUsedMB  *float64
	CommitLimitMB *float64
	PagefilePct   *float64
}

// GPUSample 是一张 GPU 的一次采样。
type GPUSample struct {
	Name        string
	UtilPct     *float64
	VRAMUsedMB  *float64
	VRAMTotalMB *float64
	TempC       *float64
	PowerW      *float64
	ClockMHz    *float64
}

// VolumeSample 是一个磁盘卷的一次采样。
type VolumeSample struct {
	Name    string
	FreePct *float64
	FreeGB  *float64
	TotalGB *float64
}

// FromProbe 把一次探针结果转成采样行；ok=false 的探针字段留空。
func FromProbe(p core.ProbeResult, at time.Time) Sample {
	s := Sample{At: at}
	if p.CPUOK {
		s.CPUPct = floatPtr(clampPct(float64(p.CPUUtilPct)))
	}
	if p.RamOK && p.RamTotalGB > 0 {
		used := p.RamTotalGB - p.RamFreeGB
		if used < 0 {
			used = 0
		}
		if used > p.RamTotalGB {
			used = p.RamTotalGB
		}
		s.RAMUsedMB = floatPtr(round1(used * 1024))
		s.RAMTotalMB = floatPtr(round1(p.RamTotalGB * 1024))
	}
	if p.VramOK && p.VramTotalGB > 0 {
		used := p.VramUsedGB
		if used < 0 {
			used = 0
		}
		if used > p.VramTotalGB {
			used = p.VramTotalGB
		}
		s.VRAMUsedMB = floatPtr(round1(used * 1024))
		s.VRAMTotalMB = floatPtr(round1(p.VramTotalGB * 1024))
		s.GPUUtilPct = floatPtr(clampPct(float64(p.VramUtilPct)))
	}
	for _, g := range p.GPUs {
		gs := GPUSample{Name: g.Name}
		if g.VRAMTotalGB > 0 {
			gs.VRAMTotalMB = floatPtr(round1(g.VRAMTotalGB * 1024))
			used := g.VRAMUsedGB
			if used < 0 {
				used = 0
			}
			if used > g.VRAMTotalGB {
				used = g.VRAMTotalGB
			}
			gs.VRAMUsedMB = floatPtr(round1(used * 1024))
			gs.UtilPct = floatPtr(clampPct(float64(g.UtilPct)))
			gs.TempC = floatPtr(round1(g.TempC))
			gs.PowerW = floatPtr(round1(g.PowerW))
			gs.ClockMHz = floatPtr(round1(g.ClockMHz))
			s.GPUs = append(s.GPUs, gs)
		}
	}
	for _, v := range p.Volumes {
		if v.TotalGB <= 0 {
			continue
		}
		free := v.FreeGB
		if free < 0 {
			free = 0
		}
		if free > v.TotalGB {
			free = v.TotalGB
		}
		vs := VolumeSample{
			Name:    v.Name,
			TotalGB: floatPtr(round1(v.TotalGB)),
			FreeGB:  floatPtr(round1(free)),
			FreePct: floatPtr(round1(clampPct(free / v.TotalGB * 100))),
		}
		s.Volumes = append(s.Volumes, vs)
	}
	if p.DiskOK {
		s.DiskReadKBps = floatPtr(round1(p.DiskReadKBps))
		s.DiskWriteKBps = floatPtr(round1(p.DiskWriteKBps))
	}
	if p.NetOK {
		s.NetRxKBps = floatPtr(round1(p.NetRxKBps))
		s.NetTxKBps = floatPtr(round1(p.NetTxKBps))
	}
	if p.CommitOK {
		s.CommitUsedMB = floatPtr(round1(p.CommitUsedMB))
		s.CommitLimitMB = floatPtr(round1(p.CommitLimitMB))
	}
	if p.PagefileOK {
		s.PagefilePct = floatPtr(round1(clampPct(p.PagefilePct)))
	}
	return s
}

// Row 把一行采样格式化成 CSV 文本（不带换行）。
func (s Sample) Row() string {
	at := s.At
	if at.IsZero() {
		at = time.Now()
	}
	_ = at
	return rowV2(s)
}

// Append 追加一行到 CSV（O_APPEND 单次写入 + fsync；文件为空时先写表头）。
//
// 原子追加：整行一次 Write 落盘，读侧不会看到半行；表头只在文件大小为 0 时写，
// 所以重复启动不会重复表头。并发写同一文件的极端情况（两个进程同时采样）不在
// 设计范围内——生产上只有服务进程或桌面本地库模式其中之一会采样。
func Append(path string, s Sample) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	// v1 → v2 迁移：已有文件如果是旧表头，先轮转成 metrics-v1*.csv（读取时仍会合并聚合），
	// 再以 v2 表头新建当前文件。避免把 v2 行追加到 v1 表头下造成解析错位。
	if h := firstLine(path); h != "" && h != CSVHeaderV2 {
		if err := os.Rename(path, legacyPath(path)); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // 受控路径：Append 的生产调用方只有 metrics.Sampler（Path 由 metrics.Path(数据目录) 固定生成 <数据目录>/logs/metrics.csv），非请求输入
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	var b strings.Builder
	if st.Size() == 0 {
		b.WriteString(CSVHeaderV2)
		b.WriteByte('\n')
	}
	b.WriteString(s.Row())
	b.WriteByte('\n')
	if _, err := f.WriteString(b.String()); err != nil {
		_ = f.Close()
		return err
	}
	// flush：显式 fsync，保证崩溃/断电后已写行的 at 不丢（旁路数据，失败只报错）。
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// Read 读取整份 CSV，坏行 / 表头跳过；文件不存在返回空切片（还没采过样属正常）。
func Read(path string) ([]Sample, error) {
	f, err := os.Open(path) //nolint:gosec // 受控路径：Read 只由 ReadAll 调用，path 来自 apibase.MetricsLogPath（数据目录约定 <数据目录>/logs/metrics.csv），非请求输入
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return []Sample{}, nil
		}
		return nil, err
	}
	defer f.Close()
	return readSamples(f)
}

// ReadAll 读取当前 v2 文件 + 轮转出来的 v1 文件，按时间升序合并。
//
// v1 文件保留是为了升级当天不丢 7 天历史；查询按时间范围过滤，旧协议字段照常聚合。
func ReadAll(path string) ([]Sample, error) {
	out, err := Read(path)
	if err != nil {
		return nil, err
	}
	for _, legacy := range legacyFiles(path) {
		extra, lerr := Read(legacy)
		if lerr != nil {
			continue // 旧文件读失败不影响主曲线
		}
		out = append(out, extra...)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out, nil
}

// readSamples 按首行表头决定 v1/v2 解析。
func readSamples(r io.Reader) ([]Sample, error) {
	rdr := csv.NewReader(r)
	rdr.FieldsPerRecord = -1
	rdr.LazyQuotes = true
	out := make([]Sample, 0, 128)
	first, ferr := rdr.Read()
	if ferr == io.EOF {
		return out, nil
	}
	if ferr != nil {
		return nil, ferr
	}
	v2 := false
	var idx map[string]int
	if strings.EqualFold(strings.TrimSpace(first[0]), "at") {
		if strings.Join(first, ",") == CSVHeaderV2 {
			v2 = true
			idx = headerIndex(first)
		}
		// v1 表头：不解析，继续读数据行
	} else if s, ok := parseRow(first); ok {
		out = append(out, s) // 无表头的旧文件：首行就是数据
	}
	for {
		rec, rerr := rdr.Read()
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			var perr *csv.ParseError
			if errors.As(rerr, &perr) {
				continue
			}
			break
		}
		if v2 {
			if s, ok := parseRowV2(rec, idx); ok {
				out = append(out, s)
			}
			continue
		}
		if s, ok := parseRow(rec); ok {
			out = append(out, s)
		}
	}
	return out, nil
}

// Prune 按留存天数裁剪历史：删掉 at 早于 now-retentionDays*24h 的行。
//
// retentionDays<=0 表示一直留存；文件不存在返回 (0,nil)。保留表头（统一重写一次），
// 用「同目录临时文件 + Rename」原子替换，读侧不会读到半截文件。
// 解析不了的行原样保留 —— 无法证明它们过期，就不删数据。
func Prune(path string, now time.Time, retentionDays int) (int, error) {
	if retentionDays <= 0 {
		return 0, nil
	}
	raw, err := os.ReadFile(path) //nolint:gosec // 受控路径：Prune 只由 Sampler.prune 调用，path 同 Append（数据目录固定 metrics.csv），非请求输入
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}

	cutoff := now.Add(-time.Duration(retentionDays) * 24 * time.Hour)
	header := ""
	var idx map[string]int
	v2 := false
	kept := make([]string, 0, 256)
	deleted := 0
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue // 丢弃空行（包括文件末尾的换行）
		}
		if header == "" && strings.HasPrefix(strings.ToLower(strings.TrimSpace(line)), "at,") {
			header = line
			if rec, perr := csv.NewReader(strings.NewReader(line)).Read(); perr == nil {
				if strings.Join(rec, ",") == CSVHeaderV2 {
					v2 = true
					idx = headerIndex(rec)
				}
			}
			continue
		}
		rec, perr := csv.NewReader(strings.NewReader(line)).Read()
		if perr == nil {
			var s Sample
			var ok bool
			if v2 {
				s, ok = parseRowV2(rec, idx)
			} else {
				s, ok = parseRow(rec)
			}
			if ok && s.At.Before(cutoff) {
				deleted++
				continue
			}
			kept = append(kept, line)
			continue
		}
		kept = append(kept, line) // 无法解析的坏行原样保留
	}
	if deleted == 0 {
		return 0, nil // 没有要删的：不碰文件（mtime 不变，避免无意义写盘）
	}
	if header == "" {
		header = CSVHeaderV2
	}

	var b strings.Builder
	b.WriteString(header)
	b.WriteByte('\n')
	for _, line := range kept {
		b.WriteString(line)
		b.WriteByte('\n')
	}
	if err := atomicWriteFile(path, []byte(b.String())); err != nil {
		return 0, err
	}
	return deleted, nil
}

// parseRow 解析一行 CSV 数据。ok=false 表示表头 / 空行 / 时间不合法（坏行）。
//
// 所有数值列都为空也返回 ok=true：那代表「探针全挂但这个时刻采过样」，
// 是有效采样点（分桶里 samples 会计数，曲线该断就断）。
func parseRow(rec []string) (Sample, bool) {
	if len(rec) < 7 {
		return Sample{}, false
	}
	atText := strings.TrimSpace(rec[0])
	if atText == "" || strings.EqualFold(atText, "at") {
		return Sample{}, false
	}
	at, err := time.Parse(TimeLayout, atText)
	if err != nil {
		return Sample{}, false
	}
	return Sample{
		At:          at,
		CPUPct:      parseOpt(rec[1]),
		RAMUsedMB:   parseOpt(rec[2]),
		RAMTotalMB:  parseOpt(rec[3]),
		VRAMUsedMB:  parseOpt(rec[4]),
		VRAMTotalMB: parseOpt(rec[5]),
		GPUUtilPct:  parseOpt(rec[6]),
	}, true
}

// parseOpt 解析可空数值列：空串 / 非法 / NaN / Inf 都当空（坏值不该让聚合/JSON 炸）。
func parseOpt(v string) *float64 {
	t := strings.TrimSpace(v)
	if t == "" {
		return nil
	}
	f, err := strconv.ParseFloat(t, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return nil
	}
	return &f
}

// atomicWriteFile 同目录写临时文件再 Rename：替换是原子的，读侧不会看到半个文件。
func atomicWriteFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".metrics-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // Rename 成功后这里是 no-op
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// Sampler 是资源趋势采样器：每 Interval 采一次、写一行 CSV，并每天裁一次旧行。
type Sampler struct {
	Path      string
	Probes    core.Probes
	Now       func() time.Time // 测试注入点；nil 用 time.Now
	Interval  time.Duration    // 0 用 SampleInterval
	Retention int              // 0 用 RetentionDays

	// RetryDelay 是首次采样失败后的重试间隔；0 用 2s（测试可注入短值）。
	RetryDelay time.Duration

	// wg 让测试在 cancel 后等待采样 goroutine 真正退出（否则 TempDir cleanup
	// 可能撞上还在写 CSV 的 goroutine：CI 上出现过 "directory is not empty"）。
	wg sync.WaitGroup
}

// Wait 等待 Start 启动的采样循环退出（调用方需先 cancel ctx）。
func (s *Sampler) Wait() { s.wg.Wait() }

// NewSampler 创建采样器。
func NewSampler(path string, probes core.Probes) *Sampler {
	return &Sampler{Path: path, Probes: probes}
}

func (s *Sampler) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Sampler) interval() time.Duration {
	if s.Interval > 0 {
		return s.Interval
	}
	return SampleInterval
}

func (s *Sampler) retention() int {
	if s.Retention > 0 {
		return s.Retention
	}
	return RetentionDays
}

// SampleOnce 采一次并追加一行。探针不可用不会返回错误（写空列），
// 只有磁盘写入失败才返回 error —— 调用方按旁路处理，不挡主流程。
func (s *Sampler) SampleOnce() error {
	var p core.ProbeResult
	if s.Probes != nil {
		p = s.Probes.Snapshot()
	}
	return Append(s.Path, FromProbe(p, s.now()))
}

// Start 启动采样循环：启动即先采一次，之后每 Interval 一次；启动时与每天各裁一次。
//
// 非阻塞；ctx 取消后循环退出（cmd/arbiter 在优雅退出时调用 cancel）。
// T76：单轮 panic 只记日志、不终止循环（趋势采样是旁路，不能让一次 CSV 写失败
// 停掉整条曲线；更不能把常驻服务带崩）。
func (s *Sampler) Start(ctx context.Context) {
	s.wg.Add(1)
	safego.Go("metrics-sampler", func() {
		defer s.wg.Done()
		safego.Do("metrics-sample", func() {
			s.prune()
			// 2026-12-03：部署 ACL 重写窗口里首次采样可能被拒；2s 后重试一次，
			// 避免整段趋势从启动第一分钟就缺行（仍只重试一次，失败不阻塞服务）。
			s.sampleInitial(ctx)
		})
		lastPrune := s.now()
		t := time.NewTicker(s.interval())
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				safego.Do("metrics-sample", func() {
					if now := s.now(); now.Sub(lastPrune) >= 24*time.Hour {
						lastPrune = now
						s.prune()
					}
					if err := s.SampleOnce(); err != nil {
						log.Printf("资源趋势采样失败（旁路，不影响服务）：%v", err)
					}
				})
			}
		}
	})
}

// prune 裁剪旧行；失败只记日志（趋势是旁路，不能影响服务）。
// sampleInitial 采首次样本；失败后等待 RetryDelay（默认 2s）重试一次。
func (s *Sampler) sampleInitial(ctx context.Context) {
	if err := s.SampleOnce(); err == nil {
		return
	} else {
		log.Printf("资源趋势首次采样失败（旁路，不影响服务）：%v；2s 后重试一次", err)
	}
	delay := s.RetryDelay
	if delay <= 0 {
		delay = 2 * time.Second
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(delay):
	}
	if err := s.SampleOnce(); err != nil {
		log.Printf("资源趋势首次采样重试仍失败（旁路，不影响服务）：%v", err)
	}
}

func (s *Sampler) prune() {
	n, err := Prune(s.Path, s.now(), s.retention())
	if err != nil {
		log.Printf("资源趋势裁剪失败（不影响服务）：%v", err)
		return
	}
	if n > 0 {
		log.Printf("资源趋势裁剪：按 %d 天留存删除 %d 行", s.retention(), n)
	}
}

// floatPtr 返回 v 的指针（构造可空字段用）。
func floatPtr(v float64) *float64 { return &v }

// formatOpt 把可空数值格式化成 CSV 列：nil → 空串，其余保留 1 位小数。
func formatOpt(v *float64) string {
	if v == nil {
		return ""
	}
	return strconv.FormatFloat(round1(*v), 'f', 1, 64)
}

func clampPct(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }
