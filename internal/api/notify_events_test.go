package api

// T58：业务事件 → 通知渠道的端到端测试。
//
// 用 TLS 假 provider（webhook）接收消息，断言：
//   - 至少 5 类业务事件在真实业务路径上会被分发（pending / 最终失败 / 让路 / preempted /
//     备份失败 / 服务降级 / 租约过期等）；
//   - severity 映射、去重键、全局免打扰、总开关、渠道 minSeverity 生效；
//   - 生产默认异步：慢/坏 provider 不拖慢主流程（建任务照常 200 且很快返回）。
//
// 测试里把 s.NotifyEventsSync 置 true 是为了确定性（生产默认 false = 异步）。

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/notify"
)

// countNow 线程安全地读假 provider 的命中数（异步用例会跨协程计数）。
func (f *fakeNotifyEndpoint) countNow() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.count
}

// newNotifyEventServer 建一个带假 webhook 渠道、同步分发、可拨时钟的测试服务器。
func newNotifyEventServer(t *testing.T, st *core.State, p core.ProbeResult) (*Server, *fakeNotifyEndpoint, *testClock) {
	t.Helper()
	ep, ts, client := newFakeNotifyEndpoint(t, 0)
	s := newTestServer(t, st, p)
	clock := newTestClock(time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local))
	s.Now = clock.Now
	s.NotifyHTTPClient = client
	s.NotifyEventsSync = true
	createWebhookChannel(t, s, "ch-events", ts.URL+"/hook", nil)
	return s, ep, clock
}

// testNotifyEvent 构造一条 warn 级测试事件（severity 由事件映射表兜底，这里显式给）。
func testNotifyEvent(dedupeKey, title string) apibase.NotifyEvent {
	return apibase.NotifyEvent{
		Event:     "test_event",
		Severity:  notify.SeverityWarn,
		Title:     title,
		Body:      "测试正文",
		DedupeKey: dedupeKey,
	}
}

// notifyDeliveries 返回最近的发送记录（新→旧）。
func notifyDeliveries(t *testing.T, s *Server) []map[string]any {
	t.Helper()
	code, out := doAPI(t, s, http.MethodGet, "/api/notify/deliveries?limit=50", nil, true)
	if code != 200 {
		t.Fatalf("读发送记录失败：%d %v", code, out)
	}
	raw, _ := out["deliveries"].([]any)
	list := make([]map[string]any, 0, len(raw))
	for _, it := range raw {
		if m, ok := it.(map[string]any); ok {
			list = append(list, m)
		}
	}
	return list
}

// notifyEventNames 提取发送记录里的事件名（失败信息用）。
func notifyEventNames(t *testing.T, s *Server) []string {
	t.Helper()
	out := []string{}
	for _, d := range notifyDeliveries(t, s) {
		if name, _ := d["event"].(string); name != "" {
			out = append(out, name)
		}
	}
	return out
}

// assertDelivery 断言最近发送记录里存在指定事件且状态/严重度符合预期。
func assertDelivery(t *testing.T, s *Server, event, severity, status string) map[string]any {
	t.Helper()
	for _, d := range notifyDeliveries(t, s) {
		if d["event"] != event {
			continue
		}
		if severity != "" && d["severity"] != severity {
			t.Fatalf("事件 %s 严重度应为 %s，got %v（记录：%v）", event, severity, d["severity"], d)
		}
		if status != "" && d["status"] != status {
			t.Fatalf("事件 %s 状态应为 %s，got %v（记录：%v）", event, status, d["status"], d)
		}
		return d
	}
	t.Fatalf("发送记录里找不到事件 %s（现有：%v）", event, notifyEventNames(t, s))
	return nil
}

