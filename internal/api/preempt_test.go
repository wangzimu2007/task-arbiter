package api

import (
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

// ---------- T21 抢占阶段 1 的端到端用例 ----------
//
// 覆盖验收要求：让路请求可下发、preempted 可恢复、签到类默认不可抢占；
// 另外覆盖风险点：P-1 永不让、让路宽限超时转人工、冷却/指数退避防无限循环。

// newPreemptClock 建一个可手动推进时钟的服务器（release/acquire 的时间都走 s.Now）。
func newPreemptClock(t *testing.T) (*Server, *testClock) {
	t.Helper()
	s := newTestServer(t, freeState(), goodProbe())
	clock := newTestClock(time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local))
	s.Now = clock.Now
	return s, clock
}

func advanceClock(clock *testClock, d time.Duration) { clock.Advance(d) }

func createTaskT21(t *testing.T, s *Server, body map[string]any) string {
	t.Helper()
	code, out := post(t, s, "/api/tasks", body)
	if code != 200 {
		t.Fatalf("建任务失败：%d %v", code, out)
	}
	return out["task"].(map[string]any)["id"].(string)
}

func acquireTaskT21(t *testing.T, s *Server, id string) (int, map[string]any) {
	t.Helper()
	return post(t, s, "/api/acquire", map[string]any{"id": id})
}

func releaseTaskT21(t *testing.T, s *Server, id, result string) (int, map[string]any) {
	t.Helper()
	body := map[string]any{"id": id}
	if result != "" {
		body["result"] = result
	}
	return post(t, s, "/api/release", body)
}

// stateTaskT21 从 /api/state 里取一个任务（不存在直接 Fatal）。
func stateTaskT21(t *testing.T, s *Server, id string) map[string]any {
	t.Helper()
	_, st := getDesktop(t, s, "/api/state")
	for _, raw := range st["tasks"].([]any) {
		m := raw.(map[string]any)
		if m["id"] == id {
			return m
		}
	}
	t.Fatalf("state 里找不到任务 %s", id)
	return nil
}

func stateLeasesT21(t *testing.T, s *Server) []any {
	t.Helper()
	_, st := getDesktop(t, s, "/api/state")
	return st["leases"].([]any)
}

// eventKindsT21 读最近的审计事件 kind（新→旧），用于断言状态机确实写了事件。
func eventKindsT21(t *testing.T, s *Server) map[string]bool {
	t.Helper()
	evs, err := s.Store.RecentEvents(50)
	if err != nil {
		t.Fatalf("读审计事件失败：%v", err)
	}
	out := map[string]bool{}
	for _, e := range evs {
		out[e.Kind] = true
	}
	return out
}

