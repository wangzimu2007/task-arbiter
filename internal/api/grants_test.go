package api

import (
	"testing"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
)

func desktopGrantHeaders(s *Server) map[string]string {
	return map[string]string{
		apibase.HeaderClient:     apibase.ClientDesktop,
		apibase.HeaderDesktopCap: s.DesktopCapability(),
	}
}

func TestGrantDesktopIssueAndConsume(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	headers := desktopGrantHeaders(s)

	code, body := postWithHeaders(t, s, "/api/approval/grants", map[string]any{
		"scope": "batch", "batchId": "batch-grant-1", "maxUses": 1, "ttlMin": 5,
	}, headers)
	if code != 200 {
		t.Fatalf("桌面签发 grant 失败：%d %v", code, body)
	}
	grant := body["grant"].(map[string]any)
	id := grant["id"].(string)
	if id == "" || grant["scope"] != "batch" {
		t.Fatalf("grant 返回不对：%v", grant)
	}

	// 非桌面来源不能签发/查看。
	if code, _ := postAgent(t, s, "/api/approval/grants", map[string]any{"scope": "batch", "batchId": "x"}); code != 403 {
		t.Fatalf("非桌面签发应 403，实际 %d", code)
	}
	if code, _ := getWithHeaders(t, s, "/api/approval/grants", nil); code != 403 {
		t.Fatalf("非桌面查看应 403，实际 %d", code)
	}

	// 保留时段里，grant 让任务直接 approved。
	code, body = postAgent(t, s, "/api/tasks", map[string]any{
		"title": "grant batch", "batchId": "batch-grant-1", "resources": []string{"cpu"},
		"durationMin": 5, "grantId": id,
	})
	if code != 200 {
		t.Fatalf("grant 消费失败：%d %v", code, body)
	}
	task := body["task"].(map[string]any)
	if task["status"] != "approved" || task["grantId"] != id {
		t.Fatalf("grant 任务应 approved 且记录 grantId：%v", task)
	}

	// 同一 batch 重放：幂等返回已有任务，不重复消费 grant。
	code, body = postAgent(t, s, "/api/tasks", map[string]any{
		"title": "grant replay", "batchId": "batch-grant-1", "resources": []string{"cpu"},
		"durationMin": 5, "grantId": id,
	})
	if code != 200 || body["idempotent"] != true {
		t.Fatalf("同 batch 重放应幂等 200，实际 %d %v", code, body)
	}
}

func TestGrantBatchMismatchAndForeground(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	headers := desktopGrantHeaders(s)

	code, body := postWithHeaders(t, s, "/api/approval/grants", map[string]any{
		"scope": "batch", "batchId": "batch-a", "ttlMin": 5,
	}, headers)
	if code != 200 {
		t.Fatalf("签发失败：%d %v", code, body)
	}
	id := body["grant"].(map[string]any)["id"].(string)

	code, _ = postAgent(t, s, "/api/tasks", map[string]any{
		"title": "wrong batch", "batchId": "batch-b", "resources": []string{"cpu"},
		"durationMin": 5, "grantId": id,
	})
	if code != 403 {
		t.Fatalf("跨 batch 应 403，实际 %d", code)
	}

	// grant 不能包含 foreground。
	code, _ = postWithHeaders(t, s, "/api/approval/grants", map[string]any{
		"scope": "batch", "batchId": "batch-fg", "resources": map[string]int{"foreground": 1},
	}, headers)
	if code != 400 {
		t.Fatalf("foreground grant 应 400，实际 %d", code)
	}
}

