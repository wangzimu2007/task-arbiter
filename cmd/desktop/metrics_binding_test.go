//go:build windows

package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/metrics"
)

// GetMetricsHistory 绑定：参数传给服务端（range/bucket）、返回 JSON 形状与错误透传。
func TestGetMetricsHistoryBinding(t *testing.T) {
	app, srv := newTestApp(t)
	path := filepath.Join(t.TempDir(), "logs", "metrics.csv")
	srv.MetricsLog = path
	cpu := 42.0
	if err := metrics.Append(path, metrics.Sample{
		At:         srv.CurTime().Add(-2 * time.Minute),
		CPUPct:     &cpu,
		RAMUsedMB:  ptrF(8192),
		RAMTotalMB: ptrF(16384),
	}); err != nil {
		t.Fatalf("造数据失败：%v", err)
	}

	raw, err := app.GetMetricsHistory("7d", "15m")
	if err != nil {
		t.Fatalf("绑定返回错误：%v", err)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatalf("返回不是 JSON：%v %s", err, raw)
	}
	if body["range"] != "7d" || body["bucket"] != "15m" {
		t.Fatalf("range/bucket 没透传到服务端：%v", body)
	}
	points, ok := body["points"].([]any)
	if !ok || len(points) != 1 {
		t.Fatalf("应返回 1 个聚合点：%v", body["points"])
	}
	p := points[0].(map[string]any)
	if p["cpu"].(float64) != 42 || p["samples"].(float64) != 1 {
		t.Fatalf("聚合点内容不对：%v", p)
	}

	// bucket 传空串：服务端按 range 自动（7d → 15m）
	raw, err = app.GetMetricsHistory("7d", "")
	if err != nil {
		t.Fatalf("空 bucket 不应报错：%v", err)
	}
	var auto map[string]any
	if err := json.Unmarshal([]byte(raw), &auto); err != nil || auto["bucket"] != "15m" {
		t.Fatalf("空 bucket 自动选择不对：%v %s", err, raw)
	}

	// 非法参数：服务端 400 的 JSON 原样透传（App.result 不改 4xx）
	raw, err = app.GetMetricsHistory("1h", "")
	if err != nil {
		t.Fatalf("400 不应升级成 error：%v", err)
	}
	if !strings.Contains(raw, "invalid_param") {
		t.Fatalf("应透传 invalid_param：%s", raw)
	}
}

func ptrF(v float64) *float64 { return &v }
