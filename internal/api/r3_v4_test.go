package api

// R3-V4 / C1 R3-V3 复核收口回归：
//   - C11 升级遗留 approved+失效标记归一化/重批、grant 与前台授权清失效标记；
//   - C14 速率模式单请求超预算零让路；
//   - C16 /api/yield、/api/renew 对外脱敏。
// 仅临时 DB/httptest/假时钟/测试钩子，不碰生产。

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

func r3v4SetTask(t *testing.T, s *Server, id string, fn func(t *core.Task)) {
	t.Helper()
	if err := s.Store.Update(func(st *core.State) error {
		for i := range st.Tasks {
			if st.Tasks[i].ID == id {
				fn(&st.Tasks[i])
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func r3v4LegacyCombo(t *testing.T, s *Server, id string, at time.Time) {
	t.Helper()
	r3v4SetTask(t, s, id, func(t *core.Task) {
		ts := core.TimeOf(at)
		t.Status = core.TaskApproved
		t.ApprovedAt = nil
		t.ApprovalInvalidatedAt = &ts
		t.ApprovalTTLMin = 0
		t.ApprovalScope = ""
	})
}

func TestR3V4_C11_LegacyComboAndReauth(t *testing.T) {
	base := time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local)

	t.Run("legacy_combo_visible_reapprove_no_resurrect", func(t *testing.T) {
		s := newTestServer(t, reservedState(), goodProbe())
		s.Now = func() time.Time { return base }
		id := r3v3CreatePending(t, s, "R3V4-旧失效-收回", map[string]int{"cpu": 1}, nil)
		r3fixApprove(t, s, id, 5)
		r3v4LegacyCombo(t, s, id, base.Add(6*time.Minute))

		// 升级后旧桌面 pending 列表立即可见（即使尚未 acquire 归一化）。
		_, sb := getDesktop(t, s, "/api/state")
		found := false
		for _, x := range sb["pending"].([]any) {
			if m, ok := x.(map[string]any); ok && m["id"] == id {
				found = true
			}
		}
		if !found {
			t.Fatalf("旧组合 approved+失效标记应在 pending 视图可见：%v", sb["pending"])
		}
		// 保留时段 acquire：归一化 pending → 409 pending_reserved；不能回拨复活。
		s.Now = func() time.Time { return base.Add(6 * time.Minute) }
		if code, body := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5}); code != 409 || body["code"] != "pending_reserved" {
			t.Fatalf("旧组合保留时段应 409 pending_reserved：%d %v", code, body)
		}
		got := r3v3TaskState(t, s, id)
		if got.Status != core.TaskPending || got.ApprovedAt != nil || got.ApprovalInvalidatedAt == nil {
			t.Fatalf("旧组合应归一化为 pending+marker+ApprovedAt 空：%+v", got)
		}
		// 回拨到批准后 2m（正年龄窗口）：仍不得复活。
		s.Now = func() time.Time { return base.Add(2 * time.Minute) }
		if code, body := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5}); code != 409 || body["code"] != "pending_reserved" {
			t.Fatalf("旧组合回拨不得复活：%d %v", code, body)
		}
		// 重批（同 ID）→ 可领取；重复批准拒绝。
		if code, body := post(t, s, "/api/approve", map[string]any{"id": id, "ttlMin": 5}); code != 200 {
			t.Fatalf("旧组合重批：%d %v", code, body)
		}
		evs := recentEventsByKind(t, s, "task_approved")
		if len(evs) == 0 || evs[0].Fields["from"] != "pending" || evs[0].Fields["reapproval"] != true {
			t.Fatalf("重批审计应 from=pending+reapproval：%v", evs)
		}
		if code, body := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5}); code != 200 {
			t.Fatalf("重批后可领取：%d %v", code, body)
		}
		if code, body := post(t, s, "/api/approve", map[string]any{"id": id, "ttlMin": 5}); code != 409 || body["error"] != "bad_state" {
			t.Fatalf("重复批准应 409 bad_state：%d %v", code, body)
		}
	})

	t.Run("legacy_combo_direct_approve_audit_true_prior", func(t *testing.T) {
		s := newTestServer(t, reservedState(), goodProbe())
		s.Now = func() time.Time { return base }
		id := r3v3CreatePending(t, s, "R3V4-旧失效-直接重批", map[string]int{"cpu": 1}, nil)
		r3fixApprove(t, s, id, 5)
		r3v4LegacyCombo(t, s, id, base.Add(6*time.Minute))
		// 直接按 ID 重批（旧桌面从 pending 列表点批准）：允许，审计真实前态 approved。
		if code, body := post(t, s, "/api/approve", map[string]any{"id": id, "ttlMin": 5}); code != 200 {
			t.Fatalf("旧组合直接重批：%d %v", code, body)
		}
		evs := recentEventsByKind(t, s, "task_approved")
		if len(evs) == 0 || evs[0].Fields["from"] != "approved" || evs[0].Fields["reapproval"] != true {
			t.Fatalf("直接重批审计应 from=approved+reapproval：%v", evs)
		}
		got := r3v3TaskState(t, s, id)
		if got.Status != core.TaskApproved || got.ApprovedAt == nil || got.ApprovalInvalidatedAt != nil {
			t.Fatalf("重批后应 approved+ApprovedAt+清失效标记：%+v", got)
		}
		if code, body := post(t, s, "/api/approve", map[string]any{"id": id, "ttlMin": 5}); code != 409 || body["error"] != "bad_state" {
			t.Fatalf("重批后再次批准应 409 bad_state：%d %v", code, body)
		}
	})

	t.Run("grant_clears_invalidation_marker_duplicate_rejected", func(t *testing.T) {
		s := newTestServer(t, reservedState(), goodProbe())
		s.Now = func() time.Time { return base }
		id := r3v3CreatePending(t, s, "R3V4-grant重建批准", map[string]int{"cpu": 1}, map[string]any{"batchId": "batch-r3v4-grant"})
		r3fixApprove(t, s, id, 5)
		headers := desktopGrantHeaders(s)
		code, gb := postWithHeaders(t, s, "/api/approval/grants", map[string]any{
			"scope": "batch", "batchId": "batch-r3v4-grant", "maxUses": 1, "ttlMin": 30,
		}, headers)
		if code != 200 {
			t.Fatalf("issue grant: %d %v", code, gb)
		}
		grantID := gb["grant"].(map[string]any)["id"].(string)

		s.Now = func() time.Time { return base.Add(6 * time.Minute) }
		// 过期失效→pending（batch 任务返回 blocked_by_arbiter_approval，但仍应持久化失效）。
		if code, body := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5, "batchId": "batch-r3v4-grant"}); code != 409 {
			t.Fatalf("过期 batch acquire 应 409：%d %v", code, body)
		}
		got := r3v3TaskState(t, s, id)
		if got.Status != core.TaskPending || got.ApprovalInvalidatedAt == nil {
			t.Fatalf("过期后应 pending+失效标记：%+v", got)
		}
		// grant 消费重建批准：必须清失效标记；之后普通重复批准应 409（不再被误判可重批）。
		code, ab := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5, "batchId": "batch-r3v4-grant", "grantId": grantID})
		if code != 200 {
			t.Fatalf("grant 重建批准后领取：%d %v", code, ab)
		}
		got = r3v3TaskState(t, s, id)
		if got.ApprovedAt == nil || got.ApprovalInvalidatedAt != nil {
			t.Fatalf("grant 成功授权后应清失效标记：%+v", got)
		}
		if code, body := post(t, s, "/api/approve", map[string]any{"id": id, "ttlMin": 5}); code != 409 || body["error"] != "bad_state" {
			t.Fatalf("grant 重建后再次批准应 409 bad_state（不得误判可重批）：%d %v", code, body)
		}
	})

	t.Run("foreground_grant_clears_invalidation_marker", func(t *testing.T) {
		s := newTestServer(t, reservedState(), goodProbe())
		s.Now = func() time.Time { return base }
		r3fixAway(s)
		code, tb := post(t, s, "/api/tasks", map[string]any{
			"title": "R3V4-前台授权重建", "kind": "file", "resources": map[string]int{"foreground": 1, "cpu": 1}, "durationMin": 10,
		})
		if code != 200 {
			t.Fatalf("create fg: %d %v", code, tb)
		}
		id := tb["task"].(map[string]any)["id"].(string)
		r3fixApprove(t, s, id, 5)
		s.Now = func() time.Time { return base.Add(6 * time.Minute) }
		if code, body := post(t, s, "/api/acquire", map[string]any{"id": id, "ttlMin": 5}); code != 409 {
			t.Fatalf("过期前台 acquire 应 409：%d %v", code, body)
		}
		got := r3v3TaskState(t, s, id)
		if got.Status != core.TaskPending || got.ApprovalInvalidatedAt == nil {
			t.Fatalf("过期后应 pending+失效标记：%+v", got)
		}
		if code, body := postAsDesktop(t, s, "/api/tasks/"+id+"/foreground-grant", nil); code != 200 {
			t.Fatalf("foreground grant：%d %v", code, body)
		}
		got = r3v3TaskState(t, s, id)
		if got.ApprovedAt == nil || got.ApprovalInvalidatedAt != nil || !got.Manual {
			t.Fatalf("前台授权应重建 ApprovedAt 并清失效标记：%+v", got)
		}
		if code, body := post(t, s, "/api/approve", map[string]any{"id": id, "ttlMin": 5}); code != 409 || body["error"] != "bad_state" {
			t.Fatalf("前台授权重建后再次批准应 409 bad_state：%d %v", code, body)
		}
	})
}