func TestGrantRevokeAndList(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	headers := desktopGrantHeaders(s)
	code, body := postWithHeaders(t, s, "/api/approval/grants", map[string]any{
		"scope": "batch", "batchId": "batch-revoke", "ttlMin": 5,
	}, headers)
	if code != 200 {
		t.Fatalf("签发失败：%d %v", code, body)
	}
	id := body["grant"].(map[string]any)["id"].(string)

	code, body = getWithHeaders(t, s, "/api/approval/grants", headers)
	if code != 200 || len(body["grants"].([]any)) != 1 {
		t.Fatalf("列表不对：%d %v", code, body)
	}
	code, body = postWithHeaders(t, s, "/api/approval/grants/"+id+"/revoke", map[string]any{}, headers)
	if code != 200 || body["grant"].(map[string]any)["revoked"] != true {
		t.Fatalf("撤销失败：%d %v", code, body)
	}
	code, _ = postAgent(t, s, "/api/tasks", map[string]any{
		"title": "revoked", "batchId": "batch-revoke", "resources": []string{"cpu"},
		"durationMin": 5, "grantId": id,
	})
	if code != 403 {
		t.Fatalf("撤销后应 403，实际 %d", code)
	}
}

// GPU grant 次数耗尽：第二次不同任务应 403。
func TestGrantGPUExhausted(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	headers := desktopGrantHeaders(s)
	code, body := postWithHeaders(t, s, "/api/approval/grants", map[string]any{
		"scope": "gpu", "vramGB": 8, "maxUses": 1, "ttlMin": 5,
	}, headers)
	if code != 200 {
		t.Fatalf("GPU grant 签发失败：%d %v", code, body)
	}
	id := body["grant"].(map[string]any)["id"].(string)
	code, body = postAgent(t, s, "/api/tasks", map[string]any{
		"title": "gpu grant 1", "resources": []string{"gpu"}, "vramGB": 8,
		"durationMin": 5, "grantId": id,
	})
	if code != 200 || body["task"].(map[string]any)["status"] != "approved" {
		t.Fatalf("GPU grant 消费失败：%d %v", code, body)
	}
	code, _ = postAgent(t, s, "/api/tasks", map[string]any{
		"title": "gpu grant 2", "resources": []string{"gpu"}, "vramGB": 8,
		"durationMin": 5, "grantId": id,
	})
	if code != 403 {
		t.Fatalf("GPU grant 次数耗尽应 403，实际 %d", code)
	}
}

func TestGrantExpired(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	headers := desktopGrantHeaders(s)
	code, body := postWithHeaders(t, s, "/api/approval/grants", map[string]any{
		"scope": "batch", "batchId": "batch-expired", "ttlMin": 1,
	}, headers)
	if code != 200 {
		t.Fatalf("签发失败：%d %v", code, body)
	}
	id := body["grant"].(map[string]any)["id"].(string)
	// 把服务时钟拨到 2 分钟后。
	now := s.CurTime().Add(2 * time.Minute)
	s.Now = func() time.Time { return now }
	code, _ = postAgent(t, s, "/api/tasks", map[string]any{
		"title": "expired grant", "batchId": "batch-expired", "resources": []string{"cpu"},
		"durationMin": 5, "grantId": id,
	})
	if code != 403 {
		t.Fatalf("过期 grant 应 403，实际 %d", code)
	}
}

func TestGrantModuleMetadataRoundTrip(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	headers := desktopGrantHeaders(s)

	code, body := postWithHeaders(t, s, "/api/approval/grants", map[string]any{
		"scope": "batch", "batchId": "batch-audio-1", "module": "audio",
		"actions": []string{"transcribe"}, "audience": "office",
		"maxUses": 3, "ttlMin": 60,
	}, headers)
	if code != 200 {
		t.Fatalf("签发模块 grant 失败：%d %v", code, body)
	}
	grant := body["grant"].(map[string]any)
	id := grant["id"].(string)
	if grant["module"] != "audio" || grant["audience"] != "office" {
		t.Fatalf("模块元数据未回显：%v", grant)
	}
	actions, _ := grant["actions"].([]any)
	if len(actions) != 1 || actions[0] != "transcribe" {
		t.Fatalf("actions 未回显：%v", grant)
	}

	// P0 只存元数据，旧消费语义不变：任务仍可按 grant 自动批准。
	code, body = postAgent(t, s, "/api/tasks", map[string]any{
		"title": "audio grant", "batchId": "batch-audio-1", "resources": []string{"cpu"},
		"durationMin": 5, "grantId": id,
	})
	if code != 200 || body["task"].(map[string]any)["status"] != "approved" {
		t.Fatalf("带模块元数据的 grant 仍应可消费：%d %v", code, body)
	}

	// 非法：提供 actions 但缺 module。
	code, _ = postWithHeaders(t, s, "/api/approval/grants", map[string]any{
		"scope": "batch", "batchId": "batch-audio-2", "actions": []string{"transcribe"},
	}, headers)
	if code != 400 {
		t.Fatalf("actions 缺 module 应 400，实际 %d", code)
	}
}

