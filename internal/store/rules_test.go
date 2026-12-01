package store

import (
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// TestRulesRoundTrip（T24）：规则落库 → 重开库读回；HasEnabledRules 只查 rules 表。
func TestRulesRoundTrip(t *testing.T) {
	st := sampleState("规则任务")
	st.Rules = []core.Rule{{
		ID: "rule-1", Name: "显存不足", Enabled: true,
		Trigger:         core.RuleTrigger{Kind: core.RuleTriggerProbe, Probe: "vramFreeGB", Op: core.RuleOpLT, Value: floatPtrTest(5)},
		Action:          core.RuleAction{Kind: core.RuleActionNotify, Message: "显存不足"},
		CooldownSeconds: 300, Priority: 10, FireCount: 2,
	}}
	db, path := openTestDB(t, st)

	loaded, err := db.Load()
	if err != nil {
		t.Fatalf("读库失败：%v", err)
	}
	if len(loaded.Rules) != 1 {
		t.Fatalf("规则没有落库/读回：%+v", loaded.Rules)
	}
	r := loaded.Rules[0]
	if r.ID != "rule-1" || r.Name != "显存不足" || !r.Enabled || r.FireCount != 2 {
		t.Fatalf("规则字段往返失真：%+v", r)
	}

	// HasEnabledRules：启用 → true；停用 → false（只查 rules 表，不 Load 整库）。
	if !db.HasEnabledRules() {
		t.Fatalf("有启用规则时 HasEnabledRules 应为 true")
	}
	loaded.Rules[0].Enabled = false
	if err := db.Save(loaded); err != nil {
		t.Fatalf("保存停用状态失败：%v", err)
	}
	if db.HasEnabledRules() {
		t.Fatalf("规则全部停用后 HasEnabledRules 应为 false")
	}

	// 重新打开同一文件，停用状态仍保留（重启后一致）。
	db2, err := Open(path)
	if err != nil {
		t.Fatalf("重新打开库失败：%v", err)
	}
	defer db2.Close()
	if db2.HasEnabledRules() {
		t.Fatalf("重开库后停用状态应保留")
	}
}

// floatPtrTest 是阈值指针的小工具（本文件专用，避免与其它测试重名）。
func floatPtrTest(f float64) *float64 { return &f }