func TestR3V4_C14_RateOverBudgetNoYield(t *testing.T) {
	mkState := func() *core.State {
		st := &core.State{
			Resources: map[string]core.Resource{"cpu": {Capacity: 2}, "gpu": {Capacity: 1}, "foreground": {Capacity: 1}, "network": {Capacity: 1}},
			Timetable: core.Timetable{DefaultPolicy: core.PolicyFree},
		}
		st.Settings.NetworkBudgetKBps = 300
		return st
	}

	// 单请求超总预算（stream 1000 > 300）：即使有更低等级可让路者也不发让路。
	t.Run("single_request_over_budget_no_yield", func(t *testing.T) {
		s := newTestServer(t, mkState(), goodProbe())
		code, hb := post(t, s, "/api/tasks", map[string]any{
			"title": "R3V4-预算持有者", "kind": "file", "resources": map[string]int{"network": 1}, "durationMin": 30, "priority": "P3", "manual": true, "networkClass": "normal",
		})
		if code != 200 {
			t.Fatalf("holder create: %d %v", code, hb)
		}
		holderID := hb["task"].(map[string]any)["id"].(string)
		if code, body := post(t, s, "/api/acquire", map[string]any{"id": holderID, "ttlMin": 20}); code != 200 {
			t.Fatalf("holder acquire: %d %v", code, body)
		}
		rid := r3v3CreatePending(t, s, "R3V4-超预算请求", map[string]int{"network": 1}, map[string]any{"priority": "P0", "networkClass": "stream"})
		code, body := post(t, s, "/api/acquire", map[string]any{"id": rid, "ttlMin": 10})
		if code != 409 || body["overBudget"] != true || body["error"] != "resource_busy" {
			t.Fatalf("单请求超总预算应 409 overBudget：%d %v", code, body)
		}
		if _, has := body["holders"]; has {
			t.Fatalf("超预算硬约束不应带 holders：%v", body)
		}
		_, sb := getDesktop(t, s, "/api/state")
		for _, x := range sb["leases"].([]any) {
			m := x.(map[string]any)
			if m["taskId"] == holderID && m["yieldRequested"] != nil {
				t.Fatalf("超预算不得向持有者写 yieldRequested：%v", m)
			}
		}
		if n := len(sb["leases"].([]any)); n != 1 {
			t.Fatalf("只应有原持有者租约 1 个：%d", n)
		}
	})

	// 释放后能满足：请求 200 <= 预算 300；持有者占 200 时让路；释放后可领取。
	t.Run("release_then_satisfied", func(t *testing.T) {
		s := newTestServer(t, mkState(), goodProbe())
		code, hb := post(t, s, "/api/tasks", map[string]any{
			"title": "R3V4-预算持有者P3", "kind": "file", "resources": map[string]int{"network": 1}, "durationMin": 30, "priority": "P3", "networkClass": "normal",
		})
		if code != 200 {
			t.Fatalf("holder create: %d %v", code, hb)
		}
		holderID := hb["task"].(map[string]any)["id"].(string)
		code, hb2 := post(t, s, "/api/acquire", map[string]any{"id": holderID, "ttlMin": 20})
		if code != 200 {
			t.Fatalf("holder acquire: %d %v", code, hb2)
		}
		rid := r3v3CreatePending(t, s, "R3V4-预算请求P0", map[string]int{"network": 1}, map[string]any{"priority": "P0", "networkClass": "normal"})
		code, body := post(t, s, "/api/acquire", map[string]any{"id": rid, "ttlMin": 10})
		if code != 409 || body["error"] != "yield_requested" {
			t.Fatalf("预算不足但可让路应 409 yield_requested：%d %v", code, body)
		}
		if code, body := post(t, s, "/api/release", map[string]any{"taskId": holderID, "leaseId": hb2["lease"].(map[string]any)["id"], "result": "ok"}); code != 200 {
			t.Fatalf("release holder: %d %v", code, body)
		}
		if code, body := post(t, s, "/api/acquire", map[string]any{"id": rid, "ttlMin": 10}); code != 200 {
			t.Fatalf("释放后预算应满足：%d %v", code, body)
		}
	})
}

