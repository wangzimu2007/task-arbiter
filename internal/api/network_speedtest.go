package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

const (
	// v3：日校准（固定时长、多流、P30）+ 小时健康检查。
	defaultSpeedWarmup  = 1 * time.Second
	defaultSpeedSteady  = 2 * time.Second
	defaultSpeedRounds  = 3
	speedTestStreams    = 4
	speedTestStreamCap  = 512 * 1024 * 1024 // Range 上限，防止真下整包
	speedTestHealthSize = 2 * 1024 * 1024
	speedTestTimeout    = 90 * time.Second
	speedTestBudget     = 0.8
	healthTestInterval  = time.Hour
	calibrationInterval = 24 * time.Hour
)

var defaultSpeedTestURLs = []string{
	"https://mirrors.huaweicloud.com/ubuntu-releases/22.04/ubuntu-22.04.5-live-server-amd64.iso",
	"https://mirrors.ustc.edu.cn/ubuntu-releases/22.04/ubuntu-22.04.5-live-server-amd64.iso",
	"https://mirrors.tuna.tsinghua.edu.cn/ubuntu-releases/22.04/ubuntu-22.04.5-live-server-amd64.iso",
	// 国内镜像 WAF 时兜底；Cloudflare 支持 __down?bytes=，客户端只读固定稳态窗口。
	"https://speed.cloudflare.com/__down?bytes=67108864",
}

// ErrSpeedTestSkipped 表示当前有租约，测速跳过（不是失败）。
var ErrSpeedTestSkipped = errors.New("skipped: active leases")

type speedSample struct {
	bytes  int64
	steady time.Duration
	ttfb   time.Duration
	err    error
}

func (s *Server) speedDurations() (warmup, steady time.Duration, rounds int) {
	warmup, steady, rounds = defaultSpeedWarmup, defaultSpeedSteady, defaultSpeedRounds
	if s.SpeedTestWarmup > 0 {
		warmup = s.SpeedTestWarmup
	}
	if s.SpeedTestSteady > 0 {
		steady = s.SpeedTestSteady
	}
	if s.SpeedTestRounds > 0 {
		rounds = s.SpeedTestRounds
	}
	return
}

// RunNetworkSpeedTest 做日校准：预热 + 固定稳态窗口 × 多流 × 多轮，取 P30。
func (s *Server) RunNetworkSpeedTest(ctx context.Context) error {
	st, err := s.Store.Load()
	if err != nil {
		return err
	}
	if st == nil || len(st.Leases) > 0 {
		return ErrSpeedTestSkipped
	}
	client := s.SpeedTestClient
	if client == nil {
		client = &http.Client{Timeout: speedTestTimeout}
	}
	urls := defaultSpeedTestURLs
	if s.SpeedTestURL != "" {
		urls = []string{s.SpeedTestURL}
	}
	warmup, steady, rounds := s.speedDurations()
	var aggregates, singles, latencies, jitters []float64
	var source string
	var lastErr error
	for round := 0; round < rounds; round++ {
		ok := false
		for _, url := range urls {
			agg, single, lat, jit, err := measureSpeedRound(ctx, client, url, warmup, steady)
			if err != nil {
				lastErr = err
				continue
			}
			if agg <= 0 {
				lastErr = fmt.Errorf("speedtest 聚合数据不足：%s", url)
				continue
			}
			aggregates = append(aggregates, agg)
			singles = append(singles, single)
			latencies = append(latencies, lat)
			jitters = append(jitters, jit)
			source = hostOf(url)
			ok = true
			break
		}
		if !ok {
			break
		}
	}
	if len(aggregates) == 0 {
		if lastErr == nil {
			lastErr = errors.New("没有可用的测速源")
		}
		s.recordSpeedTestError(lastErr)
		return lastErr
	}
	aggregate := percentileFloat(aggregates, 0.30)
	single := medianFloat(singles)
	latency := medianFloat(latencies)
	jitter := medianFloat(jitters)
	return s.applySpeedTestResult(aggregate, single, latency, jitter, source)
}

