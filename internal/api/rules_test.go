package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// ---------- T24 规则引擎 + 任务队列 DAG 的端到端用例 ----------
//
// 覆盖验收要求：规则可存可停、DAG 按依赖执行、并发上限生效；
// 另外覆盖权限、参数校验、冷却/幂等、重试/放弃/依赖级联、持久化与状态输出。
// 时间由 s.Now 注入、探针由 fakeProbes 注入，不依赖真实时钟与真实资源。

// newRuleClock 建一个可手动推进时钟的服务器（free 时段 + 好探针）。
func newRuleClock(t *testing.T) (*Server, *testClock) {
	t.Helper()
	s := newTestServer(t, freeState(), goodProbe())
	clock := newTestClock(time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local)) // 周一 10:00
	s.Now = clock.Now
	return s, clock
}

// ruleBody 组装一条规则请求体（默认 enabled 由服务端决定）。
func ruleBody(name string, tr map[string]any, action map[string]any, extra map[string]any) map[string]any {
	body := map[string]any{"name": name, "trigger": tr, "action": action}
	for k, v := range extra {
		body[k] = v
	}
	return body
}

// listRules 取规则列表。
func listRules(t *testing.T, s *Server) (int, map[string]any) {
	t.Helper()
	return getDesktop(t, s, "/api/rules")
}

// stateRule 从 /api/state 里按 id 取规则。
func stateRule(t *testing.T, s *Server, id string) map[string]any {
	t.Helper()
	_, st := getDesktop(t, s, "/api/state")
	rules, _ := st["rules"].([]any)
	for _, raw := range rules {
		m := raw.(map[string]any)
		if m["id"] == id {
			return m
		}
	}
	t.Fatalf("state 里找不到规则 %s", id)
	return nil
}

// eventKindsMap 读最近审计事件的 kind 集合。
func eventKindsMap(t *testing.T, s *Server) map[string]bool {
	t.Helper()
	evs, err := s.Store.RecentEvents(100)
	if err != nil {
		t.Fatalf("读审计事件失败：%v", err)
	}
	out := map[string]bool{}
	for _, e := range evs {
		out[e.Kind] = true
	}
	return out
}

// createTaskT24 建任务并返回 id（断言 200）。
func createTaskT24(t *testing.T, s *Server, body map[string]any) string {
	t.Helper()
	code, out := post(t, s, "/api/tasks", body)
	if code != 200 {
		t.Fatalf("建任务失败：%d %v", code, out)
	}
	return out["task"].(map[string]any)["id"].(string)
}

// ---------- 规则 CRUD / 启停 / 持久化 ----------

func TestRulesCRUDAndPersistence(t *testing.T) {
	s, _ := newRuleClock(t)

	// 1) 新建：默认启用、冷却默认 300、id 自动生成
	code, out := post(t, s, "/api/rules", ruleBody("显存不足通知",
		map[string]any{"kind": "probe", "probe": "vramFreeGB", "op": "lt", "value": 5},
		map[string]any{"kind": "notify", "message": "显存不足"},
		nil,
	))
	if code != 200 || out["created"] != true {
		t.Fatalf("建规则失败：%d %v", code, out)
	}
	rule := out["rule"].(map[string]any)
	id := rule["id"].(string)
	if !strings.HasPrefix(id, "rule-") {
		t.Fatalf("规则 id 应以 rule- 开头：%s", id)
	}
	if rule["enabled"] != true {
		t.Fatalf("新建默认应启用：%v", rule["enabled"])
	}
	if rule["cooldownSeconds"] != float64(core.DefaultRuleCooldownSeconds) {
		t.Fatalf("默认冷却应为 %d：%v", core.DefaultRuleCooldownSeconds, rule["cooldownSeconds"])
	}
	if rule["createdAt"] == nil || rule["updatedAt"] == nil {
		t.Fatalf("应带创建/更新时间：%v", rule)
	}

	// 2) 列表
	code, body := listRules(t, s)
	if code != 200 || body["count"] != float64(1) {
		t.Fatalf("列表不对：%d %v", code, body)
	}
	if _, ok := body["meta"].(map[string]any)["maxRules"]; !ok {
		t.Fatalf("列表应带可配置范围元数据：%v", body["meta"])
	}

	// 3) 更新（同 id）：保留创建时间，不传的字段保持原值
	code, out = post(t, s, "/api/rules", ruleBody("显存不足通知（改）",
		map[string]any{"kind": "probe", "probe": "vramFreeGB", "op": "lt", "value": 4},
		map[string]any{"kind": "notify", "message": "显存不足！"},
		map[string]any{"id": id},
	))
	if code != 200 || out["created"] != false {
		t.Fatalf("更新规则失败：%d %v", code, out)
	}
	updated := out["rule"].(map[string]any)
	if updated["name"] != "显存不足通知（改）" {
		t.Fatalf("名字没更新：%v", updated["name"])
	}
	if updated["createdAt"] != rule["createdAt"] {
		t.Fatalf("更新时间不应改创建时间：%v → %v", rule["createdAt"], updated["createdAt"])
	}
	if updated["enabled"] != true || updated["cooldownSeconds"] != float64(core.DefaultRuleCooldownSeconds) {
		t.Fatalf("没传的字段应保持原值：%v", updated)
	}

	// 4) 停用 / 启用
	code, out = post(t, s, "/api/rules/toggle", map[string]any{"id": id, "enabled": false})
	if code != 200 || out["changed"] != true {
		t.Fatalf("停用失败：%d %v", code, out)
	}
	if r := stateRule(t, s, id); r["enabled"] != false {
		t.Fatalf("state 里应停用：%v", r["enabled"])
	}
	// 不传 enabled = 翻转
	code, out = post(t, s, "/api/rules/toggle", map[string]any{"id": id})
	if code != 200 || out["rule"].(map[string]any)["enabled"] != true {
		t.Fatalf("翻转失败：%d %v", code, out)
	}
	// 幂等：已经启用再启用 → changed=false
	code, out = post(t, s, "/api/rules/toggle", map[string]any{"id": id, "enabled": true})
	if code != 200 || out["changed"] != false {
		t.Fatalf("重复启停应幂等：%d %v", code, out)
	}

	// 5) 重启后保留：同一库文件重新打开读得到
	db2, err := store.Open(s.Store.Path())
	if err != nil {
		t.Fatalf("重新打开库失败：%v", err)
	}
	defer db2.Close()
	st2, err := db2.Load()
	if err != nil {
		t.Fatalf("读库失败：%v", err)
	}
	if len(st2.Rules) != 1 || st2.Rules[0].ID != id || st2.Rules[0].Name != "显存不足通知（改）" {
		t.Fatalf("规则没有持久化：%+v", st2.Rules)
	}

	// 6) 删除
	code, out = post(t, s, "/api/rules/delete", map[string]any{"id": id})
	if code != 200 || out["deleted"] != id {
		t.Fatalf("删除失败：%d %v", code, out)
	}
	_, body = listRules(t, s)
	if body["count"] != float64(0) {
		t.Fatalf("删除后应为空：%v", body["count"])
	}
	// 再删 → 404
	code, out = post(t, s, "/api/rules/delete", map[string]any{"id": id})
	if code != 404 || out["error"] != "rule_not_found" {
		t.Fatalf("重复删除应 404：%d %v", code, out)
	}
}