// TestNotifyEventTaskDepFailed：依赖任务最终失败 → 后继任务被级联放弃并发 warn 通知。
func TestNotifyEventTaskDepFailed(t *testing.T) {
	s, _, clock := newNotifyEventServer(t, freeState(), goodProbe())
	upstream := createTaskT21(t, s, map[string]any{
		"title": "上游任务", "resources": map[string]int{"gpu": 1}, "durationMin": 10,
		"maxAttempts": 2, "retryDelaySec": 1,
	})
	downstream := createTaskT21(t, s, map[string]any{
		"title": "下游任务", "resources": map[string]int{"gpu": 1}, "durationMin": 10,
		"dependsOn": []string{upstream},
	})
	// 第一轮失败 → 重试排期；第二轮失败 → 上游 exhausted，下游级联失败。
	if code, _ := acquireTaskT21(t, s, upstream); code != 200 {
		t.Fatalf("上游 acquire 失败：%d", code)
	}
	if code, _ := releaseTaskT21(t, s, upstream, "failed"); code != 200 {
		t.Fatalf("上游第一次 release 失败：%d", code)
	}
	advanceClock(clock, 3*time.Second)
	if code, _ := acquireTaskT21(t, s, upstream); code != 200 {
		t.Fatalf("上游重试 acquire 失败：%d", code)
	}
	code, out := releaseTaskT21(t, s, upstream, "failed")
	if code != 200 || out["exhausted"] != true {
		t.Fatalf("上游应重试用尽：%d %v", code, out)
	}
	assertDelivery(t, s, "task_dep_failed", "warn", "skipped_severity")
	// 下游任务应真的被标 failed（通知不是凭空发的）。
	if got := stateTaskT21(t, s, downstream)["status"]; got != "failed" {
		t.Fatalf("依赖失败的下游任务应标记 failed，got %v", got)
	}
}

// TestNotifyEventYieldTimeout：让路宽限期已过 → task_yield_timeout（critical）。
func TestNotifyEventYieldTimeout(t *testing.T) {
	s, _, clock := newNotifyEventServer(t, freeState(), goodProbe())
	holder := createTaskT21(t, s, map[string]any{
		"title": "赖着不走", "resources": map[string]int{"gpu": 1}, "priority": "P3",
	})
	if code, _ := acquireTaskT21(t, s, holder); code != 200 {
		t.Fatalf("持有者应拿到租约：%d", code)
	}
	requester := createTaskT21(t, s, map[string]any{
		"title": "等不到", "resources": map[string]int{"gpu": 1}, "priority": "P0",
	})
	if code, body := acquireTaskT21(t, s, requester); code != 409 || body["error"] != "yield_requested" {
		t.Fatalf("应先请求让路：%d %v", code, body)
	}
	// 宽限期（180s）过后重试：sweep 标超时并产生 task_yield_timeout 事件 → 通知。
	advanceClock(clock, 181*time.Second)
	if code, body := acquireTaskT21(t, s, requester); code != 409 || body["error"] != "blocked_by_non_yieldable" {
		t.Fatalf("超时后应返回 blocked_by_non_yieldable：%d %v", code, body)
	}
	assertDelivery(t, s, "task_yield_timeout", "critical", "sent")
}

// TestNotifyEventPreemptNeedsManual：连续被让路超限 → task_preempt_needs_manual（critical）。
func TestNotifyEventPreemptNeedsManual(t *testing.T) {
	s, _, clock := newNotifyEventServer(t, freeState(), goodProbe())
	holder := createTaskT21(t, s, map[string]any{
		"title": "总被挤", "resources": map[string]int{"gpu": 1}, "priority": "P3",
	})
	// 复刻 preempt_test 的 3 轮让路闭环（前两轮冷却后请求者释放资源，第 3 轮转人工）。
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
		if code, rel := releaseTaskT21(t, s, holder, "yielded"); code != 200 || rel["preempted"] != true {
			t.Fatalf("第 %d 轮让路应进 preempted：%d %v", round, code, rel)
		}
		if round == 3 {
			break
		}
		// 冷却到期 → holder 自动重排队，请求者拿资源后释放，给下一轮腾槽位。
		advanceClock(clock, time.Duration(120*1<<(round-1)+1)*time.Second)
		if code, out := acquireTaskT21(t, s, requester); code != 200 {
			t.Fatalf("第 %d 轮冷却到期后请求者应拿到资源：%d %v", round, code, out)
		}
		if code, _ := releaseTaskT21(t, s, requester, "ok"); code != 200 {
			t.Fatalf("第 %d 轮释放请求者失败", round)
		}
	}
	task := stateTaskT21(t, s, holder)
	if task["needsManual"] != true || task["manualReason"] == nil {
		t.Fatalf("连续让路超限应转人工：%v", task)
	}
	assertDelivery(t, s, "task_preempt_needs_manual", "critical", "sent")
}

