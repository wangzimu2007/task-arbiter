package devices

import (
	"context"
	"sync"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/safego"
)

// Snapshotter 是设备事实探针的最小接口（apibase.Server 只依赖它，便于单测注入假实现）。
type Snapshotter interface {
	Snapshot() Snapshot
}

// Prober 是带缓存与失败隔离的设备事实采集器。
//
// 缓存语义（stale-while-revalidate）：
//   - TTL（默认 8s）内直接返回缓存，零探测开销；
//   - 过期时**立即返回上一轮快照**，同时在后台刷新——/api/state 的请求路径不会被
//     nvidia-smi 这类 2s 级探测阻塞（实测同步重采会让那次状态请求多花 ~1s，并占住
//     服务端写锁）；
//   - 进程启动后第一次调用没有旧数据，此时同步采集一次（最多 CollectTimeout），
//     并发调用会等待这一轮完成，不会重复探测。
//
// 单类失败/panic 只影响该类（见 collect / safeGather），不会让整份快照变成不可用。
type Prober struct {
	mu   sync.Mutex
	ttl  time.Duration
	now  func() time.Time
	gath func(context.Context) Snapshot
	// adbOpts 是可选的动态配置提供者（服务启动后从 DB settings 注入）。
	// nil = 用环境变量 ARBITER_ADB_*；改设置后下一轮 TTL 刷新生效。
	adbOpts func() AdbOptions

	have bool
	at   time.Time
	snap Snapshot

	warming    chan struct{} // 首次采集进行中：并发调用等它完成
	refreshing bool          // 后台刷新进行中（避免重复刷新）
}

// NewProber 创建真实探针（Windows 采集各类事实；其他平台返回空结构）。
func NewProber() *Prober {
	p := newProber(DefaultTTL, nil, time.Now)
	p.gath = func(ctx context.Context) Snapshot { return collectAll(ctx, p.currentAdbOptions()) }
	return p
}

// SetAdbOptionsProvider 注入 adb 前台检测配置（服务启动后读 DB settings）。
//
// 传 nil = 回退环境变量；配置在每轮采集开始时读取，所以设置改动无需重启服务，
// 最多等一个 TTL（8s）。
func (p *Prober) SetAdbOptionsProvider(fn func() AdbOptions) {
	p.mu.Lock()
	p.adbOpts = fn
	p.mu.Unlock()
}

// currentAdbOptions 返回当前 adb 配置：provider 优先，否则环境变量。
func (p *Prober) currentAdbOptions() AdbOptions {
	p.mu.Lock()
	fn := p.adbOpts
	p.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return AdbOptionsFromEnv()
}

// newProber 是测试注入点：gather 决定采什么，now 决定缓存时间怎么走。
func newProber(ttl time.Duration, gather func(context.Context) Snapshot, now func() time.Time) *Prober {
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	if now == nil {
		now = time.Now
	}
	return &Prober{ttl: ttl, now: now, gath: gather}
}

// Snapshot 返回设备快照：TTL 内命中缓存；过期先返回旧值并后台刷新；
// 首次调用同步采集（并发调用共享同一轮）。
func (p *Prober) Snapshot() Snapshot {
	for {
		p.mu.Lock()
		now := p.now()
		if p.have && now.Sub(p.at) < p.ttl {
			s := p.snap
			p.mu.Unlock()
			return s
		}
		if p.have {
			// 过期：先给旧快照，后台刷新；调用方不等 nvidia-smi。
			s := p.snap
			if !p.refreshing {
				p.refreshing = true
				// T76：后台刷新协程也有兜底（safeGather 已 recover 采集段；
				// 这里防的是采集段之外的意外 panic，保证进程不退）。
				safego.Go("device-refresh", p.refreshInBackground)
			}
			p.mu.Unlock()
			return s
		}
		if ch := p.warming; ch != nil {
			// 首次采集进行中：等它完成再取缓存（不会重复探测）。
			p.mu.Unlock()
			<-ch
			continue
		}
		ch := make(chan struct{})
		p.warming = ch
		p.mu.Unlock()

		s := p.safeGather()
		if s.At == "" {
			s.At = p.now().Format(time.RFC3339)
		}
		p.mu.Lock()
		p.snap, p.at, p.have = s, p.now(), true
		p.warming = nil
		close(ch)
		p.mu.Unlock()
		return s
	}
}

// refreshInBackground 在缓存过期后重采一轮（调用方已经拿到旧快照）。
func (p *Prober) refreshInBackground() {
	s := p.safeGather()
	if s.At == "" {
		s.At = p.now().Format(time.RFC3339)
	}
	p.mu.Lock()
	p.snap, p.at = s, p.now()
	p.refreshing = false
	p.mu.Unlock()
}