func TestRulesConditionAcceptedAndValidation(t *testing.T) {
	s, _ := newRuleClock(t)

	// condition（单对象）也能用：available 时段才触发
	code, out := post(t, s, "/api/rules", ruleBody("时段规则",
		map[string]any{"kind": "event", "event": "acquire"},
		map[string]any{"kind": "notify", "message": "x"},
		map[string]any{"condition": map[string]any{"kind": "mode", "metric": "available"}},
	))
	if code != 200 {
		t.Fatalf("condition 单对象应被接受：%d %v", code, out)
	}
	// condition + conditions 同时给 → 400
	code, _ = post(t, s, "/api/rules", ruleBody("冲突",
		map[string]any{"kind": "event", "event": "acquire"},
		map[string]any{"kind": "notify", "message": "x"},
		map[string]any{
			"condition":  map[string]any{"kind": "mode", "metric": "available"},
			"conditions": []any{map[string]any{"kind": "mode", "metric": "available"}},
		},
	))
	if code != 400 {
		t.Fatalf("condition/conditions 同时给应 400：%d", code)
	}

	bad := []struct {
		name string
		body map[string]any
	}{
		{"未知动作（执行命令）", ruleBody("x", map[string]any{"kind": "event", "event": "acquire"},
			map[string]any{"kind": "exec", "cmd": "rm -rf /"}, nil)},
		{"shell 动作", ruleBody("x", map[string]any{"kind": "event", "event": "acquire"},
			map[string]any{"kind": "shell"}, nil)},
		{"未知触发", ruleBody("x", map[string]any{"kind": "magic"},
			map[string]any{"kind": "notify", "message": "x"}, nil)},
		{"坏 cron", ruleBody("x", map[string]any{"kind": "time", "cron": "* * *"},
			map[string]any{"kind": "notify", "message": "x"}, nil)},
		{"通知空正文", ruleBody("x", map[string]any{"kind": "event", "event": "acquire"},
			map[string]any{"kind": "notify"}, nil)},
		{"暂停目标不存在", ruleBody("x", map[string]any{"kind": "event", "event": "acquire"},
			map[string]any{"kind": "pause_rules", "ruleIds": []string{"rule-nope"}}, nil)},
	}
	for _, c := range bad {
		code, out := post(t, s, "/api/rules", c.body)
		if code != 400 || out["error"] != "invalid_param" {
			t.Fatalf("%s 应 400 invalid_param：%d %v", c.name, code, out)
		}
	}
	// 确认都被拒绝，没落库（只剩第一条合法规则）
	_, body := listRules(t, s)
	if body["count"] != float64(1) {
		t.Fatalf("非法规则不应落库：%v", body["count"])
	}

	// 更新不存在 → 404
	code, out = post(t, s, "/api/rules", ruleBody("x",
		map[string]any{"kind": "event", "event": "acquire"},
		map[string]any{"kind": "notify", "message": "x"},
		map[string]any{"id": "rule-nope"}))
	if code != 404 || out["error"] != "rule_not_found" {
		t.Fatalf("更新不存在应 404：%d %v", code, out)
	}
}

