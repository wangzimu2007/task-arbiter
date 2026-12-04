package api

import (
	"strings"
	"testing"
)

// 非桌面来源的 manual/preapproved 只记 warning（strict 模式才降级），
// kind=game 形状不符也只记 warning，不改变当前可用性。
func TestApprovalClaimsAndShapeWarnings(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := postAgent(t, s, "/api/tasks", map[string]any{
		"title": "M7A 测试", "resources": []string{"cpu", "network"},
		"durationMin": 10, "kind": "game", "manual": true,
	})
	if code != 200 {
		t.Fatalf("建任务失败：%d %v", code, body)
	}
	task := body["task"].(map[string]any)
	warns, _ := task["warnings"].([]any)
	var joined []string
	for _, w := range warns {
		joined = append(joined, w.(string))
	}
	text := strings.Join(joined, "\n")
	for _, want := range []string{"非桌面来源自报 manual 已忽略", "kind=game 但未声明 foreground", "kind=game 但未声明 gpu"} {
		if !strings.Contains(text, want) {
			t.Fatalf("缺 warning %q，实际：%v", want, joined)
		}
	}
}
