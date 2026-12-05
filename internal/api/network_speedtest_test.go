package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRunNetworkSpeedTestUpdatesBudget(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		buf := make([]byte, 64*1024)
		for {
			if _, err := w.Write(buf); err != nil {
				return
			}
			if r.Context().Err() != nil {
				return
			}
		}
	}))
	defer ts.Close()
	s.SpeedTestURL = ts.URL
	s.SpeedTestClient = ts.Client()
	s.SpeedTestWarmup = 10 * time.Millisecond
	s.SpeedTestSteady = 30 * time.Millisecond
	s.SpeedTestRounds = 1
	if err := s.RunNetworkSpeedTest(context.Background()); err != nil {
		t.Fatalf("测速失败：%v", err)
	}
	st, err := s.Store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.Settings.NetworkMeasuredKBps <= 0 || st.Settings.NetworkBudgetKBps <= 0 {
		t.Fatalf("测速结果/预算未写入：measured=%v budget=%v", st.Settings.NetworkMeasuredKBps, st.Settings.NetworkBudgetKBps)
	}
	if st.Settings.NetworkSpeedTestAt == "" || st.Settings.NetworkSpeedTestError != "" {
		t.Fatalf("测速元数据不对：%+v", st.Settings)
	}
	if st.Settings.NetworkMeasuredSingleKBps <= 0 || st.Settings.NetworkSpeedTestSource == "" {
		t.Fatalf("单流/来源指标未写入：%+v", st.Settings)
	}
	if st.Settings.NetworkSpeedTestLatencyMs < 0 || st.Settings.NetworkSpeedTestJitterMs < 0 {
		t.Fatalf("延迟/抖动指标异常：%+v", st.Settings)
	}
}

func TestRunNetworkSpeedTestSkipsActiveLeases(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	// 先拿一条 network 租约，测速必须跳过且不改预算。
	code, body := postAgent(t, s, "/api/tasks", map[string]any{
		"title": "占网任务", "kind": "content", "resources": []string{"network"}, "durationMin": 120,
	})
	if code != 200 {
		t.Fatalf("create: %d %v", code, body)
	}
	id := body["task"].(map[string]any)["id"].(string)
	if code, body := postAgent(t, s, "/api/acquire", map[string]any{"id": id}); code != 200 {
		t.Fatalf("acquire: %d %v", code, body)
	}
	before, _ := s.Store.Load()
	err := s.RunNetworkSpeedTest(context.Background())
	if !errors.Is(err, ErrSpeedTestSkipped) {
		t.Fatalf("有租约应跳过，实际 %v", err)
	}
	after, _ := s.Store.Load()
	if after.Settings.NetworkBudgetKBps != before.Settings.NetworkBudgetKBps {
		t.Fatalf("跳过时不应改预算：before=%v after=%v", before.Settings.NetworkBudgetKBps, after.Settings.NetworkBudgetKBps)
	}
}

func TestRunNetworkHealthCheck(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(make([]byte, 2*1024*1024))
	}))
	defer ts.Close()
	s.SpeedTestURL = ts.URL
	s.SpeedTestClient = ts.Client()
	if err := s.RunNetworkHealthCheck(context.Background()); err != nil {
		t.Fatalf("健康检查失败：%v", err)
	}
	st, _ := s.Store.Load()
	if st.Settings.NetworkHealthAt == "" || st.Settings.NetworkHealthError != "" {
		t.Fatalf("健康检查元数据不对：%+v", st.Settings)
	}
}

func TestIsDomesticSpeedSource(t *testing.T) {
	yes := []string{"mirrors.huaweicloud.com", "mirrors.ustc.edu.cn", "mirrors.tuna.tsinghua.edu.cn"}
	for _, h := range yes {
		if !isDomesticSpeedSource(h) {
			t.Fatalf("%s 应识别为国内源", h)
		}
	}
	if isDomesticSpeedSource("speed.cloudflare.com") {
		t.Fatal("Cloudflare 不应识别为国内源")
	}
}