func TestRulesPermission(t *testing.T) {
	s, _ := newRuleClock(t)
	body := ruleBody("权限", map[string]any{"kind": "event", "event": "acquire"},
		map[string]any{"kind": "notify", "message": "x"}, nil)

	// 默认 readonly：普通本机 AI 代理（非桌面端）不能写规则（规则是策略，不是调度白名单）
	code, out := postAgent(t, s, "/api/rules", body)
	if code != 403 || out["error"] != "read_only" {
		t.Fatalf("readonly 下写规则应 403：%d %v", code, out)
	}
	for _, path := range []string{"/api/rules/delete", "/api/rules/toggle", "/api/rules/run"} {
		code, out := postAgent(t, s, path, map[string]any{"id": "rule-x"})
		if code != 403 || out["error"] != "read_only" {
			t.Fatalf("readonly 下 %s 应 403：%d %v", path, code, out)
		}
	}
	// 读接口始终放行
	code, _ = getDesktop(t, s, "/api/rules")
	if code != 200 {
		t.Fatalf("readonly 下读规则应 200：%d", code)
	}
	// 桌面端（用户自己的界面）可以写
	code, _ = post(t, s, "/api/rules", body)
	if code != 200 {
		t.Fatalf("桌面端应能写规则：%d", code)
	}
}

// ---------- 规则推进（run 端点）：触发/冷却/事件/建任务 ----------

func TestRuleRunTimeTriggerCooldownAndEvents(t *testing.T) {
	s, _ := newRuleClock(t)

	// 时间规则：每天 10:00 发通知；显式冷却 0（只做同分钟去重）
	code, out := post(t, s, "/api/rules", ruleBody("十点提醒",
		map[string]any{"kind": "time", "at": "10:00"},
		map[string]any{"kind": "notify", "message": "开工"},
		map[string]any{"cooldownSeconds": 0},
	))
	if code != 200 {
		t.Fatalf("建时间规则失败：%d %v", code, out)
	}
	code, out = post(t, s, "/api/rules/run", nil)
	if code != 200 || len(out["fired"].([]any)) != 1 {
		t.Fatalf("10:00 应触发 1 条：%d %v", code, out)
	}
	if out["changed"] != true {
		t.Fatalf("触发后应 changed=true：%v", out)
	}
	// 同一分钟再跑 → 去重
	code, out = post(t, s, "/api/rules/run", nil)
	if code != 200 || len(out["fired"].([]any)) != 0 {
		t.Fatalf("同一分钟不应重复触发：%d %v", code, out)
	}
	// 通知动作写了 rule_notify 审计事件
	if !eventKindsMap(t, s)["rule_notify"] {
		t.Fatalf("应写 rule_notify 审计事件")
	}

	// probe 规则：CPU < 50（探针 10）→ 命中
	code, _ = post(t, s, "/api/rules", ruleBody("CPU 告警",
		map[string]any{"kind": "probe", "probe": "cpuPct", "op": "lt", "value": 50},
		map[string]any{"kind": "notify", "message": "CPU 空闲"},
		map[string]any{"cooldownSeconds": 0},
	))
	if code != 200 {
		t.Fatalf("建探针规则失败：%d", code)
	}
	// 探针可用时：时间规则同分钟去重、探针规则命中 → 1 条
	code, out = post(t, s, "/api/rules/run", nil)
	if code != 200 || len(out["fired"].([]any)) != 1 {
		t.Fatalf("探针规则应触发：%d %v", code, out)
	}
}

func TestRuleRunQueueTaskAction(t *testing.T) {
	s := newTestServer(t, freeState(), core.ProbeResult{
		VramTotalGB: 24, VramUsedGB: 20, VramUtilPct: 80, VramOK: true,
		RamTotalGB: 64, RamFreeGB: 8, RamLoadPct: 80, RamOK: true,
		CPUUtilPct: 10, CPUOK: true, ForegroundOK: true,
	})
	clock := newTestClock(time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local))
	s.Now = clock.Now

	code, out := post(t, s, "/api/rules", ruleBody("自动建任务",
		map[string]any{"kind": "probe", "probe": "vramFreeGB", "op": "lt", "value": 5},
		map[string]any{"kind": "queue_task", "taskTitle": "清理显存", "resources": map[string]int{"cpu": 1},
			"durationMin": 5},
		map[string]any{"cooldownSeconds": 0},
	))
	if code != 200 {
		t.Fatalf("建规则失败：%d %v", code, out)
	}
	code, out = post(t, s, "/api/rules/run", nil)
	if code != 200 || len(out["fired"].([]any)) != 1 {
		t.Fatalf("应触发建任务：%d %v", code, out)
	}
	_, st := getDesktop(t, s, "/api/state")
	tasks := st["tasks"].([]any)
	if len(tasks) != 1 {
		t.Fatalf("应创建 1 个任务：%d", len(tasks))
	}
	task := tasks[0].(map[string]any)
	if !strings.HasPrefix(task["origin"].(string), "rule:") {
		t.Fatalf("任务应带规则来源：%v", task["origin"])
	}
	// 同源去重：下一分钟再触发（分钟级去抖允许新的一轮），仍算一次触发，
	// 但不会再建第二个任务（同源任务在队列里）。
	clock.Advance(61 * time.Second)
	if _, out = post(t, s, "/api/rules/run", nil); len(out["fired"].([]any)) != 1 {
		t.Fatalf("下一分钟应再触发一次（同源去重后不建新任务）：%v", out)
	}
	_, st = getDesktop(t, s, "/api/state")
	if len(st["tasks"].([]any)) != 1 {
		t.Fatalf("同源任务在队列中时不应重复创建：%d", len(st["tasks"].([]any)))
	}
}

