package ruleengine

import (
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// ---------- 夹具 ----------

// testNow 是固定时间（2026-11-30 周一 10:00）。
func testNow() time.Time { return time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local) }

func goodProbe() core.ProbeResult {
	return core.ProbeResult{
		VramTotalGB: 24, VramUsedGB: 4, VramUtilPct: 10, VramOK: true,
		RamTotalGB: 64, RamFreeGB: 48, RamLoadPct: 20, RamOK: true,
		CPUUtilPct: 10, CPUOK: true, ForegroundOK: true,
	}
}

func freeState() *core.State {
	return &core.State{
		SchemaVersion: 1,
		Resources:     map[string]core.Resource{"gpu": {Capacity: 2}, "cpu": {Capacity: 4}, "foreground": {Capacity: 1}},
		Timetable:     core.Timetable{DefaultPolicy: core.PolicyFree},
	}
}

func ptr(f float64) *float64 { return &f }

// validRule 返回一条已规范化的规则（name/id 由调用方给）。
func validRule(id, name string, tr core.RuleTrigger, action core.RuleAction) core.Rule {
	return core.Rule{ID: id, Name: name, Enabled: true, Trigger: tr, Action: action}
}

// mustNormalize 规范化并断言无误。
func mustNormalize(t *testing.T, r core.Rule) core.Rule {
	t.Helper()
	out, err := Normalize(r, testNow())
	if err != nil {
		t.Fatalf("规则应合法：%v", err)
	}
	return out
}

// eventKinds 返回审计事件 kind 列表。
func eventKinds(evs []AuditEvent) []string {
	out := make([]string, 0, len(evs))
	for _, e := range evs {
		out = append(out, e.Kind)
	}
	return out
}

// okTrigger 是「事件触发」的最小合法触发源（测试里当占位基线用）。
func okTrigger() core.RuleTrigger {
	return core.RuleTrigger{Kind: core.RuleTriggerEvent, Event: core.RuleEventAcquire}
}

// ---------- 校验 ----------

func TestNormalizeValid(t *testing.T) {
	// probe 触发 + notify
	r := mustNormalize(t, validRule("r1", "显存不够", core.RuleTrigger{
		Kind: core.RuleTriggerProbe, Probe: "vramFreeGB", Op: core.RuleOpLT, Value: ptr(5),
	}, core.RuleAction{Kind: core.RuleActionNotify, Message: "显存不足"}))
	if r.CooldownSeconds != 0 { // 规范层不补默认冷却（默认值在 API 层给）
		t.Fatalf("Normalize 不应补冷却：%d", r.CooldownSeconds)
	}
	if r.CreatedAt.IsZero() || r.UpdatedAt.IsZero() {
		t.Fatalf("应补时间戳")
	}
	// time 触发：三种写法各一
	for _, tr := range []core.RuleTrigger{
		{Kind: core.RuleTriggerTime, At: "09:30"},
		{Kind: core.RuleTriggerTime, Cron: "*/5 * * * *"},
		{Kind: core.RuleTriggerTime, EveryMin: 10, Days: []int{3, 1, 1}},
	} {
		mustNormalize(t, validRule("r", "时间", tr, core.RuleAction{Kind: core.RuleActionNotify, Message: "x"}))
	}
	// event 触发
	mustNormalize(t, validRule("r", "事件", core.RuleTrigger{
		Kind: core.RuleTriggerEvent, Event: core.RuleEventTaskDone,
	}, core.RuleAction{Kind: core.RuleActionNotify, Message: "x"}))
	// queue_task 默认值
	q := mustNormalize(t, validRule("r", "建任务", core.RuleTrigger{
		Kind: core.RuleTriggerEvent, Event: core.RuleEventAcquire,
	}, core.RuleAction{Kind: core.RuleActionQueueTask}))
	if q.Action.TaskKind != "file" || q.Action.DurationMin != 30 || q.Action.Resources["cpu"] != 1 {
		t.Fatalf("queue_task 默认值不对：%+v", q.Action)
	}
}

