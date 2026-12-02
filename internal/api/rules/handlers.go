package rules

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/ruleengine"
)

// 规则域审计事件 kind（写 events 表）。
const (
	KindRuleSaved   = "rule_saved"
	KindRuleDeleted = "rule_deleted"
	KindRuleToggled = "rule_toggled"
	KindRulesRun    = "rules_run"
)

// ruleReq 是 POST /api/rules 的请求体。
//
// Condition / Conditions 都接受：要求里写的是「condition」，但多条条件的自然写法是
// 数组。这里两者都收，**只能给一个**（同时给 → 400），值可以是单个对象或对象数组。
type ruleReq struct {
	ID         string           `json:"id"`
	Name       string           `json:"name"`
	Enabled    *bool            `json:"enabled"`
	Trigger    core.RuleTrigger `json:"trigger"`
	Condition  json.RawMessage  `json:"condition"`
	Conditions json.RawMessage  `json:"conditions"`
	Action     core.RuleAction  `json:"action"`
	// CooldownSeconds 不传 = 新建用默认 300 / 更新保持原值；显式 0 = 只做同分钟去重。
	CooldownSeconds *int `json:"cooldownSeconds"`
	Priority        *int `json:"priority"`
}

// handleRules 处理 GET（列表）与 POST（新增/更新）。
func (s *Server) handleRules(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.listRules(w)
	case http.MethodPost:
		s.saveRule(w, r)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, errBody("method_not_allowed", "只支持 GET / POST"))
	}
}

// listRules 返回规则列表 + 可配置范围元数据（界面/脚本据此渲染表单）。
func (s *Server) listRules(w http.ResponseWriter) {
	s.Lock()
	defer s.Unlock()
	st, err := s.Store.Load()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errBody("state_corrupted", err.Error()))
		return
	}
	now := s.CurTime()
	writeJSON(w, http.StatusOK, map[string]any{
		"rules": apibase.OrEmpty(st.Rules),
		"count": len(st.Rules),
		"now":   core.TimeOf(now),
		"meta":  rulesMeta(),
	})
}

// rulesMeta 是规则可配置范围的公开元数据（与 internal/ruleengine 的校验共用常量）。
func rulesMeta() map[string]any {
	return map[string]any{
		"maxRules":               core.MaxRules,
		"maxConditions":          core.MaxRuleConditions,
		"defaultCooldownSeconds": core.DefaultRuleCooldownSeconds,
		"maxCooldownSeconds":     core.MaxRuleCooldownSeconds,
		"triggerKinds":           []string{core.RuleTriggerProbe, core.RuleTriggerTime, core.RuleTriggerEvent},
		"actionKinds": []string{
			core.RuleActionQueueTask, core.RuleActionNotify,
			core.RuleActionPauseRules, core.RuleActionResumeRules,
			core.RuleActionYield,
		},
		"ops": []string{core.RuleOpLT, core.RuleOpLTE, core.RuleOpGT, core.RuleOpGTE, core.RuleOpEQ},
		"events": []string{
			core.RuleEventAcquire, core.RuleEventRelease, core.RuleEventTaskDone,
			core.RuleEventTaskFail, core.RuleEventPreempt, core.RuleEventTaskRetry,
		},
	}
}