func TestRuleRunEventTrigger(t *testing.T) {
	s, _ := newRuleClock(t)
	// 任务完成 → 通知
	code, _ := post(t, s, "/api/rules", ruleBody("完成通知",
		map[string]any{"kind": "event", "event": "task_done"},
		map[string]any{"kind": "notify", "message": "任务完成"},
		map[string]any{"cooldownSeconds": 0},
	))
	if code != 200 {
		t.Fatalf("建事件规则失败：%d", code)
	}
	// 跑一个正常任务：建 → 拿租约 → 释放 ok（release 会顺手推进规则）
	id := createTaskT24(t, s, map[string]any{
		"title": "普通任务", "resources": map[string]int{"cpu": 1}, "durationMin": 5,
	})
	if code, out := post(t, s, "/api/acquire", map[string]any{"id": id}); code != 200 {
		t.Fatalf("拿租约失败：%d %v", code, out)
	}
	if code, out := post(t, s, "/api/release", map[string]any{"id": id, "result": "ok"}); code != 200 {
		t.Fatalf("释放失败：%d %v", code, out)
	}
	if !eventKindsMap(t, s)["rule_notify"] {
		t.Fatalf("任务完成应触发事件规则并写通知审计")
	}
}

// ---------- 任务队列 DAG：依赖 / 防环 / 并发上限 ----------

func TestDAGDependencyGate(t *testing.T) {
	s, _ := newRuleClock(t)
	a := createTaskT24(t, s, map[string]any{
		"title": "A 前置", "resources": map[string]int{"gpu": 1}, "durationMin": 5,
	})
	b := createTaskT24(t, s, map[string]any{
		"title": "B 后继", "resources": map[string]int{"cpu": 1}, "durationMin": 5,
		"dependsOn": []string{a},
	})
	f := createTaskT24(t, s, map[string]any{
		"title": "F", "resources": map[string]int{"cpu": 1}, "durationMin": 5,
		"dependsOn": []string{a},
	})

	// 写入口的防环校验（A/B/F 都还是 approved）：
	// 自依赖 → 400
	code, out := post(t, s, "/api/tasks/deps", map[string]any{"id": b, "dependsOn": []string{b}})
	if code != 400 {
		t.Fatalf("自依赖应 400：%d %v", code, out)
	}
	// 成环：A 依赖 B（B 已依赖 A）→ 400
	code, out = post(t, s, "/api/tasks/deps", map[string]any{"id": a, "dependsOn": []string{b}})
	if code != 400 || !strings.Contains(out["detail"].(string), "成环") {
		t.Fatalf("成环应 400：%d %v", code, out)
	}
	// 依赖不存在 → 建任务时 400
	code, out = post(t, s, "/api/tasks", map[string]any{
		"title": "坏依赖", "resources": map[string]int{"cpu": 1}, "dependsOn": []string{"task-nope"},
	})
	if code != 400 || out["error"] != "invalid_param" {
		t.Fatalf("未知依赖应 400：%d %v", code, out)
	}

	// 依赖未满足 → 409 dependency_blocked 并列出等待项
	code, out = post(t, s, "/api/acquire", map[string]any{"id": b})
	if code != 409 || out["error"] != "dependency_blocked" {
		t.Fatalf("依赖未满足应 409：%d %v", code, out)
	}
	waiting := out["waitingOn"].([]any)
	if len(waiting) != 1 || waiting[0] != a {
		t.Fatalf("waitingOn 应列出 A：%v", waiting)
	}
	// A 可以正常跑
	if code, out := post(t, s, "/api/acquire", map[string]any{"id": a}); code != 200 {
		t.Fatalf("A 应能拿租约：%d %v", code, out)
	}
	if code, out := post(t, s, "/api/release", map[string]any{"id": a, "result": "ok"}); code != 200 {
		t.Fatalf("A 释放失败：%d %v", code, out)
	}
	// A 完成后 B 可跑
	if code, out := post(t, s, "/api/acquire", map[string]any{"id": b}); code != 200 {
		t.Fatalf("依赖完成后 B 应能拿租约：%d %v", code, out)
	}
	// F 清空依赖（A 已完成，F 仍 approved）→ 200
	code, out = post(t, s, "/api/tasks/deps", map[string]any{"id": f, "dependsOn": []string{}})
	if code != 200 {
		t.Fatalf("清空依赖应 200：%d %v", code, out)
	}

	// DAG 端点：节点/边/顺序（A、B、F；F 已清依赖，只剩 A→B 一条边）
	code, dag := getDesktop(t, s, "/api/dag")
	if code != 200 {
		t.Fatalf("DAG 端点失败：%d", code)
	}
	if len(dag["nodes"].([]any)) != 3 {
		t.Fatalf("DAG 应有 3 个节点：%v", dag["nodes"])
	}
	edges := dag["edges"].([]any)
	if len(edges) != 1 {
		t.Fatalf("应只剩 A→B 一条边：%v", edges)
	}
	edge := edges[0].(map[string]any)
	if edge["from"] != a || edge["to"] != b {
		t.Fatalf("边方向应为 A→B：%v", edge)
	}
	order := dag["order"].([]any)
	if order[0] != a {
		t.Fatalf("拓扑序应 A 在前：%v", order)
	}
}