func TestNormalizeRejects(t *testing.T) {
	cases := []struct {
		name string
		rule core.Rule
		want string
	}{
		{"没名字", validRule("r", " ", okTrigger(), core.RuleAction{Kind: core.RuleActionNotify, Message: "x"}), "name"},
		{"未知动作（执行命令不允许）", validRule("r", "n", okTrigger(),
			core.RuleAction{Kind: "exec", Message: "rm -rf /"}), "action.kind"},
		{"shell 动作", validRule("r", "n", okTrigger(),
			core.RuleAction{Kind: "shell"}), "action.kind"},
		{"未知触发", validRule("r", "n", core.RuleTrigger{Kind: "magic"},
			core.RuleAction{Kind: core.RuleActionNotify, Message: "x"}), "trigger.kind"},
		{"探针未知", validRule("r", "n", core.RuleTrigger{
			Kind: core.RuleTriggerProbe, Probe: "gpuTemp", Op: core.RuleOpGT, Value: ptr(1),
		}, core.RuleAction{Kind: core.RuleActionNotify, Message: "x"}), "trigger.probe"},
		{"缺阈值", validRule("r", "n", core.RuleTrigger{
			Kind: core.RuleTriggerProbe, Probe: "cpuPct", Op: core.RuleOpGT,
		}, core.RuleAction{Kind: core.RuleActionNotify, Message: "x"}), "trigger.value"},
		{"非法运算符", validRule("r", "n", core.RuleTrigger{
			Kind: core.RuleTriggerProbe, Probe: "cpuPct", Op: "approx", Value: ptr(1),
		}, core.RuleAction{Kind: core.RuleActionNotify, Message: "x"}), "trigger.op"},
		{"坏 cron", validRule("r", "n", core.RuleTrigger{
			Kind: core.RuleTriggerTime, Cron: "* * *",
		}, core.RuleAction{Kind: core.RuleActionNotify, Message: "x"}), "cron"},
		{"cron 日字段", validRule("r", "n", core.RuleTrigger{
			Kind: core.RuleTriggerTime, Cron: "0 9 1 * *",
		}, core.RuleAction{Kind: core.RuleActionNotify, Message: "x"}), "cron-lite"},
		{"时间触发两个参数", validRule("r", "n", core.RuleTrigger{
			Kind: core.RuleTriggerTime, At: "09:00", EveryMin: 5,
		}, core.RuleAction{Kind: core.RuleActionNotify, Message: "x"}), "恰好给一个"},
		{"坏 at", validRule("r", "n", core.RuleTrigger{
			Kind: core.RuleTriggerTime, At: "25:99",
		}, core.RuleAction{Kind: core.RuleActionNotify, Message: "x"}), "trigger.at"},
		{"坏星期", validRule("r", "n", core.RuleTrigger{
			Kind: core.RuleTriggerTime, At: "09:00", Days: []int{8},
		}, core.RuleAction{Kind: core.RuleActionNotify, Message: "x"}), "days"},
		{"未知事件", validRule("r", "n", core.RuleTrigger{
			Kind: core.RuleTriggerEvent, Event: "explode",
		}, core.RuleAction{Kind: core.RuleActionNotify, Message: "x"}), "trigger.event"},
		{"通知空正文", validRule("r", "n", okTrigger(),
			core.RuleAction{Kind: core.RuleActionNotify}), "message"},
		{"资源未知", validRule("r", "n", okTrigger(),
			core.RuleAction{Kind: core.RuleActionQueueTask, Resources: map[string]int{"disk": 1}}), "resources"},
		{"时长非法", validRule("r", "n", okTrigger(),
			core.RuleAction{Kind: core.RuleActionQueueTask, DurationMin: 9999}), "durationMin"},
		{"优先级非法", validRule("r", "n", okTrigger(),
			core.RuleAction{Kind: core.RuleActionQueueTask, Priority: "P9"}), "priority"},
		{"冷却过大", func() core.Rule {
			r := validRule("r", "n", okTrigger(), core.RuleAction{Kind: core.RuleActionNotify, Message: "x"})
			r.CooldownSeconds = core.MaxRuleCooldownSeconds + 1
			return r
		}(), "cooldownSeconds"},
		{"条件太多", func() core.Rule {
			r := validRule("r", "n", okTrigger(), core.RuleAction{Kind: core.RuleActionNotify, Message: "x"})
			for i := 0; i <= core.MaxRuleConditions; i++ {
				r.Conditions = append(r.Conditions, core.RuleCondition{Kind: core.ConditionMode, Metric: "available"})
			}
			return r
		}(), "conditions"},
		{"未知条件", validRule("r", "n", okTrigger(),
			core.RuleAction{Kind: core.RuleActionNotify, Message: "x"}), ""}, // 占位，见下方单独断言
	}
	for _, c := range cases {
		if c.want == "" {
			continue
		}
		_, err := Normalize(c.rule, testNow())
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s：期望错误含 %q，got %v", c.name, c.want, err)
		}
	}
	// 未知条件单独构造（避免上面的占位 rule 带 nil 值混淆）
	r := validRule("r", "n", okTrigger(), core.RuleAction{Kind: core.RuleActionNotify, Message: "x"})
	r.Conditions = []core.RuleCondition{{Kind: "network"}}
	if _, err := Normalize(r, testNow()); err == nil || !strings.Contains(err.Error(), "condition.kind") {
		t.Fatalf("未知条件应报错：%v", err)
	}
	// pause 目标不存在
	r = validRule("r", "n", okTrigger(), core.RuleAction{
		Kind: core.RuleActionPauseRules, RuleIDs: []string{"rule-nope"},
	})
	if err := ValidateRuleTargets(nil, r.Action); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("pause 目标不存在应报错：%v", err)
	}
}

