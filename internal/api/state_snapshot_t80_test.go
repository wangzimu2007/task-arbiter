package api

// T80：探针锁外采样。
//
// 验收三件事：
//  1. 确定性证明：探针采样期间写请求不被挡住（以前探针在 s.Lock() 里跑，会挡住）；
//  2. 压测：100 个并发 /api/state + 同时写请求，写请求 P95 无显著退化 ——
//     用「零成本探针 vs 5ms 探针」两组对照隔离出探针的影响（DB 竞争两组相同，
//     修复前 5ms 会乘以 100 个持锁读，修复后两组应基本持平）；
//  3. 基准测试：基准数据留档，防止以后有人把探针/设备快照挪回锁内。
//
// 这里用假探针把「探针耗时」变成可控的（真探针的 CPU 采样一次要 ~300ms），
// 不依赖机器负载，因此可以在 -p 1 的全量门禁里稳定跑。

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// gatedProbe 第一次 Snapshot 卡住，直到测试放行；后续调用立刻返回。
//
// 「只卡第一次」是必要的：写请求（POST /api/tasks）自身也会经 GPUCardModel 采一次
// 探针（这是另一条请求路径，不在 T80 的锁内采样范围内），如果每次都卡，
// 测出来的是「探针本身慢」而不是「探针占着业务锁」。
type gatedProbe struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	calls   int32
}

func newGatedProbe() *gatedProbe {
	return &gatedProbe{entered: make(chan struct{}), release: make(chan struct{})}
}

func (p *gatedProbe) Snapshot() core.ProbeResult {
	if atomic.AddInt32(&p.calls, 1) == 1 {
		close(p.entered)
		<-p.release
	}
	return goodProbe()
}

// slowProbe 每次采样固定睡 d（模拟真实探针的 CPU 采样/设备采集耗时）。
type slowProbe struct {
	d time.Duration
}

func (p slowProbe) Snapshot() core.ProbeResult {
	time.Sleep(p.d)
	return goodProbe()
}

// newProbeTestServer 与 newTestServer 同构，但允许注入任意 core.Probes 实现。
func newProbeTestServer(tb testing.TB, st *core.State, probes core.Probes) *Server {
	tb.Helper()
	db, err := store.Open(filepath.Join(tb.TempDir(), "t.db"))
	if err != nil {
		tb.Fatalf("打开库失败：%v", err)
	}
	tb.Cleanup(func() { _ = db.Close() })
	if st != nil {
		if err := db.Save(st); err != nil {
			tb.Fatalf("保存失败：%v", err)
		}
	}
	s := New(db, probes)
	s.Now = func() time.Time { return time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local) }
	s.Proc = &fakeProcController{}
	s.HolderPIDLookup = func(string) int { return 4000 }
	s.AllowUnverifiedDesktop = true
	return s
}

