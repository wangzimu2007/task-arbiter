package ruleengine

import (
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// at 构造一个本地时间点（与引擎一致，用 Local 时区）。
func nfAt(y int, mo time.Month, d, h, mi int) time.Time {
	return time.Date(y, mo, d, h, mi, 0, 0, time.Local)
}

// At "09:30"：同一天内取下一次；已经过了这一分钟就取次日。
func TestNextFireAt(t *testing.T) {
	tr := core.RuleTrigger{Kind: core.RuleTriggerTime, At: "09:30"}

	got, ok := NextFire(tr, nfAt(2026, 12, 2, 8, 0))
	if !ok || !got.Equal(nfAt(2026, 12, 2, 9, 30)) {
		t.Fatalf("08:00 之后应 09:30 触发：%v %v", got, ok)
	}

	// 正好在 09:30 这一分钟：引擎已经触发过，下一次是明天。
	got, ok = NextFire(tr, nfAt(2026, 12, 2, 9, 30))
	if !ok || !got.Equal(nfAt(2026, 12, 3, 9, 30)) {
		t.Fatalf("09:30 之后应次日 09:30：%v %v", got, ok)
	}

	// 跨天边界：23:59 → 次日 09:30。
	got, ok = NextFire(tr, nfAt(2026, 12, 2, 23, 59))
	if !ok || !got.Equal(nfAt(2026, 12, 3, 9, 30)) {
		t.Fatalf("23:59 之后应次日 09:30：%v %v", got, ok)
	}
}

// Days 过滤：只在周一触发时，从周三算下一次应落到下周一。
func TestNextFireAtDaysFilter(t *testing.T) {
	// 2026-12-02 是周三；只允许周一（1）。
	tr := core.RuleTrigger{Kind: core.RuleTriggerTime, At: "07:20", Days: []int{1}}
	got, ok := NextFire(tr, nfAt(2026, 12, 2, 10, 0))
	if !ok || !got.Equal(nfAt(2026, 12, 7, 7, 20)) {
		t.Fatalf("周三之后应下周一 07:20：%v %v", got, ok)
	}
	if got.Weekday() != time.Monday {
		t.Fatalf("应落在周一：%v", got.Weekday())
	}
}

// EveryMin：引擎语义是「分钟数 % N == 0」（每小时循环），必须与之一致。
func TestNextFireEveryMin(t *testing.T) {
	tr := core.RuleTrigger{Kind: core.RuleTriggerTime, EveryMin: 5}
	got, ok := NextFire(tr, nfAt(2026, 12, 2, 10, 3))
	if !ok || !got.Equal(nfAt(2026, 12, 2, 10, 5)) {
		t.Fatalf("10:03 之后应 10:05：%v %v", got, ok)
	}
	// 跨小时：10:58 → 11:00（不是 11:05）。
	got, ok = NextFire(tr, nfAt(2026, 12, 2, 10, 58))
	if !ok || !got.Equal(nfAt(2026, 12, 2, 11, 0)) {
		t.Fatalf("10:58 之后应 11:00：%v %v", got, ok)
	}
	// 跨天：23:59 → 次日 00:00。
	got, ok = NextFire(tr, nfAt(2026, 12, 2, 23, 59))
	if !ok || !got.Equal(nfAt(2026, 12, 3, 0, 0)) {
		t.Fatalf("23:59 之后应次日 00:00：%v %v", got, ok)
	}
}

// cron-lite：工作日 09:00 触发；周末之后应回到下周一。
func TestNextFireCron(t *testing.T) {
	tr := core.RuleTrigger{Kind: core.RuleTriggerTime, Cron: "0 9 * * 1-5"}
	// 2026-12-04 是周五，10:00 之后下一次是下周一 12-07 09:00。
	got, ok := NextFire(tr, nfAt(2026, 12, 4, 10, 0))
	if !ok || !got.Equal(nfAt(2026, 12, 7, 9, 0)) {
		t.Fatalf("周五之后应下周一 09:00：%v %v", got, ok)
	}
	// 步长写法 */10 在 09:03 之后应 09:10。
	tr2 := core.RuleTrigger{Kind: core.RuleTriggerTime, Cron: "*/10 9 * * *"}
	got, ok = NextFire(tr2, nfAt(2026, 12, 2, 9, 3))
	if !ok || !got.Equal(nfAt(2026, 12, 2, 9, 10)) {
		t.Fatalf("09:03 之后应 09:10：%v %v", got, ok)
	}
}

// 非时间触发 / 空触发 / 非法表达式：不伪造时刻，一律 ok=false。
func TestNextFireNotApplicable(t *testing.T) {
	cases := []core.RuleTrigger{
		{Kind: core.RuleTriggerProbe, Probe: "vramFreeGB", Op: core.RuleOpLT, Value: ptrFloat(1)},
		{Kind: core.RuleTriggerEvent, Event: core.RuleEventAcquire},
		{Kind: core.RuleTriggerTime},                              // 三选一全空
		{Kind: core.RuleTriggerTime, At: "25:99"},                 // 非法时刻
		{Kind: core.RuleTriggerTime, Cron: "bad"},                 // 非法 cron
		{Kind: core.RuleTriggerTime, At: "09:30", Days: []int{9}}, // 星期全部非法 → 永不触发
	}
	for i, tr := range cases {
		if got, ok := NextFire(tr, nfAt(2026, 12, 2, 8, 0)); ok {
			t.Fatalf("case %d 不该返回触发时刻：%v", i, got)
		}
	}
}

// 秒/纳秒必须归零：引擎按分钟判定，返回带秒的时间会误导调用方。
func TestNextFireMinutePrecision(t *testing.T) {
	tr := core.RuleTrigger{Kind: core.RuleTriggerTime, At: "09:30"}
	after := time.Date(2026, 12, 2, 8, 0, 30, 123456789, time.Local)
	got, ok := NextFire(tr, after)
	if !ok || got.Second() != 0 || got.Nanosecond() != 0 {
		t.Fatalf("应返回整分钟：%v %v", got, ok)
	}
}

func ptrFloat(v float64) *float64 { return &v }