// ---------- 触发 ----------

func TestProbeTriggerAndFailClosed(t *testing.T) {
	st := freeState()
	r := mustNormalize(t, validRule("r1", "显存不足", core.RuleTrigger{
		Kind: core.RuleTriggerProbe, Probe: "vramFreeGB", Op: core.RuleOpLT, Value: ptr(5),
	}, core.RuleAction{Kind: core.RuleActionNotify, Message: "显存不足"}))
	r.CooldownSeconds = 600
	st.Rules = []core.Rule{r}
	now := testNow()

	// 24-20=4 < 5 → 触发
	p := goodProbe()
	p.VramUsedGB = 20
	res := Advance(st, p, now, nil)
	if len(res.Fired) != 1 || !res.Changed {
		t.Fatalf("应触发：%+v", res)
	}
	if st.Rules[0].LastFiredAt == nil || st.Rules[0].FireCount != 1 {
		t.Fatalf("应记录 LastFiredAt/FireCount：%+v", st.Rules[0])
	}
	if got := eventKinds(res.Events); len(got) < 2 || got[0] != KindRuleNotify {
		t.Fatalf("应产生通知 + rule_fired 审计事件：%v", got)
	}

	// 同一时刻再推进 → 冷却挡住
	res = Advance(st, p, now, nil)
	if len(res.Fired) != 0 {
		t.Fatalf("冷却期内不应再触发：%+v", res.Fired)
	}

	// 冷却过后仍满足 → 再触发
	res = Advance(st, p, now.Add(601*time.Second), nil)
	if len(res.Fired) != 1 {
		t.Fatalf("冷却过后应再触发：%+v", res.Fired)
	}

	// 探针不可用 → fail-closed，不触发
	st.Rules[0].LastFiredAt = nil
	bad := goodProbe()
	bad.VramOK = false
	res = Advance(st, bad, now, nil)
	if len(res.Fired) != 0 {
		t.Fatalf("探针不可用不应触发：%+v", res.Fired)
	}
}

func TestTimeTrigger(t *testing.T) {
	st := freeState()
	r := mustNormalize(t, validRule("r1", "每天十点", core.RuleTrigger{
		Kind: core.RuleTriggerTime, At: "10:00",
	}, core.RuleAction{Kind: core.RuleActionNotify, Message: "开工"}))
	r.CooldownSeconds = 0 // 只靠同分钟去重
	st.Rules = []core.Rule{r}
	now := testNow() // 10:00

	res := Advance(st, goodProbe(), now, nil)
	if len(res.Fired) != 1 {
		t.Fatalf("10:00 应触发：%+v", res.Fired)
	}
	// 同一分钟内第二次推进 → 去重
	res = Advance(st, goodProbe(), now.Add(30*time.Second), nil)
	if len(res.Fired) != 0 {
		t.Fatalf("同一分钟不应重复触发：%+v", res.Fired)
	}
	// 10:01 → 不是 at 时刻
	res = Advance(st, goodProbe(), now.Add(time.Minute), nil)
	if len(res.Fired) != 0 {
		t.Fatalf("10:01 不应触发：%+v", res.Fired)
	}
	// 明天 10:00 → 再次触发
	res = Advance(st, goodProbe(), now.Add(24*time.Hour), nil)
	if len(res.Fired) != 1 {
		t.Fatalf("次日 10:00 应再次触发：%+v", res.Fired)
	}
}

func TestTimeTriggerDays(t *testing.T) {
	st := freeState()
	// 只允许周二（2026-11-30 是周一）→ 不应触发
	r := mustNormalize(t, validRule("r1", "周二", core.RuleTrigger{
		Kind: core.RuleTriggerTime, At: "10:00", Days: []int{2},
	}, core.RuleAction{Kind: core.RuleActionNotify, Message: "x"}))
	st.Rules = []core.Rule{r}
	if res := Advance(st, goodProbe(), testNow(), nil); len(res.Fired) != 0 {
		t.Fatalf("周一不应命中周二规则：%+v", res.Fired)
	}
	// 周二 10:00 → 触发
	if res := Advance(st, goodProbe(), testNow().Add(24*time.Hour), nil); len(res.Fired) != 1 {
		t.Fatalf("周二 10:00 应触发：%+v", res.Fired)
	}
}