// TestPreemptPriorityAndRequeue 覆盖核心闭环：
// 高优先级请求让路（带宽限期）→ 持有者到安全点 yielded → 进入 preempted + 中断快照 →
// 冷却期内不可运行 → 冷却到期自动重排队 → 请求方拿到资源。
func TestPreemptPriorityAndRequeue(t *testing.T) {
	s, clock := newPreemptClock(t)

	holder := createTaskT21(t, s, map[string]any{
		"title": "低优先持有者", "resources": map[string]int{"gpu": 1},
		"durationMin": 30, "priority": "P3",
	})
	if code, _ := acquireTaskT21(t, s, holder); code != 200 {
		t.Fatalf("持有者应拿到租约：%d", code)
	}
	requester := createTaskT21(t, s, map[string]any{
		"title": "高优先请求者", "resources": map[string]int{"gpu": 1},
		"durationMin": 10, "priority": "P0",
	})

	// 1) 让路请求可下发：409 yield_requested + 宽限期信息。
	code, body := acquireTaskT21(t, s, requester)
	if code != 409 || body["error"] != "yield_requested" {
		t.Fatalf("高优先级应收到 yield_requested：%d %v", code, body)
	}
	if got := body["retryAfterSec"].(float64); got <= 0 || got > 180 {
		t.Fatalf("retryAfterSec 应在 (0,180]，got %v", got)
	}
	if body["graceSec"].(float64) != 180 {
		t.Fatalf("graceSec 应为 180，got %v", body["graceSec"])
	}
	holders := body["holders"].([]any)
	if len(holders) != 1 || holders[0].(map[string]any)["yieldable"] != true {
		t.Fatalf("应列出可让路的持有者：%v", holders)
	}
	// 让路标记落到租约上，带宽限期截止时间。
	leases := stateLeasesT21(t, s)
	if len(leases) != 1 {
		t.Fatalf("应只有一条租约：%d", len(leases))
	}
	yr := leases[0].(map[string]any)["yieldRequested"].(map[string]any)
	if yr["deadline"] == nil || yr["timedOut"] == true {
		t.Fatalf("租约应带未超时的宽限期截止时间：%v", yr)
	}

	// 2) 防无限宽限：重试不刷新截止时间，剩余时间递减。
	advanceClock(clock, 30*time.Second)
	code, body = acquireTaskT21(t, s, requester)
	if code != 409 || body["error"] != "yield_requested" {
		t.Fatalf("宽限期内重试仍是 yield_requested：%d %v", code, body)
	}
	if got := body["retryAfterSec"].(float64); got > 150 {
		t.Fatalf("剩余宽限不应被刷新（30s 后应 ≤150s），got %v", got)
	}

	// 3) 持有者到安全点让路（v1 wrap-task 的 result=yielded）→ preempted + 快照。
	code, rel := releaseTaskT21(t, s, holder, "yielded")
	if code != 200 || rel["preempted"] != true {
		t.Fatalf("yielded 释放应进入 preempted：%d %v", code, rel)
	}
	if rel["interrupt"] == nil {
		t.Fatalf("释放响应应带中断快照：%v", rel)
	}
	if len(stateLeasesT21(t, s)) != 0 {
		t.Fatalf("让路后租约应释放")
	}
	task := stateTaskT21(t, s, holder)
	if task["status"] != "preempted" {
		t.Fatalf("任务应进入 preempted，got %v", task["status"])
	}
	if task["preemptCount"].(float64) != 1 || task["preemptedAt"] == nil || task["preemptReason"] == nil {
		t.Fatalf("任务应带让路计数/时间/原因：%v", task)
	}
	snap := task["interrupt"].(map[string]any)
	if snap["taskId"] != holder || snap["leaseId"] == nil || snap["statusBefore"] != "running" {
		t.Fatalf("快照关键字段不全：%v", snap)
	}
	if snap["yieldRequested"] == nil || snap["at"] == nil || snap["requeueAt"] == nil {
		t.Fatalf("快照应记录让路请求/时间点/重排队时间：%v", snap)
	}
	if res := snap["resources"].(map[string]any); res["gpu"].(float64) != 1 {
		t.Fatalf("快照应记录资源：%v", res)
	}
	_, st := getDesktop(t, s, "/api/state")
	if preempted := st["preempted"].([]any); len(preempted) != 1 {
		t.Fatalf("/api/state 应有 1 条 preempted 任务：%v", preempted)
	}

	// 4) 冷却期内该任务不可运行，但错误里带 preempted 状态与剩余冷却。
	code, cold := acquireTaskT21(t, s, holder)
	if code != 409 || cold["error"] != "not approved" || cold["status"] != "preempted" {
		t.Fatalf("冷却期内 acquire 应返回 not approved + status=preempted：%d %v", code, cold)
	}
	if cold["retryAfterSec"].(float64) <= 0 || cold["manualRequired"] == true {
		t.Fatalf("冷却期内应给 retryAfterSec 且不要求人工：%v", cold)
	}

	// 5) 冷却到期 → 自动重排队；请求方拿到资源。
	advanceClock(clock, 121*time.Second)
	if code, out := acquireTaskT21(t, s, requester); code != 200 {
		t.Fatalf("冷却到期后请求方应能拿到资源：%d %v", code, out)
	}
	task = stateTaskT21(t, s, holder)
	if task["status"] != "approved" {
		t.Fatalf("让路任务应自动重排队（approved），got %v", task["status"])
	}
	snap = task["interrupt"].(map[string]any)
	if snap["recoveredAt"] == nil || snap["requeueReason"] != "auto" {
		t.Fatalf("快照应记录自动恢复：%v", snap)
	}

	// 6) 审计事件齐全。
	kinds := eventKindsT21(t, s)
	for _, want := range []string{"task_yield_requested", "task_preempted", "task_requeued"} {
		if !kinds[want] {
			t.Fatalf("应写入审计事件 %s，实际：%v", want, kinds)
		}
	}
}

