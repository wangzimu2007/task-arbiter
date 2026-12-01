//go:build windows

package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestAppRulesBindings 桌面绑定（T24）：规则 CRUD/启停/立即推进 + DAG 状态 + 任务依赖。
//
// 绑定只做转发，语义全在服务端一份；这里验证「转发链路 + 响应形状」，
// 具体业务规则由 internal/api 的 rules_test.go 覆盖。
func TestAppRulesBindings(t *testing.T) {
	app, srv := newTestApp(t)

	// 1) 初始空列表 + 元数据
	res, err := app.ListRules()
	if err != nil {
		t.Fatalf("列规则出错：%v", err)
	}
	if !strings.Contains(res, `"rules":[]`) || !strings.Contains(res, `"maxRules"`) {
		t.Fatalf("空列表应带 rules:[] 与 meta：%s", res)
	}

	// 2) 新建：时间规则（10:00 正好是测试时钟），动作发通知
	body := `{"name":"十点提醒","trigger":{"kind":"time","at":"10:00"},` +
		`"action":{"kind":"notify","message":"开工啦"},"cooldownSeconds":0}`
	res, err = app.SaveRule(body)
	if err != nil {
		t.Fatalf("建规则出错：%v", err)
	}
	var saved map[string]any
	if err := json.Unmarshal([]byte(res), &saved); err != nil {
		t.Fatalf("解析建规则响应失败：%v", err)
	}
	rule := saved["rule"].(map[string]any)
	id := rule["id"].(string)
	if !strings.HasPrefix(id, "rule-") || rule["enabled"] != true {
		t.Fatalf("规则应自动生成 id 且默认启用：%v", rule)
	}

	// 3) 立即推进 → 命中 1 条
	res, err = app.RunRules()
	if err != nil {
		t.Fatalf("推进规则出错：%v", err)
	}
	var run map[string]any
	if err := json.Unmarshal([]byte(res), &run); err != nil {
		t.Fatalf("解析推进响应失败：%v", err)
	}
	if fired, _ := run["fired"].([]any); len(fired) != 1 {
		t.Fatalf("10:00 应命中 1 条：%s", res)
	}

	// 4) 停用 → GetState 里 enabled=false；再跑不触发
	res, err = app.ToggleRule(id, false)
	if err != nil {
		t.Fatalf("停用出错：%v", err)
	}
	if !strings.Contains(res, `"changed":true`) || !strings.Contains(res, `"enabled":false`) {
		t.Fatalf("停用响应不对：%s", res)
	}
	res, err = app.GetState()
	if err != nil {
		t.Fatalf("取状态出错：%v", err)
	}
	var st map[string]any
	if err := json.Unmarshal([]byte(res), &st); err != nil {
		t.Fatalf("解析 state 失败：%v", err)
	}
	rules, _ := st["rules"].([]any)
	if len(rules) != 1 || rules[0].(map[string]any)["enabled"] != false {
		t.Fatalf("state 里规则应停用：%v", rules)
	}
	if _, ok := st["dag"].(map[string]any); !ok {
		t.Fatalf("state 应带 dag 摘要：%v", st["dag"])
	}

	// 5) 任务依赖：两个待批准任务 → 设置依赖 → DAG 有边；成环被拒
	a := createPending(t, srv)
	b := createPending(t, srv)
	res, err = app.SetTaskDeps(b, []string{a})
	if err != nil {
		t.Fatalf("设依赖出错：%v", err)
	}
	if !strings.Contains(res, `"ok":true`) || !strings.Contains(res, a) {
		t.Fatalf("依赖响应应带 ok 与依赖 id：%s", res)
	}
	// 成环：a 依赖 b（b 已依赖 a）→ 400 invalid_param（<500 不抛 error）
	res, _ = app.SetTaskDeps(a, []string{b})
	if !strings.Contains(res, "invalid_param") || !strings.Contains(res, "成环") {
		t.Fatalf("成环应被拒：%s", res)
	}

	// 6) DAG 状态：两个节点 + 一条边
	res, err = app.GetDAG()
	if err != nil {
		t.Fatalf("取 DAG 出错：%v", err)
	}
	var dag map[string]any
	if err := json.Unmarshal([]byte(res), &dag); err != nil {
		t.Fatalf("解析 DAG 失败：%v", err)
	}
	if len(dag["nodes"].([]any)) != 2 || len(dag["edges"].([]any)) != 1 {
		t.Fatalf("DAG 应有 2 节点 1 边：%s", res)
	}

	// 7) 删除：成功；再删 → rule_not_found
	if res, err = app.DeleteRule(id); err != nil || !strings.Contains(res, `"ok":true`) {
		t.Fatalf("删除规则出错：%v %s", err, res)
	}
	res, _ = app.DeleteRule(id)
	if !strings.Contains(res, "rule_not_found") {
		t.Fatalf("重复删除应 rule_not_found：%s", res)
	}
}