func TestEveryMinAndCron(t *testing.T) {
	st := freeState()
	every := mustNormalize(t, validRule("r-every", "每 5 分钟", core.RuleTrigger{
		Kind: core.RuleTriggerTime, EveryMin: 5,
	}, core.RuleAction{Kind: core.RuleActionNotify, Message: "tick"}))
	every.CooldownSeconds = 0
	st.Rules = []core.Rule{every}
	now := testNow() // 10:00
	if res := Advance(st, goodProbe(), now, nil); len(res.Fired) != 1 {
		t.Fatalf("每 5 分钟在 10:00 应触发：%+v", res.Fired)
	}
	if res := Advance(st, goodProbe(), now.Add(time.Minute), nil); len(res.Fired) != 0 {
		t.Fatalf("10:01 不应触发：%+v", res.Fired)
	}
	if res := Advance(st, goodProbe(), now.Add(5*time.Minute), nil); len(res.Fired) != 1 {
		t.Fatalf("10:05 应触发：%+v", res.Fired)
	}

	// cron：每分钟第 0 秒的 10 点整点（10:00 命中）
	st.Rules = []core.Rule{mustNormalize(t, validRule("r-cron", "cron", core.RuleTrigger{
		Kind: core.RuleTriggerTime, Cron: "0 10 * * *",
	}, core.RuleAction{Kind: core.RuleActionNotify, Message: "cron"}))}
	st.Rules[0].CooldownSeconds = 0
	if res := Advance(st, goodProbe(), now, nil); len(res.Fired) != 1 {
		t.Fatalf("cron 10:00 应触发：%+v", res.Fired)
	}
	if res := Advance(st, goodProbe(), now.Add(24*time.Hour), nil); len(res.Fired) != 1 {
		t.Fatalf("次日 cron 应触发：%+v", res.Fired)
	}
}

func TestEventTrigger(t *testing.T) {
	st := freeState()
	r := mustNormalize(t, validRule("r-ev", "任务完成通知", core.RuleTrigger{
		Kind: core.RuleTriggerEvent, Event: core.RuleEventTaskDone,
	}, core.RuleAction{Kind: core.RuleActionNotify, Message: "done"}))
	r.CooldownSeconds = 0
	st.Rules = []core.Rule{r}
	evs := []Event{{Kind: core.RuleEventTaskDone, TaskID: "task-1", TaskTitle: "出图"}}
	if res := Advance(st, goodProbe(), testNow(), nil); len(res.Fired) != 0 {
		t.Fatalf("没有事件不应触发：%+v", res.Fired)
	}
	if res := Advance(st, goodProbe(), testNow(), evs); len(res.Fired) != 1 {
		t.Fatalf("有匹配事件应触发：%+v", res.Fired)
	}
	// 别的事件不触发
	other := []Event{{Kind: core.RuleEventAcquire, TaskID: "task-2"}}
	st.Rules[0].LastFiredAt = nil
	if res := Advance(st, goodProbe(), testNow().Add(time.Hour), other); len(res.Fired) != 0 {
		t.Fatalf("不匹配事件不应触发：%+v", res.Fired)
	}
}

// ---------- 条件 ----------

