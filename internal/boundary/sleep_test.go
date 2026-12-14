package boundary

import (
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/ruleengine"
)

// T74 场景 A：睡眠/唤醒。
//
// 测试口径（不真睡眠）：用注入的 now 模拟「机器睡了 30 分钟 / 2 小时」——对服务而言
// 只是下一次 tick 看到的墙钟（以及 Windows 上同样前进的单调时钟）多走了 30min/2h。
// 因此这里直接给纯函数传入跳变后的 now，不依赖真实时间流逝。

// 睡眠 30 分钟：60 分钟 TTL 的租约不应过期；再睡 2 小时（累计远超 TTL）→ 标过期；
// 宽限期过后持有进程还活着 → overrun（仍保留）；进程已死在标记过期后下一 tick 即释放。
func TestSleepLeaseTTLStillCountsAsElapsed(t *testing.T) {
	const grace = 60 * time.Minute
	alive := func(pid int) bool { return pid == 1234 }
	start := localDay(2026, 12, 2, 22, 0)
	expires := start.Add(time.Hour)
	leases := []core.Lease{{ID: "l1", TaskID: "t1", HolderPID: 1234, ExpiresAt: core.TimeOf(expires)}}

	// 睡 30min（22:30）：还没到期。
	kept, changed := core.MarkExpired(leases, start.Add(30*time.Minute), grace, alive)
	if changed || len(kept) != 1 || kept[0].Expired {
		t.Fatalf("睡 30min 后不应变化：changed=%v %+v", changed, kept)
	}

	// 再睡 2h（跨到次日 00:30）：TTL 按墙钟已过 → 标过期（仍占槽等宽限）。
	kept, changed = core.MarkExpired(kept, start.Add(2*time.Hour+30*time.Minute), grace, alive)
	if !changed || len(kept) != 1 || !kept[0].Expired || kept[0].ExpiredAt == nil {
		t.Fatalf("睡眠让墙钟越过 TTL 后应标过期：changed=%v %+v", changed, kept)
	}

	// 宽限期内（再过 30min）仍保留。
	kept, _ = core.MarkExpired(kept, start.Add(3*time.Hour), grace, alive)
	if len(kept) != 1 || !kept[0].Expired || kept[0].Overrun {
		t.Fatalf("宽限期内不应释放/overrun：%+v", kept)
	}

	// 宽限过后 + 进程活着 → overrun（服务不主动杀；用户要求）。
	kept, changed = core.MarkExpired(kept, start.Add(4*time.Hour), grace, alive)
	if !changed || len(kept) != 1 || !kept[0].Overrun {
		t.Fatalf("宽限过后持有者还活着应转 overrun 且保留：changed=%v %+v", changed, kept)
	}

	// 同样场景但进程已死 → 租约被回收（槽位释放）。
	dead := func(int) bool { return false }
	kept, changed = core.MarkExpired(kept, start.Add(5*time.Hour), grace, dead)
	if !changed || len(kept) != 0 {
		t.Fatalf("宽限过后持有者已死应释放：changed=%v %+v", changed, kept)
	}
}

// 睡眠后过期租约不允许续租：睡醒必须重新申请（Renew 的既有语义）。
func TestSleepExpiredLeaseCannotRenew(t *testing.T) {
	start := localDay(2026, 12, 2, 22, 0)
	l := &core.Lease{ID: "l1", ExpiresAt: core.TimeOf(start.Add(30 * time.Minute))}
	if err := core.Renew(l, time.Hour, start.Add(10*time.Minute)); err != nil {
		t.Fatalf("到期前应能续：%v", err)
	}
	// 睡了 2h 醒来：按墙钟已过期。
	wake := start.Add(2 * time.Hour)
	if err := core.Renew(l, time.Hour, wake); err == nil {
		t.Fatal("醒来后已过期的租约不应能续")
	}
}

// 睡眠跨越签到窗口：窗口 07:20–07:40，10:00 睡到 12:00 醒来 → 窗口已过，不得
// 把「睡过头的窗口」误标成今天已签到；窗口尾部 30 分钟宽限内醒来则允许补签。
func TestSleepSigninWindowNotPhantomCompleted(t *testing.T) {
	st := &core.State{SigninWindows: []core.Window{
		{ID: "s1", Title: "早签到", Days: []int{3}, Start: "07:20", End: "07:40", Enabled: true}, // 周三
	}}
	// 2026-12-02 是周三。
	awake := localDay(2026, 12, 2, 10, 0)
	if w := apibase.CurrentSignin(st, awake); w != nil {
		t.Fatalf("10:00 不应在 07:20–07:40 窗口内：%+v", w)
	}
	// 睡 2h 到 12:00：仍在窗口外。
	if w := apibase.CurrentSignin(st, awake.Add(2*time.Hour)); w != nil {
		t.Fatalf("睡醒 12:00 窗口应已结束：%+v", w)
	}
	// 窗口结束 2h 后补签：超出 30 分钟宽限 → 不记录（不能凭空多一条签到）。
	if entry := apibase.MarkSigninDone(st, "", true, awake.Add(2*time.Hour)); entry != nil {
		t.Fatalf("睡过头 2h 后不应补记签到：%+v", entry)
	}
	if len(st.SigninLog) != 0 {
		t.Fatalf("不应产生签到记录：%+v", st.SigninLog)
	}

	// 对照：窗口刚结束 10 分钟（07:50）醒来 → 宽限内允许补签，日期记为当天。
	st2 := &core.State{SigninWindows: []core.Window{
		{ID: "s1", Title: "早签到", Days: []int{3}, Start: "07:20", End: "07:40", Enabled: true},
	}}
	entry := apibase.MarkSigninDone(st2, "", true, localDay(2026, 12, 2, 7, 50))
	if entry == nil || entry.Date != "2026-12-02" {
		t.Fatalf("宽限内应能补签且日期为当天：%+v", entry)
	}
	// 补签后同一窗口今天不再拦人。
	if len(st2.SigninLog) != 1 || st2.SigninLog[0].OK != true {
		t.Fatalf("签到记录不对：%+v", st2.SigninLog)
	}
}