func TestDAGConcurrencyLimit(t *testing.T) {
	s, _ := newRuleClock(t)
	// 设置并发上限 1
	code, out := post(t, s, "/api/settings", map[string]any{"maxConcurrentTasks": 1})
	if code != 200 {
		t.Fatalf("设置并发上限失败：%d %v", code, out)
	}
	if out["settings"].(map[string]any)["maxConcurrentTasks"] != float64(1) {
		t.Fatalf("设置没生效：%v", out["settings"])
	}
	a := createTaskT24(t, s, map[string]any{
		"title": "GPU 任务", "resources": map[string]int{"gpu": 1}, "durationMin": 5,
	})
	b := createTaskT24(t, s, map[string]any{
		"title": "CPU 任务", "resources": map[string]int{"cpu": 1}, "durationMin": 5,
	})
	if code, out := post(t, s, "/api/acquire", map[string]any{"id": a}); code != 200 {
		t.Fatalf("第一个任务应能拿租约：%d %v", code, out)
	}
	// 资源不冲突（gpu vs cpu），但并发上限 1 → 第二个被拦
	code, out = post(t, s, "/api/acquire", map[string]any{"id": b})
	if code != 409 || out["error"] != "concurrency_limit" {
		t.Fatalf("并发上限应拦第二个任务：%d %v", code, out)
	}
	if out["limit"] != float64(1) || out["running"] != float64(1) {
		t.Fatalf("并发上限响应字段不对：%v", out)
	}
	// 释放后可以跑
	if code, out := post(t, s, "/api/release", map[string]any{"id": a, "result": "ok"}); code != 200 {
		t.Fatalf("释放失败：%d %v", code, out)
	}
	if code, out := post(t, s, "/api/acquire", map[string]any{"id": b}); code != 200 {
		t.Fatalf("释放后第二个任务应能跑：%d %v", code, out)
	}
	// GET /api/dag 反映上限与运行数
	code, dag := getDesktop(t, s, "/api/dag")
	if code != 200 || dag["maxConcurrent"] != float64(1) || dag["running"] != float64(1) {
		t.Fatalf("DAG 应反映并发状态：%d %v", code, dag)
	}
	// 非法上限 → 400
	code, _ = post(t, s, "/api/settings", map[string]any{"maxConcurrentTasks": 99})
	if code != 400 {
		t.Fatalf("非法并发上限应 400：%d", code)
	}
}

// ---------- 重试 / 放弃 / 失败级联 ----------

func TestRetryPolicyAndDependentFailure(t *testing.T) {
	s, clock := newRuleClock(t)
	// R：显式重试策略（2 次尝试，60 秒后重排）
	r := createTaskT24(t, s, map[string]any{
		"title": "会失败的任务", "resources": map[string]int{"cpu": 1}, "durationMin": 5,
		"maxAttempts": 2, "retryDelaySec": 60,
	})
	// D 依赖 R，E 依赖 D（验证传递级联）
	d := createTaskT24(t, s, map[string]any{
		"title": "D 后继", "resources": map[string]int{"cpu": 1}, "durationMin": 5,
		"dependsOn": []string{r},
	})
	createTaskT24(t, s, map[string]any{
		"title": "E 后继的后继", "resources": map[string]int{"cpu": 1}, "durationMin": 5,
		"dependsOn": []string{d},
	})

	// 1) 第一次失败 → 重排（attempts=1，nextRetryAt=+60s）
	if code, out := post(t, s, "/api/acquire", map[string]any{"id": r}); code != 200 {
		t.Fatalf("R 首次拿租约失败：%d %v", code, out)
	}
	code, out := post(t, s, "/api/release", map[string]any{"id": r, "result": "failed"})
	if code != 200 {
		t.Fatalf("失败释放应 200（业务体说明重试）：%d", code)
	}
	if out["retryScheduled"] != true || out["attempts"] != float64(1) || out["status"] != "approved" {
		t.Fatalf("应重排：%v", out)
	}
	if out["nextRetryAt"] == nil {
		t.Fatalf("应带 nextRetryAt：%v", out)
	}
	// 2) 冷却期内 acquire → retry_pending
	code, out = post(t, s, "/api/acquire", map[string]any{"id": r})
	if code != 409 || out["error"] != "retry_pending" {
		t.Fatalf("重试冷却应 409 retry_pending：%d %v", code, out)
	}
	if out["retryAfterSec"].(float64) <= 0 {
		t.Fatalf("retryAfterSec 应大于 0：%v", out)
	}
	// 3) 到点后可以跑；第二次失败 → 用尽转 failed
	advanceClock(clock, 61*time.Second)
	if code, out := post(t, s, "/api/acquire", map[string]any{"id": r}); code != 200 {
		t.Fatalf("冷却到点应能再跑：%d %v", code, out)
	}
	code, out = post(t, s, "/api/release", map[string]any{"id": r, "result": "failed"})
	if code != 200 || out["exhausted"] != true || out["status"] != "failed" {
		t.Fatalf("第二次失败应放弃：%d %v", code, out)
	}
	failedDeps := out["failedDependents"].([]any)
	if len(failedDeps) != 2 {
		t.Fatalf("应级联失败 D/E 两个后继：%v", failedDeps)
	}
	// 4) 状态与审计：R/D/E 都 failed；写了 task_failed 与 task_dep_failed
	_, st := getDesktop(t, s, "/api/state")
	status := map[string]string{}
	for _, raw := range st["tasks"].([]any) {
		m := raw.(map[string]any)
		status[m["id"].(string)] = m["status"].(string)
	}
	if status[r] != "failed" || status[d] != "failed" {
		t.Fatalf("R/D 应为 failed：%v", status)
	}
	kinds := eventKindsMap(t, s)
	if !kinds["task_failed"] || !kinds["task_dep_failed"] || !kinds["task_retry_scheduled"] {
		t.Fatalf("应写重试/放弃/级联审计事件：%v", kinds)
	}
	// 5) 依赖者已被级联标成 failed，acquire 直接拒绝（不会再走到依赖闸门）
	eID := ""
	for id, s2 := range status {
		if s2 == "failed" && id != r && id != d {
			eID = id
		}
	}
	if eID != "" {
		code, out = post(t, s, "/api/acquire", map[string]any{"id": eID})
		if code != 409 || out["status"] != "failed" {
			t.Fatalf("级联放弃的任务 acquire 应 409 failed：%d %v", code, out)
		}
	}
}

