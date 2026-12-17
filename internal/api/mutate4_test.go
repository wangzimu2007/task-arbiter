package api

import (
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

func signinState() *core.State {
	st := freeState()
	st.SigninWindows = []core.Window{{ID: "s1", Title: "早签到",
		Days: []int{1, 2, 3, 4, 5, 6, 7}, Start: "00:00", End: "24:00", Enabled: true}}
	return st
}

func TestSigninDoneUnblocksWindow(t *testing.T) {
	s := newTestServer(t, signinState(), goodProbe())

	// 先确认窗口在拦人
	_, body := post(t, s, "/api/tasks", map[string]any{
		"title": "前台", "resources": map[string]int{"foreground": 1}, "manual": true,
	})
	fg := body["task"].(map[string]any)["id"].(string)
	if code, body := post(t, s, "/api/acquire", map[string]any{"id": fg}); code != 409 || body["error"] != "signin_window" {
		t.Fatalf("窗口应拦前台：%d %v", code, body)
	}

	// 标记完成
	code, body := post(t, s, "/api/signin/done", map[string]any{})
	if code != 200 {
		t.Fatalf("标记完成失败：%d %v", code, body)
	}
	entry := body["entry"].(map[string]any)
	if entry["windowId"] != "s1" || entry["ok"] != true {
		t.Fatalf("标记内容不对：%v", entry)
	}
	// state 里能看到
	_, st := getDesktop(t, s, "/api/state")
	if len(st["signinDone"].([]any)) != 1 {
		t.Fatalf("signinDone 应有一条")
	}
	if st["currentSignin"] != nil {
		t.Fatalf("已签完后 currentSignin 应为 nil")
	}
	// 现在前台任务能拿了（锁屏离开对照通过 B1 的前台闸门）
	r3fixAway(s)
	if code, body = post(t, s, "/api/acquire", map[string]any{"id": fg}); code != 200 {
		t.Fatalf("签完后前台应放行：%d %v", code, body)
	}
}

func TestSigninResetReblocks(t *testing.T) {
	s := newTestServer(t, signinState(), goodProbe())
	if code, _ := post(t, s, "/api/signin/done", map[string]any{}); code != 200 {
		t.Fatalf("标记失败")
	}
	code, body := post(t, s, "/api/signin/reset", map[string]any{})
	if code != 200 || body["removed"] != float64(1) {
		t.Fatalf("重置失败：%d %v", code, body)
	}
	_, body2 := post(t, s, "/api/tasks", map[string]any{
		"title": "前台", "resources": map[string]int{"foreground": 1}, "manual": true,
	})
	code, errBody := post(t, s, "/api/acquire", map[string]any{"id": body2["task"].(map[string]any)["id"]})
	if code != 409 || errBody["error"] != "signin_window" {
		t.Fatalf("重置后应重新拦截：%d %v", code, errBody)
	}
}

func TestSigninReleaseSignedMarksDone(t *testing.T) {
	s := newTestServer(t, signinState(), goodProbe())
	_, body := post(t, s, "/api/tasks", map[string]any{
		"title": "签到", "kind": "signin", "resources": map[string]int{"cpu": 1},
	})
	code, body := post(t, s, "/api/acquire", map[string]any{"id": body["task"].(map[string]any)["id"]})
	if code != 200 {
		t.Fatalf("签到任务应放行：%d %v", code, body)
	}
	leaseID := body["lease"].(map[string]any)["id"].(string)
	// 用 result=signed 释放 → 自动标记完成
	if code, body := post(t, s, "/api/release", map[string]any{"leaseId": leaseID, "result": "signed"}); code != 200 {
		t.Fatalf("释放失败：%d %v", code, body)
	}
	_, st := getDesktop(t, s, "/api/state")
	if len(st["signinDone"].([]any)) != 1 {
		t.Fatalf("result=signed 应自动标记完成，signinDone=%v", st["signinDone"])
	}
	// 非签到任务用 signed 不该产生记录
	s2 := newTestServer(t, signinState(), goodProbe())
	_, b2 := post(t, s2, "/api/tasks", map[string]any{
		"title": "普通", "resources": map[string]int{"cpu": 1}, "manual": true,
	})
	_, b2 = post(t, s2, "/api/acquire", map[string]any{"id": b2["task"].(map[string]any)["id"]})
	lease2 := b2["lease"].(map[string]any)["id"].(string)
	post(t, s2, "/api/release", map[string]any{"leaseId": lease2, "result": "signed"})
	_, st2 := getDesktop(t, s2, "/api/state")
	if len(st2["signinDone"].([]any)) != 0 {
		t.Fatalf("非签到任务不该产生签到记录")
	}
}
