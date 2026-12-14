package main

// T58/T59 接线测试：60s 循环（expiryTick）产生的「租约 overrun」和「服务降级」事件
// 确实会经 srv 投给通知渠道 —— 验证的是接线本身，不重复 internal/api 的事件映射测试。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/api"
	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/notify"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// tickProbe 是固定探针结果的 core.Probes 假实现。
type tickProbe struct{ p core.ProbeResult }

func (t tickProbe) Snapshot() core.ProbeResult { return t.p }

// readDeliveries 通过真实路由读发送记录（与用户排障时看到的一致）。
func readDeliveries(t *testing.T, srv *api.Server) []map[string]any {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/notify/deliveries?limit=20", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Host = "127.0.0.1:8787"
	req.Header.Set(apibase.HeaderClient, apibase.ClientDesktop)
	req.Header.Set(apibase.HeaderDesktopCap, srv.DesktopCapability())
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("读发送记录失败：%d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Deliveries []map[string]any `json:"deliveries"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("解析发送记录失败：%v", err)
	}
	return out.Deliveries
}

// TestExpiryTickNotifiesLeaseOverrunAndDegraded 钉住 60s 循环的通知接线：
//   - 过期且宽限已过、持有进程还活着 → lease_overrun（warn）；
//   - 探针不可用 → service_degraded（critical），同一降级状态不重复；
//   - 通知失败不影响 tick 本身（这里没有断言副作用，tick 正常返回即可）。
func TestExpiryTickNotifiesLeaseOverrunAndDegraded(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "arbiter.db"))
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	t.Cleanup(func() { db.Close() })

	// 假 webhook provider：记录命中数。
	var mu sync.Mutex
	hits := 0
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(ts.Close)
	hitCount := func() int {
		mu.Lock()
		defer mu.Unlock()
		return hits
	}
	chJSON := `{"version":1,"channels":[{"id":"ch-test","type":"webhook","name":"测试","enabled":true,` +
		`"minSeverity":"info","config":{"url":"` + ts.URL + `/hook"}}]}`
	if err := os.WriteFile(filepath.Join(dir, notify.ChannelsFileName), []byte(chJSON), 0o600); err != nil {
		t.Fatalf("写渠道配置失败：%v", err)
	}

	// 状态：一条已过期、宽限期已过、持有进程=本进程（活着）的租约 → overrun。
	now := time.Now()
	expiredAt := core.TimeOf(now.Add(-2 * time.Hour))
	st := &core.State{
		Resources: map[string]core.Resource{"gpu": {Capacity: 1}},
		Leases: []core.Lease{{
			ID: "lease-overrun", TaskID: "task-1", Title: "长任务",
			HolderPID: os.Getpid(), Resources: map[string]int{"gpu": 1},
			ExpiresAt: core.TimeOf(now.Add(-time.Hour)),
			Expired:   true, ExpiredAt: &expiredAt,
		}},
	}
	if err := db.Save(st); err != nil {
		t.Fatalf("写状态失败：%v", err)
	}

	srv := api.New(db, nil)
	srv.DataDir = dir
	srv.NotifyHTTPClient = ts.Client()
	srv.NotifyEventsSync = true // 测试确定性：同步分发
	srv.AllowUnverifiedDesktop = true

	// 第一轮 tick：healthy 探针 → 只有 lease_overrun 一条。
	expiryTick(db, tickProbe{p: core.ProbeResult{VramOK: true, RamOK: true}}, srv)
	if got := hitCount(); got != 1 {
		t.Fatalf("第一轮 tick 应发 1 条（lease_overrun），got %d；记录：%v", got, readDeliveries(t, srv))
	}
	if !deliveryExists(readDeliveries(t, srv), "lease_overrun", "warn") {
		t.Fatalf("应有 lease_overrun 发送记录：%v", readDeliveries(t, srv))
	}

	// 第二轮 tick：探针不可用 → service_degraded（critical）。
	expiryTick(db, tickProbe{p: core.ProbeResult{VramOK: false, RamOK: true}}, srv)
	if got := hitCount(); got != 2 {
		t.Fatalf("第二轮 tick 应再发 1 条（service_degraded），got %d；记录：%v", got, readDeliveries(t, srv))
	}
	if !deliveryExists(readDeliveries(t, srv), "service_degraded", "critical") {
		t.Fatalf("应有 service_degraded 发送记录：%v", readDeliveries(t, srv))
	}

	// 第三轮 tick：同一降级状态 → 不应重复通知。
	expiryTick(db, tickProbe{p: core.ProbeResult{VramOK: false, RamOK: true}}, srv)
	if got := hitCount(); got != 2 {
		t.Fatalf("同一降级状态不应重复通知，got %d", got)
	}
}

// TestExpiryTickNotifiesLeaseExpired：tick 首次把租约标过期 → lease_expired（warn）
// 只进应用内、不外发；同一状态后续 tick 不重复通知。
func TestExpiryTickNotifiesLeaseExpired(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "arbiter.db"))
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	t.Cleanup(func() { db.Close() })

	var mu sync.Mutex
	hits := 0
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(ts.Close)
	hitCount := func() int {
		mu.Lock()
		defer mu.Unlock()
		return hits
	}
	chJSON := `{"version":1,"channels":[{"id":"ch-test","type":"webhook","name":"测试","enabled":true,` +
		`"minSeverity":"info","config":{"url":"` + ts.URL + `/hook"}}]}`
	if err := os.WriteFile(filepath.Join(dir, notify.ChannelsFileName), []byte(chJSON), 0o600); err != nil {
		t.Fatalf("写渠道配置失败：%v", err)
	}

	// 还没被标记过期的租约（Expired=false）→ 本轮只标过期，不 overrun。
	st := &core.State{
		Resources: map[string]core.Resource{"gpu": {Capacity: 1}},
		Leases: []core.Lease{{
			ID: "lease-exp", TaskID: "task-1", Title: "到期任务",
			Resources: map[string]int{"gpu": 1},
			ExpiresAt: core.TimeOf(time.Now().Add(-time.Minute)),
		}},
	}
	if err := db.Save(st); err != nil {
		t.Fatalf("写状态失败：%v", err)
	}

	srv := api.New(db, nil)
	srv.DataDir = dir
	srv.NotifyHTTPClient = ts.Client()
	srv.NotifyEventsSync = true
	srv.AllowUnverifiedDesktop = true

	expiryTick(db, tickProbe{p: core.ProbeResult{VramOK: true, RamOK: true}}, srv)
	if got := hitCount(); got != 0 {
		t.Fatalf("lease_expired 不应外发，got %d；记录：%v", got, readDeliveries(t, srv))
	}
	deliveries := readDeliveries(t, srv)
	skipped := false
	for _, d := range deliveries {
		if d["event"] == "lease_expired" && d["severity"] == "warn" && d["status"] == "skipped_severity" {
			skipped = true
			break
		}
	}
	if !skipped {
		t.Fatalf("应有 lease_expired skipped_severity 记录：%v", deliveries)
	}
	// 已过期状态再 tick：不重复通知（状态未再次迁移）。
	expiryTick(db, tickProbe{p: core.ProbeResult{VramOK: true, RamOK: true}}, srv)
	if got := hitCount(); got != 0 {
		t.Fatalf("同一过期状态不应重复外发，got %d", got)
	}
}

// deliveryExists 判断发送记录里是否存在指定事件+严重度。
func deliveryExists(list []map[string]any, event, severity string) bool {
	for _, d := range list {
		if d["event"] == event && d["severity"] == severity {
			return true
		}
	}
	return false
}