func TestReleaseFailureWithoutRetryKeepsV1(t *testing.T) {
	s, _ := newRuleClock(t)
	id := createTaskT24(t, s, map[string]any{
		"title": "无重试策略", "resources": map[string]int{"cpu": 1}, "durationMin": 5,
	})
	if code, _ := post(t, s, "/api/acquire", map[string]any{"id": id}); code != 200 {
		t.Fatalf("拿租约失败")
	}
	code, out := post(t, s, "/api/release", map[string]any{"id": id, "result": "failed"})
	if code != 200 {
		t.Fatalf("释放失败：%d", code)
	}
	// v1 语义：没声明重试策略的任务 release 一律 done，响应字节与加功能前一致
	// （不出现 retryScheduled/status/exhausted 这些 T24 字段）。
	for _, key := range []string{"retryScheduled", "status", "exhausted", "nextRetryAt"} {
		if _, ok := out[key]; ok {
			t.Fatalf("无重试策略不应有 %s 字段：%v", key, out)
		}
	}
	_, st := getDesktop(t, s, "/api/state")
	for _, raw := range st["tasks"].([]any) {
		m := raw.(map[string]any)
		if m["id"] == id && m["status"] != "done" {
			t.Fatalf("无重试策略应保持 v1 done：%v", m["status"])
		}
	}
}

// ---------- /api/state 输出 ----------

func TestStateIncludesRulesAndDAG(t *testing.T) {
	s, _ := newRuleClock(t)
	code, out := post(t, s, "/api/rules", ruleBody("状态里的规则",
		map[string]any{"kind": "event", "event": "acquire"},
		map[string]any{"kind": "notify", "message": "x"}, nil))
	if code != 200 || out["ok"] != true {
		t.Fatalf("建规则失败：%d %v", code, out)
	}
	code, st := getDesktop(t, s, "/api/state")
	if code != 200 {
		t.Fatalf("state 失败：%d", code)
	}
	rules, ok := st["rules"].([]any)
	if !ok || len(rules) != 1 {
		t.Fatalf("state 应带规则列表：%v", st["rules"])
	}
	dag, ok := st["dag"].(map[string]any)
	if !ok {
		t.Fatalf("state 应带 dag 摘要：%v", st["dag"])
	}
	for _, key := range []string{"order", "running", "maxConcurrent", "cycles", "failed"} {
		if _, ok := dag[key]; !ok {
			t.Fatalf("dag 摘要缺 %s：%v", key, dag)
		}
	}
}

// TestRuleYieldRequestInvalidated（P2 review）：规则发起的让路请求不是永久有效。
//
// 规则删除/停用后，下一次 sweep（acquire 顺手 sweep）必须清掉遗留 yieldRequested，
// 否则规则关掉了，持有者仍被要求让路、甚至被标 needsManual。
func TestRuleYieldRequestInvalidated(t *testing.T) {
	s, clock := newRuleClock(t)
	// 持有者：P3 任务，先跑起来
	holder := createTaskT24(t, s, map[string]any{
		"title": "低优先持有者", "resources": map[string]int{"gpu": 1},
		"durationMin": 30, "priority": "P3",
	})
	if code, _ := post(t, s, "/api/acquire", map[string]any{"id": holder}); code != 200 {
		t.Fatalf("持有者应拿到租约")
	}
	// 让路规则：CPU < 90（探针 10）→ 给最低优先级运行任务发让路请求
	code, out := post(t, s, "/api/rules", ruleBody("显存让路",
		map[string]any{"kind": "probe", "probe": "cpuPct", "op": "lt", "value": 90},
		map[string]any{"kind": "yield"},
		map[string]any{"cooldownSeconds": 0},
	))
	if code != 200 {
		t.Fatalf("建让路规则失败：%d %v", code, out)
	}
	ruleID := out["rule"].(map[string]any)["id"].(string)

	// 规则启用时：run 推进 → 租约上出现 rule:<id> 的让路请求
	if code, out := post(t, s, "/api/rules/run", nil); code != 200 || len(out["fired"].([]any)) != 1 {
		t.Fatalf("让路规则应触发：%d %v", code, out)
	}
	holderLease := func() map[string]any {
		_, st := getDesktop(t, s, "/api/state")
		for _, raw := range st["leases"].([]any) {
			l := raw.(map[string]any)
			if l["taskId"] == holder {
				return l
			}
		}
		t.Fatalf("找不到持有者租约")
		return nil
	}
	l := holderLease()
	req, _ := l["yieldRequested"].(map[string]any)
	if req == nil || req["by"] != "rule:"+ruleID {
		t.Fatalf("应由规则发起让路请求：%v", l["yieldRequested"])
	}

	// 停用规则 → 下一次 acquire 顺手 sweep 应清掉遗留请求（不产生超时/needsManual）
	if code, out := post(t, s, "/api/rules/toggle", map[string]any{"id": ruleID, "enabled": false}); code != 200 {
		t.Fatalf("停用规则失败：%d %v", code, out)
	}
	extra := createTaskT24(t, s, map[string]any{
		"title": "触发 sweep 的任务", "resources": map[string]int{"cpu": 1}, "durationMin": 5,
	})
	if code, out := post(t, s, "/api/acquire", map[string]any{"id": extra}); code != 200 {
		t.Fatalf("新任务应能拿租约（sweep 顺带执行）：%d %v", code, out)
	}
	if l = holderLease(); l["yieldRequested"] != nil {
		t.Fatalf("规则停用后遗留让路请求应被清掉：%v", l["yieldRequested"])
	}
	// 清理是「静默」的：不把持有者标成 needsManual
	_, st := getDesktop(t, s, "/api/state")
	for _, raw := range st["tasks"].([]any) {
		m := raw.(map[string]any)
		if m["id"] == holder && m["needsManual"] == true {
			t.Fatalf("规则停用不应把持有者标成 needsManual：%v", m)
		}
	}

	// 规则重新启用 + 冷却过后再触发；然后删除规则 → 请求再次失效
	advanceClock(clock, 61*time.Second)
	if code, out := post(t, s, "/api/rules/toggle", map[string]any{"id": ruleID, "enabled": true}); code != 200 {
		t.Fatalf("重新启用失败：%d %v", code, out)
	}
	if code, out := post(t, s, "/api/rules/run", nil); code != 200 || len(out["fired"].([]any)) != 1 {
		t.Fatalf("重新启用后应再次触发：%d %v", code, out)
	}
	if req, _ := holderLease()["yieldRequested"].(map[string]any); req == nil {
		t.Fatalf("重新启用后应重新发让路请求")
	}
	if code, _ := post(t, s, "/api/rules/delete", map[string]any{"id": ruleID}); code != 200 {
		t.Fatalf("删除规则失败")
	}
	extra2 := createTaskT24(t, s, map[string]any{
		"title": "再次触发 sweep 的任务", "resources": map[string]int{"cpu": 1}, "durationMin": 5,
	})
	if code, out := post(t, s, "/api/acquire", map[string]any{"id": extra2}); code != 200 {
		t.Fatalf("第二个新任务应能拿租约：%d %v", code, out)
	}
	if l = holderLease(); l["yieldRequested"] != nil {
		t.Fatalf("规则删除后遗留让路请求应被清掉：%v", l["yieldRequested"])
	}
}