// TestPreemptP1AndSigninNotYieldable 覆盖「P-1 永远不让」与「签到类默认不可抢占」。
func TestPreemptP1AndSigninNotYieldable(t *testing.T) {
	s, _ := newPreemptClock(t)
	holderP1 := createTaskT21(t, s, map[string]any{
		"title": "P-1 钉住", "resources": map[string]int{"gpu": 1},
		"durationMin": 30, "priority": "P-1",
	})
	if code, _ := acquireTaskT21(t, s, holderP1); code != 200 {
		t.Fatalf("P-1 持有者申请失败")
	}
	requester := createTaskT21(t, s, map[string]any{
		"title": "P0 请求者", "resources": map[string]int{"gpu": 1}, "priority": "P0",
	})
	code, body := acquireTaskT21(t, s, requester)
	if code != 409 || body["error"] != "blocked_by_non_yieldable" {
		t.Fatalf("P-1 持有者不应被抢占：%d %v", code, body)
	}
	holders := body["holders"].([]any)
	if holders[0].(map[string]any)["yieldable"] != false {
		t.Fatalf("holders 应标 yieldable=false：%v", holders)
	}
	// 手动任务也不能要求 P-1 让路（P-1 是人工钦定的最高档）。
	manual := createTaskT21(t, s, map[string]any{
		"title": "手动抢", "resources": map[string]int{"gpu": 1}, "manual": true,
	})
	if code, body = acquireTaskT21(t, s, manual); code != 409 || body["error"] != "blocked_by_non_yieldable" {
		t.Fatalf("手动任务也不能抢 P-1：%d %v", code, body)
	}

	// 签到类持有者：默认不可抢占。
	s2, _ := newPreemptClock(t)
	signin := createTaskT21(t, s2, map[string]any{
		"title": "签到持有者", "kind": "signin", "resources": map[string]int{"gpu": 1},
	})
	if code, _ := acquireTaskT21(t, s2, signin); code != 200 {
		t.Fatalf("签到任务应能拿到租约")
	}
	req2 := createTaskT21(t, s2, map[string]any{
		"title": "普通请求者", "resources": map[string]int{"gpu": 1}, "priority": "P0",
	})
	if code, body = acquireTaskT21(t, s2, req2); code != 409 || body["error"] != "blocked_by_non_yieldable" {
		t.Fatalf("签到类不应被抢占：%d %v", code, body)
	}
}

