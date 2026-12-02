package main

import (
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// T24：60s ticker 里的规则推进步骤（advanceRulesTick）。
//
// startExpiryLoop 本身是无限循环、不好直接单测；真正会出错的逻辑（要不要推进、
// 没有探针时哪些规则还能跑、事件触发规则不重复评估）都在这一个纯函数里，
// 所以这里按「给定 state + probe + now → 是否改状态 / 写了哪些审计事件」来验。

// tickState 是 ticker 用例的最小状态：空闲时段 + 一组资源。
func tickState() *core.State {
	return &core.State{
		SchemaVersion: 1,
		Resources:     map[string]core.Resource{"gpu": {Capacity: 2}, "cpu": {Capacity: 4}},
		Timetable:     core.Timetable{DefaultPolicy: core.PolicyFree},
	}
}

// TestAdvanceRulesTickRunsTimeRulesWithoutProbes：ticker 没有探针实现时，
// time 规则仍必须推进（服务端在没有 adapters 的场景/单测里就是 nil probes）。
func TestAdvanceRulesTickRunsTimeRulesWithoutProbes(t *testing.T) {
	now := time.Date(2026, 12, 2, 3, 0, 0, 0, time.Local)
	st := tickState()
	st.Rules = []core.Rule{{
		ID: "rule-3am", Name: "凌晨三点通知", Enabled: true,
		Trigger: core.RuleTrigger{Kind: core.RuleTriggerTime, At: "03:00"},
		Action:  core.RuleAction{Kind: core.RuleActionQueueTask, TaskTitle: "凌晨任务", Resources: map[string]int{"cpu": 1}},
	}}
	changed, events := advanceRulesTick(st, core.ProbeResult{}, now)
	if !changed || len(events) == 0 {
		t.Fatalf("time 规则应推进并产生审计事件：changed=%v events=%d", changed, len(events))
	}
	if st.Rules[0].LastFiredAt == nil || st.Rules[0].FireCount != 1 {
		t.Fatalf("应记录触发时间/次数：%+v", st.Rules[0])
	}
	if len(st.Tasks) != 1 {
		t.Fatalf("queue_task 应创建 1 个任务：%d", len(st.Tasks))
	}
	// 同一分钟再 tick（实际不会，但保证幂等）→ 不重复触发
	if changed, _ := advanceRulesTick(st, core.ProbeResult{}, now.Add(30*time.Second)); changed {
		t.Fatalf("同一分钟不应重复推进")
	}
}

// TestAdvanceRulesTickProbeFailsClosed：探针不可用时探针类规则 fail-closed，
// 有真实探针数据后才触发；这保证「探针挂了」不会被误判成「显存空出来了」。
func TestAdvanceRulesTickProbeFailsClosed(t *testing.T) {
	now := time.Date(2026, 12, 2, 4, 0, 0, 0, time.Local)
	st := tickState()
	st.Rules = []core.Rule{{
		ID: "rule-vram", Name: "显存不足", Enabled: true,
		Trigger: core.RuleTrigger{Kind: core.RuleTriggerProbe, Probe: "vramFreeGB", Op: core.RuleOpLT, Value: floatPtr(5)},
		Action:  core.RuleAction{Kind: core.RuleActionNotify, Message: "显存不足"},
	}}
	// 空探针（无 implementation / 未采样）→ 不触发
	if changed, _ := advanceRulesTick(st, core.ProbeResult{}, now); changed {
		t.Fatalf("探针不可用时不应触发")
	}
	// 有采样值：24-22=2 < 5 → 触发
	probe := core.ProbeResult{VramTotalGB: 24, VramUsedGB: 22, VramOK: true}
	if changed, events := advanceRulesTick(st, probe, now); !changed || len(events) == 0 {
		t.Fatalf("探针可用且越阈值应触发：changed=%v events=%d", changed, len(events))
	}
}

// TestAdvanceRulesTickNoRules：没启用规则时直接返回（不改 state、不产生事件）。
func TestAdvanceRulesTickNoRules(t *testing.T) {
	now := time.Date(2026, 12, 2, 5, 0, 0, 0, time.Local)
	st := tickState()
	st.Rules = []core.Rule{{
		ID: "rule-off", Name: "停用的规则", Enabled: false,
		Trigger: core.RuleTrigger{Kind: core.RuleTriggerTime, At: "05:00"},
		Action:  core.RuleAction{Kind: core.RuleActionNotify, Message: "x"},
	}}
	changed, events := advanceRulesTick(st, core.ProbeResult{}, now)
	if changed || len(events) != 0 {
		t.Fatalf("没有启用规则不应有动作：changed=%v events=%v", changed, events)
	}
	if st.Rules[0].LastFiredAt != nil {
		t.Fatalf("停用规则不应被触发")
	}
}

// TestAttackRulesTickEventRulesWaitForRequestPaths：ticker 不传事件，事件触发规则
// 不应在 tick 里被评估（事件由 acquire/release 等请求路径带过来推进）。
func TestAttackRulesTickEventRulesWaitForRequestPaths(t *testing.T) {
	now := time.Date(2026, 12, 2, 6, 0, 0, 0, time.Local)
	st := tickState()
	st.Rules = []core.Rule{{
		ID: "rule-ev", Name: "任务完成通知", Enabled: true,
		Trigger: core.RuleTrigger{Kind: core.RuleTriggerEvent, Event: core.RuleEventTaskDone},
		Action:  core.RuleAction{Kind: core.RuleActionNotify, Message: "done"},
	}}
	changed, events := advanceRulesTick(st, core.ProbeResult{}, now)
	if changed || len(events) != 0 {
		t.Fatalf("ticker 没有事件时事件规则不应触发：changed=%v events=%v", changed, events)
	}
}

// floatPtr 是阈值指针的小工具。
func floatPtr(f float64) *float64 { return &f }
