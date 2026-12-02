package ruleengine

import (
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// NextFire 计算时间触发规则的下一次触发时刻（T88 排期预测的「精确层」用）。
//
// 为什么需要它：规则引擎的 TriggerMatches 只回答「此刻命中吗」，而排期预测要回答
// 「下一次精确发生在什么时候」。这里复用同一套判定（dayAllowed / atMatches /
// ParseCron / EveryMin 表达式），**只做枚举，不新增 cron 语义**，所以不会出现
// 「预测说 09:30 触发、引擎实际 09:31 才触发」这类两套实现漂移。
//
// 语义：
//   - 只处理 Kind == core.RuleTriggerTime；probe / event 触发没有可预测的精确时间，
//     返回 ok=false（调用方据此跳过，而不是伪造一个时刻）。
//   - 返回严格晚于 after 的第一个触发分钟（秒/纳秒归零），与引擎「同一分钟只触发
//     一次」的分钟粒度一致。
//   - after 之前已经发生过的不再返回；到 after 所在分钟为止。
//   - 最多向后枚举 7 天：cron-lite 不支持「日/月」字段，星期与时刻的组合以周为周期，
//     7 天足以覆盖所有合法表达式；仍然找不到（例如 At 非法、EveryMin 超范围、
//     Days 全是非法值）返回 ok=false，绝不返回一个猜的时刻。
func NextFire(tr core.RuleTrigger, after time.Time) (time.Time, bool) {
	if tr.Kind != core.RuleTriggerTime {
		return time.Time{}, false
	}
	// 三选一：At / Cron / EveryMin；都没给 = 永不触发（与 TriggerMatches 一致）。
	if tr.At == "" && tr.Cron == "" && tr.EveryMin <= 0 {
		return time.Time{}, false
	}

	// cron 只在循环外解析一次（解析失败 = 永不触发，直接返回）。
	var spec *cronSpec
	if tr.At == "" && tr.Cron != "" {
		parsed, err := ParseCron(tr.Cron)
		if err != nil {
			return time.Time{}, false
		}
		spec = parsed
	}

	// 从 after 的下一分钟开始：触发器是分钟粒度，已经过去的这一分钟不重复返回。
	t := after.Truncate(time.Minute).Add(time.Minute)
	limit := t.AddDate(0, 0, 7)

	for ; t.Before(limit); t = t.Add(time.Minute) {
		if !dayAllowed(tr.Days, t) {
			continue
		}
		switch {
		case tr.At != "":
			// 与 TriggerMatches 的时间分支完全同一判定函数。
			if atMatches(tr.At, t) {
				return t, true
			}
		case spec != nil:
			// 与 TriggerMatches 的时间分支完全同一判定方法。
			if spec.Match(t) {
				return t, true
			}
		case tr.EveryMin > 0:
			// 与 TriggerMatches 的时间分支完全同一表达式。
			if t.Minute()%tr.EveryMin == 0 {
				return t, true
			}
		}
	}
	return time.Time{}, false
}
