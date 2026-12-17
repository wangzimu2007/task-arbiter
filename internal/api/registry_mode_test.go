package api

import (
	"net/http"
	"testing"
)

func TestRegistryModeField(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())

	// 新建 cloud：合法，state 回显。
	code, body := post(t, s, "/api/registry", map[string]any{
		"name": "Cloud-Test", "title": "云游戏后台测试", "resources": []string{"cpu", "network"},
		"mode": "cloud", "preapproved": true, "kind": "game",
	})
	if code != http.StatusOK {
		t.Fatalf("cloud mode 新建失败：%d %v", code, body)
	}
	if e := body["entry"].(map[string]any); e["mode"] != "cloud" {
		t.Fatalf("mode 未回显：%v", e)
	}

	// 更新不传 mode：保留原值。
	code, body = post(t, s, "/api/registry", map[string]any{
		"name": "Cloud-Test", "title": "云游戏后台测试 2", "resources": []string{"cpu", "network"},
		"preapproved": true, "kind": "game",
	})
	if code != http.StatusOK {
		t.Fatalf("更新失败：%d %v", code, body)
	}
	if e := body["entry"].(map[string]any); e["mode"] != "cloud" {
		t.Fatalf("未传 mode 应保留原值：%v", e)
	}

	// 非法枚举。
	code, _ = post(t, s, "/api/registry", map[string]any{
		"name": "Bad-Mode", "resources": []string{"cpu"}, "mode": "cloudy",
	})
	if code != http.StatusBadRequest {
		t.Fatalf("非法 mode 应 400，实际 %d", code)
	}

	// foreground 缺 foreground 资源：只告警，不拒绝（调度侧迁移契约）。
	code, body = post(t, s, "/api/registry", map[string]any{
		"name": "Bad-Fg", "resources": []string{"cpu"}, "mode": "foreground",
	})
	if code != http.StatusOK {
		t.Fatalf("foreground 缺资源应允许并告警，实际 %d %v", code, body)
	}
	if w, _ := body["warnings"].([]any); len(w) == 0 {
		t.Fatalf("foreground 缺资源应产生 warning：%v", body)
	}

	// cloud 带 foreground 资源。
	code, _ = post(t, s, "/api/registry", map[string]any{
		"name": "Bad-Cloud-Fg", "resources": []string{"foreground", "cpu"}, "mode": "cloud",
	})
	if code != http.StatusBadRequest {
		t.Fatalf("cloud 带 foreground 应 400，实际 %d", code)
	}

	// cloud + gpu：拒绝（调度侧迁移契约）。
	code, body = post(t, s, "/api/registry", map[string]any{
		"name": "Cloud-GPU", "resources": []string{"cpu", "gpu"}, "mode": "cloud", "kind": "game",
	})
	if code != http.StatusBadRequest {
		t.Fatalf("cloud+gpu 应 400，实际 %d %v", code, body)
	}

	// 老客户端不传 mode：仍合法，mode 为空。
	code, body = post(t, s, "/api/registry", map[string]any{
		"name": "Legacy", "resources": []string{"cpu"}, "kind": "file",
	})
	if code != http.StatusOK {
		t.Fatalf("旧调用失败：%d %v", code, body)
	}
	if e := body["entry"].(map[string]any); e["mode"] != "" {
		t.Fatalf("旧调用 mode 应为空串：%v", e)
	}

	// state 回显。
	_, st := getDesktop(t, s, "/api/state")
	reg := st["registry"].([]any)
	var cloud map[string]any
	for _, raw := range reg {
		e := raw.(map[string]any)
		if e["name"] == "Cloud-Test" {
			cloud = e
		}
	}
	if cloud == nil || cloud["mode"] != "cloud" {
		t.Fatalf("state 未回显 cloud mode：%v", cloud)
	}
}