func TestConditions(t *testing.T) {
	now := testNow()
	base := func(conds ...core.RuleCondition) *core.State {
		st := freeState()
		r := mustNormalize(t, validRule("r1", "条件", core.RuleTrigger{
			Kind: core.RuleTriggerEvent, Event: core.RuleEventAcquire,
		}, core.RuleAction{Kind: core.RuleActionNotify, Message: "x"}))
		r.Conditions = conds
		r.CooldownSeconds = 0
		st.Rules = []core.Rule{r}
		st.Tasks = []core.Task{{ID: "a", Status: core.TaskFailed}}
		st.Leases = []core.Lease{{ID: "l1", TaskID: "a"}}
		return st
	}
	evs := []Event{{Kind: core.RuleEventAcquire}}

	// probe 条件：cpuPct gt 90 → 实际 10 → 不触发
	st := base(core.RuleCondition{Kind: core.ConditionProbe, Metric: "cpuPct", Op: core.RuleOpGT, Value: ptr(90)})
	if res := Advance(st, goodProbe(), now, evs); len(res.Fired) != 0 {
		t.Fatalf("probe 条件不满足不应触发")
	}
	// probe 条件：cpuPct lt 50 → 触发
	st = base(core.RuleCondition{Kind: core.ConditionProbe, Metric: "cpuPct", Op: core.RuleOpLT, Value: ptr(50)})
	if res := Advance(st, goodProbe(), now, evs); len(res.Fired) != 1 {
		t.Fatalf("probe 条件满足应触发")
	}
	// 时间窗口：10:00-11:00 → 触发；11:00-12:00 → 不触发
	st = base(core.RuleCondition{Kind: core.ConditionTime, From: "10:00", To: "11:00"})
	if res := Advance(st, goodProbe(), now, evs); len(res.Fired) != 1 {
		t.Fatalf("时间窗口内应触发")
	}
	st = base(core.RuleCondition{Kind: core.ConditionTime, From: "11:00", To: "12:00"})
	if res := Advance(st, goodProbe(), now, evs); len(res.Fired) != 0 {
		t.Fatalf("时间窗口外不应触发")
	}
	// 时段：reserved（默认 free → 不命中）
	st = base(core.RuleCondition{Kind: core.ConditionMode, Metric: "reserved"})
	if res := Advance(st, goodProbe(), now, evs); len(res.Fired) != 0 {
		t.Fatalf("available 时段不应命中 reserved 条件")
	}
	st = base(core.RuleCondition{Kind: core.ConditionMode, Metric: "available"})
	if res := Advance(st, goodProbe(), now, evs); len(res.Fired) != 1 {
		t.Fatalf("available 时段应命中 available 条件")
	}
	// 任务计数：failed >= 1 → 触发
	st = base(core.RuleCondition{Kind: core.ConditionTaskCount, Metric: "failed", Op: core.RuleOpGTE, Value: ptr(1)})
	if res := Advance(st, goodProbe(), now, evs); len(res.Fired) != 1 {
		t.Fatalf("failed 计数条件应触发")
	}
	// 任务计数：approved >= 1 → 不触发
	st = base(core.RuleCondition{Kind: core.ConditionTaskCount, Metric: "approved", Op: core.RuleOpGTE, Value: ptr(1)})
	if res := Advance(st, goodProbe(), now, evs); len(res.Fired) != 0 {
		t.Fatalf("approved 计数为 0 不应触发")
	}
	// 租约数 = 1 → 触发
	st = base(core.RuleCondition{Kind: core.ConditionLease, Op: core.RuleOpEQ, Value: ptr(1)})
	if res := Advance(st, goodProbe(), now, evs); len(res.Fired) != 1 {
		t.Fatalf("租约数条件应触发")
	}
	// 多条件 AND：一个不满足 → 不触发
	st = base(
		core.RuleCondition{Kind: core.ConditionLease, Op: core.RuleOpEQ, Value: ptr(1)},
		core.RuleCondition{Kind: core.ConditionTaskCount, Metric: "approved", Op: core.RuleOpGTE, Value: ptr(1)},
	)
	if res := Advance(st, goodProbe(), now, evs); len(res.Fired) != 0 {
		t.Fatalf("AND 条件有一条不满足不应触发")
	}
}

// ---------- 动作 ----------

func TestActionQueueTask(t *testing.T) {
	st := freeState()
	r := mustNormalize(t, validRule("r1", "建图任务", core.RuleTrigger{
		Kind: core.RuleTriggerEvent, Event: core.RuleEventTaskDone,
	}, core.RuleAction{
		Kind: core.RuleActionQueueTask, TaskTitle: "批量出图", Resources: map[string]int{"gpu": 1},
	}))
	r.CooldownSeconds = 0
	st.Rules = []core.Rule{r}
	evs := []Event{{Kind: core.RuleEventTaskDone}}

	res := Advance(st, goodProbe(), testNow(), evs)
	if len(res.Fired) != 1 || !res.Changed {
		t.Fatalf("应触发：%+v", res)
	}
	if len(st.Tasks) != 1 {
		t.Fatalf("应创建 1 个任务：%d", len(st.Tasks))
	}
	task := st.Tasks[0]
	if task.Origin != RuleOriginPrefix+"r1" {
		t.Fatalf("任务应标记来源：%q", task.Origin)
	}
	if task.Status != core.TaskApproved {
		t.Fatalf("空闲时段规则建任务应 approved：%s", task.Status)
	}
	if task.Resources["gpu"] != 1 || task.DurationMin != 30 || task.Title != "批量出图" {
		t.Fatalf("任务字段不对：%+v", task)
	}

	// 同源去重：下一分钟再触发也不会建第二个任务
	res = Advance(st, goodProbe(), testNow().Add(time.Minute), evs)
	if len(st.Tasks) != 1 {
		t.Fatalf("同源任务在队列里时不应重复创建：%d", len(st.Tasks))
	}
	if len(res.Fired) != 1 {
		t.Fatalf("去重仍算一次触发（冷却启动）：%+v", res.Fired)
	}

	// 保留时段 → 规则建任务应 pending（和人工建任务一样要批准）
	st2 := freeState()
	st2.Timetable = core.Timetable{DefaultPolicy: core.PolicyBusy}
	st2.Rules = []core.Rule{r}
	Advance(st2, goodProbe(), testNow(), evs)
	if len(st2.Tasks) != 1 || st2.Tasks[0].Status != core.TaskPending {
		t.Fatalf("保留时段规则建任务应 pending：%+v", st2.Tasks)
	}
}

