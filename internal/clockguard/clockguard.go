// Package clockguard 用「墙钟 + 单调时钟」两个读数检测系统墙钟跳变。
//
// 为什么需要它：项目里大量时间事实是**墙钟**（租约 expiresAt、规则 lastFiredAt、
// 签到窗口、备份文件名……）。墙钟会被 NTP 校时、手工改时间、虚拟机快照回滚改变，
// 而 Go 的 time.Time 在跨进程/落库后会丢掉单调读数（core.Time 序列化成无时区字符串），
// 于是「TTL 到期」这类判断只剩墙钟差。一次 +2h 的向前跳变会把还没到期的租约判成
// 过期；一次 -30min 的向后跳变会让已到期的租约继续占着槽位。
//
// 本包只做**测量**，不改变任何时间语义：调用方决定检测到跳变后做什么（本项目的
// 做法见 cmd/arbiter：租约截止时间按跳变量平移，让 TTL 仍是「真实流逝时间」；
// 规则触发/时间表仍保持墙钟语义，因为用户看到的就是墙钟）。
//
// 关键平台事实（决定睡眠/唤醒不会被误报成跳变）：
//   - Windows：Go 的单调读数取自 KUSER_SHARED_DATA 的 interrupt time（含待机/休眠
//     时间），睡眠 2 小时后墙钟和单调时钟都前进 2h，漂移≈0 → 不报跳变。
//     租约 TTL 在睡眠期间照常消耗（这是预期：用户感知的是墙钟时间）。
//   - Linux：CLOCK_MONOTONIC 不含待机时间，睡眠会被测成向前漂移。本项目主目标是
//     Windows 服务，非 Windows 上该信号只能当作「疑似跳变/睡眠」提示。
//
// 设计取舍：
//   - 阈值内的小漂移（NTP slew、时钟精度误差）不报，只重新锚定，避免每 60s 刷一条
//     噪音审计；阈值默认 2s，可用 New 覆盖。
//   - 跳变判定是「相对上一次采样」的漂移，不是绝对时钟源；因此检测粒度 = 调用间隔。
//     生产在 60s 的过期清理 tick 里采样，一次 ±2s 以内的跳变不会造成可见影响。
//   - 单调读数回退（理论上不该发生，虚拟化/恢复场景可能有）单独标 Reset：
//     此时无法计算可信 delta，调用方只能记日志、不能据此平移任何截止时间。
package clockguard

import "time"

// DefaultThreshold 是判定「墙钟跳变」的最小漂移量。
//
// 2s 的依据：正常 NTP 是 slew（每秒几十毫秒以内）或小步进（通常 <1s），
// 2s 以上的突变只会来自改时间/恢复快照/严重校时，值得记一条审计。
const DefaultThreshold = 2 * time.Second

// Jump 描述一次墙钟跳变。
type Jump struct {
	// At 是检测到跳变时读到的墙钟时间（跳变后的值）。
	At time.Time
	// Delta 是「墙钟多走的量」：正数=墙钟向前跳，负数=墙钟向后跳。
	// 例如墙钟从 10:00 跳到 12:00 而单调时钟只走了 10s，则 Delta≈+1h59m50s。
	Delta time.Duration
	// Forward 是方向（Delta>0）。
	Forward bool
	// Reset 为 true 表示单调读数回退、无法计算可信 Delta（此时 Delta=0）。
	Reset bool
}

// Backward 报告是否向后跳变（Delta<0 且不是 Reset）。
func (j Jump) Backward() bool { return !j.Reset && j.Delta < 0 }

// Guard 是并发不安全的采样器：只应由一个循环（本项目是 60s 过期清理 tick）调用。
// 需要并发时由调用方加锁或每个循环各持一个。
type Guard struct {
	wall      func() time.Time
	mono      func() time.Duration
	threshold time.Duration

	started  bool
	lastWall time.Time
	lastMono time.Duration
}

// New 用注入的两个时钟构造 Guard。
//
//   - wall：墙钟（生产 time.Now；单测用拨动的假时钟）；
//   - mono：单调读数，只需单调递增、起点任意（生产用 time.Since(start)；
//     单测用可独立拨动的假读数）；
//   - threshold：判定阈值，<=0 时用 DefaultThreshold。
//
// 两个注入点分开是刻意的：单测要能独立拨动墙钟（模拟 NTP 跳变）与单调时钟
// （模拟真实流逝/睡眠），不会因为同一个假时钟而永远测不出漂移。
func New(wall func() time.Time, mono func() time.Duration, threshold time.Duration) *Guard {
	if threshold <= 0 {
		threshold = DefaultThreshold
	}
	return &Guard{wall: wall, mono: mono, threshold: threshold}
}

// System 返回真实系统时钟的 Guard：墙钟 time.Now，单调读数 time.Since(构造时刻)。
//
// time.Since 在 Go 里优先使用单调读数（不随墙钟跳变），正适合做参考。
func System() *Guard {
	start := time.Now()
	return New(time.Now, func() time.Duration { return time.Since(start) }, DefaultThreshold)
}

// Threshold 返回生效阈值（测试/日志用）。
func (g *Guard) Threshold() time.Duration {
	if g == nil {
		return DefaultThreshold
	}
	return g.threshold
}

// Sample 采一次两个时钟，返回是否检测到跳变。
//
// 第一次调用只建立基准、永远返回 (zero, false)。此后每次：
//
//	monoDelta := mono - lastMono
//	wallDelta := wall - lastWall
//	drift     := wallDelta - monoDelta
//
// |drift| >= threshold 视为跳变，返回 Jump{Delta: drift} 并重新锚定；
// 否则视为正常，只重新锚定（NTP 的正常 slew 不应累积成误报）。
// 单调读数回退时返回 Jump{Reset: true}，不给出 Delta。
func (g *Guard) Sample() (Jump, bool) {
	if g == nil || g.wall == nil || g.mono == nil {
		return Jump{}, false
	}
	wall := g.wall()
	mono := g.mono()
	if !g.started {
		g.started = true
		g.lastWall = wall
		g.lastMono = mono
		return Jump{}, false
	}
	monoDelta := mono - g.lastMono
	wallDelta := wall.Sub(g.lastWall)
	// 先更新锚点：无论是否跳变，下一次都以本次读数为基准，避免同一跳变重复上报。
	g.lastWall = wall
	g.lastMono = mono

	if monoDelta < 0 {
		return Jump{At: wall, Reset: true}, true
	}
	drift := wallDelta - monoDelta
	switch {
	case drift >= g.threshold:
		return Jump{At: wall, Delta: drift, Forward: true}, true
	case drift <= -g.threshold:
		return Jump{At: wall, Delta: drift, Forward: false}, true
	}
	return Jump{}, false
}