// ---------- T22 加固第二轮复审 P0-2：规则入口不能自助造 P-1 ----------

// TestRuleQueueTaskRejectsP1Entry：POST /api/rules 带 action.priority=P-1 → 400 invalid_param。
//
// review 实测攻击链：伪造 X-Arbiter-Client: desktop（无 cap）→ 建 P-1 规则 → run
// 产生 P-1 任务。P-1 是人工钦定的最高档、独占强杀发起权，规则（自动化）一律不能
// 设置；这条测试钉住保存入口的拒绝。
func TestRuleQueueTaskRejectsP1Entry(t *testing.T) {
	s, _ := newRuleClock(t)
	code, out := post(t, s, "/api/rules", ruleBody("自助 P-1 规则",
		map[string]any{"kind": "probe", "probe": "cpuPct", "op": "lt", "value": 90},
		map[string]any{"kind": "queue_task", "taskTitle": "越权 P-1", "resources": map[string]int{"cpu": 1},
			"durationMin": 10, "priority": "P-1"},
		map[string]any{"cooldownSeconds": 0},
	))
	if code != 400 || out["error"] != "invalid_param" {
		t.Fatalf("规则带 P-1 应 400 invalid_param：%d %v", code, out)
	}
	if detail, _ := out["detail"].(string); !strings.Contains(detail, "不允许 P-1") {
		t.Fatalf("错误原因应说明 P-1 被禁：%v", out)
	}
	// 校验失败不能落库；P0（及以下）仍然允许，规则照常能建普通任务。
	_, st := listRules(t, s)
	if rules, _ := st["rules"].([]any); len(rules) != 0 {
		t.Fatalf("被拒绝的规则不应落库：%v", rules)
	}
	code, out = post(t, s, "/api/rules", ruleBody("正常 P0 规则",
		map[string]any{"kind": "probe", "probe": "cpuPct", "op": "lt", "value": 90},
		map[string]any{"kind": "queue_task", "taskTitle": "普通任务", "resources": map[string]int{"cpu": 1},
			"durationMin": 10, "priority": "P0"},
		map[string]any{"cooldownSeconds": 0},
	))
	if code != 200 {
		t.Fatalf("P0 规则应允许：%d %v", code, out)
	}
}

// TestRuleRunLegacyP1NeverCreatesP1：升级前存下的历史规则即使带 P-1，
// 运行期也必须降档到 P0（不产出 P-1 任务），并在 fired detail 里写明。
func TestRuleRunLegacyP1NeverCreatesP1(t *testing.T) {
	s, _ := newRuleClock(t)
	st, err := s.Store.Load()
	if err != nil {
		t.Fatalf("读状态失败：%v", err)
	}
	// 绕过 API/Normalize 直接塞进状态：模拟升级前的历史规则或直接改库。
	st.Rules = append(st.Rules, core.Rule{
		ID: "rule-legacy-p1", Name: "历史 P-1 规则", Enabled: true, CooldownSeconds: 0,
		Trigger: core.RuleTrigger{Kind: core.RuleTriggerProbe, Probe: "cpuPct", Op: core.RuleOpLT, Value: func() *float64 { v := 90.0; return &v }()},
		Action: core.RuleAction{
			Kind: core.RuleActionQueueTask, TaskTitle: "历史越权任务",
			Resources: map[string]int{"cpu": 1}, DurationMin: 10, Priority: "P-1",
		},
	})
	if err := s.Store.Save(st); err != nil {
		t.Fatalf("写状态失败：%v", err)
	}

	code, out := post(t, s, "/api/rules/run", nil)
	if code != 200 {
		t.Fatalf("推进规则应 200：%d %v", code, out)
	}
	// 从 state 复核：规则建的任务必须是 P0，且全库没有任何 P-1 任务。
	_, state := getDesktop(t, s, "/api/state")
	found := false
	for _, raw := range state["tasks"].([]any) {
		task := raw.(map[string]any)
		if task["priority"] == "P-1" {
			t.Fatalf("规则运行不得产出 P-1 任务：%v", task)
		}
		if task["origin"] == core.RuleOriginPrefix+"rule-legacy-p1" {
			found = true
			if task["priority"] != "P0" {
				t.Fatalf("历史规则的 P-1 应降档到 P0，实际 %v", task["priority"])
			}
		}
	}
	if !found {
		t.Fatalf("历史规则应触发并建任务：%v", state["tasks"])
	}
	// fired detail 里能看到降档原因（审计/排障可发现）。
	fired, _ := out["fired"].([]any)
	if len(fired) == 0 {
		t.Fatalf("应有一条规则触发：%v", out)
	}
	detail, _ := fired[0].(map[string]any)["detail"].(map[string]any)
	if detail["priorityDowngraded"] != true {
		t.Fatalf("fired detail 应标记 priorityDowngraded：%v", fired[0])
	}
}