func TestActionPauseResume(t *testing.T) {
	st := freeState()
	pause := mustNormalize(t, validRule("r-pause", "暂停通知规则", core.RuleTrigger{
		Kind: core.RuleTriggerEvent, Event: core.RuleEventAcquire,
	}, core.RuleAction{Kind: core.RuleActionPauseRules, RuleIDs: []string{"r-notify"}}))
	pause.Priority = 10
	notify := mustNormalize(t, validRule("r-notify", "通知", core.RuleTrigger{
		Kind: core.RuleTriggerEvent, Event: core.RuleEventAcquire,
	}, core.RuleAction{Kind: core.RuleActionNotify, Message: "hi"}))
	notify.CooldownSeconds = 0
	st.Rules = []core.Rule{notify, pause}
	evs := []Event{{Kind: core.RuleEventAcquire}}

	res := Advance(st, goodProbe(), testNow(), evs)
	if len(res.Fired) != 1 || res.Fired[0].RuleID != "r-pause" {
		t.Fatalf("高优先级 pause 规则应先触发：%+v", res.Fired)
	}
	if st.Rules[0].Enabled {
		t.Fatalf("r-notify 应被暂停")
	}
	kinds := eventKinds(res.Events)
	found := false
	for _, k := range kinds {
		if k == KindRulePaused {
			found = true
		}
	}
	if !found {
		t.Fatalf("应写 rule_paused 审计事件：%v", kinds)
	}
	// 已暂停的规则不再触发
	res = Advance(st, goodProbe(), testNow().Add(time.Minute), evs)
	if len(res.Fired) != 0 {
		t.Fatalf("已暂停的规则不应触发：%+v", res.Fired)
	}

	// 恢复：resume 规则（"*" = 全部）
	resume := mustNormalize(t, validRule("r-resume", "恢复全部", core.RuleTrigger{
		Kind: core.RuleTriggerEvent, Event: core.RuleEventRelease,
	}, core.RuleAction{Kind: core.RuleActionResumeRules, RuleIDs: []string{"*"}}))
	resume.CooldownSeconds = 0
	st.Rules = append(st.Rules, resume)
	res = Advance(st, goodProbe(), testNow().Add(2*time.Minute), []Event{{Kind: core.RuleEventRelease}})
	if !st.Rules[0].Enabled {
		t.Fatalf("resume 规则应恢复 r-notify：%+v", st.Rules)
	}
	_ = res
}

func TestActionYield(t *testing.T) {
	st := freeState()
	// 两个运行中任务：P0 与 P3。规则应让 P3（最低优先级）让路。
	st.Tasks = []core.Task{
		{ID: "hi", Title: "高优先", Status: core.TaskRunning, Priority: "P0", Kind: "file",
			CreatedAt: core.TimeOf(testNow().Add(-time.Hour))},
		{ID: "lo", Title: "低优先", Status: core.TaskRunning, Priority: "P3", Kind: "file",
			CreatedAt: core.TimeOf(testNow().Add(-time.Hour))},
	}
	st.Leases = []core.Lease{
		{ID: "l-hi", TaskID: "hi", Resources: map[string]int{"gpu": 1}},
		{ID: "l-lo", TaskID: "lo", Resources: map[string]int{"gpu": 1}},
	}
	r := mustNormalize(t, validRule("r-yield", "让路", core.RuleTrigger{
		Kind: core.RuleTriggerEvent, Event: core.RuleEventAcquire,
	}, core.RuleAction{Kind: core.RuleActionYield}))
	r.CooldownSeconds = 0
	st.Rules = []core.Rule{r}
	evs := []Event{{Kind: core.RuleEventAcquire}}

	res := Advance(st, goodProbe(), testNow(), evs)
	if len(res.Fired) != 1 {
		t.Fatalf("应触发让路：%+v", res.Fired)
	}
	if st.Leases[1].YieldRequested == nil {
		t.Fatalf("应让 P3 任务让路：%+v", st.Leases)
	}
	if st.Leases[0].YieldRequested != nil {
		t.Fatalf("P0 不应被让路")
	}
	if st.Leases[1].YieldRequested.By != RuleOriginPrefix+"r-yield" {
		t.Fatalf("请求方应是规则：%q", st.Leases[1].YieldRequested.By)
	}
	found := false
	for _, k := range eventKinds(res.Events) {
		if k == "task_yield_requested" {
			found = true
		}
	}
	if !found {
		t.Fatalf("应写让路审计事件：%v", eventKinds(res.Events))
	}
	// 幂等：已有让路请求时不再触发
	st.Rules[0].LastFiredAt = nil
	res = Advance(st, goodProbe(), testNow().Add(time.Minute), evs)
	if len(res.Fired) != 0 {
		t.Fatalf("已有让路请求不应重复触发：%+v", res.Fired)
	}

	// 显式 taskId
	st.Leases[0].YieldRequested = nil
	st.Leases[1].YieldRequested = nil
	r2 := mustNormalize(t, validRule("r-yield2", "指定让路", core.RuleTrigger{
		Kind: core.RuleTriggerEvent, Event: core.RuleEventRelease,
	}, core.RuleAction{Kind: core.RuleActionYield, TaskID: "hi"}))
	st.Rules = []core.Rule{r2}
	Advance(st, goodProbe(), testNow().Add(2*time.Minute), []Event{{Kind: core.RuleEventRelease}})
	if st.Leases[0].YieldRequested == nil {
		t.Fatalf("显式 taskId 应命中指定任务")
	}
	if st.Leases[1].YieldRequested != nil {
		t.Fatalf("其它任务不应被让路")
	}
}