// TestYieldGraceTimeoutNeedsManual 覆盖「不杀进程，超时标记需人工处理」：
// 宽限期内不释放 → 持有者标 needsManual + yield_timeout 事件；之后要人工 resume 才能回到排队。
func TestYieldGraceTimeoutNeedsManual(t *testing.T) {
	s, clock := newPreemptClock(t)
	holder := createTaskT21(t, s, map[string]any{
		"title": "赖着不走", "resources": map[string]int{"gpu": 1}, "priority": "P3",
	})
	acquireTaskT21(t, s, holder)
	requester := createTaskT21(t, s, map[string]any{
		"title": "等不到", "resources": map[string]int{"gpu": 1}, "priority": "P0",
	})
	if code, body := acquireTaskT21(t, s, requester); code != 409 || body["error"] != "yield_requested" {
		t.Fatalf("应先请求让路：%d %v", code, body)
	}

	// 宽限期（180s）过后重试：不再请求让路，转「不可让路/需人工」。
	advanceClock(clock, 181*time.Second)
	code, body := acquireTaskT21(t, s, requester)
	if code != 409 || body["error"] != "blocked_by_non_yieldable" {
		t.Fatalf("超时后应返回 blocked_by_non_yieldable：%d %v", code, body)
	}
	holders := body["holders"].([]any)
	if holders[0].(map[string]any)["needsManual"] != true {
		t.Fatalf("超时持有者应标 needsManual：%v", holders)
	}
	task := stateTaskT21(t, s, holder)
	if task["needsManual"] != true || task["manualReason"] == nil {
		t.Fatalf("持有者任务应标需人工处理并说明原因：%v", task)
	}
	leases := stateLeasesT21(t, s)
	yr := leases[0].(map[string]any)["yieldRequested"].(map[string]any)
	if yr["timedOut"] != true {
		t.Fatalf("租约让路请求应标 timedOut：%v", yr)
	}
	if !eventKindsT21(t, s)["task_yield_timeout"] {
		t.Fatalf("应写入 task_yield_timeout 审计事件")
	}

	// 阶段 1 不杀进程：即使超时，持有者仍可到安全点让路 → 进 preempted，但保留需人工标记。
	code, rel := releaseTaskT21(t, s, holder, "yielded")
	if code != 200 || rel["preempted"] != true {
		t.Fatalf("超时后让路仍应进入 preempted：%d %v", code, rel)
	}
	if stateTaskT21(t, s, holder)["needsManual"] != true {
		t.Fatalf("超时转人工的标记不应被自动清掉")
	}

	// 人工恢复：清标记、回排队。
	code, resumed := post(t, s, "/api/tasks/resume", map[string]any{"id": holder})
	if code != 200 || resumed["task"].(map[string]any)["status"] != "approved" {
		t.Fatalf("人工恢复应回到 approved：%d %v", code, resumed)
	}
	task = stateTaskT21(t, s, holder)
	if task["needsManual"] == true || task["manualReason"] != nil {
		t.Fatalf("人工恢复应清掉需人工标记：%v", task)
	}
	// 人工恢复清掉连续让路计数（0 带 omitempty，字段可能直接不出现）。
	if n, ok := task["preemptCount"].(float64); ok && n != 0 {
		t.Fatalf("人工恢复应清掉连续让路计数：%v", n)
	}
	if !eventKindsT21(t, s)["task_resumed"] {
		t.Fatalf("应写入 task_resumed 审计事件")
	}
}