// TestNotifyEventDispatchFailureWritesRuleNotify：业务事件投递失败也要进桌面通知中心
// （kind=rule_notify），与 HTTP /api/notify/send 路径共用同一套失败记录。
func TestNotifyEventDispatchFailureWritesRuleNotify(t *testing.T) {
	_, ts, client := newFakeNotifyEndpoint(t, http.StatusInternalServerError)
	s := newTestServer(t, freeState(), goodProbe())
	s.NotifyHTTPClient = client
	s.NotifyEventsSync = true
	createWebhookChannel(t, s, "ch-bad", ts.URL+"/hook", nil)

	s.NotifyEvent(testNotifyEvent("rule-notify-1", "投递失败业务事件"))

	evs, err := s.Store.RecentEvents(50)
	if err != nil {
		t.Fatalf("读审计事件失败：%v", err)
	}
	for _, e := range evs {
		if e.Kind != "rule_notify" {
			continue
		}
		if strings.Contains(e.Detail, "投递失败业务事件") {
			return
		}
	}
	t.Fatalf("业务事件投递失败应写 rule_notify（含标题）进通知中心；现有事件：%v", evs)
}

// TestNotifyEventTaskPending：保留时段建任务 → 进入 pending 并分发 warn 级通知。
func TestNotifyEventTaskPending(t *testing.T) {
	s, ep, _ := newNotifyEventServer(t, reservedState(), goodProbe())
	code, out := post(t, s, "/api/tasks", map[string]any{
		"title": "待批准任务", "resources": map[string]int{"gpu": 1}, "durationMin": 10,
	})
	if code != 200 {
		t.Fatalf("建任务失败：%d %v", code, out)
	}
	task := out["task"].(map[string]any)
	if task["status"] != "pending" {
		t.Fatalf("保留时段任务应 pending，got %v", task["status"])
	}
	assertDelivery(t, s, "task_pending", "warn", "sent")
	if ep.countNow() != 1 {
		t.Fatalf("应恰好发送 1 条，got %d", ep.countNow())
	}
}

// TestNotifyEventTaskFinalFailure：重试排期不打扰，重试用尽才发最终失败（warn）。
func TestNotifyEventTaskFinalFailure(t *testing.T) {
	s, _, clock := newNotifyEventServer(t, freeState(), goodProbe())
	id := createTaskT21(t, s, map[string]any{
		"title": "会失败的任务", "resources": map[string]int{"gpu": 1}, "durationMin": 10,
		"maxAttempts": 2, "retryDelaySec": 1,
	})
	if code, out := acquireTaskT21(t, s, id); code != 200 {
		t.Fatalf("第一次 acquire 失败：%d %v", code, out)
	}
	if code, out := releaseTaskT21(t, s, id, "failed"); code != 200 {
		t.Fatalf("第一次 release 失败：%d %v", code, out)
	}
	if got := notifyEventNames(t, s); len(got) != 0 {
		t.Fatalf("重试排期不应发通知，got %v", got)
	}
	advanceClock(clock, 3*time.Second)
	if code, out := acquireTaskT21(t, s, id); code != 200 {
		t.Fatalf("重试 acquire 失败：%d %v", code, out)
	}
	code, out := releaseTaskT21(t, s, id, "failed")
	if code != 200 || out["exhausted"] != true {
		t.Fatalf("第二次失败应 exhausted：%d %v", code, out)
	}
	assertDelivery(t, s, "task_failed", "warn", "skipped_severity")
}

// TestNotifyEventPreemptFlow：让路请求与 preempted 两个事件都分发。
func TestNotifyEventPreemptFlow(t *testing.T) {
	s, _, _ := newNotifyEventServer(t, freeState(), goodProbe())
	// 同包内复用 preempt_test.go 的建任务/取租约助手。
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
	if code, body := acquireTaskT21(t, s, requester); code != 409 || body["error"] != "yield_requested" {
		t.Fatalf("高优先级应收到 yield_requested：%d %v", code, body)
	}
	assertDelivery(t, s, "task_yield_requested", "warn", "sent")

	// 持有者到安全点让路 → preempted（warn）。
	if code, body := releaseTaskT21(t, s, holder, "yielded"); code != 200 || body["preempted"] != true {
		t.Fatalf("yielded 释放应进入 preempted：%d %v", code, body)
	}
	assertDelivery(t, s, "task_preempted", "warn", "sent")
}

// TestNotifyEventBackupFailure：备份目录不可用 → backup_failed（critical）。
func TestNotifyEventBackupFailure(t *testing.T) {
	s, _, _ := newNotifyEventServer(t, freeState(), goodProbe())
	// 让 <数据目录>/backups 变成普通文件：MkdirAll/ReadDir 都会失败。
	dir := filepath.Dir(s.Store.Path())
	if err := os.WriteFile(filepath.Join(dir, "backups"), []byte("not a dir"), 0o644); err != nil {
		t.Fatalf("构造失败场景失败：%v", err)
	}
	code, out := doAPI(t, s, http.MethodPost, "/api/backup", nil, true)
	if code != 500 {
		t.Fatalf("备份应失败并返回 500：%d %v", code, out)
	}
	assertDelivery(t, s, "backup_failed", "critical", "sent")
}