func TestR3V4_C16_YieldRenewExternalRedaction(t *testing.T) {
	const holderMarker = "R3V4-HOLDER-标题-秘密.docx"
	const reqMarker = "R3V4-REQ-标题-秘密.pdf"
	mkState := func() *core.State {
		return &core.State{
			Resources: map[string]core.Resource{"cpu": {Capacity: 2}, "gpu": {Capacity: 1}, "foreground": {Capacity: 1}, "network": {Capacity: 1}},
			Timetable: core.Timetable{DefaultPolicy: core.PolicyFree},
		}
	}
	setup := func(t *testing.T) (*Server, string, string) {
		s := newTestServer(t, mkState(), goodProbe())
		code, hb := post(t, s, "/api/tasks", map[string]any{
			"title": holderMarker, "kind": "file", "resources": map[string]int{"gpu": 1}, "durationMin": 30, "priority": "P2",
		})
		if code != 200 {
			t.Fatalf("holder create: %d %v", code, hb)
		}
		holderID := hb["task"].(map[string]any)["id"].(string)
		// 外部脚本领取（无 pid）：后续外部 renew 走旧租约无 PID 允许路径。
		if code, body := postAgent(t, s, "/api/acquire", map[string]any{"id": holderID, "ttlMin": 20}); code != 200 {
			t.Fatalf("holder acquire: %d %v", code, body)
		}
		rid := r3v3CreatePending(t, s, reqMarker, map[string]int{"gpu": 1}, map[string]any{"priority": "P0"})
		if code, body := postAgent(t, s, "/api/acquire", map[string]any{"id": rid, "ttlMin": 10}); code != 409 || body["error"] != "yield_requested" {
			t.Fatalf("requester should yield_requested: %d %v", code, body)
		}
		return s, holderID, reqMarker
	}

	s, holderID, reqTitle := setup(t)
	assertOnly := func(label string, m map[string]any, allowed ...string) {
		t.Helper()
		ok := map[string]bool{}
		for _, k := range allowed {
			ok[k] = true
		}
		for k := range m {
			if !ok[k] {
				t.Fatalf("%s 字段 %q 不在外部白名单内：%v", label, k, m)
			}
		}
	}
	// GET /api/yield 外部：字段白名单（无 request.byTitle）；桌面保留完整。
	code, ey := get(t, s, "/api/yield?taskId="+holderID)
	if code != 200 || ey["yield"] != true {
		t.Fatalf("external yield status: %d %v", code, ey)
	}
	eraw, _ := json.Marshal(ey)
	if strings.Contains(string(eraw), "R3V4-") {
		t.Fatalf("外部 /api/yield 不得含原文标题：%s", eraw)
	}
	assertOnly("GET /api/yield", ey, "yield", "timedOut", "retryAfterSec", "deadline", "request")
	reqObj, ok := ey["request"].(map[string]any)
	if !ok {
		t.Fatalf("外部 /api/yield 应保留白名单 request（by/at）：%v", ey)
	}
	assertOnly("GET /api/yield request", reqObj, "by", "at", "deadline")
	if _, has := reqObj["byTitle"]; has {
		t.Fatalf("外部 /api/yield request 不得含 byTitle：%v", reqObj)
	}
	if by, _ := reqObj["by"].(string); by == "" {
		t.Fatalf("外部 /api/yield request.by 应保留任务 ID：%v", reqObj)
	}
	_, dy := getDesktop(t, s, "/api/yield?taskId="+holderID)
	if reqObj, ok := dy["request"].(map[string]any); !ok || reqObj["byTitle"] != reqTitle {
		t.Fatalf("受信桌面 /api/yield 应保留 byTitle：%v", dy["request"])
	}

	// POST /api/renew 外部：lease 白名单（无 title/yieldRequested）；桌面保留。
	code, rb := postAgent(t, s, "/api/renew", map[string]any{"id": holderID, "ttlMin": 10})
	if code != 200 {
		t.Fatalf("external renew: %d %v", code, rb)
	}
	rraw, _ := json.Marshal(rb)
	if strings.Contains(string(rraw), "R3V4-") {
		t.Fatalf("外部 /api/renew 不得含原文标题：%s", rraw)
	}
	assertOnly("POST /api/renew", rb, "ok", "batchId", "hold", "lease")
	lease, _ := rb["lease"].(map[string]any)
	assertOnly("POST /api/renew lease", lease, "id", "taskId", "batchId", "startedAt", "expiresAt", "expired", "renews")
	for _, bad := range []string{"title", "yieldRequested", "processReport"} {
		if _, has := lease[bad]; has {
			t.Fatalf("外部 renew lease 不得含 %s：%v", bad, lease)
		}
	}
	if ex, _ := lease["expiresAt"].(string); ex == "" {
		t.Fatalf("外部 renew lease 应保留 expiresAt：%v", lease)
	}
	code, dr := post(t, s, "/api/renew", map[string]any{"id": holderID, "ttlMin": 10})
	if code != 200 {
		t.Fatalf("desktop renew: %d %v", code, dr)
	}
	dlease, _ := dr["lease"].(map[string]any)
	if dlease["title"] != holderMarker {
		t.Fatalf("受信桌面 renew 应保留 lease.title：%v", dlease["title"])
	}
	if yr, ok := dlease["yieldRequested"].(map[string]any); !ok || yr["byTitle"] != reqTitle {
		t.Fatalf("受信桌面 renew 应保留 yieldRequested.byTitle：%v", dlease["yieldRequested"])
	}

	// POST /api/yield ack 外部：task/interrupt 白名单（无 title/reason/preemptReason/preemptedBy）。
	code, ab := postAgent(t, s, "/api/yield", map[string]any{"taskId": holderID})
	if code != 200 {
		t.Fatalf("external yield ack: %d %v", code, ab)
	}
	araw, _ := json.Marshal(ab)
	if strings.Contains(string(araw), "R3V4-") {
		t.Fatalf("外部 /api/yield ack 不得含原文标题：%s", araw)
	}
	assertOnly("POST /api/yield", ab, "ok", "preempted", "requeueAt", "task", "interrupt")
	task, _ := ab["task"].(map[string]any)
	assertOnly("POST /api/yield task", task, "id", "status", "kind", "priority", "requeueAt", "preemptedAt", "preemptCount", "manual", "resources")
	for _, bad := range []string{"title", "reason", "preemptReason", "preemptedBy"} {
		if _, has := task[bad]; has {
			t.Fatalf("外部 yield ack task 不得含 %s：%v", bad, task)
		}
	}
	if intr, ok := ab["interrupt"].(map[string]any); ok {
		assertOnly("POST /api/yield interrupt", intr, "at", "leaseId", "requeueAt", "resources", "statusBefore", "taskId")
		if _, has := intr["yieldRequested"]; has {
			t.Fatalf("外部 yield ack interrupt 不得含 yieldRequested/byTitle：%v", intr)
		}
	}

	// 受信桌面 ack：保留原文 task.title / preemptReason。
	s2, holderID2, _ := setup(t)
	code, dab := post(t, s2, "/api/yield", map[string]any{"taskId": holderID2})
	if code != 200 {
		t.Fatalf("desktop yield ack: %d %v", code, dab)
	}
	if task, ok := dab["task"].(map[string]any); !ok || task["title"] != holderMarker {
		t.Fatalf("受信桌面 yield ack 应保留 task.title：%v", dab["task"])
	}
	if pr, _ := dab["task"].(map[string]any)["preemptReason"].(string); !strings.Contains(pr, reqTitle) {
		t.Fatalf("受信桌面 yield ack 应保留 preemptReason 原文：%v", dab["task"])
	}
}