// safeGather 保证采集函数 panic 不会把服务打挂（只降级成「不可用」）。
func (p *Prober) safeGather() (s Snapshot) {
	defer func() {
		if r := recover(); r != nil {
			s = Unavailable("设备探测内部错误")
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), CollectTimeout)
	defer cancel()
	return p.gath(ctx)
}

// Unavailable 返回一个「全部不可用」的快照（非 Windows / 探针未注入 / 采集 panic 时用）。
//
// 它刻意保留显式的 available=false + error 说明：前端显示「不可用」，而不是把 0
// 当成真实读数（例如「0 张 GPU」「0% 电量」）。
func Unavailable(reason string) Snapshot {
	if reason == "" {
		reason = "设备探测不可用"
	}
	return Snapshot{
		OK:             false,
		Platform:       platform(),
		GPUs:           []GPU{},
		Disks:          []Disk{},
		Warnings:       []Warning{},
		GPUsError:      reason,
		DisksError:     reason,
		Power:          Power{Error: reason},
		Network:        Network{Error: reason, Adapters: []NetAdapter{}},
		Session:        Session{Error: reason},
		Virtualization: Virtualization{Error: reason},
		Security:       Security{Error: reason},
		Audio:          Audio{Error: reason, Source: "unavailable"},
	}
}

// Disabled 是「探测被显式关闭」的快照（如 -probe fake / 单测默认注入）：
// 结构与 Unavailable 相同，但错误文案说明是配置原因，便于排障。
func Disabled(reason string) Snapshot {
	s := Unavailable(reason)
	s.Platform = platform()
	return s
}

// FixedSnapshot 是返回固定快照的 Snapshotter（-probe fake / 单测注入用）。
type FixedSnapshot struct{ Value Snapshot }

// Snapshot 实现 Snapshotter。
func (f FixedSnapshot) Snapshot() Snapshot { return f.Value }

// DisabledProber 返回一个「固定不可用」的探针，供 -probe fake 或单测注入。
func DisabledProber(reason string) Snapshotter {
	return FixedSnapshot{Value: Disabled(reason)}
}

// section 是一类探测：name 用于错误归因，timeout 单类上限，run 写自己的分类字段。
//
// 约定：run 只在成功时写字段（一次赋值），不要写别的分类的字段；采集器会在独立
// goroutine 里跑它并 recover panic，所以单类失败不会被其它类看到。
type section struct {
	name    string
	timeout time.Duration
	run     func(context.Context, *Snapshot) error
}

// collect 并发执行所有 section，合并成一个 Snapshot。
//
// 失败隔离的实现：每个 section 独立 goroutine + 独立超时 + recover；返回 error 或
// panic 只记进 Errors，不影响其它分类。写不同字段不会互相覆盖（各 section 只碰
// 自己的字段）。
func collect(ctx context.Context, sections []section) Snapshot {
	start := time.Now()
	s := Snapshot{
		Platform: platform(),
		GPUs:     []GPU{},
		Disks:    []Disk{},
		Warnings: []Warning{},
	}
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []string
	)
	for _, sec := range sections {
		sec := sec
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					mu.Lock()
					errs = append(errs, sec.name+": 内部错误")
					mu.Unlock()
				}
			}()
			cctx, cancel := context.WithTimeout(ctx, sec.timeout)
			defer cancel()
			if err := sec.run(cctx, &s); err != nil {
				mu.Lock()
				errs = append(errs, sec.name+": "+cleanError(err))
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	s.DurationMS = time.Since(start).Milliseconds()
	s.Errors = errs
	s.OK = anyCategoryAvailable(s)
	s.Warnings = BuildWarnings(s, nil)
	s.At = time.Now().Format(time.RFC3339)
	return s
}

// anyCategoryAvailable 判断本轮是否至少拿到一类事实（决定顶层 ok）。
func anyCategoryAvailable(s Snapshot) bool {
	return s.GPUsAvailable || s.DisksAvailable || s.Power.Available || s.Network.Available ||
		s.Session.Available || s.Virtualization.Available || s.Security.Available || s.Audio.Available
}

// cleanError 把错误压成单行短文本（错误信息可能带换行，进 API 前统一收拾一下）。
func cleanError(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	buf := make([]rune, 0, len(msg))
	for _, r := range msg {
		if r == '\n' || r == '\r' {
			r = ' '
		}
		buf = append(buf, r)
	}
	if len(buf) > 160 {
		buf = append(buf[:160], '…')
	}
	return string(buf)
}