// 睡眠跨越课表时段：09:00–11:30 保留段，10:00 睡着、12:30 醒来 → 恢复后按空闲处理。
func TestSleepTimetablePolicyAfterWake(t *testing.T) {
	tt := &core.Timetable{Blocks: []core.Block{
		{ID: "b1", Days: []int{3}, Start: "09:00", End: "11:30", Policy: core.PolicyBusy},
	}}
	before := localDay(2026, 12, 2, 10, 0) // 周三 10:00
	if p, b := tt.PolicyAt(before); p != core.PolicyBusy || b == nil {
		t.Fatalf("睡眠前应在保留段：policy=%v block=%+v", p, b)
	}
	afterWake := localDay(2026, 12, 2, 12, 30)
	if p, b := tt.PolicyAt(afterWake); p != core.PolicyFree || b != nil {
		t.Fatalf("睡醒后应恢复空闲：policy=%v block=%+v", p, b)
	}
}

// 时间规则（At）：睡眠跨过触发分钟 → 醒来不补触发（墙钟语义，漏了就漏了），
// 排期预测 NextFire 指向下一个自然触发点（次日）。
func TestSleepRuleMissesWallClockMinute(t *testing.T) {
	at := localDay(2026, 12, 2, 9, 59)
	st := &core.State{Rules: []core.Rule{{
		ID: "r-1000", Name: "10 点提醒", Enabled: true,
		Trigger: core.RuleTrigger{Kind: core.RuleTriggerTime, At: "10:00"},
		Action:  core.RuleAction{Kind: core.RuleActionNotify, Message: "到点了"},
	}}}
	// 09:59 tick：不命中。
	if res := ruleengine.Advance(st, core.ProbeResult{}, at, nil); len(res.Fired) != 0 {
		t.Fatalf("09:59 不应触发：%+v", res.Fired)
	}
	// 机器 10:00 前入睡、10:30 醒来：醒来那次 tick 看到的分钟已过 → 不补触发。
	wake := localDay(2026, 12, 2, 10, 30)
	res := ruleengine.Advance(st, core.ProbeResult{}, wake, nil)
	if len(res.Fired) != 0 {
		t.Fatalf("睡过触发分钟后醒来不应补触发：%+v", res.Fired)
	}
	// 下一次自然触发是次日 10:00（预测层与引擎同一套判定）。
	next, ok := ruleengine.NextFire(st.Rules[0].Trigger, wake)
	if !ok || !next.Equal(localDay(2026, 12, 3, 10, 0)) {
		t.Fatalf("NextFire 应指向次日 10:00：ok=%v next=%v", ok, next)
	}
}

// cron 规则：同一分钟内的多次 tick（睡醒瞬间可能连跑两轮）只触发一次。
func TestCronRuleSameMinuteOnlyOnce(t *testing.T) {
	st := &core.State{Rules: []core.Rule{{
		ID: "r-cron", Name: "每 10 分钟", Enabled: true,
		Trigger: core.RuleTrigger{Kind: core.RuleTriggerTime, Cron: "*/10 * * * *"},
		Action:  core.RuleAction{Kind: core.RuleActionNotify, Message: "cron"},
	}}}
	first := localDay(2026, 12, 2, 10, 20)
	res := ruleengine.Advance(st, core.ProbeResult{}, first, nil)
	if len(res.Fired) != 1 || st.Rules[0].FireCount != 1 {
		t.Fatalf("10:20 应触发一次：fired=%d count=%d", len(res.Fired), st.Rules[0].FireCount)
	}
	// 同一分钟内的第二次 tick（例如睡醒后补偿轮询）→ 去重。
	res = ruleengine.Advance(st, core.ProbeResult{}, first.Add(30*time.Second), nil)
	if len(res.Fired) != 0 || st.Rules[0].FireCount != 1 {
		t.Fatalf("同一分钟不应重复触发：fired=%d count=%d", len(res.Fired), st.Rules[0].FireCount)
	}
	// 下一分钟（10:21，不命中 */10）不触发。
	if res := ruleengine.Advance(st, core.ProbeResult{}, first.Add(time.Minute), nil); len(res.Fired) != 0 {
		t.Fatalf("10:21 不应触发：%+v", res.Fired)
	}
	// 10:30 命中 → 再触发一次。
	res = ruleengine.Advance(st, core.ProbeResult{}, first.Add(10*time.Minute), nil)
	if len(res.Fired) != 1 || st.Rules[0].FireCount != 2 {
		t.Fatalf("10:30 应再触发：fired=%d count=%d", len(res.Fired), st.Rules[0].FireCount)
	}
}