func TestR1_02_ReleaseRound(t *testing.T) {
	for _, which := range []string{"stale_pair", "conflicting_pair", "old_only", "current_pair", "task_only", "lease_only", "other_holder", "neither"} {
		t.Run(which, func(t *testing.T) {
			s, clock := newRuleClock(t)
			s.NotifyEventsSync = true
			s.DurationLog = filepath.Join(t.TempDir(), "durations.csv")
			s.HolderPIDLookup = func(string) int { return os.Getpid() }
			id := createTaskT24(t, s, map[string]any{"title": "retry", "resources": []string{"cpu"}, "durationMin": 5, "maxAttempts": 2, "retryDelaySec": 60})
			dep := createTaskT24(t, s, map[string]any{"title": "dependent", "resources": []string{"cpu"}, "dependsOn": []string{id}})
			acquire := func(task string) string {
				t.Helper()
				code, b := postAgent(t, s, "/api/acquire", map[string]any{"id": task})
				if code != 200 {
					t.Fatalf("acquire: %d %v", code, b["error"])
				}
				return b["lease"].(map[string]any)["id"].(string)
			}
			release := func(req map[string]any, want int) any {
				t.Helper()
				code, b := postAgent(t, s, "/api/release", req)
				if code != want {
					t.Fatalf("release: %d %v", code, b["error"])
				}
				return b["released"]
			}
			first := acquire(id)
			if release(map[string]any{"taskId": id, "leaseId": first, "result": "failed"}, 200) != id {
				t.Fatal("first failure not recorded")
			}
			advanceClock(clock, 61*time.Second)
			if which == "other_holder" {
				s.HolderPIDLookup = func(string) int { return os.Getpid() + 1 }
			}
			current := acquire(id)
			s.HolderPIDLookup = func(string) int { return os.Getpid() }
			task := findTaskByID(t, s, id)
			if current == "" || first == current || task.Status != core.TaskRunning || task.LeaseID != current || task.Attempts != 1 {
				t.Fatal("retry not active")
			}
			req := map[string]any{"taskId": id, "leaseId": current, "result": "failed"}
			want := 200
			var other, otherLease string
			switch which {
			case "stale_pair":
				req["leaseId"] = first
			case "old_only":
				delete(req, "taskId")
				req["leaseId"] = first
			case "conflicting_pair":
				other = createTaskT24(t, s, map[string]any{"title": "unrelated", "resources": []string{"cpu"}})
				otherLease = acquire(other)
				req["leaseId"] = otherLease
			case "neither":
				req = map[string]any{}
			case "other_holder":
				want = 403
			case "task_only":
				req = map[string]any{"id": id}
			case "lease_only":
				req = map[string]any{"leaseId": current}
			case "current_pair":
				req["result"] = "success"
			}
			effects := func() (int64, int) {
				f, err := os.Stat(s.DurationLog)
				if err != nil {
					t.Fatal(err)
				}
				ev, err := s.Store.RecentEvents(100)
				if err != nil {
					t.Fatal(err)
				}
				n := 0
				for _, e := range ev {
					if e.Kind == "task_failed" || e.Kind == "task_dep_failed" {
						n++
					}
				}
				return f.Size(), n
			}
			size, events := effects()
			released := release(req, want)
			task = findTaskByID(t, s, id)
			if which == "current_pair" || which == "task_only" || which == "lease_only" {
				if released != id || task.Status != core.TaskDone || task.LeaseID != "" || release(req, 200) != nil {
					t.Fatal("expected one release")
				}
				return
			}
			st, err := s.Store.Load()
			if err != nil {
				t.Fatal(err)
			}
			next, n := effects()
			l := core.HolderLease(st.Leases, id)
			t.Logf("released=%t running=%t attempts=%d durationDelta=%d failures=%d", released != nil, task.Status == core.TaskRunning, task.Attempts, next-size, n-events)
			if released != nil || l == nil || l.ID != current || task.Status != core.TaskRunning || task.LeaseID != current || task.Attempts != 1 || findTaskByID(t, s, dep).Status == core.TaskFailed || next != size || n != events {
				t.Error("release affected the next round")
			}
			if other != "" {
				if u := core.HolderLease(st.Leases, other); u == nil || u.ID != otherLease {
					t.Error("other lease lost")
				}
			}
		})
	}
}