// postTaskWrite 发一次真实写请求（POST /api/tasks），返回耗时与状态码。
func postTaskWrite(s *Server, title string) (time.Duration, int) {
	body, _ := json.Marshal(map[string]any{
		"title": title, "resources": map[string]int{"gpu": 1}, "durationMin": 5,
	})
	rec := httptest.NewRecorder()
	req := localReq(httptest.NewRequest(http.MethodPost, "/api/tasks", bytes.NewReader(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(apibase.HeaderClient, apibase.ClientDesktop)
	req.Header.Set(apibase.HeaderDesktopCap, s.DesktopCapability())
	start := time.Now()
	s.Handler().ServeHTTP(rec, req)
	return time.Since(start), rec.Code
}

// getStateRequest 发一次 GET /api/state，返回状态码。
func getStateRequest(s *Server) int {
	rec := httptest.NewRecorder()
	req := localReq(httptest.NewRequest(http.MethodGet, "/api/state", nil))
	s.Handler().ServeHTTP(rec, req)
	return rec.Code
}

// TestStateSnapshotSamplesProbesOutsideLock 是 T80 的核心确定性证明：
// 探针卡住时，写请求仍能在超时内完成（说明探针没持有业务锁）。
func TestStateSnapshotSamplesProbesOutsideLock(t *testing.T) {
	probe := newGatedProbe()
	s := newProbeTestServer(t, freeState(), probe)

	snapDone := make(chan error, 1)
	go func() {
		_, err := s.StateSnapshot()
		snapDone <- err
	}()
	// 等探针真的开始采样：此时如果实现是「先取锁再采样」，锁已被占住。
	select {
	case <-probe.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("探针没有被调用（实现可能改了采样路径）")
	}

	writeDone := make(chan int, 1)
	go func() {
		_, code := postTaskWrite(s, "锁外采样验证")
		writeDone <- code
	}()
	select {
	case code := <-writeDone:
		if code != http.StatusOK {
			t.Fatalf("探针采样期间的写请求应成功，实际 %d", code)
		}
	case <-time.After(2 * time.Second):
		close(probe.release)
		t.Fatal("探针采样期间写请求被挡住：StateSnapshot 很可能又在锁内采探针了（T80 回归）")
	}

	close(probe.release)
	select {
	case err := <-snapDone:
		if err != nil {
			t.Fatalf("StateSnapshot 失败：%v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("StateSnapshot 未在探针放行后完成")
	}
}

// loadResult 是一轮压测的观察值。
type loadResult struct {
	writeP95 time.Duration
	writeMax time.Duration
	readerOK int
	writeOK  int
}

// runStateReadWriteLoad 跑一轮「100 并发 /api/state + 20 并发写」。
// p95Index 返回最近秩（nearest-rank）P95 的 0 基下标：ceil(0.95*n)-1。
//
// 旧写法 (n*95)/100 在 n=20 时得 19 = 最大值（把 P95 当成了 max）；最近秩对 20 个
// 样本取第 19 个（index 18，至少 95% 样本 ≤ 该值）。两种定义都写明，避免悄悄放宽。
func p95Index(n int) int {
	if n <= 0 {
		return 0
	}
	idx := (n*95+99)/100 - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= n {
		idx = n - 1
	}
	return idx
}

func runStateReadWriteLoad(t *testing.T, s *Server) loadResult {
	t.Helper()
	const readers, writers = 100, 20

	readerCodes := make([]int, readers)
	var readWG sync.WaitGroup
	for i := 0; i < readers; i++ {
		readWG.Add(1)
		go func(i int) {
			defer readWG.Done()
			readerCodes[i] = getStateRequest(s)
		}(i)
	}

	latencies := make([]time.Duration, writers)
	writeCodes := make([]int, writers)
	var writeWG sync.WaitGroup
	for i := 0; i < writers; i++ {
		writeWG.Add(1)
		go func(i int) {
			defer writeWG.Done()
			latencies[i], writeCodes[i] = postTaskWrite(s, fmt.Sprintf("压测任务-%d", i))
		}(i)
	}
	readWG.Wait()
	writeWG.Wait()

	res := loadResult{}
	for _, code := range readerCodes {
		if code == http.StatusOK {
			res.readerOK++
		}
	}
	for _, code := range writeCodes {
		if code == http.StatusOK {
			res.writeOK++
		}
	}
	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	res.writeP95 = latencies[p95Index(writers)]
	res.writeMax = latencies[writers-1]
	return res
}

// TestStateSnapshotConcurrentLoadWritesP95 是 T80 的压测：
// 同一套 100 并发 /api/state + 20 并发写，分别在「零成本探针」与「5ms 探针」下跑。
// 写 P95 不应因为探针变慢而显著变化（阈值 150ms）；修复前 5ms 探针 × 100 个持锁读，
// 差值是几百毫秒量级。DB 竞争两组相同，所以对照只隔离探针的影响。
func TestStateSnapshotConcurrentLoadWritesP95(t *testing.T) {
	// 共享 CI runner（尤其 -race）的调度抖动会让单轮 P95 偶发偏高；但真正的「探针在锁内
	// 采样」回归会让 delta 稳定超阈值。因此固定跑 3 轮，**delta 取 3 轮中位数**与阈值比较：
	//   - 单轮被调度尖峰打高（如 +1.7s）不影响中位数；
	//   - 锁内采样回归三轮 delta 都超阈值 → 中位数仍超，必定 FAIL（保留回归检测）。
	// 绝对上限同样取 3 轮 slow.writeP95 的中位数，避免单轮高负载把测试判死。
	const attempts = 3
	const limit = 150 * time.Millisecond
	const absLimit = 2 * time.Second
	var slowSamples, deltas []time.Duration
	for attempt := 1; attempt <= attempts; attempt++ {
		fast := runStateReadWriteLoad(t, newProbeTestServer(t, freeState(), slowProbe{}))
		slow := runStateReadWriteLoad(t, newProbeTestServer(t, freeState(), slowProbe{d: 5 * time.Millisecond}))
		if fast.readerOK != 100 || slow.readerOK != 100 || fast.writeOK != 20 || slow.writeOK != 20 {
			t.Fatalf("压测请求未全部成功：读 %d/%d，写 %d/%d",
				fast.readerOK, slow.readerOK, fast.writeOK, slow.writeOK)
		}
		delta := slow.writeP95 - fast.writeP95
		deltas = append(deltas, delta)
		slowSamples = append(slowSamples, slow.writeP95)
		t.Logf("T80 压测第 %d/%d 轮：写 P95 零成本=%s，5ms=%s，delta=%s（中位数阈值 %s）；读成功 %d/100 & %d/100",
			attempt, attempts, fast.writeP95, slow.writeP95, delta, limit, fast.readerOK, slow.readerOK)
	}
	sort.Slice(deltas, func(i, j int) bool { return deltas[i] < deltas[j] })
	medianDelta := deltas[len(deltas)/2]
	if medianDelta > limit {
		t.Fatalf("探针变慢把写 P95 拖慢：3 轮 delta 中位数=%s > %s（各轮=%v）；探针很可能又在锁内采样（T80 回归，单轮尖峰不能解释三轮中位数）",
			medianDelta, limit, deltas)
	}
	// 绝对上限只是防病态（DB 串行读 + 200 个请求）：取 3 轮 slow.writeP95 的中位数，
	// 单轮受共享 runner 负载影响不代表回归。
	sort.Slice(slowSamples, func(i, j int) bool { return slowSamples[i] < slowSamples[j] })
	medianSlow := slowSamples[len(slowSamples)/2]
	if medianSlow > absLimit {
		t.Fatalf("写 P95 中位数=%s 病态偏高（3 轮=%v，上限 %s；压测实现或锁竞争异常）",
			medianSlow, slowSamples, absLimit)
	}
}

// BenchmarkStateSnapshot 基准：稳定状态下单次快照组装（探针零成本）。
func BenchmarkStateSnapshot(b *testing.B) {
	s := newProbeTestServer(b, freeState(), fakeProbes{goodProbe()})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := s.StateSnapshot(); err != nil {
			b.Fatalf("StateSnapshot 失败：%v", err)
		}
	}
}

// BenchmarkStateSnapshotSlowProbe 基准：探针 2ms（接近真实 CPU 采样量级）。
// 关键是并排的写基准在它旁边还能跑多快。
func BenchmarkStateSnapshotSlowProbe(b *testing.B) {
	s := newProbeTestServer(b, freeState(), slowProbe{d: 2 * time.Millisecond})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := s.StateSnapshot(); err != nil {
			b.Fatalf("StateSnapshot 失败：%v", err)
		}
	}
}

// BenchmarkWriteWithConcurrentStateReaders 基准：8 个状态读协程持续跑（探针 2ms）时，
// 单次写请求（POST /api/tasks）的耗时。探针若在锁内，这里会随读协程数线性变慢。
func BenchmarkWriteWithConcurrentStateReaders(b *testing.B) {
	s := newProbeTestServer(b, freeState(), slowProbe{d: 2 * time.Millisecond})
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					getStateRequest(s)
				}
			}
		}()
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, code := postTaskWrite(s, fmt.Sprintf("bench-%d", i)); code != http.StatusOK {
			b.Fatalf("写请求失败：%d", code)
		}
	}
	b.StopTimer()
	close(stop)
	wg.Wait()
}