// saveRule 新增（无 id）或更新（有 id）一条规则。
func (s *Server) saveRule(w http.ResponseWriter, r *http.Request) {
	var req ruleReq
	if !s.Decode(w, r, &req) {
		return
	}
	conds, err := parseConditions(req.Condition, req.Conditions)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", err.Error()))
		return
	}
	req.ID = strings.TrimSpace(req.ID)
	create := req.ID == ""

	s.WithState(w, func(st *core.State) (int, map[string]any) {
		now := s.CurTime()
		var base *core.Rule
		if !create {
			base = core.FindRule(st.Rules, req.ID)
			if base == nil {
				return http.StatusNotFound, errBody("rule_not_found", "规则不存在")
			}
		}
		if create && len(st.Rules) >= core.MaxRules {
			return http.StatusBadRequest, errBody("too_many_rules", fmt.Sprintf("规则最多 %d 条", core.MaxRules))
		}
		rule := core.Rule{
			ID:         req.ID,
			Name:       req.Name,
			Trigger:    req.Trigger,
			Conditions: conds,
			Action:     req.Action,
		}
		if create {
			rule.ID = "rule-" + core.NewID(8)
			rule.Enabled = true // 新建默认启用；要停就显式 enabled=false 或调 toggle
			rule.CooldownSeconds = core.DefaultRuleCooldownSeconds
		} else {
			// 更新：运行时事实/创建时间/启停状态在没显式给时保持原值。
			rule.Enabled = base.Enabled
			rule.CooldownSeconds = base.CooldownSeconds
			rule.CreatedAt = base.CreatedAt
			rule.LastFiredAt = base.LastFiredAt
			rule.FireCount = base.FireCount
		}
		if req.Enabled != nil {
			rule.Enabled = *req.Enabled
		}
		if req.CooldownSeconds != nil {
			rule.CooldownSeconds = *req.CooldownSeconds
		}
		if req.Priority != nil {
			rule.Priority = *req.Priority
		}

		normalized, err := ruleengine.Normalize(rule, now)
		if err != nil {
			return http.StatusBadRequest, errBody("invalid_param", err.Error())
		}
		// pause_rules / resume_rules 的目标规则必须存在（"*" 除外）；校验时把本条
		// 也放进候选池，允许规则暂停/恢复自己。
		pool := make([]core.Rule, 0, len(st.Rules)+1)
		for _, x := range st.Rules {
			if !create && x.ID == normalized.ID {
				continue
			}
			pool = append(pool, x)
		}
		pool = append(pool, normalized)
		if err := ruleengine.ValidateRuleTargets(pool, normalized.Action); err != nil {
			return http.StatusBadRequest, errBody("invalid_param", err.Error())
		}

		if create {
			st.Rules = append(st.Rules, normalized)
		} else {
			*base = normalized
		}
		if err := s.Store.Save(st); err != nil {
			return http.StatusInternalServerError, errBody("internal_error", err.Error())
		}
		s.recordRuleEvent(KindRuleSaved, map[string]any{
			"id": normalized.ID, "name": normalized.Name,
			"enabled": normalized.Enabled, "created": create,
		})
		return http.StatusOK, map[string]any{"ok": true, "created": create, "rule": normalized}
	})
}

// handleRuleDelete 删除一条规则（POST /api/rules/delete {"id":"rule-xxx"}）。
func (s *Server) handleRuleDelete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	req.ID = strings.TrimSpace(req.ID)
	if req.ID == "" {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "id 必填"))
		return
	}
	s.WithState(w, func(st *core.State) (int, map[string]any) {
		idx := -1
		for i := range st.Rules {
			if st.Rules[i].ID == req.ID {
				idx = i
				break
			}
		}
		if idx < 0 {
			return http.StatusNotFound, errBody("rule_not_found", "规则不存在")
		}
		name := st.Rules[idx].Name
		st.Rules = append(st.Rules[:idx], st.Rules[idx+1:]...)
		if err := s.Store.Save(st); err != nil {
			return http.StatusInternalServerError, errBody("internal_error", err.Error())
		}
		s.recordRuleEvent(KindRuleDeleted, map[string]any{"id": req.ID, "name": name})
		return http.StatusOK, map[string]any{"ok": true, "deleted": req.ID}
	})
}