// TestNotifyEventServiceHealth：服务降级/恢复只在状态迁移时各通知一次（不刷屏）。
func TestNotifyEventServiceHealth(t *testing.T) {
	s, ep, _ := newNotifyEventServer(t, freeState(), goodProbe())
	degraded := core.ProbeResult{VramOK: false, RamOK: true}
	s.CheckServiceHealth(degraded, true)
	assertDelivery(t, s, "service_degraded", "critical", "sent")
	if ep.countNow() != 1 {
		t.Fatalf("降级应只发 1 条，got %d", ep.countNow())
	}
	// 同一状态再检查两次：不应重复发（状态未迁移）。
	s.CheckServiceHealth(degraded, true)
	s.CheckServiceHealth(degraded, true)
	if ep.countNow() != 1 {
		t.Fatalf("同一降级状态不应重复通知（期待 1 条，got %d）", ep.countNow())
	}
	// 恢复 → info 级 service_recovered。
	s.CheckServiceHealth(goodProbe(), true)
	assertDelivery(t, s, "service_recovered", "info", "sent")
	// 再次健康：不重复。
	s.CheckServiceHealth(goodProbe(), true)
	if ep.countNow() != 2 {
		t.Fatalf("恢复后应共 2 条（降级+恢复），got %d", ep.countNow())
	}
}

// TestNotifyEventLeaseTransitions：租约刚过期 / 刚 overrun 各自分发 warn 级通知；
// M1：overrun 实际投递正文必须是“尚未确认退出/仍占用”，不能断言“仍在运行”。
func TestNotifyEventLeaseTransitions(t *testing.T) {
	s, ep, _ := newNotifyEventServer(t, freeState(), goodProbe())
	lease := core.Lease{ID: "lease-x", TaskID: "task-x", Title: "长任务", HolderPID: 1234}
	s.NotifyLeaseTransitions([]core.LeaseTransition{{Kind: core.LeaseExpiredEvent, Lease: lease}})
	assertDelivery(t, s, "lease_expired", "warn", "skipped_severity")
	s.NotifyLeaseTransitions([]core.LeaseTransition{{Kind: core.LeaseOverrunEvent, Lease: lease}})
	assertDelivery(t, s, "lease_overrun", "warn", "sent")
	body := string(ep.body)
	if !strings.Contains(body, "尚未确认相关进程均已退出") || !strings.Contains(body, "不会终止进程") {
		t.Fatalf("overrun 实际投递正文不符合 M1 口径：%s", body)
	}
	if strings.Contains(body, "仍在运行") {
		t.Fatalf("overrun 实际投递正文不应断言仍在运行：%s", body)
	}
}

