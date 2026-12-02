package boundary

import (
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/ruleengine"
)

// T74 场景 B：系统墙钟跳变（NTP 校时/手工改时间；不真改系统时钟）。
//
// 与「睡眠」的区别：睡眠是墙钟与单调时钟同步前进（真实时间过去了）；跳变是墙钟
// 单独突变（真实只过了几秒）。规则引擎是墙钟语义，跳变会造成「漏触发/重复触发」；
// 租约截止时间用 core.RebaseLeaseDeadlines 按真实流逝时间校正（见 cmd/arbiter 接线）。

// 向前跳 +2h（真实只过几秒）：09:00 那次 tick 之后，10:00/11:00 的触发分钟被跳过，
// 醒来那次 tick 不补触发（墙钟语义），下一次自然触发是次日。
func TestForwardJumpSkipsRuleMinute(t *testing.T) {
	at := time.Date(2026, 12, 2, 9, 0, 0, 0, time.Local)
	st := &core.State{Rules: []core.Rule{{
		ID: "r-1000", Name: "10 点提醒", Enabled: true,
		Trigger: core.RuleTrigger{Kind: core.RuleTriggerTime, At: "10:00"},
		Action:  core.RuleAction{Kind: core.RuleActionNotify, Message: "到点了"},
	}}}
	// 09:00 tick：未到触发分钟。
	if res := ruleengine.Advance(st, core.ProbeResult{}, at, nil); len(res.Fired) != 0 {
		t.Fatalf("09:00 不应触发：%+v", res.Fired)
	}
	// 09:01 时 NTP 把墙钟向前跳 2h → 下一次 tick 看到的 11:01 已越过 10:00。
	jumpTick := time.Date(2026, 12, 2, 11, 1, 0, 0, time.Local)
	if res := ruleengine.Advance(st, core.ProbeResult{}, jumpTick, nil); len(res.Fired) != 0 {
		t.Fatalf("越过触发分钟后不应补触发：%+v", res.Fired)
	}
	// 排期预测如实指向次日 10:00（不伪造一个“马上补触发”的时刻）。
	next, ok := ruleengine.NextFire(st.Rules[0].Trigger, jumpTick)
	if !ok || !next.Equal(time.Date(2026, 12, 3, 10, 0, 0, 0, time.Local)) {
		t.Fatalf("NextFire 应为次日 10:00：ok=%v next=%v", ok, next)
	}
}

// 向后跳 -30min（真实只过几秒）：不防护时，规则会在极短时间内重复触发
// （10:00 已触发一次，回拨到 09:30 后 minute 对 EveryMin 又命中）。
// T74 的防护在 ruleengine.CooldownOK：now 早于 lastFiredAt 时保守阻断。
func TestBackwardJumpDoesNotDuplicateRuleFire(t *testing.T) {
	// 模拟「从库里读出来的状态」：时间不带单调读数（落库再加载后就是这样）。
	last := localDay(2026, 12, 2, 10, 0)
	st := &core.State{Rules: []core.Rule{{
		ID: "r-every15", Name: "每 15 分钟", Enabled: true,
		Trigger: core.RuleTrigger{Kind: core.RuleTriggerTime, EveryMin: 15},
		Action:  core.RuleAction{Kind: core.RuleActionNotify, Message: "tick"},
		LastFiredAt: func() *core.Time {
			v := core.TimeOf(last)
			return &v
		}(),
		FireCount: 1,
	}}}

	// 不防护的对照组（直接看纯函数判定会重复命中）：sameMinute 挡不住不同分钟。
	if ruleengine.CooldownOK(&st.Rules[0], localDay(2026, 12, 2, 9, 30)) {
		// 若这里返回 true，说明防护没有生效 —— 测试必须失败。
		t.Fatal("回拨后 now 早于 lastFiredAt，冷却判定应阻断")
	}
	// 真实推进点：回拨到 09:30（minute 30 % 15 == 0 本来会命中）→ 被阻断，不重复触发。
	res := ruleengine.Advance(st, core.ProbeResult{}, localDay(2026, 12, 2, 9, 30), nil)
	if len(res.Fired) != 0 || st.Rules[0].FireCount != 1 {
		t.Fatalf("回拨后不应重复触发：fired=%d count=%d", len(res.Fired), st.Rules[0].FireCount)
	}
	// 墙钟追回到 lastFiredAt 之后：10:15 命中 EveryMin，正常触发。
	res = ruleengine.Advance(st, core.ProbeResult{}, localDay(2026, 12, 2, 10, 15), nil)
	if len(res.Fired) != 1 || st.Rules[0].FireCount != 2 {
		t.Fatalf("墙钟追上后应恢复触发：fired=%d count=%d", len(res.Fired), st.Rules[0].FireCount)
	}
}

