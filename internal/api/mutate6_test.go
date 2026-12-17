package api

import (
	"testing"
)

func TestRegistryUpsertAndDelete(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())

	code, body := post(t, s, "/api/registry", map[string]any{
		"name": "Daily-All", "title": "每日", "resources": []string{"gpu", "bogus"},
		"durationMin": 65, "preapproved": true, "kind": "game",
	})
	if code != 200 {
		t.Fatalf("登记失败：%d %v", code, body)
	}
	entry := body["entry"].(map[string]any)
	res := entry["resources"].([]any)
	if len(res) != 1 || res[0] != "gpu" {
		t.Fatalf("未知资源应被过滤：%v", entry["resources"])
	}
	if entry["priority"] != "P2" || entry["enabled"] != true {
		t.Fatalf("默认值不对：%v", entry)
	}

	// 全部资源都不认识 → 退回 cpu（v1 行为）
	code, body = post(t, s, "/api/registry", map[string]any{
		"name": "Weird", "resources": []string{"bogus"},
	})
	if code != 200 {
		t.Fatalf("登记失败：%d %v", code, body)
	}
	if body["entry"].(map[string]any)["resources"].([]any)[0] != "cpu" {
		t.Fatalf("应退回 cpu")
	}

	// 同名更新：覆盖 + 追加到末尾
	code, body = post(t, s, "/api/registry", map[string]any{
		"name": "Daily-All", "title": "每日(改)", "resources": []string{"cpu"}, "durationMin": 10,
	})
	if code != 200 {
		t.Fatalf("更新失败：%d %v", code, body)
	}
	_, st := getDesktop(t, s, "/api/state")
	reg := st["registry"].([]any)
	if len(reg) != 2 {
		t.Fatalf("应仍是 2 条，实际 %d", len(reg))
	}
	last := reg[len(reg)-1].(map[string]any)
	if last["name"] != "Daily-All" || last["title"] != "每日(改)" {
		t.Fatalf("更新后应追加到末尾：%v", last)
	}

	// 参数校验
	if code, _ := post(t, s, "/api/registry", map[string]any{"name": ""}); code != 400 {
		t.Fatalf("缺 name 应 400")
	}
	if code, _ := post(t, s, "/api/registry", map[string]any{
		"name": "x", "durationMin": 0,
	}); code != 400 {
		t.Fatalf("非法 durationMin 应 400")
	}

	// 删除
	code, body = post(t, s, "/api/registry/delete", map[string]any{"name": "Daily-All"})
	if code != 200 || body["removed"] != float64(1) {
		t.Fatalf("删除失败：%d %v", code, body)
	}
	_, st = getDesktop(t, s, "/api/state")
	if len(st["registry"].([]any)) != 1 {
		t.Fatalf("删除后应剩 1 条")
	}
}

func TestHealthIsLightweight(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := getDesktop(t, s, "/api/health")
	if code != 200 || body["stateReadable"] != true {
		t.Fatalf("health 不对：%d %v", code, body)
	}
	// 连续调用应稳定（不每次全表 Load）
	for i := 0; i < 5; i++ {
		if code, _ := getDesktop(t, s, "/api/health"); code != 200 {
			t.Fatalf("第 %d 次 health 失败", i)
		}
	}
}
