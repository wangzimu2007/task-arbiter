package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

const (
	// CARD-A v2：2 轮 × 4 路并行 × 5MB，测聚合吞吐；只在国内镜像上跑。
	speedTestRounds       = 2
	speedTestStreams      = 4
	speedTestStreamBytes  = 5 * 1024 * 1024
	speedTestTimeout      = 60 * time.Second
	speedTestBudgetRatio  = 0.8
	speedTestMinBytes     = 4 * 1024 * 1024
	speedTestSkipNoLeases = "skipped: active leases"
)

var defaultSpeedTestURLs = []string{
	// 华为云对 Range 最稳定；USTC/TUNA 对 Go/curl 的请求可能返回 WAF 页，作为 fallback。
	"https://repo.huaweicloud.com/ubuntu-releases/22.04/ubuntu-22.04.5-live-server-amd64.iso",
	"https://mirrors.ustc.edu.cn/ubuntu-releases/22.04/ubuntu-22.04.5-live-server-amd64.iso",
	"https://mirrors.tuna.tsinghua.edu.cn/ubuntu-releases/22.04/ubuntu-22.04.5-live-server-amd64.iso",
}

// ErrSpeedTestSkipped 表示当前有租约，测速跳过（不是失败）。
var ErrSpeedTestSkipped = errors.New(speedTestSkipNoLeases)

type speedSample struct {
	bytes   int64
	elapsed time.Duration
	ttfb    time.Duration
	err     error
}

// RunNetworkSpeedTest v2：2 轮 × 4 路并行 × 5MB，记录聚合/单流/TTFB/抖动。
// 只在 leases=0 时更新预算；失败只记录错误，不覆盖已有预算。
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

	var aggregates, singles, latencies, jitters []float64
	var source string
	var lastErr error
	for round := 0; round < speedTestRounds; round++ {
		ok := false
		for _, url := range urls {
			agg, single, lat, jit, err := measureSpeedRound(ctx, client, url, speedTestStreams, speedTestStreamBytes)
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
	aggregate := medianFloat(aggregates)
	single := medianFloat(singles)
	latency := medianFloat(latencies)
	jitter := medianFloat(jitters)
	if aggregate < speedTestMinBytes/1024 {
		s.recordSpeedTestError(fmt.Errorf("speedtest 聚合速率过低：%.1f KB/s", aggregate))
		return fmt.Errorf("speedtest 聚合速率过低：%.1f KB/s", aggregate)
	}
	return s.applySpeedTestResult(aggregate, single, latency, jitter, source)
}

func measureSpeedRound(ctx context.Context, client *http.Client, url string, streams, bytes int64) (agg, single, latency, jitter float64, err error) {
	results := make([]speedSample, streams)
	var wg sync.WaitGroup
	start := time.Now()
	for i := int64(0); i < streams; i++ {
		wg.Add(1)
		go func(idx int64) {
			defer wg.Done()
			results[idx] = measureSpeedOne(ctx, client, url, bytes)
		}(i)
	}
	wg.Wait()
	elapsed := time.Since(start)
	var total int64
	var ttfb []float64
	var singles []float64
	for _, r := range results {
		if r.err != nil {
			return 0, 0, 0, 0, r.err
		}
		total += r.bytes
		ttfb = append(ttfb, float64(r.ttfb.Microseconds())/1000)
		if r.elapsed > 0 {
			singles = append(singles, float64(r.bytes)/1024/r.elapsed.Seconds())
		}
	}
	if elapsed <= 0 || total <= 0 {
		return 0, 0, 0, 0, errors.New("speedtest 没有有效数据")
	}
	return float64(total) / 1024 / elapsed.Seconds(), medianFloat(singles), meanFloat(ttfb), spreadFloat(ttfb), nil
}

func measureSpeedOne(ctx context.Context, client *http.Client, url string, bytes int64) speedSample {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return speedSample{err: err}
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", bytes-1))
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
	buf := make([]byte, 1)
	if _, err := io.ReadFull(resp.Body, buf); err != nil {
		return speedSample{err: err}
	}
	ttfb := time.Since(start)
	n, err := io.Copy(io.Discard, io.LimitReader(resp.Body, bytes-1))
	if err != nil {
		return speedSample{bytes: n + 1, elapsed: time.Since(start), ttfb: ttfb, err: err}
	}
	return speedSample{bytes: n + 1, elapsed: time.Since(start), ttfb: ttfb}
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
		// 测速期间如果来了新租约，不用这次结果覆盖预算。
		if len(st.Leases) > 0 {
			return ErrSpeedTestSkipped
		}
		st.Settings.NetworkMeasuredKBps = aggregate
		st.Settings.NetworkMeasuredSingleKBps = single
		st.Settings.NetworkSpeedTestLatencyMs = latency
		st.Settings.NetworkSpeedTestJitterMs = jitter
		st.Settings.NetworkSpeedTestSource = source
		st.Settings.NetworkSpeedTestAt = s.CurTime().Format(time.RFC3339)
		st.Settings.NetworkSpeedTestError = ""
		st.Settings.NetworkBudgetKBps = aggregate * speedTestBudgetRatio
		return nil
	})
	if err != nil {
		return err
	}
	detail := fmt.Sprintf(`{"aggregateKBps":%.1f,"singleKBps":%.1f,"latencyMs":%.2f,"jitterMs":%.2f,"source":%q,"budgetKBps":%.1f}`,
		aggregate, single, latency, jitter, source, aggregate*speedTestBudgetRatio)
	_ = s.Store.InsertEvent("network_speedtest", "system", detail, s.CurTime().Format("2006-01-02T15:04:05"))
	return nil
}

func medianFloat(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	x := append([]float64(nil), v...)
	sort.Float64s(x)
	return x[len(x)/2]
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

func hostOf(raw string) string {
	u, err := http.NewRequest(http.MethodGet, raw, nil)
	if err != nil || u == nil || u.URL == nil {
		return raw
	}
	return u.URL.Host
}

// RunNetworkSpeedTestLoop 启动周期测速；首轮延迟 1 分钟，之后每 interval 一次。
func (s *Server) RunNetworkSpeedTestLoop(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 2 * time.Hour
	}
	timer := time.NewTimer(time.Minute)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			_ = s.RunNetworkSpeedTest(ctx)
			timer.Reset(interval)
		}
	}
}
