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
	defaultSpeedTestURL   = "https://speed.cloudflare.com/__down?bytes=8388608"
	speedTestTimeout      = 60 * time.Second
	speedTestBudgetRatio  = 0.8
	speedTestMinBytes     = 4 * 1024 * 1024
	speedTestSkipNoLeases = "skipped: active leases"
)

// ErrSpeedTestSkipped 表示当前有租约，测速跳过（不是失败）。
var ErrSpeedTestSkipped = errors.New(speedTestSkipNoLeases)

// RunNetworkSpeedTest 做一次 8MB 下载测速；只在 leases=0 时更新预算。
// 失败只记录错误，不覆盖已有预算（避免一次网络抖动把预算打太低）。
func (s *Server) RunNetworkSpeedTest(ctx context.Context) error {
	st, err := s.Store.Load()
	if err != nil {
		return err
	}
	if st == nil || len(st.Leases) > 0 {
		return ErrSpeedTestSkipped
	}
	url := s.SpeedTestURL
	if url == "" {
		url = defaultSpeedTestURL
	}
	client := s.SpeedTestClient
	if client == nil {
		client = &http.Client{Timeout: speedTestTimeout}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		s.recordSpeedTestError(err)
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		err := fmt.Errorf("speedtest HTTP %d", resp.StatusCode)
		s.recordSpeedTestError(err)
		return err
	}
	n, err := io.Copy(io.Discard, resp.Body)
	elapsed := time.Since(start)
	if err != nil {
		s.recordSpeedTestError(err)
		return err
	}
	if n < speedTestMinBytes || elapsed <= 0 {
		err := fmt.Errorf("speedtest 数据不足：%d bytes / %s", n, elapsed)
		s.recordSpeedTestError(err)
		return err
	}
	kbps := float64(n) / 1024 / elapsed.Seconds()
	return s.applySpeedTestResult(kbps)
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