// handleRuleToggle 启停一条规则：{"id":"rule-x","enabled":false}。
// enabled 不传 = 翻转当前值。
func (s *Server) handleRuleToggle(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID      string `json:"id"`
		Enabled *bool  `json:"enabled"`
	}
	if !s.Decode(w, r, &req) {
		return
	}
	req.ID = strings.TrimSpace(req.ID)
	if req.ID == "" {
		writeJSON(w, http.StatusBadRequest, errBody("invalid_param", "id 必填"))
		return
	}
	s.WithState(w, func(st *core.State) (int, map[string]any) {
		rule := core.FindRule(st.Rules, req.ID)
		if rule == nil {
			return http.StatusNotFound, errBody("rule_not_found", "规则不存在")
		}
		next := !rule.Enabled
		if req.Enabled != nil {
			next = *req.Enabled
		}
		if rule.Enabled == next {
			// 幂等：已经处于目标状态，回当前值、不写库也不记审计。
			return http.StatusOK, map[string]any{"ok": true, "changed": false, "rule": *rule}
		}
		rule.Enabled = next
		rule.UpdatedAt = core.TimeOf(s.CurTime())
		if err := s.Store.Save(st); err != nil {
			return http.StatusInternalServerError, errBody("internal_error", err.Error())
		}
		s.recordRuleEvent(KindRuleToggled, map[string]any{"id": rule.ID, "name": rule.Name, "enabled": next})
		return http.StatusOK, map[string]any{"ok": true, "changed": true, "rule": *rule}
	})
}

// handleRuleRun 立即推进一轮规则引擎（不依赖 ticker）。
//
// 用途：手动验证规则、脚本在关键节点主动评估、以及给「60s ticker 不在本写范围」
// 的场景提供确定性入口（见 T24 的 NOTES）。评估用的探针/时间与生产完全同源。
func (s *Server) handleRuleRun(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, errBody("method_not_allowed", "只支持 POST"))
		return
	}
	s.WithState(w, func(st *core.State) (int, map[string]any) {
		now := s.CurTime()
		res := ruleengine.Advance(st, s.probeSnapshot(), now, nil)
		if err := s.Store.Save(st); err != nil {
			return http.StatusInternalServerError, errBody("internal_error", err.Error())
		}
		// 审计在保存成功后写（旁路：写失败只记日志）。
		s.RecordRuleEvents(res.Events, "arbiter")
		s.recordRuleEvent(KindRulesRun, map[string]any{
			"fired": len(res.Fired), "changed": res.Changed,
		})
		return http.StatusOK, map[string]any{
			"ok":      true,
			"changed": res.Changed,
			"fired":   apibase.OrEmpty(res.Fired),
			"rules":   apibase.OrEmpty(st.Rules),
		}
	})
}

// probeSnapshot 采一次探针（没有探针实现时返回空结果 → 探针类规则 fail-closed）。
func (s *Server) probeSnapshot() core.ProbeResult {
	if s.Probes == nil {
		return core.ProbeResult{}
	}
	return s.Probes.Snapshot()
}

// recordRuleEvent 写一条规则域审计事件；失败只记日志（业务已生效）。
func (s *Server) recordRuleEvent(kind string, detail map[string]any) {
	if s.Store == nil {
		return
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		return
	}
	_ = s.Store.InsertEvent(kind, "api", string(raw), s.CurTime().Format("2006-01-02T15:04:05"))
}

// parseConditions 解析 condition / conditions 两种写法（对象或对象数组，只能给一个）。
func parseConditions(one, many json.RawMessage) ([]core.RuleCondition, error) {
	oneEmpty := len(bytes.TrimSpace(one)) == 0
	manyEmpty := len(bytes.TrimSpace(many)) == 0
	if oneEmpty && manyEmpty {
		return nil, nil
	}
	if !oneEmpty && !manyEmpty {
		return nil, fmt.Errorf("condition 与 conditions 只能给一个")
	}
	raw := one
	if oneEmpty {
		raw = many
	}
	trimmed := bytes.TrimSpace(raw)
	if bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var list []core.RuleCondition
	if err := json.Unmarshal(raw, &list); err == nil {
		return list, nil
	}
	var single core.RuleCondition
	if err := json.Unmarshal(raw, &single); err == nil {
		return []core.RuleCondition{single}, nil
	}
	return nil, fmt.Errorf("condition 必须是条件对象或对象数组")
}