// 向后跳让签到「已完成」的日期键对不上：跨午夜回拨会把昨天的窗口重新打开
// （今天 00:30 签完，回拨到昨天 23:30 → 昨天窗口又活了，会再拦人）。
// 这是墙钟回拨的固有限制：只记行为（审计可查 clock_jump），不做跨天补偿。
func TestBackwardJumpAcrossMidnightReopensSignin(t *testing.T) {
	window := core.Window{ID: "night", Title: "夜间签到", Days: []int{1, 2, 3, 4, 5, 6, 7}, Start: "23:00", End: "23:59", Enabled: true}
	st := &core.State{SigninWindows: []core.Window{window}}

	// 12-02 00:30：当天窗口早已结束 → 无生效窗口；这里模拟用户在 00:30 完成“今天”签到
	// （写一条 12-02 的记录，日期键来自墙钟）。
	entry := apibase.MarkSigninDone(st, "night", true, localDay(2026, 12, 2, 0, 30))
	if entry == nil || entry.Date != "2026-12-02" {
		t.Fatalf("应记录 12-02 的签到：%+v", entry)
	}

	// 墙钟回拨 1h 到 12-01 23:30：昨天 23:00–23:59 窗口重新生效，且 done 集合里
	// 没有 12-01 的记录 → 窗口重新拦人（固有限制）。
	back := localDay(2026, 12, 1, 23, 30)
	if w := apibase.CurrentSignin(st, back); w == nil || w.ID != "night" {
		t.Fatalf("跨午夜回拨后昨天的窗口会重新生效（已知限制）：%+v", w)
	}
	// 墙钟回到 12-02 00:30 之后：12-02 的记录命中，窗口不再拦人。
	recovered := localDay(2026, 12, 2, 0, 31)
	if w := apibase.CurrentSignin(st, recovered); w != nil {
		t.Fatalf("墙钟恢复后 12-02 已签到的窗口不应再拦人：%+v", w)
	}
}

// 签到窗口剩余分钟数随跳变改变：10:30 剩 30 分钟；回拨到 09:00 剩 120 分钟。
// 优先级打分（签到窗口紧迫度）会随墙钟跳变波动，属于墙钟语义，记录行为供排查。
func TestSigninWindowRemainingAcrossJump(t *testing.T) {
	st := &core.State{SigninWindows: []core.Window{
		{ID: "morning", Title: "早签到", Days: []int{3}, Start: "09:00", End: "11:00", Enabled: true},
	}}
	if got := apibase.SigninWindowRemainingMin(st, localDay(2026, 12, 2, 10, 30)); got != 30 {
		t.Fatalf("10:30 应剩 30 分钟，got %d", got)
	}
	if got := apibase.SigninWindowRemainingMin(st, localDay(2026, 12, 2, 9, 0)); got != 120 {
		t.Fatalf("回拨到 09:00 应剩 120 分钟，got %d", got)
	}
}

// 向后跳后 NextFire 仍指向同一天稍后的触发点：预测不会因为回拨而给出已过去的时刻。
func TestNextFireAfterBackwardJump(t *testing.T) {
	tr := core.RuleTrigger{Kind: core.RuleTriggerTime, At: "10:00"}
	next, ok := ruleengine.NextFire(tr, localDay(2026, 12, 2, 9, 30))
	if !ok || !next.Equal(localDay(2026, 12, 2, 10, 0)) {
		t.Fatalf("回拨到 09:30 后 NextFire 应为当天 10:00：ok=%v next=%v", ok, next)
	}
}
