package apibase

import (
	"encoding/json"
	"log"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/ruleengine"
)

// 规则引擎的推进助手（T24）：把 internal/ruleengine 的纯函数接到「有 Store / 有探针」
// 的服务器上，供任务域（acquire/release）与规则域（POST /api/rules/run）共用。
//
// 为什么放在 apibase：internal/api 的各领域子包都依赖它，而 internal/api 本身是
// 路由聚合层（基座不能反向 import 它，否则成环）。这里只做「采样探针 → 调纯函数 →
// 返回待写审计事件」，不做任何判定。

// AdvanceRules 用服务器当前的探针快照推进一次规则引擎。
//
// 返回值是**待写入** events 表的事件：调用方应在自己的 Store.Save 成功之后再调用
// RecordRuleEvents（与 preempt 事件同一套旁路语义：业务已经生效，审计写失败只记日志）。
//
// 没有任何启用规则时直接返回 nil，不采样探针（acquire 每个请求都会顺手推一次，
// 不能让没配置规则的用户白付一次 GPU 查询）。
func (s *Server) AdvanceRules(st *core.State, now time.Time, events []ruleengine.Event) []ruleengine.AuditEvent {
	if !ruleengine.HasEnabledRules(st) {
		return nil
	}
	probe := core.ProbeResult{}
	if s.Probes != nil {
		probe = s.Probes.Snapshot()
	}
	return s.AdvanceRulesWithProbes(st, probe, now, events)
}

// AdvanceRulesWithProbes 与 AdvanceRules 相同，但探针快照由调用方提供（避免重复采样）。
func (s *Server) AdvanceRulesWithProbes(st *core.State, probe core.ProbeResult, now time.Time, events []ruleengine.Event) []ruleengine.AuditEvent {
	if !ruleengine.HasEnabledRules(st) {
		return nil
	}
	res := ruleengine.Advance(st, probe, now, events)
	return res.Events
}

// RecordRuleEvents 把规则引擎产生的审计事件写进 events 表。
func (s *Server) RecordRuleEvents(events []ruleengine.AuditEvent, actor string) {
	if s == nil || s.Store == nil {
		return
	}
	for _, ev := range events {
		raw, err := json.Marshal(ev.Detail)
		if err != nil {
			log.Printf("警告：规则审计事件 %s 序列化失败：%v", ev.Kind, err)
			continue
		}
		if err := s.Store.InsertEvent(ev.Kind, actor, string(raw), s.CurTime().Format("2006-01-02T15:04:05")); err != nil {
			log.Printf("警告：规则审计事件 %s 写入失败（业务已生效）：%v", ev.Kind, err)
		}
	}
}