// TestNotifyEventPolicyGates：去重 / 全局免打扰 / 总开关 / 渠道 minSeverity 都生效。
func TestNotifyEventPolicyGates(t *testing.T) {
	s, ep, _ := newNotifyEventServer(t, freeState(), goodProbe())
	// 1) 去重：同 dedupeKey 的第二次分发被跳过（不产生第二条发送记录）。
	s.NotifyEvent(testNotifyEvent("dedupe-1", "第一次"))
	s.NotifyEvent(testNotifyEvent("dedupe-1", "第二次"))
	if ep.countNow() != 1 {
		t.Fatalf("同 dedupeKey 应只发 1 条，got %d", ep.countNow())
	}
	// 2) 全局免打扰：当前 10:00 落在 09:00-18:00 内 → 不发。
	if err := s.Store.UpdateAlways(func(st *core.State) {
		st.Settings.QuietFrom, st.Settings.QuietTo = "09:00", "18:00"
	}); err != nil {
		t.Fatalf("写设置失败：%v", err)
	}
	s.NotifyEvent(testNotifyEvent("dedupe-2", "免打扰中"))
	if ep.countNow() != 1 {
		t.Fatalf("免打扰时段不应发送，got %d", ep.countNow())
	}
	// 3) 总开关关闭：清掉免打扰，关 notifyEnabled → 不发。
	if err := s.Store.UpdateAlways(func(st *core.State) {
		st.Settings.QuietFrom, st.Settings.QuietTo = "", ""
		off := false
		st.Settings.NotifyEnabled = &off
	}); err != nil {
		t.Fatalf("写设置失败：%v", err)
	}
	s.NotifyEvent(testNotifyEvent("dedupe-3", "总开关关"))
	if ep.countNow() != 1 {
		t.Fatalf("总开关关闭后不应发送，got %d", ep.countNow())
	}
	// 4) 渠道 minSeverity：重新开总开关，渠道只收 critical；info 事件被跳过但留记录。
	if err := s.Store.UpdateAlways(func(st *core.State) {
		on := true
		st.Settings.NotifyEnabled = &on
	}); err != nil {
		t.Fatalf("写设置失败：%v", err)
	}
	if code, out := doAPI(t, s, http.MethodPut, "/api/notify/channels/ch-events", map[string]any{
		"minSeverity": "critical",
	}, true); code != 200 {
		t.Fatalf("更新渠道失败：%d %v", code, out)
	}
	s.NotifyEvent(apibase.NotifyEvent{
		Event: "test_event", Severity: notify.SeverityInfo,
		Title: "info 事件", Body: "测试正文", DedupeKey: "dedupe-4",
	})
	if ep.countNow() != 1 {
		t.Fatalf("低于渠道 minSeverity 的事件不应发送，got %d", ep.countNow())
	}
	// 记录里应有一条 skipped_severity（可观测，不是静默丢弃）。
	found := false
	for _, d := range notifyDeliveries(t, s) {
		if d["event"] == "test_event" && d["status"] == notify.DeliverySkippedSeverity {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("低级别事件应留下 skipped_severity 记录：%v", notifyDeliveries(t, s))
	}
}

// TestNotifyEventAsyncDoesNotBlock：生产默认异步 —— provider 慢/坏都不拖慢主流程。
func TestNotifyEventAsyncDoesNotBlock(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	s.NotifyEventsSync = false // 生产默认：异步

	// 假 provider 故意慢 300ms；主流程应在远小于它的时间内返回。
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(ts.Close)
	s.NotifyHTTPClient = ts.Client()
	createWebhookChannel(t, s, "ch-slow", ts.URL+"/hook", nil)

	start := time.Now()
	code, out := post(t, s, "/api/tasks", map[string]any{
		"title": "异步通知不阻塞", "resources": map[string]int{"gpu": 1}, "durationMin": 10,
	})
	elapsed := time.Since(start)
	if code != 200 {
		t.Fatalf("建任务失败：%d %v", code, out)
	}
	if elapsed > 150*time.Millisecond {
		t.Fatalf("异步通知不应阻塞主流程：建任务耗时 %v（provider 慢 300ms）", elapsed)
	}
	// 后台最终仍会送达：轮询发送记录（最多 3s）。
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if hasSentEvent(t, s, "task_pending") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("异步通知最终应送达；记录：%v", notifyEventNames(t, s))
}

// hasSentEvent 判断发送记录里是否已有指定事件的 sent 记录。
func hasSentEvent(t *testing.T, s *Server, event string) bool {
	t.Helper()
	for _, d := range notifyDeliveries(t, s) {
		if d["event"] == event && d["status"] == notify.DeliverySent {
			return true
		}
	}
	return false
}

// TestNotifyEventAsyncFailureKeepsBusinessOK：provider 失败只写日志/通知中心，业务照常成功。
func TestNotifyEventAsyncFailureKeepsBusinessOK(t *testing.T) {
	ep, ts, client := newFakeNotifyEndpoint(t, http.StatusInternalServerError)
	s := newTestServer(t, reservedState(), goodProbe())
	s.NotifyEventsSync = false
	s.NotifyHTTPClient = client
	createWebhookChannel(t, s, "ch-bad", ts.URL+"/hook", nil)

	code, out := post(t, s, "/api/tasks", map[string]any{
		"title": "provider 坏也不能影响建任务", "resources": map[string]int{"gpu": 1}, "durationMin": 10,
	})
	if code != 200 {
		t.Fatalf("通知渠道故障不应影响主流程：%d %v", code, out)
	}
	// 后台应真的尝试过发送（最多等 1s）。
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && ep.countNow() == 0 {
		time.Sleep(20 * time.Millisecond)
	}
	if ep.countNow() == 0 {
		t.Fatalf("后台应至少尝试一次发送")
	}
	code, _ = getDesktop(t, s, "/api/state")
	if code != 200 {
		t.Fatalf("通知失败后 state 仍应可读：%d", code)
	}
}
