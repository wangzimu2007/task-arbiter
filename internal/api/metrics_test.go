package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/metrics"
)

// metricsServer 建一个把 MetricsLog 指到临时目录的测试服务端（Now 固定）。
func metricsServer(t *testing.T, readonly bool) (*Server, string) {
	t.Helper()
	st := &core.State{SchemaVersion: 1}
	if readonly {
		st.Settings.AIAccessMode = apibase.AccessModeReadOnly
	}
	s := newTestServer(t, st, core.ProbeResult{})
	path := filepath.Join(t.TempDir(), "logs", "metrics.csv")
	s.MetricsLog = path
	return s, path
}

func fp(v float64) *float64 { return &v }

// GET /api/metrics/history：没有数据时 200 + 空数组（不是 null、不是 404）。
func TestMetricsHistoryEmpty(t *testing.T) {
	s, _ := metricsServer(t, false)
	code, body := get(t, s, "/api/metrics/history")
	if code != 200 || body["ok"] != true {
		t.Fatalf("空历史应 200：%d %v", code, body)
	}
	points, ok := body["points"].([]any)
	if !ok || len(points) != 0 {
		t.Fatalf("points 应是空数组：%v", body["points"])
	}
	// 默认 range=24h、bucket 自动 5m
	if body["range"] != "24h" || body["bucket"] != "5m" {
		t.Fatalf("默认参数不对：%v", body)
	}
	// from/to 必须是 RFC3339
	if _, err := time.Parse(time.RFC3339, body["from"].(string)); err != nil {
		t.Fatalf("from 不是 RFC3339：%v", body["from"])
	}
}

// 有数据时：分桶聚合后的点形状 / 采样数 / 最大值。
func TestMetricsHistoryAggregatedShape(t *testing.T) {
	s, path := metricsServer(t, false)
	now := s.CurTime() // newTestServer 固定 2026-11-30 10:00:00 local
	for _, x := range []struct {
		offset time.Duration
		cpu    float64
	}{
		{-12 * time.Minute, 10},
		{-11 * time.Minute, 30},
	} {
		sample := metrics.FromProbe(core.ProbeResult{
			CPUUtilPct: int(x.cpu), CPUOK: true,
			RamTotalGB: 16, RamFreeGB: 6, RamOK: true,
			VramTotalGB: 8, VramUsedGB: 3, VramUtilPct: 25, VramOK: true,
		}, now.Add(x.offset))
		if err := metrics.Append(path, sample); err != nil {
			t.Fatalf("造数据失败：%v", err)
		}
	}
	code, body := get(t, s, "/api/metrics/history?range=24h&bucket=5m")
	if code != 200 {
		t.Fatalf("应 200：%d %v", code, body)
	}
	points := body["points"].([]any)
	if len(points) != 1 {
		t.Fatalf("同一 5m 桶应只出 1 个点：%d %v", len(points), points)
	}
	p := points[0].(map[string]any)
	for _, key := range []string{"t", "cpu", "cpuMax", "ramPct", "ramMax", "ramUsedMB", "vramPct", "vramMax", "vramUsedMB", "gpuUtil", "gpuMax", "samples"} {
		if _, ok := p[key]; !ok {
			t.Fatalf("点缺少字段 %s：%v", key, p)
		}
	}
	if _, err := time.Parse(time.RFC3339, p["t"].(string)); err != nil {
		t.Fatalf("点 t 不是 RFC3339：%v", p["t"])
	}
	if p["cpu"].(float64) != 20 || p["cpuMax"].(float64) != 30 {
		t.Fatalf("CPU 平均/最大不对：%v", p)
	}
	if p["samples"].(float64) != 2 {
		t.Fatalf("samples 应为 2：%v", p["samples"])
	}
	if p["vramPct"].(float64) != 37.5 { // 3072/8192
		t.Fatalf("显存百分比不对：%v", p["vramPct"])
	}
}

// 显式参数：range=7d 默认桶 15m、30d 默认 1h；显式 bucket 优先。
func TestMetricsHistoryBucketParams(t *testing.T) {
	s, _ := metricsServer(t, false)
	for _, c := range []struct{ url, wantRange, wantBucket string }{
		{"/api/metrics/history?range=7d", "7d", "15m"},
		{"/api/metrics/history?range=30d", "30d", "1h"},
		{"/api/metrics/history?range=7d&bucket=1m", "7d", "1m"},
	} {
		code, body := get(t, s, c.url)
		if code != 200 || body["range"] != c.wantRange || body["bucket"] != c.wantBucket {
			t.Fatalf("%s 参数回显不对：%d %v", c.url, code, body)
		}
	}
}

// 非法参数 → 400 invalid_param（range / bucket 都算）。
func TestMetricsHistoryInvalidParams(t *testing.T) {
	s, _ := metricsServer(t, false)
	for _, url := range []string{
		"/api/metrics/history?range=1h",
		"/api/metrics/history?range=today",
		"/api/metrics/history?bucket=2m",
	} {
		code, body := get(t, s, url)
		if code != http.StatusBadRequest || body["error"] != "invalid_param" {
			t.Fatalf("%s 应 400 invalid_param：%d %v", url, code, body)
		}
	}
}

// 只读档（默认档）：GET 放行（不需要桌面标记），读不到 403。
func TestMetricsHistoryAllowedInReadOnlyMode(t *testing.T) {
	s, _ := metricsServer(t, true)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/metrics/history?range=24h", nil)
	// 不带 X-Arbiter-Client: desktop，模拟本机 AI 代理/脚本的只读请求
	req = localReq(req)
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("只读档 GET 应放行：%d %s", rec.Code, rec.Body.String())
	}
}

// 只支持 GET：POST 返回 405（与其它只读端点一致）。
// 带桌面标记，绕过只读档的写拦截，直接验证路由/方法处理。
func TestMetricsHistoryMethodNotAllowed(t *testing.T) {
	s, _ := metricsServer(t, false)
	rec := httptest.NewRecorder()
	req := localReq(httptest.NewRequest(http.MethodPost, "/api/metrics/history", nil))
	req.Header.Set(apibase.HeaderClient, apibase.ClientDesktop)
	// T22 复审 A：凡带桌面标记的请求都要正确 capability（这里验的是 405，不是豁免）。
	req.Header.Set(apibase.HeaderDesktopCap, s.DesktopCapability())
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST 应 405：%d %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["error"] != "method_not_allowed" {
		t.Fatalf("405 错误体不对：%s", rec.Body.String())
	}
}
