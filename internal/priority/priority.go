// Package priority 是「任务优先级」的纯模型层：机器打分 + 人工钉住。
//
// 设计（详见 docs/PRIORITY.md）：
//   - 优先级档位是 P-1 / P0 / P1 / P2 / P3（P-1 最强，且只能人工设置）；
//   - 机器分 0..100 由 Score 按可解释的加减分因子算出，TierFor 把分数映射成档位；
//   - 人工钉住存在 core.Task.Priority（非空 = 显式，空 = 交给机器）；
//   - Effective 决定最终档位与来源（explicit / auto），P-1 永不自动产生；
//   - SortTasks 是下游「让路/排期」的唯一排序口径：先档位、再分数、再先到先得。
//
// 本包是**纯函数**：不读时钟、不碰存储、不写日志。时间与时段由调用方通过 Context
// 传入，这样单测与线上完全同一份实现，也不会因为跨请求缓存时间导致结果漂移。
package priority

import (
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// 权重表：调权重只改这里（docs/PRIORITY.md 有同一张表，改一处必须同步另一处）。
//
// 数值含义见各常量注释；Score 的每一条都会在 reasons 里留一行「因子 +N / -N」，
// 所以界面上永远能解释一个任务为什么被排到某个档位。
const (
	// WSigninKind 签到类任务（kind=signin 或标题含「签到」）的基础权重。
	WSigninKind = 50
	// WManual 人工建的任务（manual=true）的基础权重。
	WManual = 30
	// WPreapproved 预批准任务的权重（调度脚本声明过「不用再批」）。
	WPreapproved = 5
	// WSigninWindow 签到窗口即将结束（剩余 <15 分钟）的紧迫权重。
	WSigninWindow = 25
	// WAgingPer10Min 等待时长：每满 10 分钟加 5 分（连续折算，25 分钟 = 12 分）。
	WAgingPer10Min = 5
	// WAgingMax 等待时长的加分上限（60 分钟及以上封顶）。
	WAgingMax = 30
	// WShortTask 短任务（DurationMin < 10）的权重：占坑时间短，先放它。
	WShortTask = 10
	// WLongTask 长任务（DurationMin > 60）的权重：占坑久，往后放。
	WLongTask = -10
	// WWarningEach 每条告警/失败记录的扣分。
	WWarningEach = -5
	// WWarningMaxNeg 告警扣分的下限（最多扣 20 分）。
	WWarningMaxNeg = -20
	// WReservedNonManual 保留时段里非手动、非签到任务的扣分（把前台留给用户）。
	WReservedNonManual = -10

	// ScoreMin / ScoreMax 是最终分数的裁剪区间。
	ScoreMin = 0
	ScoreMax = 100

	// agingStepMinutes 是等待时长的一个计分步长。
	agingStepMinutes = 10
	// signinUrgentMinutes 是「签到窗口即将结束」的判定阈值（严格小于）。
	signinUrgentMinutes = 15
	// shortTaskMinutes / longTaskMinutes 是时长因子的两个阈值。
	shortTaskMinutes = 10
	longTaskMinutes  = 60
)

// TierPinned / TierHighest / TierLowest 是档位边界（P-1 只能人工）。
const (
	TierPinned = "P-1"
)

// tiers 是全部合法档位，顺序 = 强度从高到低（下标越小越优先）。
var tiers = []string{TierPinned, "P0", "P1", "P2", "P3"}

// tierRank 把档位转成「越小越优先」的序号；未知按 P2（与 core.PriorityRank 一致）。
func tierRank(tier string) int {
	for i, x := range tiers {
		if x == tier {
			return i
		}
	}
	return tierRank("P2")
}

// Source 是优先级的来源（写进 task.PrioritySource，UI 据此显示「钉住」标记）。
const (
	SourceAuto     = "auto"
	SourceExplicit = "explicit"
)

// Context 是打分的只读输入：时间、当前时段、签到窗口紧迫度。
//
// 零值合法：Now 为零值时不做 aging（等价于「刚建的任务」），Mode 为空按非保留时段，
// SigninWindowRemainingMin 为 0 表示「当前没有签到窗口」。
type Context struct {
	// Now 是打分基准时间（调用方注入，便于测试与确定性重放）。
	Now time.Time
	// Mode 是当前时间表时段：core.ModeAvailable / core.ModeReserved。
	Mode core.Mode
	// SigninWindowRemainingMin 是当前签到窗口剩余分钟；0 = 没有生效的签到窗口。
	SigninWindowRemainingMin int
	// SigninTitleCompat 对应 settings.signinTitleCompat（默认 false）：仅显式开启时
	// 标题含“签到”才按签到类计分/保留时段待遇（R3-V3 C15 / R2-14）。
	SigninTitleCompat bool
}

// Score 计算机器分（0..100）与可解释的加减分明细。
//
// reasons 与最终分数严格对应：每条形如「签到类 +50」「等待 25 分钟 +12」，
// 分数被裁剪时也会留一条说明（「分数裁剪到上限 100」）。
func Score(task core.Task, ctx Context) (int, []string) {
	score := 0
	var reasons []string
	add := func(points int, reason string) {
		score += points
		reasons = append(reasons, reason)
	}

	signin := IsSigninTaskWithCompat(task, ctx.SigninTitleCompat)
	if signin {
		add(WSigninKind, "签到类 +"+strconv.Itoa(WSigninKind))
	}
	if task.Manual {
		add(WManual, "手动任务 +"+strconv.Itoa(WManual))
	}
	if task.Preapproved {
		add(WPreapproved, "预批准 +"+strconv.Itoa(WPreapproved))
	}

	// 签到窗口只剩不到 15 分钟：再不做就错过了，给一档紧迫加分。
	if ctx.SigninWindowRemainingMin > 0 && ctx.SigninWindowRemainingMin < signinUrgentMinutes {
		add(WSigninWindow, "签到窗口剩余 "+strconv.Itoa(ctx.SigninWindowRemainingMin)+" 分钟 +"+strconv.Itoa(WSigninWindow))
	}

	// 等待时长（aging）：先到先得的机器化表达，封顶 30 分（60 分钟）。
	// 连续折算：每分钟值 0.5 分，向下取整 —— 25 分钟 = 12 分（12.5 取整），
	// 这样「每 10 分钟 +5」在不足一整步时也不会被吞掉。
	if minutes, ok := waitedMinutes(task, ctx.Now); ok && minutes > 0 {
		points := minutes * WAgingPer10Min / agingStepMinutes
		if points > WAgingMax {
			points = WAgingMax
		}
		if points > 0 {
			add(points, "等待 "+strconv.Itoa(minutes)+" 分钟 +"+strconv.Itoa(points))
		}
	}

	// 资源成本：短任务占坑短，长任务占坑长。
	switch {
	case task.DurationMin > 0 && task.DurationMin < shortTaskMinutes:
		add(WShortTask, "短任务（"+strconv.Itoa(task.DurationMin)+" 分钟）+"+strconv.Itoa(WShortTask))
	case task.DurationMin > longTaskMinutes:
		add(WLongTask, "长任务（"+strconv.Itoa(task.DurationMin)+" 分钟）"+strconv.Itoa(WLongTask))
	}

	// 失败/告警：有告警的任务更可能失败，降权但不至于归零。
	if n := len(task.Warnings); n > 0 {
		points := n * WWarningEach
		if points < WWarningMaxNeg {
			points = WWarningMaxNeg
		}
		add(points, "告警 "+strconv.Itoa(n)+" 条 "+strconv.Itoa(points))
	}

	// 保留时段：把前台留给用户，非手动、非签到的自动化任务降权。
	if ctx.Mode == core.ModeReserved && !task.Manual && !signin {
		add(WReservedNonManual, "保留时段 "+strconv.Itoa(WReservedNonManual))
	}

	// 裁到 [0,100]；裁剪本身也写进 reasons，避免「明细加起来对不上分数」。
	if score > ScoreMax {
		score = ScoreMax
		reasons = append(reasons, "分数裁剪到上限 "+strconv.Itoa(ScoreMax))
	} else if score < ScoreMin {
		score = ScoreMin
		reasons = append(reasons, "分数裁剪到下限 "+strconv.Itoa(ScoreMin))
	}
	return score, reasons
}

// IsSigninTask 是兼容入口（默认标题不授权：只认 kind=signin）。
// 需要 settings.signinTitleCompat 的调用方请用 IsSigninTaskWithCompat 或 core.IsSigninTask。
func IsSigninTask(task core.Task) bool {
	return core.IsSigninTask(&task, false)
}

// IsSigninTaskWithCompat 按统一口径判定签到类：kind=signin；仅 titleCompat 开启时
// 标题含“签到”也算（R3-V3 C15 / R2-14）。
func IsSigninTaskWithCompat(task core.Task, titleCompat bool) bool {
	return core.IsSigninTask(&task, titleCompat)
}

// TierFor 把机器分映射成档位：>=70 → P0，40..69 → P1，15..39 → P2，<15 → P3。
//
// 注意它**永远不会**返回 P-1：P-1 只能人工设置（见 Effective / NormalizeTier）。
func TierFor(score int) string {
	switch {
	case score >= 70:
		return "P0"
	case score >= 40:
		return "P1"
	case score >= 15:
		return "P2"
	default:
		return "P3"
	}
}

// NormalizeTier 规范化档位字符串：接受 P-1 / P0 / P1 / P2 / P3，
// 大小写与首尾空格容错；非法值返回 ("", false)。
func NormalizeTier(s string) (string, bool) {
	t := strings.ToUpper(strings.TrimSpace(s))
	for _, x := range tiers {
		if x == t {
			return x, true
		}
	}
	return "", false
}

// Effective 计算任务的最终档位与来源。
//
//   - task.Priority 非空且合法 → 视为人工钉住：tier = 规范化后的 Priority，
//     source = "explicit"；非法值忽略，退回机器判断（不因为脏数据把任务钉死在怪档位）。
//   - 否则 tier = TierFor(score)，source = "auto"。
//
// P-1 只能从 task.Priority 走到这里，自动路径永远不会产生 P-1。
func Effective(task core.Task, score int) (tier string, source string) {
	if t, ok := NormalizeTier(task.Priority); ok {
		return t, SourceExplicit
	}
	return TierFor(score), SourceAuto
}

// Enrich 返回填好「读时计算字段」的任务副本：分数 / 明细 / 最终档位 / 来源。
//
// 这些字段**不落库**（存储层只保存用户输入）：/api/state 与写接口的响应在返回前
// 用 Enrich 现场填充；不要把它用在做 Save 之前，否则会把某一次打分的快照固化。
func Enrich(task core.Task, ctx Context) core.Task {
	score, reasons := Score(task, ctx)
	tier, source := Effective(task, score)
	task.PriorityScore = score
	task.PriorityReasons = reasons
	task.PriorityTier = tier
	task.PrioritySource = source
	return task
}

// SortTasks 按「优先级事实」排序，返回新切片（不改调用方原切片的顺序）。
//
// 排序口径（阶段 1 只排序，不抢占）：
//  1. 最终档位升序（P-1 最强，P3 最弱）；
//  2. 同档按机器分降序；
//  3. 再按 CreatedAt 升序（先到先得）；
//  4. 最后按传入顺序（保证同分同刻时结果确定）。
//
// scores 以任务 ID 为键；缺失的按 0 分处理（只影响同档内的次序，不改变档位来源）。
func SortTasks(tasks []core.Task, scores map[string]int) []core.Task {
	out := make([]core.Task, len(tasks))
	copy(out, tasks)
	idx := make(map[string]int, len(out))
	for i := range out {
		idx[out[i].ID] = i
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		ta, _ := Effective(a, scores[a.ID])
		tb, _ := Effective(b, scores[b.ID])
		if ra, rb := tierRank(ta), tierRank(tb); ra != rb {
			return ra < rb
		}
		sa, sb := scores[a.ID], scores[b.ID]
		if sa != sb {
			return sa > sb
		}
		at, bt := a.CreatedAt.Std(), b.CreatedAt.Std()
		if !at.Equal(bt) {
			return at.Before(bt)
		}
		return idx[a.ID] < idx[b.ID]
	})
	return out
}