func measureSpeedRound(ctx context.Context, client *http.Client, url string, warmup, steady time.Duration) (agg, single, latency, jitter float64, err error) {
	results := make([]speedSample, speedTestStreams)
	var wg sync.WaitGroup
	for i := 0; i < speedTestStreams; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx] = measureSpeedStream(ctx, client, url, warmup, steady)
		}(i)
	}
	wg.Wait()
	var totalBytes int64
	var totalSteady time.Duration
	var ttfb []float64
	var singles []float64
	for _, r := range results {
		if r.err != nil {
			return 0, 0, 0, 0, r.err
		}
		totalBytes += r.bytes
		totalSteady += r.steady
		ttfb = append(ttfb, float64(r.ttfb.Microseconds())/1000)
		if r.steady > 0 {
			singles = append(singles, float64(r.bytes)/1024/r.steady.Seconds())
		}
	}
	if totalBytes <= 0 || totalSteady <= 0 {
		return 0, 0, 0, 0, errors.New("speedtest 没有有效数据")
	}
	// 聚合吞吐 = 所有流在各自稳态窗口内的字节 / 窗口总和（不是总墙钟，避免建连/预热污染）。
	return float64(totalBytes) / 1024 / (totalSteady.Seconds() / float64(speedTestStreams)),
		medianFloat(singles), meanFloat(ttfb), spreadFloat(ttfb), nil
}

func measureSpeedStream(ctx context.Context, client *http.Client, url string, warmup, steady time.Duration) speedSample {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return speedSample{err: err}
	}
	// Cloudflare __down 不支持 Range（会 403）；它按 bytes= 返回，客户端只读固定窗口。
	if !strings.Contains(url, "speed.cloudflare.com") {
		req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", speedTestStreamCap-1))
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64)")
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return speedSample{err: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return speedSample{err: fmt.Errorf("speedtest HTTP %d", resp.StatusCode)}
	}
	one := make([]byte, 1)
	if _, err := io.ReadFull(resp.Body, one); err != nil {
		return speedSample{err: err}
	}
	ttfb := time.Since(start)
	warmUntil := start.Add(warmup)
	buf := make([]byte, 64*1024)
	for time.Now().Before(warmUntil) {
		if _, err := resp.Body.Read(buf); err != nil {
			if err == io.EOF {
				return speedSample{err: errors.New("speedtest 预热阶段数据结束")}
			}
			return speedSample{err: err}
		}
	}
	steadyStart := time.Now()
	steadyEnd := steadyStart.Add(steady)
	var n int64
	for time.Now().Before(steadyEnd) {
		read, err := resp.Body.Read(buf)
		n += int64(read)
		if err != nil {
			if err == io.EOF {
				return speedSample{bytes: n, steady: time.Since(steadyStart), ttfb: ttfb, err: errors.New("speedtest 稳态阶段数据结束")}
			}
			return speedSample{bytes: n, steady: time.Since(steadyStart), ttfb: ttfb, err: err}
		}
	}
	return speedSample{bytes: n, steady: time.Since(steadyStart), ttfb: ttfb}
}

// RunNetworkHealthCheck 小时健康检查：只测可达性和延迟，不改预算。
func (s *Server) RunNetworkHealthCheck(ctx context.Context) error {
	st, err := s.Store.Load()
	if err != nil {
		return err
	}
	if st == nil || len(st.Leases) > 0 {
		return ErrSpeedTestSkipped
	}
	client := s.SpeedTestClient
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	urls := defaultSpeedTestURLs
	if s.SpeedTestURL != "" {
		urls = []string{s.SpeedTestURL}
	}
	var lastErr error
	for _, url := range urls {
		lat, err := measureHealth(ctx, client, url)
		if err != nil {
			lastErr = err
			continue
		}
		source := hostOf(url)
		prevCalSource := st.Settings.NetworkSpeedTestSource
		_ = s.Store.Update(func(st *core.State) error {
			st.Settings.NetworkHealthAt = s.CurTime().Format(time.RFC3339)
			st.Settings.NetworkHealthLatencyMs = lat
			st.Settings.NetworkHealthError = ""
			st.Settings.NetworkHealthSource = source
			return nil
		})
		// 国内源恢复且当前校准来源不是国内：立即补跑校准，把预算切回国内。
		if isDomesticSpeedSource(source) && !isDomesticSpeedSource(prevCalSource) {
			_ = s.RunNetworkSpeedTest(ctx)
		}
		return nil
	}
	if lastErr == nil {
		lastErr = errors.New("健康检查无可用源")
	}
	_ = s.Store.Update(func(st *core.State) error {
		st.Settings.NetworkHealthAt = s.CurTime().Format(time.RFC3339)
		st.Settings.NetworkHealthError = lastErr.Error()
		return nil
	})
	return lastErr
}

