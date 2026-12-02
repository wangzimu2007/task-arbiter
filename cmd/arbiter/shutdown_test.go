package main

// T53：优雅停止的端到端测试（真监听 + 在途请求 + 审计 + 可配置超时）。
//
// 两件必须证明的事：
//  1. 停止会**等**在途请求（不是硬断）；等待上限由 ARBITER_STOP_TIMEOUT_SEC 控制；
//  2. 停止会写 service_stopping 审计（带运行中任务/租约快照），并删掉公布文件。

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/devices"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// TestShutdownTimeoutFromEnv：默认 5s；正整数生效；0/负数/非法值回退默认。
func TestShutdownTimeoutFromEnv(t *testing.T) {
	t.Setenv(EnvStopTimeoutSec, "")
	if got := shutdownTimeoutFromEnv(); got != defaultStopTimeout {
		t.Fatalf("默认超时应为 %s，实际 %s", defaultStopTimeout, got)
	}
	t.Setenv(EnvStopTimeoutSec, "1")
	if got := shutdownTimeoutFromEnv(); got != time.Second {
		t.Fatalf("应解析为 1s，实际 %s", got)
	}
	for _, bad := range []string{"0", "-3", "abc", "1.5"} {
		t.Setenv(EnvStopTimeoutSec, bad)
		if got := shutdownTimeoutFromEnv(); got != defaultStopTimeout {
			t.Fatalf("%q 应回退默认 %s，实际 %s", bad, defaultStopTimeout, got)
		}
	}
}

// gatedProbe 的 Snapshot 在第一次调用时阻塞，直到 release 关闭（模拟慢探针）。
type gatedProbe struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func newGatedProbe() *gatedProbe {
	return &gatedProbe{entered: make(chan struct{}), release: make(chan struct{})}
}

func (p *gatedProbe) Snapshot() core.ProbeResult {
	p.once.Do(func() { close(p.entered) })
	<-p.release
	return core.ProbeResult{
		VramTotalGB: 24, VramUsedGB: 4, VramOK: true,
		RamTotalGB: 64, RamFreeGB: 48, RamOK: true,
		CPUOK: true, ForegroundOK: true,
	}
}

// startServeForTest 起一个真实监听的服务（临时库/临时数据目录），返回基址与 stop。
//
// stop 用 sync.Once 包裹：用例显式调用后，Cleanup 再调不会重复关库/重复删公布文件。
func startServeForTest(t *testing.T, probes core.Probes) (base string, stop func(), dbPath string) {
	t.Helper()
	t.Setenv("LOCALAPPDATA", t.TempDir())
	t.Setenv("ARBITER_DATA_DIR", t.TempDir())

	dbPath = filepath.Join(t.TempDir(), "arbiter.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("开库失败：%v", err)
	}
	now := time.Now()
	st := &core.State{
		SchemaVersion: store.SchemaVersion,
		Resources:     map[string]core.Resource{},
		Tasks: []core.Task{{
			ID: "task-run", Title: "运行中任务", Status: core.TaskRunning, DurationMin: 10,
		}},
		Leases: []core.Lease{{
			ID: "lease-1", TaskID: "task-run", Title: "运行中任务",
			Resources: map[string]int{"cpu": 1},
			StartedAt: core.TimeOf(now), ExpiresAt: core.TimeOf(now.Add(time.Hour)),
		}},
	}
	if err := db.Save(st); err != nil {
		t.Fatalf("写状态失败：%v", err)
	}

	stopFn, err := runServeWithDB(db, "127.0.0.1:0", probes, devices.DisabledProber("test"), false, serveNetOptions{})
	if err != nil {
		_ = db.Close()
		t.Fatalf("启动服务失败：%v", err)
	}
	var once sync.Once
	stop = func() { once.Do(stopFn) }
	t.Cleanup(stop)

	rec, err := apibase.LoadServiceAddr()
	if err != nil {
		t.Fatalf("服务应公布地址：%v", err)
	}
	return rec.Base, stop, dbPath
}

// waitProbeEntered 等探针开始采样（同时留了超时，避免用例挂死）。
func waitProbeEntered(t *testing.T, p *gatedProbe) {
	t.Helper()
	select {
	case <-p.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("探针没有被调用（/api/state 没进入采样路径）")
	}
}