// CanPreempt 判定 requester 能否要求 holder 让路（T21 抢占阶段 1 的让路判定）。
//
// 与 SortTasks 用同一份「优先级事实」：先按 Context 现场算双方机器分，再用 Effective
// 取**生效档位**（人工钉住优先、否则分数映射），最后交给 core.CanPreemptWith 做唯一
// 的机械比较。这样 HTTP 层不需要知道「谁更高」的细节，也不会出现两套判定。
//
// 关键边界（在 core 里落地，这里只负责把档位/分数算对）：
//   - P-1 永不让路：它只能人工钉住，core.IsYieldable 会挡住；
//   - 签到 / 游戏 / 手动任务不让路；
//   - 同档看机器分，再同则先到先得。
func CanPreempt(requester, holder core.Task, ctx Context) bool {
	requesterScore, _ := Score(requester, ctx)
	holderScore, _ := Score(holder, ctx)
	requesterTier, _ := Effective(requester, requesterScore)
	holderTier, _ := Effective(holder, holderScore)
	return core.CanPreemptWith(&requester, &holder, requesterTier, holderTier, requesterScore, holderScore, ctx.SigninTitleCompat)
}

// waitedMinutes 返回任务已等待的整分钟数；Now 为零值或 CreatedAt 为零值时返回 ok=false。
func waitedMinutes(task core.Task, now time.Time) (int, bool) {
	if now.IsZero() || task.CreatedAt.IsZero() {
		return 0, false
	}
	d := now.Sub(task.CreatedAt.Std())
	if d <= 0 {
		return 0, true
	}
	return int(d / time.Minute), true
}