func TestActionPriorityOrder(t *testing.T) {
	st := freeState()
	low := mustNormalize(t, validRule("r-low", "低", core.RuleTrigger{
		Kind: core.RuleTriggerEvent, Event: core.RuleEventAcquire,
	}, core.RuleAction{Kind: core.RuleActionNotify, Message: "low"}))
	low.Priority = 1
	low.CooldownSeconds = 0
	high := mustNormalize(t, validRule("r-high", "高", core.RuleTrigger{
		Kind: core.RuleTriggerEvent, Event: core.RuleEventAcquire,
	}, core.RuleAction{Kind: core.RuleActionNotify, Message: "high"}))
	high.Priority = 50
	high.CooldownSeconds = 0
	st.Rules = []core.Rule{low, high}
	res := Advance(st, goodProbe(), testNow(), []Event{{Kind: core.RuleEventAcquire}})
	if len(res.Fired) != 2 || res.Fired[0].RuleID != "r-high" || res.Fired[1].RuleID != "r-low" {
		t.Fatalf("应按优先级从高到低触发：%+v", res.Fired)
	}
}

func TestNoRulesFastPath(t *testing.T) {
	st := freeState()
	if HasEnabledRules(st) {
		t.Fatalf("没有规则不应返回 true")
	}
	r := mustNormalize(t, validRule("r1", "x", core.RuleTrigger{
		Kind: core.RuleTriggerEvent, Event: core.RuleEventAcquire,
	}, core.RuleAction{Kind: core.RuleActionNotify, Message: "x"}))
	r.Enabled = false
	st.Rules = []core.Rule{r}
	if HasEnabledRules(st) {
		t.Fatalf("停用的规则不算启用")
	}
	res := Advance(st, goodProbe(), testNow(), nil)
	if res.Changed || len(res.Fired) != 0 {
		t.Fatalf("没有启用规则应无动作：%+v", res)
	}
}

// TestCooldownZeroIsMinuteDedupe（P3）：cooldownSeconds=0 的口径是「同一分钟最多一次」，
// 不是「每次推进都触发」——acequire 每个成功请求都会顺手推进，如果不做分钟级去抖，
// probe/event 规则会在一分钟内重复建任务/发通知。
func TestCooldownZeroIsMinuteDedupe(t *testing.T) {
	now := testNow()

	// probe 规则：同一分钟第二次推进不触发，下一分钟再触发。
	st := freeState()
	probe := mustNormalize(t, validRule("r-probe", "探针", core.RuleTrigger{
		Kind: core.RuleTriggerProbe, Probe: "cpuPct", Op: core.RuleOpLT, Value: ptr(50),
	}, core.RuleAction{Kind: core.RuleActionNotify, Message: "x"}))
	probe.CooldownSeconds = 0
	st.Rules = []core.Rule{probe}
	if res := Advance(st, goodProbe(), now, nil); len(res.Fired) != 1 {
		t.Fatalf("首次应触发：%+v", res.Fired)
	}
	if res := Advance(st, goodProbe(), now.Add(20*time.Second), nil); len(res.Fired) != 0 {
		t.Fatalf("同一分钟第二次不应触发：%+v", res.Fired)
	}
	if res := Advance(st, goodProbe(), now.Add(time.Minute), nil); len(res.Fired) != 1 {
		t.Fatalf("下一分钟应再次触发：%+v", res.Fired)
	}

	// event 规则：同一分钟两个事件只触发一次；下一分钟的事件再触发。
	st = freeState()
	ev := mustNormalize(t, validRule("r-ev", "事件", core.RuleTrigger{
		Kind: core.RuleTriggerEvent, Event: core.RuleEventTaskDone,
	}, core.RuleAction{Kind: core.RuleActionNotify, Message: "x"}))
	ev.CooldownSeconds = 0
	st.Rules = []core.Rule{ev}
	events := []Event{{Kind: core.RuleEventTaskDone, TaskID: "t1"}}
	if res := Advance(st, goodProbe(), now, events); len(res.Fired) != 1 {
		t.Fatalf("首个事件应触发：%+v", res.Fired)
	}
	if res := Advance(st, goodProbe(), now.Add(10*time.Second), events); len(res.Fired) != 0 {
		t.Fatalf("同一分钟第二个事件不应触发：%+v", res.Fired)
	}
	if res := Advance(st, goodProbe(), now.Add(time.Minute), events); len(res.Fired) != 1 {
		t.Fatalf("下一分钟事件应触发：%+v", res.Fired)
	}
}