// getAsync 在后台发 GET，返回状态码通道（错误码记 0）。
func getAsync(url string) <-chan int {
	ch := make(chan int, 1)
	go func() {
		resp, err := http.Get(url)
		if err != nil {
			ch <- 0
			return
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		ch <- resp.StatusCode
	}()
	return ch
}

// TestGracefulStopWaitsInFlightAndWritesAudit：
// 停止会等在途 /api/state 完成（不硬断），写 service_stopping 审计，删除公布文件。
//
// 停止超时给 8s（不是为了等这么久，而是让断言与机器负载解耦：被测行为是
// 「Shutdown 等在途请求」，只要求 >=250ms 且远小于超时上限即可）。
func TestGracefulStopWaitsInFlightAndWritesAudit(t *testing.T) {
	t.Setenv(EnvStopTimeoutSec, "8")
	probe := newGatedProbe()
	base, stop, dbPath := startServeForTest(t, probe)

	// 先确认服务可用。
	resp, err := http.Get(base + "/api/health")
	if err != nil {
		t.Fatalf("/api/health 不可达：%v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/api/health 应 200：%d", resp.StatusCode)
	}

	// 一个卡在探针里的 /api/state（模拟慢探针/慢请求）。
	stateCh := getAsync(base + "/api/state")
	waitProbeEntered(t, probe)

	// 停止开始后 300ms 放行探针：停止应当等这次请求收尾（< 3s 超时）。
	time.AfterFunc(300*time.Millisecond, func() { close(probe.release) })
	start := time.Now()
	stop()
	elapsed := time.Since(start)

	if code := <-stateCh; code != http.StatusOK {
		t.Fatalf("在途 /api/state 应在停止宽限内完成并 200，实际 %d", code)
	}
	if elapsed < 250*time.Millisecond {
		t.Fatalf("停止没有明确等待在途请求（只用了 %s），可能硬断了", elapsed)
	}
	if elapsed > 8*time.Second {
		t.Fatalf("停止超过配置超时 8s（实际 %s）", elapsed)
	}

	// 审计：service_stopping 带运行中任务/租约快照。
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("停止后重新开库失败：%v", err)
	}
	defer func() { _ = db.Close() }()
	events, err := db.RecentEvents(20)
	if err != nil {
		t.Fatalf("读审计失败：%v", err)
	}
	var found bool
	for _, ev := range events {
		if ev.Kind != "service_stopping" {
			continue
		}
		found = true
		if ev.Actor != "arbiter" {
			t.Fatalf("service_stopping actor 应为 arbiter：%q", ev.Actor)
		}
		var detail map[string]any
		if err := json.Unmarshal([]byte(ev.Detail), &detail); err != nil {
			t.Fatalf("service_stopping detail 不是 JSON：%q", ev.Detail)
		}
		if detail["runningTasks"] != float64(1) || detail["activeLeases"] != float64(1) {
			t.Fatalf("停止快照计数不对：%v", detail)
		}
	}
	if !found {
		t.Fatalf("停止后应有 service_stopping 审计：%+v", events)
	}

	// 公布文件已删除。
	if _, err := apibase.LoadServiceAddr(); !os.IsNotExist(err) {
		t.Fatalf("停止后公布文件应删除，实际 err=%v", err)
	}
}

// TestGracefulStopRespectsShortTimeout：在途请求超过停止超时时，停止按超时返回，
// 不会无限等待（也不崩）。
func TestGracefulStopRespectsShortTimeout(t *testing.T) {
	t.Setenv(EnvStopTimeoutSec, "1")
	probe := newGatedProbe()
	base, stop, _ := startServeForTest(t, probe)

	stateCh := getAsync(base + "/api/state")
	waitProbeEntered(t, probe)

	// 2 秒后才放行：停止超时 1 秒，所以 stop 应该先返回（不等这次请求）。
	time.AfterFunc(2*time.Second, func() { close(probe.release) })
	start := time.Now()
	stop()
	elapsed := time.Since(start)

	if elapsed < 800*time.Millisecond {
		t.Fatalf("停止应按 1s 超时等待，实际只用了 %s", elapsed)
	}
	if elapsed > 2500*time.Millisecond {
		t.Fatalf("停止应受 %s 超时约束（1s），实际用了 %s", EnvStopTimeoutSec, elapsed)
	}
	// 等在途请求自己收尾（此时库已关，请求会失败，但**不能**卡住测试进程）。
	select {
	case <-stateCh:
	case <-time.After(5 * time.Second):
		t.Fatal("在途请求没有收尾，可能有 goroutine 泄漏")
	}
}

// 断言测试不会把数据写到仓库目录：LOCALAPPDATA/ARBITER_DATA_DIR 都在临时目录。
func TestStartServeIsolatesDataDir(t *testing.T) {
	probe := newGatedProbe()
	close(probe.release) // 本用例不关心探针，直接放行
	_, stop, _ := startServeForTest(t, probe)
	stop()
	// 仓库根目录不该出现 data/service-addr.json 等产物（抽查相对路径即可）。
	if _, err := os.Stat("data"); err == nil {
		t.Fatalf("测试不该在包目录生成 data/：%v", err)
	}
}