func measureHealth(ctx context.Context, client *http.Client, url string) (float64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	if !strings.Contains(url, "speed.cloudflare.com") {
		req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", speedTestHealthSize-1))
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64)")
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return 0, fmt.Errorf("health HTTP %d", resp.StatusCode)
	}
	one := make([]byte, 1)
	if _, err := io.ReadFull(resp.Body, one); err != nil {
		return 0, err
	}
	return float64(time.Since(start).Microseconds()) / 1000, nil
}

func (s *Server) recordSpeedTestError(err error) {
	_ = s.Store.Update(func(st *core.State) error {
		st.Settings.NetworkSpeedTestAt = s.CurTime().Format(time.RFC3339)
		st.Settings.NetworkSpeedTestError = err.Error()
		return nil
	})
}

func (s *Server) applySpeedTestResult(aggregate, single, latency, jitter float64, source string) error {
	err := s.Store.Update(func(st *core.State) error {
		if len(st.Leases) > 0 {
			return ErrSpeedTestSkipped
		}
		newBudget := aggregate * speedTestBudget
		// 防抖：变化 <20% 时不改预算，避免单次抖动来回拉。
		if st.Settings.NetworkBudgetKBps > 0 {
			old := st.Settings.NetworkBudgetKBps
			if diff := newBudget - old; diff < 0.2*old && diff > -0.2*old {
				newBudget = old
			}
		}
		st.Settings.NetworkMeasuredKBps = aggregate
		st.Settings.NetworkMeasuredSingleKBps = single
		st.Settings.NetworkSpeedTestLatencyMs = latency
		st.Settings.NetworkSpeedTestJitterMs = jitter
		st.Settings.NetworkSpeedTestSource = source
		st.Settings.NetworkSpeedTestAt = s.CurTime().Format(time.RFC3339)
		st.Settings.NetworkSpeedTestError = ""
		st.Settings.NetworkBudgetKBps = newBudget
		return nil
	})
	if err != nil {
		return err
	}
	detail := fmt.Sprintf(`{"aggregateKBps":%.1f,"singleKBps":%.1f,"latencyMs":%.2f,"jitterMs":%.2f,"source":%q,"budgetKBps":%.1f}`,
		aggregate, single, latency, jitter, source, aggregate*speedTestBudget)
	_ = s.Store.InsertEvent("network_speedtest", "system", detail, s.CurTime().Format("2006-01-02T15:04:05"))
	return nil
}

func medianFloat(v []float64) float64 { return percentileFloat(v, 0.5) }

func percentileFloat(v []float64, p float64) float64 {
	if len(v) == 0 {
		return 0
	}
	x := append([]float64(nil), v...)
	sort.Float64s(x)
	idx := int(p * float64(len(x)-1))
	if idx < 0 {
		idx = 0
	}
	if idx >= len(x) {
		idx = len(x) - 1
	}
	return x[idx]
}

func meanFloat(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	var sum float64
	for _, x := range v {
		sum += x
	}
	return sum / float64(len(v))
}

func spreadFloat(v []float64) float64 {
	if len(v) < 2 {
		return 0
	}
	min, max := v[0], v[0]
	for _, x := range v[1:] {
		if x < min {
			min = x
		}
		if x > max {
			max = x
		}
	}
	return max - min
}

func isDomesticSpeedSource(host string) bool {
	h := strings.ToLower(host)
	return strings.Contains(h, "huaweicloud.com") ||
		strings.Contains(h, "ustc.edu.cn") ||
		strings.Contains(h, "tuna.tsinghua.edu.cn")
}

func hostOf(raw string) string {
	req, err := http.NewRequest(http.MethodGet, raw, nil)
	if err != nil || req == nil || req.URL == nil {
		return raw
	}
	return req.URL.Host
}

// RunNetworkSpeedTestLoop 启动 v3 循环：日校准 + 小时健康检查。
func (s *Server) RunNetworkSpeedTestLoop(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = calibrationInterval
	}
	calTimer := time.NewTimer(time.Minute)
	healthTimer := time.NewTimer(time.Minute)
	defer calTimer.Stop()
	defer healthTimer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-calTimer.C:
			_ = s.RunNetworkSpeedTest(ctx)
			calTimer.Reset(interval)
		case <-healthTimer.C:
			_ = s.RunNetworkHealthCheck(ctx)
			healthTimer.Reset(healthTestInterval)
		}
	}
}
