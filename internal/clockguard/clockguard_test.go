package clockguard

import (
	"testing"
	"time"
)

// fakeClocks 是独立可拨动的墙钟/单调时钟对：墙钟可以跳，单调时钟只走真实流逝。
type fakeClocks struct {
	wall time.Time
	mono time.Duration
}

func (f *fakeClocks) Wall() time.Time     { return f.wall }
func (f *fakeClocks) Mono() time.Duration { return f.mono }

// advance 模拟「真实流逝 d」：两个时钟都前进 d（睡眠/唤醒在 Windows 上就是这种形态）。
func (f *fakeClocks) advance(d time.Duration) {
	f.wall = f.wall.Add(d)
	f.mono += d
}

// jumpWall 只拨墙钟（NTP 校时/手工改时间）。
func (f *fakeClocks) jumpWall(d time.Duration) { f.wall = f.wall.Add(d) }

// newGuard 用假时钟构造 Guard。
func newGuard(f *fakeClocks) *Guard {
	return New(f.Wall, f.Mono, DefaultThreshold)
}

// 正常流逝（含 Windows 睡眠：墙钟与单调时钟同量前进）不应报跳变。
func TestNoJumpOnNormalAdvanceAndSleep(t *testing.T) {
	f := &fakeClocks{wall: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)}
	g := newGuard(f)
	if _, ok := g.Sample(); ok {
		t.Fatal("第一次采样只建立基准，不应报跳变")
	}
	// 普通 60s tick。
	f.advance(60 * time.Second)
	if j, ok := g.Sample(); ok {
		t.Fatalf("正常流逝不应报跳变：%+v", j)
	}
	// 模拟睡眠 2h：Windows 的单调读数含待机时间，两个读数同量前进 → 不是跳变。
	f.advance(2 * time.Hour)
	if j, ok := g.Sample(); ok {
		t.Fatalf("睡眠唤醒（墙钟与单调时钟同步前进）不应报跳变：%+v", j)
	}
}

// 向前跳 +2h：Delta 精确等于跳变量，方向 Forward。
func TestForwardJumpDetected(t *testing.T) {
	f := &fakeClocks{wall: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)}
	g := newGuard(f)
	g.Sample()

	f.advance(60 * time.Second) // 正常 60s
	f.jumpWall(2 * time.Hour)   // NTP 校时向前跳 2h
	j, ok := g.Sample()
	if !ok || j.Reset {
		t.Fatalf("应检测到向前跳变：ok=%v jump=%+v", ok, j)
	}
	if !j.Forward || j.Backward() {
		t.Fatalf("方向应为 Forward：%+v", j)
	}
	if j.Delta != 2*time.Hour {
		t.Fatalf("Delta 应为 2h，got %v", j.Delta)
	}
	if !j.At.Equal(f.wall) {
		t.Fatalf("At 应是跳变后的墙钟读数，got %v want %v", j.At, f.wall)
	}

	// 同一跳变不能重复上报：下一次采样应恢复安静。
	f.advance(60 * time.Second)
	if j2, ok := g.Sample(); ok {
		t.Fatalf("跳变已锚定，下一次正常采样不应重复上报：%+v", j2)
	}
}

// 向后跳 -30min：Delta 为负，Backward=true。
func TestBackwardJumpDetected(t *testing.T) {
	f := &fakeClocks{wall: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)}
	g := newGuard(f)
	g.Sample()

	f.advance(60 * time.Second)
	f.jumpWall(-30 * time.Minute)
	j, ok := g.Sample()
	if !ok || !j.Backward() {
		t.Fatalf("应检测到向后跳变：ok=%v jump=%+v", ok, j)
	}
	if j.Delta != -30*time.Minute {
		t.Fatalf("Delta 应为 -30m，got %v", j.Delta)
	}
	if j.Forward {
		t.Fatalf("向后跳变 Forward 必须为 false：%+v", j)
	}
}

// 阈值内的漂移（NTP slew / 时钟精度）不报，只重新锚定。
func TestBelowThresholdIgnored(t *testing.T) {
	f := &fakeClocks{wall: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)}
	g := newGuard(f)
	g.Sample()

	f.advance(time.Minute)
	f.jumpWall(1 * time.Second) // 1s < 2s 阈值
	if j, ok := g.Sample(); ok {
		t.Fatalf("阈值内漂移不应报跳变：%+v", j)
	}
	// 重新锚定后，再发生一次真正的 5s 跳变仍要被发现（不是累积成 6s 才算）。
	f.advance(time.Minute)
	f.jumpWall(5 * time.Second)
	j, ok := g.Sample()
	if !ok || j.Delta != 5*time.Second {
		t.Fatalf("应检测到 5s 跳变：ok=%v jump=%+v", ok, j)
	}
}

// 单调读数回退：标 Reset、Delta=0，调用方不得据此平移截止时间。
func TestMonotonicReset(t *testing.T) {
	f := &fakeClocks{wall: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)}
	g := newGuard(f)
	g.Sample()

	f.wall = f.wall.Add(time.Minute)
	f.mono = -time.Second // 单调读数回退
	j, ok := g.Sample()
	if !ok || !j.Reset {
		t.Fatalf("单调回退应报 Reset：ok=%v jump=%+v", ok, j)
	}
	if j.Delta != 0 {
		t.Fatalf("Reset 时不应给出可疑 Delta，got %v", j.Delta)
	}

	// 恢复后重新建立基准，工作正常。
	f.advance(time.Minute)
	if _, ok := g.Sample(); ok {
		t.Fatal("Reset 后正常流逝不应再报跳变")
	}
}

// 阈值为 0 时回落默认值；自定义阈值生效。
func TestThresholdOverride(t *testing.T) {
	if got := New(time.Now, func() time.Duration { return 0 }, 0).Threshold(); got != DefaultThreshold {
		t.Fatalf("threshold<=0 应回落默认值，got %v", got)
	}
	f := &fakeClocks{wall: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)}
	g := New(f.Wall, f.Mono, 10*time.Minute) // 10min 阈值
	g.Sample()
	f.advance(time.Minute)
	f.jumpWall(5 * time.Minute) // < 10min
	if _, ok := g.Sample(); ok {
		t.Fatal("自定义阈值内的跳变不应上报")
	}
}

// nil Guard 是安全的（调用方没接线时 tick 不应 panic）。
func TestNilGuardSafe(t *testing.T) {
	var g *Guard
	if _, ok := g.Sample(); ok {
		t.Fatal("nil Guard 不应报跳变")
	}
	if got := g.Threshold(); got != DefaultThreshold {
		t.Fatalf("nil Guard 阈值应为默认值，got %v", got)
	}
}

// System() 用真实时钟：连续两次采样不应误报（间隔只有微秒级）。
func TestSystemGuardQuiet(t *testing.T) {
	g := System()
	if _, ok := g.Sample(); ok {
		t.Fatal("System 第一次采样不应报跳变")
	}
	time.Sleep(10 * time.Millisecond)
	if j, ok := g.Sample(); ok {
		t.Fatalf("真实时钟 10ms 内不应报跳变：%+v", j)
	}
}