// ---------- T22 加固第二轮复审 P0-2：规则入口不能产出 P-1 ----------

// TestNormalizeRejectsQueueTaskP1：保存规则时就拒绝 P-1（API 层转 400 invalid_param）。
func TestNormalizeRejectsQueueTaskP1(t *testing.T) {
	r := validRule("r-p1", "自助 P-1", core.RuleTrigger{
		Kind: core.RuleTriggerProbe, Probe: "cpuPct", Op: core.RuleOpLT, Value: ptr(90),
	}, core.RuleAction{
		Kind: core.RuleActionQueueTask, TaskTitle: "P-1 任务", Resources: map[string]int{"cpu": 1},
		DurationMin: 10, Priority: "P-1", // 大小写/空格变体也应被拒
	})
	if _, err := Normalize(r, testNow()); err == nil || !strings.Contains(err.Error(), "不允许 P-1") {
		t.Fatalf("queue_task 的 P-1 应被拒绝：%v", err)
	}
	// 小写/带空格同样拒绝（NormalizeTier 会归一化，不能用字符串精确比较绕过去）
	r.Action.Priority = " p-1 "
	if _, err := Normalize(r, testNow()); err == nil {
		t.Fatalf("priority 变体「 p-1 」也必须被拒绝")
	}
	// P0 及以下仍然允许（规则是自动化，不能占最高档，但能建普通任务）。
	r.Action.Priority = "P0"
	if _, err := Normalize(r, testNow()); err != nil {
		t.Fatalf("P0 应允许：%v", err)
	}
}

// TestActionQueueTaskLegacyP1Downgraded：升级前存下的历史规则可能仍带 P-1；
// 运行期必须降档到 P0 并在 detail 里写明，绝不产出 P-1 任务。
func TestActionQueueTaskLegacyP1Downgraded(t *testing.T) {
	st := freeState()
	// 故意绕过 Normalize 直接塞进状态：模拟升级前的历史规则/直接改库。
	legacy := core.Rule{
		ID: "r-legacy-p1", Name: "历史规则（想设 P-1）", Enabled: true, CooldownSeconds: 0,
		Trigger: core.RuleTrigger{Kind: core.RuleTriggerProbe, Probe: "cpuPct", Op: core.RuleOpLT, Value: ptr(90)},
		Action: core.RuleAction{
			Kind: core.RuleActionQueueTask, TaskTitle: "历史 P-1 任务",
			Resources: map[string]int{"cpu": 1}, DurationMin: 30, Priority: "P-1",
		},
	}
	st.Rules = []core.Rule{legacy}

	res := Advance(st, goodProbe(), testNow(), nil)
	if len(res.Fired) != 1 || len(st.Tasks) != 1 {
		t.Fatalf("历史规则应触发并建任务：fired=%d tasks=%d", len(res.Fired), len(st.Tasks))
	}
	task := st.Tasks[0]
	if task.Priority != "P0" {
		t.Fatalf("历史规则的 P-1 必须降档到 P0，实际 %q", task.Priority)
	}
	detail := res.Fired[0].Detail
	if detail["priorityDowngraded"] != true {
		t.Fatalf("降档必须在 detail 里可见：%v", detail)
	}
	if warn, _ := detail["warning"].(string); !strings.Contains(warn, "不允许 P-1") {
		t.Fatalf("降档应写明原因：%v", detail)
	}
	// 全量复核：任何任务都不能是 P-1。
	for _, x := range st.Tasks {
		if x.Priority == "P-1" {
			t.Fatalf("规则不得产出 P-1 任务：%+v", x)
		}
	}
}