// TestPreemptLoopGuardEndToEnd 覆盖「不能无限循环让路」：
// 同一任务连续被让路 3 次 → 转人工，不再自动重排队；人工 resume 后恢复。
func TestPreemptLoopGuardEndToEnd(t *testing.T) {
	s, clock := newPreemptClock(t)
	holder := createTaskT21(t, s, map[string]any{
		"title": "总被挤", "resources": map[string]int{"gpu": 1}, "priority": "P3",
	})

	var prevRequester string
	for round := 1; round <= 3; round++ {
		if code, out := acquireTaskT21(t, s, holder); code != 200 {
			t.Fatalf("第 %d 轮持有者应能拿到租约：%d %v", round, code, out)
		}
		requester := createTaskT21(t, s, map[string]any{
			"title": "插队者", "resources": map[string]int{"gpu": 1}, "priority": "P0",
			"durationMin": 5,
		})
		if code, body := acquireTaskT21(t, s, requester); code != 409 || body["error"] != "yield_requested" {
			t.Fatalf("第 %d 轮应请求让路：%d %v", round, code, body)
		}
		code, rel := releaseTaskT21(t, s, holder, "yielded")
		if code != 200 || rel["preempted"] != true {
			t.Fatalf("第 %d 轮让路应进 preempted：%d %v", round, code, rel)
		}
		task := stateTaskT21(t, s, holder)
		if got := task["preemptCount"].(float64); int(got) != round {
			t.Fatalf("第 %d 轮让路计数应为 %d，got %v", round, round, got)
		}
		if round == 3 {
			break
		}
		// 冷却（指数退避：120s / 240s）到期 → 自动重排队，然后释放请求者给下一轮腾资源。
		advanceClock(clock, time.Duration(120*1<<(round-1)+1)*time.Second)
		if code, out := acquireTaskT21(t, s, requester); code != 200 {
			t.Fatalf("第 %d 轮冷却到期后请求者应拿到资源：%d %v", round, code, out)
		}
		if task := stateTaskT21(t, s, holder); task["status"] != "approved" {
			t.Fatalf("第 %d 轮让路任务应自动重排队，got %v", round, task["status"])
		}
		if code, _ := releaseTaskT21(t, s, requester, "ok"); code != 200 {
			t.Fatalf("第 %d 轮释放请求者失败", round)
		}
		prevRequester = requester
	}
	_ = prevRequester

	// 第 3 次让路达到上限：转人工、停止自动重排队。
	task := stateTaskT21(t, s, holder)
	if task["needsManual"] != true || task["manualReason"] == nil {
		t.Fatalf("连续让路超限应转人工：%v", task)
	}
	if !eventKindsT21(t, s)["task_preempt_needs_manual"] {
		t.Fatalf("应写入 task_preempt_needs_manual 审计事件")
	}
	advanceClock(clock, 24*time.Hour)
	if task = stateTaskT21(t, s, holder); task["status"] != "preempted" {
		t.Fatalf("需人工后不应再自动重排队，got %v", task["status"])
	}
	code, cold := acquireTaskT21(t, s, holder)
	if code != 409 || cold["manualRequired"] != true {
		t.Fatalf("需人工时应提示 manualRequired：%d %v", code, cold)
	}

	// 人工恢复后可以继续跑。
	if code, out := post(t, s, "/api/tasks/resume", map[string]any{"id": holder}); code != 200 {
		t.Fatalf("人工恢复失败：%d %v", code, out)
	}
	if code, out := acquireTaskT21(t, s, holder); code != 200 {
		t.Fatalf("人工恢复后应能拿到租约：%d %v", code, out)
	}
}

// TestYieldAckEndpoint 覆盖「持有者主动上报已到安全点」的 POST /api/yield 变体。
func TestYieldAckEndpoint(t *testing.T) {
	s, _ := newPreemptClock(t)
	holder := createTaskT21(t, s, map[string]any{
		"title": "可暂停的持有者", "resources": map[string]int{"gpu": 1}, "priority": "P3",
	})
	acquireTaskT21(t, s, holder)
	requester := createTaskT21(t, s, map[string]any{
		"title": "等让路", "resources": map[string]int{"gpu": 1}, "priority": "P0",
	})
	if code, body := acquireTaskT21(t, s, requester); code != 409 || body["error"] != "yield_requested" {
		t.Fatalf("应先请求让路：%d %v", code, body)
	}

	code, out := post(t, s, "/api/yield", map[string]any{"taskId": holder})
	if code != 200 || out["preempted"] != true {
		t.Fatalf("yield ack 应进入 preempted：%d %v", code, out)
	}
	if len(stateLeasesT21(t, s)) != 0 {
		t.Fatalf("yield ack 后租约应释放")
	}
	task := stateTaskT21(t, s, holder)
	if task["status"] != "preempted" || task["interrupt"] == nil {
		t.Fatalf("yield ack 应留下中断快照：%v", task)
	}

	// 重复 ack：租约已不在 → 404 lease_not_found。
	if code, _ := post(t, s, "/api/yield", map[string]any{"taskId": holder}); code != 404 {
		t.Fatalf("重复 yield ack 应 404 lease_not_found，got %d", code)
	}

	// 没有让路请求时不能主动进 preempted。
	other := createTaskT21(t, s, map[string]any{
		"title": "没人请我让路", "resources": map[string]int{"gpu": 1},
	})
	acquireTaskT21(t, s, other)
	code, body := post(t, s, "/api/yield", map[string]any{"taskId": other})
	if code != 409 || body["error"] != "no_yield_request" {
		t.Fatalf("没有让路请求时应 no_yield_request：%d %v", code, body)
	}
	// 缺 taskId → 400。
	if code, _ := post(t, s, "/api/yield", map[string]any{}); code != 400 {
		t.Fatalf("缺 taskId 应 400，got %d", code)
	}
}