func TestGrantAuthorizationDetails(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	headers := desktopGrantHeaders(s)
	code, body := postWithHeaders(t, s, "/api/approval/grants", map[string]any{
		"scope": "batch", "batchId": "batch-multi-1", "audience": "office",
		"authorizationDetails": []map[string]any{
			{"module": "office-docs", "actions": []string{"pptx.create"}, "resources": map[string]int{"cpu": 1}},
			{"module": "audio", "actions": []string{"transcribe"}, "resources": map[string]int{"gpu": 1}, "vramGB": 8},
		},
		"maxUses": 3, "ttlMin": 60,
	}, headers)
	if code != 200 {
		t.Fatalf("签发多模块 grant 失败：%d %v", code, body)
	}
	grant := body["grant"].(map[string]any)
	details, _ := grant["authorizationDetails"].([]any)
	if len(details) != 2 {
		t.Fatalf("authorizationDetails 未回显：%v", grant)
	}
	first := details[0].(map[string]any)
	if first["module"] != "office-docs" {
		t.Fatalf("detail module 不对：%v", first)
	}

	// details 不允许 foreground
	code, _ = postWithHeaders(t, s, "/api/approval/grants", map[string]any{
		"scope": "batch", "batchId": "batch-multi-2",
		"authorizationDetails": []map[string]any{
			{"module": "office-docs", "actions": []string{"pptx.create"}, "resources": map[string]int{"foreground": 1}},
		},
	}, headers)
	if code != 400 {
		t.Fatalf("details 带 foreground 应 400，实际 %d", code)
	}
}

func TestGrantAuthorizationDetailsConsumption(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	headers := desktopGrantHeaders(s)
	issue := func(batch string) string {
		code, body := postWithHeaders(t, s, "/api/approval/grants", map[string]any{
			"scope": "batch", "batchId": batch, "audience": "office",
			"authorizationDetails": []map[string]any{
				{"module": "office-docs", "actions": []string{"pptx.create"}, "resources": map[string]int{"cpu": 1}},
				{"module": "audio", "actions": []string{"transcribe"}, "resources": map[string]int{"gpu": 1}, "vramGB": 8},
			},
			"maxUses": 3, "ttlMin": 60,
		}, headers)
		if code != 200 {
			t.Fatalf("issue: %d %v", code, body)
		}
		return body["grant"].(map[string]any)["id"].(string)
	}

	grant1 := issue("batch-multi-match")
	code, body := post(t, s, "/api/tasks", map[string]any{
		"title": "multi-grant-office", "batchId": "batch-multi-match",
		"grantId": grant1, "module": "office-docs", "action": "pptx.create",
		"resources": []string{"cpu"}, "durationMin": 5,
	})
	if code != 200 {
		t.Fatalf("matching detail should approve task: %d %v", code, body)
	}

	grant2 := issue("batch-multi-wrong")
	code, body = post(t, s, "/api/tasks", map[string]any{
		"title": "multi-grant-wrong-action", "batchId": "batch-multi-wrong",
		"grantId": grant2, "module": "office-docs", "action": "pptx.export",
		"resources": []string{"cpu"}, "durationMin": 5,
	})
	if code != 403 || body["error"] != "grant_scope_mismatch" {
		t.Fatalf("wrong action should be rejected: %d %v", code, body)
	}

	grant3 := issue("batch-multi-missing")
	code, body = post(t, s, "/api/tasks", map[string]any{
		"title": "multi-grant-no-scope", "batchId": "batch-multi-missing",
		"grantId": grant3, "resources": []string{"cpu"}, "durationMin": 5,
	})
	if code != 403 || body["error"] != "grant_scope_required" {
		t.Fatalf("missing module/action should be rejected: %d %v", code, body)
	}
}
