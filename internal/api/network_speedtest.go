package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

const (
	// 国内镜像（支持 Range）作为默认测速源；国际 Cloudflare 直连会被跨网路径拖慢。
	speedTestBytes        = 10 * 1024 * 1024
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

// RunNetworkSpeedTest 做一次 10MB 下载测速；只在 leases=0 时更新预算。
// 默认用国内镜像；失败只记录错误，不覆盖已有预算。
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
	var lastErr error
	for _, url := range urls {
		kbps, n, err := measureSpeedTestURL(ctx, client, url)
		if err != nil {
			lastErr = err
			continue
		}
		if n < speedTestMinBytes || kbps <= 0 {
			lastErr = fmt.Errorf("speedtest 数据不足：%d bytes", n)
			continue
		}
		return s.applySpeedTestResult(kbps)
	}
	if lastErr == nil {
		lastErr = errors.New("没有可用的测速源")
	}
	s.recordSpeedTestError(lastErr)
	return lastErr
}

func measureSpeedTestURL(ctx context.Context, client *http.Client, url string) (float64, int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, 0, err
	}
	// 只取前 10MB；镜像必须支持 Range（不支持也能通过 LimitReader 截断）。
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", speedTestBytes-1))
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64)")
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return 0, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return 0, 0, fmt.Errorf("speedtest HTTP %d", resp.StatusCode)
	}
	n, err := io.Copy(io.Discard, io.LimitReader(resp.Body, speedTestBytes))
	elapsed := time.Since(start)
	if err != nil {
		return 0, n, err
	}
	if elapsed <= 0 {
		return 0, n, fmt.Errorf("speedtest elapsed <= 0")
	}
	return float64(n) / 1024 / elapsed.Seconds(), n, nil
}

func (s *Server) recordSpeedTestError(err error) {
	_ = s.Store.Update(func(st *core.State) error {
		st.Settings.NetworkSpeedTestAt = s.CurTime().Format(time.RFC3339)
		st.Settings.NetworkSpeedTestError = err.Error()
		return nil
	})
}

func (s *Server) applySpeedTestResult(kbps float64) error {
	err := s.Store.Update(func(st *core.State) error {
		// 测速期间如果来了新租约，不用这次结果覆盖预算。
		if len(st.Leases) > 0 {
			return ErrSpeedTestSkipped
		}
		st.Settings.NetworkMeasuredKBps = kbps
		st.Settings.NetworkSpeedTestAt = s.CurTime().Format(time.RFC3339)
		st.Settings.NetworkSpeedTestError = ""
		st.Settings.NetworkBudgetKBps = kbps * speedTestBudgetRatio
		return nil
	})
	if err != nil {
		return err
	}
	detail := fmt.Sprintf(`{"measuredKBps":%.1f,"budgetKBps":%.1f}`, kbps, kbps*speedTestBudgetRatio)
	_ = s.Store.InsertEvent("network_speedtest", "system", detail, s.CurTime().Format("2006-01-02T15:04:05"))
	return nil
}

// RunNetworkSpeedTestLoop 启动周期测速；首轮延迟 1 分钟，之后每 interval 一次。
func (s *Server) RunNetworkSpeedTestLoop(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Minute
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
