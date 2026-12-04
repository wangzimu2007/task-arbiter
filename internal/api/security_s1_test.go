package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
	"github.com/wangzimu2007/task-arbiter/internal/core"
)

func TestS1NonDesktopManualIgnored(t *testing.T) {
	s := newTestServer(t, reservedState(), goodProbe())
	code, body := postAgent(t, s, "/api/tasks", map[string]any{
		"title": "非桌面自批", "resources": []string{"cpu"}, "durationMin": 5, "manual": true,
	})
	if code != 200 {
		t.Fatalf("创建应 200：%d %v", code, body)
	}
	task := body["task"].(map[string]any)
	if task["status"] != "pending" {
		t.Fatalf("非桌面 manual 应被忽略并进 pending，实际 %v", task["status"])
	}
	warns := toStrings(task["warnings"])
	if !strings.Contains(strings.Join(warns, "\n"), "非桌面来源自报 manual 已忽略") {
		t.Fatalf("缺 manual ignored warning：%v", warns)
	}
}

func TestS1RegistryPreapprovedDerived(t *testing.T) {
	st := reservedState()
	st.Registry = []core.RegistryEntry{{
		Name: "Known-Background", Title: "Known", Resources: []string{"cpu"},
		DurationMin: 10, Kind: "file", Preapproved: true, Enabled: true,
	}}
	s := newTestServer(t, st, goodProbe())
	code, body := postAgent(t, s, "/api/tasks", map[string]any{
		"title": "Known-Background", "resources": []string{"cpu"}, "durationMin": 10,
	})
	if code != 200 {
		t.Fatalf("创建应 200：%d %v", code, body)
	}
	task := body["task"].(map[string]any)
	if task["status"] != "approved" {
		t.Fatalf("registry preapproved 后台任务应 approved，实际 %v", task["status"])
	}
	if !strings.Contains(strings.Join(toStrings(task["warnings"]), "\n"), "registry") {
		t.Fatalf("缺 registry 派生 warning：%v", task["warnings"])
	}
}

func TestS1TakeoverRequiresKnownTarget(t *testing.T) {
	s := newTestServer(t, freeState(), goodProbe())
	code, body := post(t, s, "/api/tasks", map[string]any{
		"title": "S1 takeover", "resources": []string{"foreground", "cpu"},
		"durationMin": 5, "manual": true,
	})
	if code != 200 {
		t.Fatalf("建任务失败：%d %v", code, body)
	}
	id := body["task"].(map[string]any)["id"].(string)

	// 没有 targetPid：拒绝
	code, body = post(t, s, "/api/acquire", map[string]any{
		"id": id, "foregroundIntent": "takeover",
	})
	if code != 409 || body["code"] != "target_identity_required" {
		t.Fatalf("无 targetPid 应拒绝：%d %v", code, body)
	}

	// provider 未知：拒绝
	code, body = post(t, s, "/api/acquire", map[string]any{
		"id": id, "foregroundIntent": "takeover", "targetPid": 4242,
	})
	if code != 409 || body["code"] != "foreground_probe_unavailable" {
		t.Fatalf("provider 未知应拒绝：%d %v", code, body)
	}

	// provider 已知且匹配：放行
	s.SetForegroundReport(apibase.ForegroundReport{OK: true, PID: 4242, Process: "zenlesszonezero.exe"})
	code, body = post(t, s, "/api/acquire", map[string]any{
		"id": id, "foregroundIntent": "takeover", "targetPid": 4242,
	})
	if code != http.StatusOK {
		t.Fatalf("正确 targetPid 应放行：%d %v", code, body)
	}
}

func toStrings(v any) []string {
	arr, _ := v.([]any)
	out := make([]string, 0, len(arr))
	for _, x := range arr {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