// TestResumeValidation 覆盖 resume 的边界：只有 preempted 能恢复。
func TestResumeValidation(t *testing.T) {
	s, _ := newPreemptClock(t)
	if code, body := post(t, s, "/api/tasks/resume", map[string]any{"id": ""}); code != 400 {
		t.Fatalf("空 id 应 400：%d %v", code, body)
	}
	if code, body := post(t, s, "/api/tasks/resume", map[string]any{"id": "task-nope"}); code != 404 {
		t.Fatalf("不存在的任务应 404：%d %v", code, body)
	}
	id := createTaskT21(t, s, map[string]any{
		"title": "普通任务", "resources": map[string]int{"cpu": 1},
	})
	if code, body := post(t, s, "/api/tasks/resume", map[string]any{"id": id}); code != 400 {
		t.Fatalf("非 preempted 且无 needsManual 的任务应 400：%d %v", code, body)
	}

	// 运行中的任务被标 needsManual 后，端点必须允许清除标记（否则无解除路径）。
	if err := s.Store.Update(func(st *core.State) error {
		for i := range st.Tasks {
			if st.Tasks[i].ID == id {
				st.Tasks[i].Status = core.TaskRunning
				st.Tasks[i].NeedsManual = true
				st.Tasks[i].ManualReason = "让路超时"
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("改状态失败：%v", err)
	}
	if code, body := post(t, s, "/api/tasks/resume", map[string]any{"id": id}); code != 200 {
		t.Fatalf("needsManual 的运行任务应允许清除：%d %v", code, body)
	}
	got := stateTaskT21(t, s, id)
	if got["status"] != "running" || got["needsManual"] == true {
		t.Fatalf("只应清标记、不应改状态：%v", got)
	}
}

// TestDeleteRequesterClearsYield：请求方被删后，让路请求应立即失效；
// 持有者随后以 yielded 释放应按普通完成处理，不能多排一轮 preempted。
func TestDeleteRequesterClearsYield(t *testing.T) {
	s, _ := newPreemptClock(t)
	holder := createTaskT21(t, s, map[string]any{
		"title": "持有者", "resources": map[string]int{"gpu": 1}, "priority": "P3",
	})
	if code, _ := acquireTaskT21(t, s, holder); code != 200 {
		t.Fatalf("持有者应拿到租约：%d", code)
	}
	requester := createTaskT21(t, s, map[string]any{
		"title": "请求者", "resources": map[string]int{"gpu": 1}, "priority": "P0",
	})
	if code, body := acquireTaskT21(t, s, requester); code != 409 || body["error"] != "yield_requested" {
		t.Fatalf("应先请求让路：%d %v", code, body)
	}
	if code, body := post(t, s, "/api/tasks/delete", map[string]any{"id": requester}); code != 200 {
		t.Fatalf("删除请求方应 200：%d %v", code, body)
	}
	leases := stateLeasesT21(t, s)
	if leases[0].(map[string]any)["yieldRequested"] == nil {
		t.Fatalf("删除后请求标记应保留给 release/sweep 做 liveness 判定：%v", leases[0])
	}
	code, rel := releaseTaskT21(t, s, holder, "yielded")
	if code != 200 || rel["preempted"] == true {
		t.Fatalf("死请求下的 yielded 应走普通完成：%d %v", code, rel)
	}
	if got := stateTaskT21(t, s, holder); got["status"] != "done" {
		t.Fatalf("持有者应完成而不是 preempted：%v", got)
	}
}
