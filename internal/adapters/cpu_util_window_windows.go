//go:build windows

package adapters

import (
	"context"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/safego"
)

// 每核利用率滚动窗口（T46）：放置建议要「避开近 30s 平均占用高的核」。
//
// 为什么单独维护：T45 的 CPUPerCorePct 是单次采样窗口（约 200ms）的平均，
// 只能说明「这一刻」；放一个任务上去要看最近半分钟的趋势。
//
// 采样策略：
//   - StartCoreUtilSampler 每 5s 用 NtQuerySystemInformation 采一次每核计数，
//     与上次计数求 delta 得到这 5s 的每核占用，放进 30s 窗口；
//   - 窗口最多保留 12 个样本（60s 覆盖，30s 裁剪），平均时只算窗口内的；
//   - 采样器没启动/样本不足时，Snapshot 里的每核瞬时值也会被记进窗口当兜底；
//   - recordCoreUtilLocked 有 5s 去重：queryCPU 的 1s 缓存不会被重复计入。
//
// 成本：每 5s 两次 WinAPI 调用，不读 GPU/内存/进程列表，可忽略不计。
const (
	coreUtilWindowDuration = 30 * time.Second
	coreUtilSampleInterval = 5 * time.Second
	coreUtilMaxSamples     = 12
)

type coreUtilSample struct {
	at      time.Time
	perCore []int
}

// coreUtilWindow 是 30s 每核利用率滚动窗口。
//
// 由 Probes.mu 保护：Snapshot 持锁调用 recordCoreUtilLocked；
// 后台采样器 sampleCoreUtilOnce 自己加锁。
type coreUtilWindow struct {
	samples   []coreUtilSample
	lastTimes []cpuTimes // 采样器的上一次每核计数（算 delta 用）
	appendAt  time.Time  // 最近一次入窗时间（去重用）
}

// recordCoreUtilLocked 把一次每核瞬时占用放进滚动窗口并返回窗口平均。
// 调用方必须已经持有 p.mu。
func (p *Probes) recordCoreUtilLocked(perCore []int) []int {
	if len(perCore) == 0 {
		return nil
	}
	p.util.append(perCore, time.Now())
	return p.util.avg(len(perCore))
}

// append 入窗：5s 内的重复调用直接忽略（避免把 1s 缓存的同一读数重复计入）。
func (w *coreUtilWindow) append(perCore []int, at time.Time) {
	if len(w.samples) > 0 && !w.appendAt.IsZero() && at.Sub(w.appendAt) < coreUtilSampleInterval {
		return
	}
	cp := append([]int(nil), perCore...)
	w.samples = append(w.samples, coreUtilSample{at: at, perCore: cp})
	w.appendAt = at
	w.prune(at)
}

// prune 裁掉 30s 之前的样本，并限制窗口长度。
func (w *coreUtilWindow) prune(now time.Time) {
	cut := 0
	for cut < len(w.samples) && now.Sub(w.samples[cut].at) > coreUtilWindowDuration {
		cut++
	}
	if cut > 0 {
		w.samples = append([]coreUtilSample(nil), w.samples[cut:]...)
	}
	if len(w.samples) > coreUtilMaxSamples {
		w.samples = w.samples[len(w.samples)-coreUtilMaxSamples:]
	}
}

// avg 返回窗口内每核平均占用（四舍五入）；窗口为空或无同长度样本时返回 nil。
func (w *coreUtilWindow) avg(n int) []int {
	if len(w.samples) == 0 || n <= 0 {
		return nil
	}
	sums := make([]int, n)
	cnts := make([]int, n)
	for _, s := range w.samples {
		if len(s.perCore) < n {
			continue
		}
		for i := 0; i < n; i++ {
			sums[i] += s.perCore[i]
			cnts[i]++
		}
	}
	out := make([]int, n)
	for i := range out {
		if cnts[i] > 0 {
			out[i] = (sums[i] + cnts[i]/2) / cnts[i]
		}
	}
	return out
}

// sampleCoreUtilOnce 采一次每核占用并放进滚动窗口。
func (p *Probes) sampleCoreUtilOnce() {
	cur, ok := queryPerCoreTimes()
	if !ok || len(cur) == 0 {
		return
	}
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.util.lastTimes) == len(cur) {
		if per := perCorePct([][]cpuTimes{p.util.lastTimes, cur}); len(per) > 0 {
			p.util.append(per, now)
		}
	}
	p.util.lastTimes = cur
}

// StartCoreUtilSampler 启动每核利用率采样协程（每 5s 一次，维护 30s 窗口）。
//
// ctx 取消即退出；重复调用会起多个协程，调用方只应调用一次。
// T76：单轮采样 panic 只记日志、不终止循环（WinAPI 调用异常不能让采样器永久停摆）。
func (p *Probes) StartCoreUtilSampler(ctx context.Context) {
	safego.Do("core-util-sample", p.sampleCoreUtilOnce) // 先存基准点，下一次才有 delta
	t := time.NewTicker(coreUtilSampleInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			safego.Do("core-util-sample", p.sampleCoreUtilOnce)
		}
	}
}
